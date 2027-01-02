package main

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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

const (
	ghWaitReplyGrace     = 2 * time.Second
	ghWaitMostRetryAfter = 24 * 60 * 60
	ghWaitRefusalRead    = 5 * time.Second
)

// envoyWaitFull are the listener's refusals of a wait while the caller, or the listener, already holds the most open
// waits it serves, by status: a wait's command waits out their Retry-After and asks again.
var envoyWaitFull = map[int]string{
	http.StatusTooManyRequests:    listenerwire.CodeCheckWaitsCallerFull,
	http.StatusServiceUnavailable: listenerwire.CodeCheckWaitsFull,
}

// envoyLongPoll is one command's wait on the Envoy listener: a GET that the listener answers when the wait ends. The
// command gives the route, its messages and how each ending maps to an exit code; run does the exchange.
type envoyLongPoll struct {
	command    string // prefixes the lines run prints itself, such as "legion gh wait-ci"
	path       string
	timeout    time.Duration
	maxPayload int64
	// query renders the request parameters for a wait of timeout that ends at deadline.
	query func(timeout time.Duration, deadline time.Time) url.Values
	// full maps the status of each refusal with which the listener says it already holds the most open waits it serves to
	// that refusal's code. run waits out such a refusal's Retry-After and asks again, with a new credential, until the
	// wait's deadline, and sends GitHub nothing meanwhile; about names the wait in the lines it prints while it waits.
	full  map[int]string
	about string
	// end prints why the wait ended and returns the exit code. err is the context error that sets the code, if any.
	end func(err error, message string) int
	// connectionFailed and closedEarly are what end prints when the connection fails, or the reply ends before its body;
	// noMatch is what it prints when a 200 OK reply holds nothing the wait asked for.
	connectionFailed, closedEarly, noMatch string
	// refused answers a reply other than 200 OK from its status and body, and returns the exit code.
	refused func(status int, body io.Reader) int
	// match reads a 200 OK reply's body, read up to one byte past maxPayload. It returns nil where the body holds nothing
	// the wait asked for, and otherwise accept, which prints the answer and returns the exit code. run calls accept only
	// while the wait's deadline has not passed and its context is live.
	match func(body []byte) (accept func() int)
}

