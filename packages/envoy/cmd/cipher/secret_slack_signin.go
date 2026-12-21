// packages/envoy/cmd/cipher/secret_slack_signin.go
//
// The Slack sign-in `secret create` and `secret set` run in place of reading the value, given
// --slack-client-id: an OAuth authorization code grant with PKCE (RFC 7636) at the endpoints the
// Slack MCP server's authorization metadata names
// (https://mcp.slack.com/.well-known/oauth-authorization-server), whose sign-in the form stores as
// a slack-login secret's value (secrets.EncodeSlackLogin), the seed of the refresh chain the broker
// keeps for it. Nothing it prints or puts in an error holds a token, the code, the verifier or a
// body of Slack's.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redirects"
)

// slackTokenURL is the method the sign-in trades the code at, slackResourceMetadataURL the Slack
// MCP server's protected-resource metadata (RFC 9728), whose scopes the link asks for, and
// slackRevokeURL the method that revokes the access token of a sign-in that came back too late to
// store; tests point them at a stand-in.
var (
	slackTokenURL            = slackTokenMethod
	slackResourceMetadataURL = "https://mcp.slack.com/.well-known/oauth-protected-resource"
	slackRevokeURL           = "https://slack.com/api/auth.revoke"
)

const (
	// slackAuthorizeURL is Slack's authorization endpoint, which the sign-in's link opens.
	slackAuthorizeURL = "https://slack.com/oauth/v2_user/authorize"
	// slackTokenMethod is the token_url a stored sign-in names, where the broker refreshes it.
	slackTokenMethod = "https://slack.com/api/oauth.v2.user.access"
	// slackResource is the RFC 8707 resource the sign-in asks for, the Slack MCP server; the broker
	// asks for it again at each refresh.
	slackResource = "https://mcp.slack.com"
	// slackAnswerLimit bounds how much of Slack's answer to the exchange, and of the Slack MCP
	// server's metadata, is read.
	slackAnswerLimit = 1 << 20
	// slackCodeLimit bounds the length of a code of Slack's that a refusal names.
	slackCodeLimit = 64
	// slackRevokeBound bounds the revoke of a sign-in that came back too late to store, which the
	// person waits on after the create has already given up.
	slackRevokeBound = 10 * time.Second
)

// slackRedirectPage is what the listener answers the browser Slack sends back.
const slackRedirectPage = "agent-secrets has Slack's answer to the sign-in. Return to the terminal, which says whether the sign-in is stored.\n"

const defaultSlackRedirectURI = "http://localhost:3118/callback"

// slackSignInFlags are --slack-client-id and --slack-redirect-uri, which create and set register
// on their flag sets (addSlackSignInFlags) and read once those are parsed.
type slackSignInFlags struct {
	flags                 *flagSet
	clientID, redirectURI string
}

func addSlackSignInFlags(flags *flagSet) *slackSignInFlags {
	s := &slackSignInFlags{flags: flags}
	flags.StringVar(&s.clientID, "slack-client-id", "", "the client id of a Slack app: rather than read a value, sign in to Slack with that app (OAuth with PKCE) and store the sign-in, for a slack-login secret alone")
	flags.StringVar(&s.redirectURI, "slack-redirect-uri", defaultSlackRedirectURI, "with --slack-client-id, a redirect URL the Slack app names, http://localhost:PORT/PATH or http://127.0.0.1:PORT/PATH: the form listens there, on 127.0.0.1, for the browser Slack sends back")
	return s
}

// signsIn reports whether the command line named --slack-client-id, so the form signs in to Slack
// rather than reading a value.
func (s *slackSignInFlags) signsIn() bool { return flagGiven(s.flags, "slack-client-id") }

// check refuses, as a usage error, --slack-redirect-uri without --slack-client-id, a client id that
// is empty or white space alone, and a redirect the sign-in cannot listen at (slackRedirect).
func (s *slackSignInFlags) check() error {
	if !s.signsIn() {
		if flagGiven(s.flags, "slack-redirect-uri") {
			return usageErr{errors.New("--slack-redirect-uri is read with --slack-client-id alone")}
		}
		return nil
	}
	if strings.TrimSpace(s.clientID) == "" {
		return usageErr{errors.New("--slack-client-id names the client id of the Slack app to sign in with")}
	}
	_, _, err := slackRedirect(s.redirectURI)
	return err
}

