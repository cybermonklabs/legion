package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/cipherclient"
)

const defaultDispatch = "http://localhost:8766"

func (h hook) configFile() (string, error) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "ENVOY_CONFIG_FILE", "XDG_CONFIG_HOME"} {
		if key == "CLAUDE_CONFIG_DIR" && h.host != agentsession.ClaudeCode {
			continue
		}
		value := h.env(key)
		if value == "" {
			continue
		}
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("%s is not an absolute path", key)
		}
		switch key {
		case "CLAUDE_CONFIG_DIR":
			return filepath.Join(value, "envoy.json"), nil
		case "XDG_CONFIG_HOME":
			return filepath.Join(value, "legion", "envoy.json"), nil
		default:
			return filepath.Clean(value), nil
		}
	}
	return filepath.Join(h.home(), ".config", "legion", "envoy.json"), nil
}

type dispatchSection struct {
	Enabled *bool   `json:"enabled"`
	URL     string  `json:"serverUrl"`
	Token   *string `json:"token"`
}

func readDispatchSection(path string) (dispatchSection, error) {
	var file struct {
		Dispatch json.RawMessage `json:"dispatch"`
	}
	var section dispatchSection
	if err := readJSON(path, &file); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return section, nil
		}
		return section, fmt.Errorf("%s: cannot read envoy.json", path)
	}
	if file.Dispatch != nil {
		decoder := json.NewDecoder(strings.NewReader(string(file.Dispatch)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&section); err != nil || string(file.Dispatch) == "null" {
			return section, fmt.Errorf("%s: invalid dispatch section", path)
		}
	}
	if section.URL != "" && !validHTTPURL(section.URL) {
		return section, fmt.Errorf("%s: dispatch.serverUrl must be an http or https URL", path)
	}
	return section, nil
}

func validHTTPURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func sameOrigin(a, b string) bool {
	if !validHTTPURL(a) || !validHTTPURL(b) {
		return false
	}
	one, _ := url.Parse(a)
	two, _ := url.Parse(b)
	port := func(u *url.URL) string {
		if u.Port() != "" {
			return u.Port()
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return one.Scheme == two.Scheme && strings.EqualFold(one.Hostname(), two.Hostname()) && port(one) == port(two)
}

type dispatchTarget struct {
	base       string
	public     string
	bearer     string
	command    string
	commandDir string
	credential func(http.RoundTripper) (http.RoundTripper, error)
	asOf       string
}

func (d dispatchTarget) enabled() bool {
	return d.bearer != "" || d.command != "" || d.credential != nil
}

func (h hook) dispatchSettings(cwd, session string) (dispatchTarget, error) {
	path, err := h.configFile()
	if err != nil {
		return dispatchTarget{}, err
	}
	own, err := readDispatchSection(path)
	if err != nil {
		return dispatchTarget{}, err
	}
	if own.Enabled != nil && !*own.Enabled {
		return dispatchTarget{}, nil
	}
	explicit := h.env("DISPATCH_URL")
	checkoutPath := filepath.Join(cwd, ".envoy", "envoy.json")
	var checkout dispatchSection
	if explicit == "" && checkoutPath != path {
		checkout, err = readDispatchSection(checkoutPath)
		if err != nil {
			return dispatchTarget{}, err
		}
		if checkout.Enabled != nil && !*checkout.Enabled {
			return dispatchTarget{}, nil
		}
	}
	if explicit == "" && own.URL == "" && checkout.URL == "" && (own.Enabled == nil || !*own.Enabled) {
		return dispatchTarget{}, nil
	}
	if explicit != "" && !validHTTPURL(explicit) {
		return dispatchTarget{}, errors.New("DISPATCH_URL must be an http or https URL")
	}
	base := strings.TrimRight(first(explicit, checkout.URL, own.URL, defaultDispatch), "/")
	public := strings.TrimRight(first(h.env("DISPATCH_PUBLIC_URL"), base), "/")
	if h.env("DISPATCH_PUBLIC_URL") != "" && !validHTTPURL(public) {
		return dispatchTarget{}, errors.New("DISPATCH_PUBLIC_URL must be an http or https URL")
	}
	d := dispatchTarget{base: base, public: public}
	files, set, err := cipherclient.DispatchTokenFiles(h.env)
	if err != nil {
		return d, err
	}
	if set {
		if own.Token != nil {
			return d, fmt.Errorf("dispatch.token in %s cannot be used beside the Dispatch broker token files", path)
		}
		d.credential = func(base http.RoundTripper) (http.RoundTripper, error) {
			return cipherclient.NewTokenFilesTransport(files, base)
		}
		return d, nil
	}
	read := h.env("DISPATCH_TOKEN_BROKER_READ")
	forced := h.env("DISPATCH_TOKEN_BROKER")
	asOf := h.env("DISPATCH_TOKEN_BROKER_AS_OF")
	if read != "" && read != "1" {
		return d, errors.New("DISPATCH_TOKEN_BROKER_READ takes 1")
	}
	if asOf != "" && read != "1" {
		return d, errors.New("DISPATCH_TOKEN_BROKER_AS_OF requires DISPATCH_TOKEN_BROKER_READ=1")
	}
	if forced != "" && forced != "1" {
		return d, errors.New("DISPATCH_TOKEN_BROKER takes 1")
	}
	if forced != "1" && read == "" && h.env("CIPHER_TOKEN_FILE") == "" && h.env(cipherclient.IdentityVar) != cipherclient.IdentityTokenFile {
		switch {
		case checkout.URL != "":
			d, err = d.fileCredential(checkout, checkoutPath, true)
		case h.env("DISPATCH_TOKEN_FILE") != "":
			name := h.env("DISPATCH_TOKEN_FILE")
			data, readErr := readLimited(name)
			if readErr != nil {
				return d, errors.New("DISPATCH_TOKEN_FILE could not be read")
			}
			d.bearer = strings.TrimSpace(string(data))
			if d.bearer == "" {
				return d, errors.New("DISPATCH_TOKEN_FILE is empty")
			}
		case h.env("DISPATCH_TOKEN") != "":
			d.bearer = strings.TrimSpace(h.env("DISPATCH_TOKEN"))
		case own.Token != nil:
			d, err = d.fileCredential(own, path, false)
		}
		if err != nil || d.enabled() {
			return d, err
		}
	}
	if checkout.URL == "" {
		d.credential, err = h.dispatchCredential(d.base, session, read == "1", asOf)
		d.asOf = asOf
		if err != nil || d.enabled() {
			return d, err
		}
	}
	if explicit == "" {
		return d, fmt.Errorf("%s: dispatch is enabled and no token is: set dispatch.token, or DISPATCH_TOKEN or DISPATCH_TOKEN_FILE", path)
	}
	return d, fmt.Errorf("DISPATCH_URL is set and no token is: set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE, or dispatch.token in %s", path)
}

func (d dispatchTarget) fileCredential(section dispatchSection, path string, checkout bool) (dispatchTarget, error) {
	if section.Token == nil {
		return d, fmt.Errorf("%s: dispatch.serverUrl needs dispatch.token", path)
	}
	if !sameOrigin(d.base, first(section.URL, defaultDispatch)) {
		return d, fmt.Errorf("dispatch.token in %s is for a different Dispatch origin", path)
	}
	token := strings.TrimSpace(*section.Token)
	if command, ok := strings.CutPrefix(token, "!"); ok {
		if checkout {
			return d, fmt.Errorf("%s: dispatch.token is a command, which a checkout's envoy.json cannot run", path)
		}
		d.command, d.commandDir = command, filepath.Dir(path)
	} else {
		d.bearer = token
	}
	return d, nil
}

func (h hook) dispatchCredential(base, session string, read bool, asOf string) (func(http.RoundTripper) (http.RoundTripper, error), error) {
	identity := h.env(cipherclient.IdentityVar)
	if identity == "" && h.env("CIPHER_TOKEN_FILE") != "" {
		identity = cipherclient.IdentityTokenFile
	}
	if identity == "" || identity != cipherclient.IdentityTokenFile && h.env(cipherclient.BrokerURLVar) == "" {
		return nil, nil
	}
	endpoint, err := url.Parse(base)
	if err != nil {
		return nil, errors.New("cannot name the Dispatch credential origin")
	}
	getenv := func(key string) string {
		if key == cipherclient.IdentityVar {
			return identity
		}
		return h.env(key)
	}
	cred, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
		Getenv: getenv, Origin: endpoint.Scheme + "://" + endpoint.Host,
		Session: session, Read: read, AsOf: asOf, UserAgent: "agent-host-hook",
	})
	if err != nil {
		return nil, err
	}
	return func(base http.RoundTripper) (http.RoundTripper, error) { return cred.Transport(base), nil }, nil
}

