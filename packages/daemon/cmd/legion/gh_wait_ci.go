package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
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

const ghWaitReplyGrace = 2 * time.Second

func runGhWaitCI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("legion gh wait-ci", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: legion gh wait-ci --repo OWNER/REPO --pr NUMBER --sha SHA [--timeout DURATION]")
		fmt.Fprintln(stderr, "Wait for an Envoy check settlement and print its JSON. Use the full head SHA and the repository spelling from GitHub.")
		fmt.Fprintln(stderr, "The timeout defaults to 10m and accepts up to 24h. Envoy credential expiry can end the wait sooner.")
		fmt.Fprintln(stderr, "When Envoy already holds the most open waits it serves, the command waits the Retry-After it answers and asks Envoy again, until the timeout; it asks GitHub nothing.")
		fmt.Fprintln(stderr, "Exit 0: settled. Exit 1: Envoy or delivery error. Exit 2: invalid arguments. Exit 3: checks cancelled. Exit 4: deadline. Exit 130: interrupted.")
	}
	repo := flags.String("repo", "", "GitHub repository")
	pr := flags.String("pr", "", "pull request number")
	sha := flags.String("sha", "", "full head SHA")
	timeout := flags.Duration("timeout", 10*time.Minute, "maximum time to wait")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	wait := listenerwire.CheckWait{Repo: *repo, PR: *pr, SHA: strings.ToLower(*sha), Timeout: *timeout}
	if flags.NArg() != 0 || !wait.Valid() {
		flags.Usage()
		return 2
	}
	endpoint, err := url.Parse(os.Getenv("ENVOY_URL"))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		fmt.Fprintln(stderr, "legion gh wait-ci: ENVOY_URL must name the Envoy listener")
		return 1
	}
	endpoint = endpoint.JoinPath(listenerwire.CheckWaitPath)
	waitCtx, cancel := context.WithTimeout(ctx, wait.Timeout)
	defer cancel()
	waitUntil, _ := waitCtx.Deadline()
	wait.Deadline = waitUntil
	endpoint.RawQuery = wait.Query().Encode()
	replyCtx, stopReply := context.WithDeadline(ctx, waitUntil.Add(ghWaitReplyGrace))
	defer stopReply()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var response *http.Response
	for {
		req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			fmt.Fprintln(stderr, "legion gh wait-ci: invalid Envoy request")
			return 1
		}
		if err := authorizeGhWait(req); err != nil {
			return ghWaitEnd(waitCtx.Err(), wait, stderr, err.Error())
		}
		if err := waitCtx.Err(); err != nil {
			return ghWaitEnd(err, wait, stderr, "Envoy subscription connection failed")
		}
		wait.Timeout = time.Until(waitUntil)
		if wait.Timeout <= 0 {
			return ghWaitEnd(context.DeadlineExceeded, wait, stderr, "")
		}
		req.URL.RawQuery = wait.Query().Encode()
		response, err = client.Do(req.WithContext(replyCtx))
		if err != nil {
			return ghWaitEnd(waitCtx.Err(), wait, stderr, "Envoy subscription connection failed")
		}
		pause, refusal, full := ghWaitFull(response)
		if !full {
			break
		}
		response.Body.Close()
		if pause >= time.Until(waitUntil) {
			fmt.Fprintf(stderr, "legion gh wait-ci: %s; the wait ends before Envoy's Retry-After of %s for %s #%s at %s\n", refusal, pause, wait.Repo, wait.PR, wait.SHA)
			<-waitCtx.Done()
			return ghWaitEnd(waitCtx.Err(), wait, stderr, "")
		}
		fmt.Fprintf(stderr, "legion gh wait-ci: %s; asking Envoy again in %s for %s #%s at %s\n", refusal, pause, wait.Repo, wait.PR, wait.SHA)
		again := time.NewTimer(pause)
		select {
		case <-again.C:
		case <-waitCtx.Done():
			again.Stop()
			return ghWaitEnd(waitCtx.Err(), wait, stderr, "")
		}
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusRequestTimeout {
		fmt.Fprintf(stderr, "legion gh wait-ci: timed out waiting for %s #%s at %s\n", wait.Repo, wait.PR, wait.SHA)
		return 4
	}
	if response.StatusCode == http.StatusUnauthorized {
		var problem listenerwire.APIError
		if json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&problem) == nil &&
			problem.Code == listenerwire.CheckWaitCredentialExpired {
			return ghWaitEnd(ctx.Err(), wait, stderr, "Envoy credentials expired while waiting")
		}
	}
	if response.StatusCode != http.StatusOK {
		return ghWaitEnd(ctx.Err(), wait, stderr, fmt.Sprintf("Envoy subscription unavailable (HTTP %d)", response.StatusCode))
	}
	if !time.Now().Before(waitUntil) {
		stopReply()
		return ghWaitEnd(context.DeadlineExceeded, wait, stderr, "")
	}
	stopRead := context.AfterFunc(waitCtx, stopReply)
	defer stopRead()
	body, err := io.ReadAll(io.LimitReader(response.Body, listenerwire.CheckWaitMaxPayload+1))
	if !time.Now().Before(waitUntil) {
		return ghWaitEnd(context.DeadlineExceeded, wait, stderr, "")
	}
	if err != nil {
		return ghWaitEnd(waitCtx.Err(), wait, stderr, "Envoy subscription closed before sending the result")
	}
	settlement, ok := wait.Match(body)
	if !time.Now().Before(waitUntil) {
		return ghWaitEnd(context.DeadlineExceeded, wait, stderr, "")
	}
	if err := waitCtx.Err(); err != nil {
		return ghWaitEnd(err, wait, stderr, "")
	}
	if !ok {
		return ghWaitEnd(ctx.Err(), wait, stderr, "Envoy returned no matching settlement")
	}
	if _, err := fmt.Fprintln(stdout, string(bytes.TrimSpace(body))); err != nil {
		fmt.Fprintln(stderr, "legion gh wait-ci: could not write the settlement")
		return 1
	}
	if settlement.Cancelled.Count > 0 {
		fmt.Fprintf(stderr, "legion gh wait-ci: checks cancelled for %s #%s at %s\n", wait.Repo, wait.PR, wait.SHA)
		return 3
	}
	return 0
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