// run sends the wait to the listener that ENVOY_URL names, with a credential from dispatch envoy-credential, and returns
// the exit code. The request asks for the time left after the credential, and the wait ends at its deadline even when
// the listener's reply arrives later or stops partway.
func (poll envoyLongPoll) run(ctx context.Context, stderr io.Writer) int {
	endpoint, err := url.Parse(os.Getenv("ENVOY_URL"))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		fmt.Fprintf(stderr, "%s: ENVOY_URL must name the Envoy listener\n", poll.command)
		return 1
	}
	endpoint = endpoint.JoinPath(poll.path)
	waitCtx, cancel := context.WithTimeout(ctx, poll.timeout)
	defer cancel()
	waitUntil, _ := waitCtx.Deadline()
	endpoint.RawQuery = poll.query(poll.timeout, waitUntil).Encode()
	replyCtx, stopReply := context.WithDeadline(ctx, waitUntil.Add(ghWaitReplyGrace))
	defer stopReply()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var response *http.Response
	for {
		req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			fmt.Fprintf(stderr, "%s: invalid Envoy request\n", poll.command)
			return 1
		}
		if err := authorizeGhWait(req); err != nil {
			return poll.end(waitCtx.Err(), err.Error())
		}
		if err := waitCtx.Err(); err != nil {
			return poll.end(err, poll.connectionFailed)
		}
		left := time.Until(waitUntil)
		if left <= 0 {
			return poll.end(context.DeadlineExceeded, "")
		}
		req.URL.RawQuery = poll.query(left, waitUntil).Encode()
		response, err = client.Do(req.WithContext(replyCtx))
		if err != nil {
			return poll.end(waitCtx.Err(), poll.connectionFailed)
		}
		pause, refusal, full := ghWaitFull(response, poll.full)
		if !full {
			break
		}
		response.Body.Close()
		if pause >= time.Until(waitUntil) {
			fmt.Fprintf(stderr, "%s: %s; the wait ends before Envoy's Retry-After of %s for %s\n", poll.command, refusal, pause, poll.about)
			<-waitCtx.Done()
			return poll.end(waitCtx.Err(), "")
		}
		fmt.Fprintf(stderr, "%s: %s; asking Envoy again in %s for %s\n", poll.command, refusal, pause, poll.about)
		again := time.NewTimer(pause)
		select {
		case <-again.C:
		case <-waitCtx.Done():
			again.Stop()
			return poll.end(waitCtx.Err(), "")
		}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return poll.refused(response.StatusCode, response.Body)
	}
	if !time.Now().Before(waitUntil) {
		stopReply()
		return poll.end(context.DeadlineExceeded, "")
	}
	stopRead := context.AfterFunc(waitCtx, stopReply)
	defer stopRead()
	body, err := io.ReadAll(io.LimitReader(response.Body, poll.maxPayload+1))
	if !time.Now().Before(waitUntil) {
		return poll.end(context.DeadlineExceeded, "")
	}
	if err != nil {
		return poll.end(waitCtx.Err(), poll.closedEarly)
	}
	accept := poll.match(body)
	if !time.Now().Before(waitUntil) {
		return poll.end(context.DeadlineExceeded, "")
	}
	if err := waitCtx.Err(); err != nil {
		return poll.end(err, "")
	}
	if accept == nil {
		return poll.end(ctx.Err(), poll.noMatch)
	}
	return accept()
}

// ghWaitFull reads whether response is a refusal that full names, and returns its Retry-After, at least 1 s, and its
// text. It reads at most 4 KiB of the body and stops once it holds the body's first JSON value, so it does not wait for
// the end of a reply the listener has sent but not yet ended. It gives any other reply its body back unchanged.
func ghWaitFull(response *http.Response, full map[int]string) (time.Duration, string, bool) {
	want := full[response.StatusCode]
	if want == "" {
		return 0, "", false
	}
	stalled := time.AfterFunc(ghWaitRefusalRead, func() { response.Body.Close() })
	var read bytes.Buffer
	var problem listenerwire.APIError
	decoded := json.NewDecoder(io.TeeReader(io.LimitReader(response.Body, 4<<10), &read)).Decode(&problem)
	stalled.Stop()
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&read, response.Body), response.Body}
	if decoded != nil || problem.Code != want {
		return 0, "", false
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(response.Header.Get("Retry-After")))
	if err != nil || seconds < 1 {
		seconds = 1
	}
	return time.Duration(min(seconds, ghWaitMostRetryAfter)) * time.Second, problem.Error, true
}

func authorizeGhWait(req *http.Request) error {
	args := []string{"envoy-credential", "--method", req.Method, "--url", req.URL.String()}
	if session := os.Getenv("DISPATCH_SESSION_ID"); session != "" {
		args = append(args, "--session", session)
	}
	command := exec.CommandContext(req.Context(), "dispatch", args...)
	command.Env = append(command.Environ(), "ACTIONS_ID_TOKEN_REQUEST_URL=", "ACTIONS_ID_TOKEN_REQUEST_TOKEN=")
	headers, err := command.Output()
	if err != nil {
		return errors.New("could not get Envoy credentials from dispatch envoy-credential")
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(headers)), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok || (name != "Authorization" && name != "DPoP") || req.Header.Get(name) != "" {
			return errors.New("dispatch envoy-credential returned invalid headers")
		}
		req.Header.Set(name, strings.TrimSpace(value))
	}
	if req.Header.Get("Authorization") == "" {
		return errors.New("dispatch envoy-credential returned no authorization")
	}
	return nil
}
