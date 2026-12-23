package leakguard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

type transportError struct {
	program string
	said    string
}

func (e *transportError) Error() string {
	return e.program + " could not reach GitHub: " + e.said
}

type stoppedAfterAnswerError struct {
	stop, status string
}

func (e *stoppedAfterAnswerError) Error() string {
	return "gh's read was stopped by its bound after GitHub answered (" + e.status + "): " + e.stop
}

const gitHubAPIHost = "api.github.com"

const gitHubAPI = "https://" + gitHubAPIHost

var ghTransportFailures = []string{
	"net/http: TLS handshake timeout",
	"i/o timeout",
	"connection reset by peer",
	"connection refused",
	"context deadline exceeded (Client.Timeout exceeded while awaiting headers)",
	"EOF",
}

func ghTransportFailure(status int, stdout, stderr, slug string) *transportError {
	if status == 0 || strings.TrimSpace(stdout) != "" {
		return nil
	}
	line := strings.TrimSpace(stderr)
	if strings.ContainsAny(line, "\r\n") {
		return nil
	}
	cause, ok := strings.CutPrefix(line, `Get "`+gitHubAPI+"/repos/"+slug+`": `)
	if !ok {
		return nil
	}
	for _, failure := range ghTransportFailures {
		if strings.HasSuffix(cause, failure) {
			return &transportError{program: "gh", said: line}
		}
	}
	return nil
}

var ghReadBound = 8 * time.Second

func init() {
	programbound.Register(&ghReadBound, &curlBound)
}

const curlReserve = 5 * time.Second

func (g *Guard) ghReadContext(ctx context.Context) (bounded context.Context, cancel context.CancelFunc, whole bool) {
	bound := ownBound(g.ghReadBound, &ghReadBound)
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline) - cmp.Or(g.curlReserve, curlReserve)
		if left <= 0 {
			return ctx, func() {}, false
		}
		if left < bound {
			bounded, cancel = g.withGhReadBound(ctx, left)
			return bounded, cancel, false
		}
	}
	bounded, cancel = g.withGhReadBound(ctx, bound)
	return bounded, cancel, true
}

func (g *Guard) withGhReadBound(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	if g.ghReadDeadline != nil {
		return g.ghReadDeadline(ctx, bound)
	}
	return context.WithTimeout(ctx, bound)
}

func stoppedByItsOwnBound(ctx context.Context, err error) (*stoppedError, bool) {
	var stopped *stoppedError
	return stopped, errors.As(err, &stopped) && ctx.Err() == nil
}

func ghStoppedByItsBound(ctx context.Context, err error, stdout, stderr string, whole bool) error {
	stopped, own := stoppedByItsOwnBound(ctx, err)
	if !own {
		return nil
	}
	if httpStatus, _ := responseHeaders(stdout); httpStatus != 0 {
		if whole {
			return nil
		}
		status, _, _ := statusLine(stdout)
		return &stoppedAfterAnswerError{stop: stopped.Error(), status: status}
	}
	line, _, _ := strings.Cut(strings.TrimSpace(stderr), "\n")
	line = strings.TrimSpace(line)
	message := stopped.Error()
	if line != "" {
		message += ": " + line
	}
	return &transportError{program: "gh", said: message}
}

var errNoCurlRead = errors.New("the read through curl could not be made")

var errNoTimeForCurl = errors.New("too little of the caller's bound is left for the read through curl")

func (g *Guard) readWithoutGh(ctx context.Context, slug string, ghFailed error) (Visibility, VisibilitySource, error) {
	if g.opts.NoDirectGitHub {
		visibility, err := g.lsRemote(ctx, g.lsRemoteOrigin(), slug)
		if err != nil {
			return "", "", fmt.Errorf("%w; anonymous git ls-remote could not establish public visibility: %w", ghFailed, err)
		}
		return visibility, VisibilityFromLsRemote, nil
	}
	visibility, err := g.curlVisibility(ctx, slug)
	var limited *rateLimitError
	switch {
	case err == nil:
		return visibility, VisibilityFromCurl, nil
	case errors.As(err, &limited):
		visibility, source, err := g.readWithoutREST(ctx, slug, limited)
		if err != nil {
			return "", "", fmt.Errorf("%w; the read through curl: %w", ghFailed, err)
		}
		return visibility, source, nil
	case errors.As(err, new(*transportError)), errors.Is(err, errNoCurlRead):
		visibility, lsErr := g.lsRemote(ctx, g.lsRemoteOrigin(), slug)
		if lsErr != nil {
			return "", "", fmt.Errorf("%w, %w, and git ls-remote could not answer: %w", ghFailed, err, lsErr)
		}
		return visibility, VisibilityFromLsRemote, nil
	case errors.Is(err, errNoTimeForCurl):
		return "", "", fmt.Errorf("%w, and %w", ghFailed, err)
	default:
		return "", "", fmt.Errorf("%w, and curl could not answer: %w", ghFailed, err)
	}
}