func ghWaitEnd(err error, wait listenerwire.CheckWait, stderr io.Writer, message string) int {
	code := 1
	switch err {
	case context.DeadlineExceeded:
		message, code = "timed out waiting for settlement", 4
	case context.Canceled:
		message, code = "wait interrupted", 130
	}
	fmt.Fprintf(stderr, "legion gh wait-ci: %s for %s #%s at %s\n", message, wait.Repo, wait.PR, wait.SHA)
	return code
}

// ghWaitMostRetryAfter bounds the Retry-After the command reads, which a wait of at most 24h
// never outlasts.
const ghWaitMostRetryAfter = 24 * 60 * 60

// ghWaitFull reads the listener's answer that it, or the caller, already holds the most open check
// waits it serves (listenerwire.CodeCheckWaitsFull, CodeCheckWaitsCallerFull): the Retry-After to
// wait before asking again, at least 1 s, and the listener's words. Any other answer is no such
// refusal, and the command reads it as before.
func ghWaitFull(response *http.Response) (time.Duration, string, bool) {
	if response.StatusCode != http.StatusTooManyRequests && response.StatusCode != http.StatusServiceUnavailable {
		return 0, "", false
	}
	var problem listenerwire.APIError
	if json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&problem) != nil ||
		(problem.Code != listenerwire.CodeCheckWaitsCallerFull && problem.Code != listenerwire.CodeCheckWaitsFull) {
		return 0, "", false
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(response.Header.Get("Retry-After")))
	if err != nil || seconds < 1 {
		seconds = 1
	}
	return time.Duration(min(seconds, ghWaitMostRetryAfter)) * time.Second, problem.Error, true
}