// checkType refuses --slack-client-id, as a usage error, where the secret's type is not
// slack-login: secretType is the type the write leaves ("" or none for none), and whose says where
// the form read it.
func (s *slackSignInFlags) checkType(secretType, whose string) error {
	if !s.signsIn() || secretType == policy.TypeSlackLogin {
		return nil
	}
	if secretType == "" {
		secretType = tagNone
	}
	return usageErr{fmt.Errorf("--slack-client-id stores a Slack sign-in, which a %s secret alone holds, and %s names %s", policy.TypeSlackLogin, whose, secretType)}
}

// checkTeams refuses a sign-in through a broker that names no Slack workspace it serves a sign-in
// made in (Settings.SlackTeams, BROKER_SLACK_TEAMS): it would serve nothing the form stored. The
// forms call it before they write anything, and slackSignIn again before it prints a link.
func (s *slackSignInFlags) checkTeams(teams []string) error {
	if !s.signsIn() || len(teams) > 0 {
		return nil
	}
	return errNoSlackTeams
}

// errNoSlackTeams is checkTeams' refusal.
var errNoSlackTeams = errors.New("the broker names no Slack workspace it serves a sign-in made in (its BROKER_SLACK_TEAMS), so it would serve none: nothing was signed in or written. Ask the broker's operator to name the workspace")

// args are the two flags as the command line named them, for the command line a failure names to
// run again; none where the form reads a value.
func (s *slackSignInFlags) args() []string {
	if !s.signsIn() {
		return nil
	}
	args := []string{"--slack-client-id", s.clientID}
	if flagGiven(s.flags, "slack-redirect-uri") {
		args = append(args, "--slack-redirect-uri", s.redirectURI)
	}
	return args
}

// value is the value the form stores for the secret name: the Slack sign-in (slackSignIn) where the
// command line named --slack-client-id, and otherwise the value readSecretValue reads. rerun is the
// form's command line, which a failure names to run again, teams the Slack workspaces the broker
// serves a sign-in made in (Settings.SlackTeams), and deadline when the form stops waiting, the
// zero time for never.
func (s *slackSignInFlags) value(form, name, rerun string, teams []string, deadline time.Time, stderr io.Writer) (string, error) {
	if s.signsIn() {
		return slackSignIn(form, s.clientID, s.redirectURI, rerun, teams, deadline, stderr)
	}
	return readSecretValue(name, rerun, deadline, stderr)
}