var curlBound = 20 * time.Second

const curlMargin = 500 * time.Millisecond

const curlLeast = time.Second

func curlTime(deadline time.Time) (time.Duration, bool) {
	left := time.Until(deadline) - curlMargin
	return left, left >= curlLeast
}

const curlProgram = "/usr/bin/curl"

func (g *Guard) curlVisibility(ctx context.Context, slug string) (Visibility, error) {
	bounded, cancel := context.WithTimeout(ctx, programbound.Of(&curlBound))
	defer cancel()
	deadline, _ := bounded.Deadline()
	if _, ok := curlTime(deadline); !ok {
		return "", errNoTimeForCurl
	}
	if err := g.curlMissing(); err != nil {
		return "", err
	}
	source := VisibilityTokenOf(g.base())
	token, err := g.ghToken(bounded, slug, source)
	switch {
	case err != nil && ctx.Err() != nil:
		return "", err
	case err != nil:
		return "", fmt.Errorf("%w: %w", errNoCurlRead, err)
	}
	response, err := g.CurlGet(bounded, "repos/"+slug, token, source)
	if err != nil {
		if stopped, own := stoppedByItsOwnBound(ctx, err); own {
			return "", &transportError{program: "curl", said: stopped.Error()}
		}
		return "", err
	}
	return curlAnswer(response.Exit, response.Stdout, response.Stderr, slug)
}

func (g *Guard) curlMissing() error {
	if info, err := os.Stat(g.curl); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: there is no curl at %s", errNoCurlRead, g.curl)
	}
	return nil
}

func (g *Guard) CurlGet(ctx context.Context, path, token string, source TokenSource) (CurlResponse, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return CurlResponse{}, errors.New("the read through curl has no deadline, which curl's --max-time needs")
	}
	maxTime, ok := curlTime(deadline)
	if !ok {
		return CurlResponse{}, errNoTimeForCurl
	}
	if err := g.curlMissing(); err != nil {
		return CurlResponse{}, err
	}
	if strings.ContainsAny(token, "\r\n") {
		return CurlResponse{}, fmt.Errorf("%w: the token holds a line break, which would add a header of its own to the request", errNoCurlRead)
	}
	if ctx.Err() != nil {
		return CurlResponse{}, ctx.Err()
	}
	var output func(io.Writer) (io.Writer, func(int))
	exit := -1
	if g.opts.OnCurl != nil {
		output = func(stderr io.Writer) (io.Writer, func(int)) {
			return stderr, func(status int) { exit = status }
		}
	}
	var stderr bytes.Buffer
	status, printed, err := g.run(ctx, child{
		argv: []string{g.curl, "-q", "--no-netrc", "--silent", "--show-error", "--include", "--suppress-connect-headers",
			"--globoff", "--proto", "=https", "--max-time", strconv.FormatFloat(maxTime.Seconds(), 'f', 1, 64),
			"--header", "@-", "--header", "Accept: application/vnd.github+json", "--header", "X-GitHub-Api-Version: 2022-11-28",
			gitHubAPI + "/" + path},
		inherit: func(base []string) func(name, value string) bool { return TokenChildKeeps(base, source, token) },
		stdin:   strings.NewReader("Authorization: Bearer " + token + "\n"),
		stderr:  &stderr,
		output:  output,
	})
	response := CurlResponse{Exit: status, Stdout: printed, Stderr: stderr.String()}
	if err != nil {
		err = procgroup.Said(err, visibilityBody(printed)+"\n"+response.Stderr)
	}
	if g.opts.OnCurl != nil {
		response.Exit = exit
		g.opts.OnCurl(path, response)
	}
	if err != nil {
		return CurlResponse{}, err
	}
	return response, nil
}

type CurlResponse struct {
	Exit   int
	Stdout string
	Stderr string
}

func (r CurlResponse) Status() (int, map[string]string) { return responseHeaders(r.Stdout) }

func (r CurlResponse) Body() string { return visibilityBody(r.Stdout) }

func (r CurlResponse) RateLimit() error {
	if limited := rateLimitFrom(r.Stdout); limited != nil {
		return limited
	}
	return nil
}

func (r CurlResponse) Unreached() error {
	if httpStatus, _ := r.Status(); !curlUnreached(r.Exit, httpStatus) {
		return nil
	}
	return &transportError{program: "curl", said: fmt.Sprintf("exit %d: %s", r.Exit, said(r.Body(), r.Stderr))}
}

type TokenSource int

const (
	DirectoryToken TokenSource = iota
	CallersToken
)

func TokenOf(environ []string) TokenSource {
	if _, token := callersToken(environ); token != "" {
		return CallersToken
	}
	return DirectoryToken
}

func VisibilityTokenOf(environ []string) TokenSource {
	_, token := callersToken(environ)
	if NamesAirlock(environ) && strings.HasPrefix(token, cipheraddr.PlaceholderPrefix) {
		return DirectoryToken
	}
	return TokenOf(environ)
}