func (d dispatchTarget) resolveCommand(ctx context.Context) (dispatchTarget, error) {
	if d.command == "" {
		return d, nil
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", d.command)
	cmd.Dir = d.commandDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.Output()
	if err != nil {
		return d, errors.New("a \"!\" command in envoy.json did not yield a Dispatch token")
	}
	d.bearer = strings.TrimSpace(string(out))
	d.command = ""
	if d.bearer == "" || strings.ContainsAny(d.bearer, "\r\n\t ") {
		return d, errors.New("a \"!\" command in envoy.json did not print one Dispatch token")
	}
	return d, nil
}

type dispatchRefusal struct {
	status  int
	code    string
	missing bool
}

func (r *dispatchRefusal) Error() string {
	if r.code != "" {
		return fmt.Sprintf("Dispatch returned HTTP %d (%s)", r.status, r.code)
	}
	return fmt.Sprintf("Dispatch returned HTTP %d", r.status)
}

type dispatchRoundTrip func(*http.Request) (*http.Response, error)

func (f dispatchRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (d dispatchTarget) request(ctx context.Context, path string, query url.Values) (*http.Request, error) {
	d, err := d.resolveCommand(ctx)
	if err != nil {
		return nil, err
	}
	address := d.base + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("cannot form the Dispatch read")
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "agent-host-hook")
	if d.credential == nil {
		request.Header.Set("Authorization", "Bearer "+d.bearer)
		return request, nil
	}
	var signed *http.Request
	signer, err := d.credential(dispatchRoundTrip(func(r *http.Request) (*http.Response, error) {
		signed = r
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	}))
	if err != nil {
		return nil, err
	}
	response, err := signer.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	_ = response.Body.Close()
	return signed, nil
}

func (d dispatchTarget) read(ctx context.Context, path string, query url.Values, target any) (http.Header, error) {
	request, err := d.request(ctx, path, query)
	if err != nil {
		return nil, err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("could not reach Dispatch")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, fileLimit+1))
	if err != nil {
		return response.Header, err
	}
	if len(body) > fileLimit {
		return response.Header, errors.New("Dispatch response exceeds 4 MiB")
	}
	auth := request.Header.Get("Authorization")
	_, token, _ := strings.Cut(auth, " ")
	if reflectsCredential(body, auth, token, request.Header.Get("DPoP")) {
		return nil, errors.New("Dispatch returned the credential used for the read")
	}
	if response.StatusCode != 200 {
		var info struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &info)
		missing := response.StatusCode == 404 && info.Code == "NOT_FOUND" && info.Error == "no route for GET "+path
		return response.Header, &dispatchRefusal{status: response.StatusCode, code: info.Code, missing: missing}
	}
	if err := json.Unmarshal(body, target); err != nil {
		return response.Header, errors.New("Dispatch did not return a readable JSON answer")
	}
	return response.Header, nil
}

func reflectsCredential(body []byte, values ...string) bool {
	for _, value := range values {
		if value != "" && bytes.Contains(body, []byte(value)) {
			return true
		}
	}
	if !bytes.ContainsRune(body, '\\') {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	for {
		value, err := decoder.Token()
		if err != nil {
			return false
		}
		if text, ok := value.(string); ok {
			for _, secret := range values {
				if secret != "" && strings.Contains(text, secret) {
					return true
				}
			}
		}
	}
}