// slackSignIn signs in to Slack with the app clientID and answers the sign-in as a slack-login
// secret's value. It prints, on stderr, a link to Slack's authorization that carries an S256
// challenge of a verifier it draws and a state of its own, and waits for the address Slack sends
// the browser back to, whichever comes first: a GET the listener at redirectURI takes with this
// sign-in's state, or that address pasted into standard input (awaitSlackRedirect). A GET with
// another state is answered and ignored, so a page or process that sends the listener a forged
// redirect ends nothing. It then trades the code the address carries for the sign-in
// (exchangeSlackCode). A redirect it cannot listen at leaves the paste, and says so.
//
// teams is the Slack workspaces the broker serves a sign-in made in: with none, the form refuses
// before it prints a link, since the broker would serve nothing it stored. Whoever reads the link
// can approve it with their own Slack account, so a sign-in made in another workspace is not
// stored, and the access token Slack issued for it is revoked (revokeSlackToken); the one stored
// is named by its user and workspace on stderr, as `secret show` names it after. A sign-in Slack
// answers once deadline has passed is not stored either, and its access token is revoked; stderr
// says so.
func slackSignIn(form, clientID, redirectURI, rerun string, teams []string, deadline time.Time, stderr io.Writer) (string, error) {
	if len(teams) == 0 {
		return "", errNoSlackTeams
	}
	if err := disableCoreDumps(); err != nil {
		return "", err
	}
	listenAt, path, err := slackRedirect(redirectURI)
	if err != nil {
		return "", err
	}
	scopes, err := slackScopes(rerun)
	if err != nil {
		return "", err
	}
	verifier, state := oauth2.GenerateVerifier(), rand.Text()
	link := slackAuthorizeURL + "?" + url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirectURI}, "state": {state},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}, "code_challenge_method": {"S256"}, "resource": {slackResource},
		"scope": {scopes},
	}.Encode()
	redirected := make(chan url.Values, 1)
	listener, err := net.Listen("tcp", listenAt)
	listening := err == nil
	way := "let the browser come back to " + redirectURI + ", or paste here the address the browser was sent to"
	if listening {
		server := slackRedirectServer(path, state, redirected)
		go func() { _ = server.Serve(listener) }()
		defer server.Close()
	} else {
		fmt.Fprintf(stderr, "agent-secrets %s: cannot listen for Slack's redirect: %v\n", form, err)
		way = "paste here the address the browser was sent to"
	}
	if !deadline.IsZero() {
		fmt.Fprintf(stderr, "Sign in by %s, %s after the create, or nothing is stored.\n", deadline.Format("15:04:05 MST"), valueWindowText())
	}
	fmt.Fprintf(stderr, "Open this link, approve the sign-in in Slack, and %s:\n%s\n", way, link)
	query, err := awaitSlackRedirect(redirected, listening, deadline, rerun)
	if err != nil {
		return "", err
	}
	code, err := slackRedirectCode(query, state, rerun)
	if err != nil {
		return "", err
	}
	signIn, err := exchangeSlackCode(clientID, redirectURI, code, verifier, rerun)
	if err != nil {
		return "", err
	}
	// revoked says what became of the access token Slack issued for a sign-in the form does not
	// store: nothing then holds it, so it is revoked rather than left live until it expires.
	revoked := func() string {
		if err := revokeSlackToken(signIn.AccessToken); err != nil {
			return fmt.Sprintf("and the revoke of the access token it issued failed (%v), so that token stays live until it expires", err)
		}
		return "so the access token it issued is revoked"
	}
	if !slices.Contains(teams, signIn.TeamID) {
		return "", fmt.Errorf("the sign-in was made in the Slack workspace %s, which the broker does not serve (it serves %s), so nothing was stored, %s; sign in to one of those workspaces, then run %s again",
			signIn.TeamID, strings.Join(teams, ", "), revoked(), rerun)
	}
	// A create stores no value once the broker has stopped holding its secret as waiting for one,
	// as readSecretValue refuses a value read whole after the deadline.
	if !deadline.IsZero() && !promptClock.Now().Before(deadline) {
		fmt.Fprintf(stderr, "agent-secrets %s: Slack answered the trade of the code after the create's window, %s\n", form, revoked())
		return "", valueTimedOut(rerun)
	}
	fmt.Fprintf(stderr, "Signed in to Slack as the user %s, in the workspace %s.\n", signIn.UserID, signIn.TeamID)
	return secrets.EncodeSlackLogin(signIn)
}

// slackRedirect is redirectURI's address to listen at, on 127.0.0.1, and its path, or a usage error
// where it is not http://localhost:PORT/PATH or http://127.0.0.1:PORT/PATH: the sign-in listens on
// the loopback alone, for a browser on this machine. The value is not printed.
func slackRedirect(redirectURI string) (listenAt, path string, err error) {
	refused := usageErr{fmt.Errorf("--slack-redirect-uri is http://localhost:PORT/PATH or http://127.0.0.1:PORT/PATH %s", valueNotPrinted)}
	parsed, err := url.Parse(redirectURI)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
		(parsed.Hostname() != "localhost" && parsed.Hostname() != "127.0.0.1") || len(parsed.Path) < 2 {
		return "", "", refused
	}
	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", "", refused
	}
	return net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10)), parsed.Path, nil
}