func callersToken(environ []string) (name, token string) {
	for _, name = range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token = value(environ, name); token != "" {
			return name, token
		}
	}
	return "", ""
}

func TokenChildKeeps(environ []string, source TokenSource, token string) func(name, value string) bool {
	airlocked := source == DirectoryToken && NamesAirlock(environ)
	placeholder := airlocked && strings.HasPrefix(token, cipheraddr.PlaceholderPrefix)
	return func(name, val string) bool {
		switch {
		case placeholder:
			return tokenChildNames[name] || name == "SSL_CERT_FILE" || name == "GIT_SSL_CAINFO"
		case !tokenChildNames[name]:
			return false
		case !airlocked:
			return true
		case name == "ALL_PROXY" || name == "all_proxy":
			return false
		}
		return !cipheraddr.NamesAirlockProxy(val)
	}
}

func NamesAirlock(environ []string) bool {
	return cipheraddr.NamesAirlockProxy(value(environ, "HTTPS_PROXY")) || cipheraddr.NamesAirlockProxy(value(environ, "https_proxy"))
}

var tokenChildNames = map[string]bool{
	"PATH": true, "HOME": true, "TMPDIR": true, "TERM": true, "TZ": true, "LANG": true,
	"LC_ADDRESS": true, "LC_ALL": true, "LC_COLLATE": true, "LC_CTYPE": true, "LC_IDENTIFICATION": true,
	"LC_MEASUREMENT": true, "LC_MESSAGES": true, "LC_MONETARY": true, "LC_NAME": true, "LC_NUMERIC": true,
	"LC_PAPER": true, "LC_TELEPHONE": true, "LC_TIME": true,
	"HTTPS_PROXY": true, "https_proxy": true, "HTTP_PROXY": true, "http_proxy": true,
	"ALL_PROXY": true, "all_proxy": true, "NO_PROXY": true, "no_proxy": true,
}

var curlTransportExits = []int{5, 6, 7, 28, 35, 52, 55, 56}

func curlUnreached(exit, httpStatus int) bool {
	return httpStatus == 0 && slices.Contains(curlTransportExits, exit)
}

func curlAnswer(status int, stdout, stderr, slug string) (Visibility, error) {
	body := visibilityBody(stdout)
	httpStatus, _ := responseHeaders(stdout)
	if status != 0 {
		if curlUnreached(status, httpStatus) {
			return "", &transportError{program: "curl", said: fmt.Sprintf("exit %d: %s", status, said(body, stderr))}
		}
		return "", fmt.Errorf("curl's read of repos/%s exited %d: %s", shownText(slug), status, said(body, stderr))
	}
	if limited := rateLimitFrom(stdout); limited != nil {
		return "", limited
	}
	if httpStatus == http.StatusNotFound {
		return "", &notFoundError{slug: slug}
	}
	if httpStatus != http.StatusOK {
		return "", fmt.Errorf("curl's read of repos/%s answered the status %d: %s", shownText(slug), httpStatus, said(body, stderr))
	}
	var answer struct {
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		return "", fmt.Errorf("curl's read of repos/%s answered a body that is not JSON: %v", shownText(slug), err)
	}
	switch visibility := Visibility(strings.ToLower(strings.TrimSpace(answer.Visibility))); visibility {
	case Public, Private, Internal:
		return visibility, nil
	default:
		return "", fmt.Errorf("curl's read of repos/%s answered no visibility GitHub reports", shownText(slug))
	}
}

func (g *Guard) ghToken(ctx context.Context, slug string, source TokenSource) (string, error) {
	if source == CallersToken {
		switch name, token := callersToken(g.base()); {
		case token == "":
		case strings.ContainsAny(token, "\r\n"):
			return "", fmt.Errorf("%s holds a line break", name)
		default:
			return token, nil
		}
	}
	argv := []string{"gh", "auth", "git-credential", "get"}
	if g.opts.GitCredentialHelper != "" {
		argv = []string{g.opts.GitCredentialHelper, "git-credential", "get"}
	}
	name := strings.Join(argv[:len(argv)-1], " ")
	var stderr bytes.Buffer
	status, printed, err := g.run(ctx, child{
		argv:   argv,
		stdin:  strings.NewReader("protocol=https\nhost=github.com\npath=" + slug + ".git\n\n"),
		stderr: &stderr,
	})
	if err != nil {
		return "", procgroup.Said(err, stderr.String())
	}
	if status != 0 {
		return "", fmt.Errorf("%s get exited %d: %s", name, status, said("", stderr.String()))
	}
	token := ""
	for line := range strings.Lines(printed) {
		if password, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "password="); ok {
			token = password
		}
	}
	switch {
	case token == "":
		return "", fmt.Errorf("%s get answered no password", name)
	case strings.ContainsAny(token, "\r\n"):
		return "", fmt.Errorf("%s get answered a password that holds a line break", name)
	}
	return token, nil
}
