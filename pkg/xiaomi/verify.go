package xiaomi

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const accountURL = "https://account.xiaomi.com"

// CodeReader asks the user for the verification code sent by Xiaomi.
// It can be replaced, for example, in tests or non-interactive environments.
var CodeReader = func(prompt string) (string, error) {
	// don't block Docker or Home Assistant, where nobody can type the code
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return "", errors.New("xiaomi: verification code required, run the program once in a terminal")
	}
	fmt.Print(prompt)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("xiaomi: verification code required, run the program in a terminal")
	}
	return strings.TrimSpace(line), nil
}

// verifyIdentity handles the Xiaomi "identity verification" step (code sent by email).
// Returns a token in "userId:passToken" format.
func (c *Client) verifyIdentity(notificationURL string) (string, error) {
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Timeout: time.Minute, Jar: jar}

	u, err := url.Parse(notificationURL)
	if err != nil {
		return "", err
	}
	context := u.Query().Get("context")

	// 1. open verification page (sets session cookies)
	if err = getAndClose(client, notificationURL); err != nil {
		return "", err
	}

	query := url.Values{
		"sid":     {c.sid},
		"context": {context},
		"_locale": {"en_US"},
	}

	// 2. list verification options (sets identity_session cookie)
	if err = getAndClose(client, accountURL+"/identity/list?"+query.Encode()); err != nil {
		return "", err
	}

	ick := cookieValue(jar, "ick")

	// 3. send code by email
	query.Set("_dc", strconv.FormatInt(time.Now().UnixMilli(), 10))
	query.Set("mask", "0")
	form := url.Values{
		"retry": {"0"},
		"icode": {""},
		"_json": {"true"},
		"ick":   {ick},
	}
	res, err := client.PostForm(accountURL+"/identity/auth/sendEmailTicket?"+query.Encode(), form)
	if err != nil {
		return "", err
	}
	var send struct {
		Code int    `json:"code"`
		Desc string `json:"desc"`
		Tips string `json:"tips"`
	}
	if err = readIdentityJSON(res, &send); err != nil {
		return "", fmt.Errorf("xiaomi: can't send verification email: %w", err)
	}
	if send.Code != 0 {
		return "", fmt.Errorf("xiaomi: can't send verification email (code %d): %s", send.Code, send.Desc+send.Tips)
	}

	code, err := CodeReader("Xiaomi sent a verification code to your email. Enter it here and press Enter: ")
	if err != nil {
		return "", err
	}
	if code == "" {
		return "", errors.New("xiaomi: empty verification code")
	}

	// 4. verify code
	query.Set("_dc", strconv.FormatInt(time.Now().UnixMilli(), 10))
	query.Set("_flag", "8")
	form = url.Values{
		"_flag":  {"8"},
		"ticket": {code},
		"trust":  {"true"},
		"_json":  {"true"},
		"ick":    {ick},
	}
	res, err = client.PostForm(accountURL+"/identity/auth/verifyEmail?"+query.Encode(), form)
	if err != nil {
		return "", err
	}
	var verify struct {
		Code     int    `json:"code"`
		Desc     string `json:"desc"`
		Tips     string `json:"tips"`
		Location string `json:"location"`
	}
	if err = readIdentityJSON(res, &verify); err != nil {
		return "", fmt.Errorf("xiaomi: can't verify code: %w", err)
	}
	if verify.Code != 0 || verify.Location == "" {
		return "", fmt.Errorf("xiaomi: wrong or expired verification code (code %d): %s", verify.Code, verify.Desc+verify.Tips)
	}

	// 5. finish login, Xiaomi sets userId and passToken cookies
	if err = getAndClose(client, verify.Location); err != nil {
		return "", err
	}

	userID := cookieValue(jar, "userId")
	passToken := cookieValue(jar, "passToken")

	// fallback: ask the login service directly, it returns the token for a verified session
	if res, err = client.Get(accountURL + "/pass/serviceLogin?_json=true&sid=" + c.sid); err == nil {
		if body, err := readLoginResponse(res); err == nil {
			var login loginResponse2
			if json.Unmarshal(body, &login) == nil && login.PassToken != "" && login.UserId != 0 {
				userID = strconv.FormatInt(login.UserId, 10)
				passToken = login.PassToken
			}
		}
	}
	if userID == "" || passToken == "" {
		return "", errors.New("xiaomi: verification finished, but no login token was received")
	}

	return userID + ":" + passToken, nil
}

func getAndClose(client *http.Client, url string) error {
	res, err := client.Get(url)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	return res.Body.Close()
}

func readIdentityJSON(res *http.Response, v any) error {
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}

	body = []byte(strings.TrimPrefix(string(body), loginPrefix))

	if err = json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("unexpected response (HTTP %d)", res.StatusCode)
	}
	return nil
}

func cookieValue(jar http.CookieJar, name string) string {
	for _, host := range []string{accountURL, "https://account.xiaomi.com/pass", "https://account.xiaomi.com/identity"} {
		u, _ := url.Parse(host)
		for _, c := range jar.Cookies(u) {
			if c.Name == name {
				return c.Value
			}
		}
	}
	return ""
}