// slackForeignRedirectPage is what the listener answers a GET of the redirect that does not carry
// this sign-in's state.
const slackForeignRedirectPage = "agent-secrets did not take this address: it is not an answer to the sign-in the terminal waits on, which waits on.\n"

// slackRedirectServer answers a GET of path, the redirect's, that carries state with
// slackRedirectPage and sends its query to redirected, the first one alone. A GET of path with
// another state, or none, is no answer to this sign-in: any web page or local process can send one
// to a port on the loopback, so it is answered 400 with slackForeignRedirectPage and ends nothing,
// and the form waits on. Any other request is answered 404 and ends nothing, such as a browser's
// ask for a favicon. The page goes out whole, with its length, before the query is sent, so the
// form may close the server once it has the query.
func slackRedirectServer(path, state string, redirected chan<- url.Values) *http.Server {
	return &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		page, status := slackRedirectPage, http.StatusOK
		ours := subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) == 1
		if !ours {
			page, status = slackForeignRedirectPage, http.StatusBadRequest
		}
		header := w.Header()
		header.Set("Content-Type", "text/plain; charset=utf-8")
		header.Set("Content-Length", strconv.Itoa(len(page)))
		header.Set("Cache-Control", "no-store")
		header.Set("Connection", "close")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, page)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if !ours {
			return
		}
		select {
		case redirected <- query:
		default:
		}
	})}
}

// awaitSlackRedirect waits for the query of the address Slack sent the browser to: the first of a
// GET the listener took (redirected) and a line of standard input that holds more than white
// space, a pasted address. It gives up at deadline, where that is not the zero time, and once
// standard input ends where nothing listens, since nothing can then bring the address back.
func awaitSlackRedirect(redirected <-chan url.Values, listening bool, deadline time.Time, rerun string) (url.Values, error) {
	pasted := make(chan string, 1)
	go readPastedLine(secretStdin, pasted)
	var expired <-chan time.Time
	if !deadline.IsZero() {
		timer := promptClock.NewTimer(deadline.Sub(promptClock.Now()))
		defer timer.Stop()
		expired = timer.C()
	}
	for {
		select {
		case query := <-redirected:
			return query, nil
		case line, open := <-pasted:
			if !open {
				if !listening {
					return nil, fmt.Errorf("standard input ended with no address pasted, and nothing listens for Slack's redirect, so nothing was stored; run %s again", rerun)
				}
				pasted = nil
				continue
			}
			address, err := url.Parse(line)
			if err != nil {
				return nil, fmt.Errorf("the line pasted is no address (not printed), so nothing was stored; run %s again and paste the whole address the browser was sent to", rerun)
			}
			return address.Query(), nil
		case <-expired:
			return nil, valueTimedOut(rerun)
		}
	}
}

// readPastedLine sends the first line of r that holds more than white space, trimmed, to lines, or
// closes lines once r ends without one. A read the form gives up on stays blocked, which costs
// nothing: the form ends at once (readAllBy).
func readPastedLine(r io.Reader, lines chan<- string) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines <- line
			return
		}
	}
	close(lines)
}

// slackRedirectCode is the authorization code query carries, the query of the address Slack sent
// the browser to. An address that does not carry this sign-in's state is no answer to it: another
// sign-in's, or a request anyone on this machine could make. An error Slack sent instead of a code
// is named by its code.
func slackRedirectCode(query url.Values, state, rerun string) (string, error) {
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 {
		return "", fmt.Errorf("the address the browser was sent to carries another state than this sign-in's, so it is no answer to this sign-in, and nothing was stored; run %s again", rerun)
	}
	if refusal := query.Get("error"); refusal != "" {
		return "", fmt.Errorf("the sign-in was refused at Slack: %s, so nothing was stored; run %s again", slackErrorCode(refusal), rerun)
	}
	code := query.Get("code")
	if code == "" {
		return "", fmt.Errorf("the address the browser was sent to carries no code, so nothing was stored; run %s again", rerun)
	}
	return code, nil
}

// slackScopes is the scopes the Slack MCP server's protected-resource metadata advertises, joined
// by spaces, which the link asks for, as omp's own sign-in to that server asks for them. A failed
// call is named by its class alone (secrets.TransportFailure), as every Slack call of the form is:
// net/http's own error quotes bytes of an answer it could not read.
func slackScopes(rerun string) (string, error) {
	response, err := redirects.Refused(cipherclient.HTTPClient()).Get(slackResourceMetadataURL)
	if err != nil {
		return "", fmt.Errorf("read the Slack MCP server's metadata for the scopes to ask for: %s; nothing was stored; run %s again", secrets.TransportFailure(context.Background(), err), rerun)
	}
	defer response.Body.Close()
	var metadata struct {
		Scopes []string `json:"scopes_supported"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, slackAnswerLimit)).Decode(&metadata) != nil || len(metadata.Scopes) == 0 {
		return "", fmt.Errorf("the Slack MCP server's metadata (HTTP %d) names no scopes to ask for, so nothing was stored; run %s again", response.StatusCode, rerun)
	}
	return strings.Join(metadata.Scopes, " "), nil
}

// slackCodeAnswer is the fields of oauth.v2.user.access's answer that the exchange reads.
type slackCodeAnswer struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	UserID       string `json:"user_id"`
	Team         struct {
		ID string `json:"id"`
	} `json:"team"`
}

// exchangeSlackCode trades code at slackTokenURL, under the verifier the link's challenge was drawn
// from and the redirect the link named, and answers the sign-in: the access token, which expires
// expires_in seconds from before the call, the refresh token, and the user and workspace Slack
// names it was made by and in. Slack answers a refusal 200 with "ok": false and its code, which
// the error names. An answer with no refresh token is refused: the broker serves a slack-login
// secret from the refresh chain it keeps, which needs one. So is one whose user_id or team id is
// no id of Slack's (secrets.SlackID), which is not printed.
func exchangeSlackCode(clientID, redirectURI, code, verifier, rerun string) (secrets.SlackLoginValue, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI}, "client_id": {clientID}, "code_verifier": {verifier}, "resource": {slackResource}}
	request, err := http.NewRequest(http.MethodPost, slackTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return secrets.SlackLoginValue{}, fmt.Errorf("make the request that trades the code at Slack: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	asked := time.Now()
	response, err := redirects.Refused(cipherclient.HTTPClient()).Do(request)
	if err != nil {
		return secrets.SlackLoginValue{}, fmt.Errorf("trade the code at Slack: %s; nothing was stored; run %s again", secrets.TransportFailure(request.Context(), err), rerun)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return secrets.SlackLoginValue{}, fmt.Errorf("the trade of the code at Slack was answered HTTP %d, so nothing was stored; run %s again", response.StatusCode, rerun)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, slackAnswerLimit))
	if err != nil {
		return secrets.SlackLoginValue{}, fmt.Errorf("read Slack's answer to the trade of the code: %s; nothing was stored; run %s again", secrets.TransportFailure(request.Context(), err), rerun)
	}
	var answer slackCodeAnswer
	// encoding/json's syntax errors quote the byte they stopped at, and the answer holds the
	// tokens, so the decode's own error is not wrapped.
	if json.Unmarshal(payload, &answer) != nil {
		return secrets.SlackLoginValue{}, fmt.Errorf("the answer to the trade of the code at Slack is not a JSON object of its fields, so nothing was stored; run %s again", rerun)
	}
	switch {
	case !answer.OK:
		return secrets.SlackLoginValue{}, fmt.Errorf("the trade of the code was refused at Slack: %s, so nothing was stored; run %s again", slackErrorCode(answer.Error), rerun)
	case answer.AccessToken == "":
		return secrets.SlackLoginValue{}, fmt.Errorf("the answer to the trade of the code at Slack holds no access token, so nothing was stored; run %s again", rerun)
	case answer.RefreshToken == "":
		return secrets.SlackLoginValue{}, fmt.Errorf("the answer to the trade of the code at Slack holds no refresh token: the Slack app does not rotate its tokens, and the broker serves a slack-login secret only from a sign-in it can refresh, so nothing was stored; turn on token rotation in the app's OAuth settings, then run %s again", rerun)
	case !secrets.SlackID(answer.UserID) || !secrets.SlackID(answer.Team.ID):
		return secrets.SlackLoginValue{}, fmt.Errorf("the answer to the trade of the code at Slack names no Slack user and workspace of Slack's form (not printed), so nothing was stored; run %s again", rerun)
	}
	signIn := secrets.SlackLoginValue{ClientID: clientID, TokenURL: slackTokenMethod, Resource: slackResource, RefreshToken: answer.RefreshToken, AccessToken: answer.AccessToken, TeamID: answer.Team.ID, UserID: answer.UserID}
	if answer.ExpiresIn > 0 {
		signIn.Expires = asked.Add(time.Duration(answer.ExpiresIn) * time.Second)
	}
	return signIn, nil
}

// revokeSlackToken revokes token, an access token of Slack's, at slackRevokeURL, Slack's
// auth.revoke (https://docs.slack.dev/reference/methods/auth.revoke), which takes the token as the
// bearer and, for an app that rotates its tokens, revokes that one token alone. It is sent on a
// client that refuses redirects, as the exchange is, within slackRevokeBound. Slack answers a
// refusal 200 with "ok": false and its code, and says whether it revoked the token in "revoked".
// The error names Slack's code, the HTTP status or the class of the failed call, never the token
// or any text of the answer.
func revokeSlackToken(token string) error {
	request, err := http.NewRequest(http.MethodPost, slackRevokeURL, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	client := redirects.Refused(cipherclient.HTTPClient())
	client.Timeout = slackRevokeBound
	response, err := client.Do(request)
	if err != nil {
		return errors.New(secrets.TransportFailure(request.Context(), err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	var answer struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Revoked bool   `json:"revoked"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, slackAnswerLimit)).Decode(&answer) != nil {
		return errors.New("an answer that is not a JSON object of its fields")
	}
	switch {
	case !answer.OK:
		return errors.New(slackErrorCode(answer.Error))
	case !answer.Revoked:
		return errors.New(`"revoked": false`)
	}
	return nil
}

// slackErrorCode is code, an error code of Slack's, as a refusal names it: itself where it has the
// shape of Slack's codes, lower-case words joined by underscores such as access_denied, and
// otherwise not printed, since it is text of the address or the answer, which a refusal quotes
// nothing else of.
func slackErrorCode(code string) string {
	if code == "" {
		return "no code"
	}
	if len(code) <= slackCodeLimit && !strings.ContainsFunc(code, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' }) {
		return code
	}
	return "a code that is not of the shape of Slack's (not printed)"
}

// slackSignInOf is the Slack user and workspace, by id, the sign-in that the slack-login secret
// name holds at source was made by and in, which show prints. Neither is secret, and nothing else
// of the value leaves this function. The value holds the sign-in's refresh token, so core dumps
// are turned off before it is read, as every form that holds a value turns them off. A value the
// store will not read, or that does not decode, answers neither, and stderr says why in words that
// quote nothing of the value; so does a process whose core dumps cannot be turned off.
func slackSignInOf(s *secretSession, source, name, form string, stderr io.Writer) (user, team string) {
	if err := disableCoreDumps(); err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %s's Slack user is not named: %v\n", form, name, err)
		return "", ""
	}
	value, err := s.backend.Read(s.ctx, source, secretstore.ReadOptions{IncludeDeleted: true})
	switch {
	case err != nil && s.backend.AccessDenied(err):
		fmt.Fprintf(stderr, "agent-secrets %s: %s's Slack user is not named: the store refused this sign-in the read of its value, which needs %s\n", form, name, s.backend.ValueReadPermission())
		return "", ""
	case err != nil:
		fmt.Fprintf(stderr, "agent-secrets %s: %s's Slack user is not named: the read of its value failed: %v\n", form, name, err)
		return "", ""
	}
	parsed, err := secrets.ParseValue(policy.TypeSlackLogin, value)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %s's Slack user is not named: %v\n", form, name, err)
		return "", ""
	}
	return parsed.SlackLogin.UserID, parsed.SlackLogin.TeamID
}
