//go:build e2e

package daemon

import (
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
	"testing"
	"time"
)

const (
	composedTestPersonRef = "3cca3c06bcd405d3eb3b2eeb462ae8767d65efc4"
	composedTestPersonDir = "packages/dispatch/e2e/test-person"
)

type composedTestPerson struct {
	t        *testing.T
	scripts  string
	private  string
	person   string
	issuer   string
	clientID string
	secret   string
	group    string
}

type composedBrowserBacklogMove struct {
	Step           string                   `json:"step"`
	Issue          string                   `json:"issue"`
	BeforeHead     int64                    `json:"head_before"`
	BeforeSeq      int64                    `json:"seq_before"`
	AnsweredStatus int                      `json:"answered_status"`
	Event          composedBacklogMoveEvent `json:"event"`
}

type composedTestPersonMove struct {
	Issue        string                   `json:"issue"`
	EventID      int64                    `json:"event_id"`
	EventSeq     int64                    `json:"event_seq"`
	BeforeSeq    int64                    `json:"before_seq"`
	BeforeHead   int64                    `json:"head_before"`
	CommittedSeq int64                    `json:"committed_seq"`
	EventType    string                   `json:"event_type"`
	Status       string                   `json:"status"`
	OIDCCookie   bool                     `json:"oidc_cookie"`
	Actor        composedBacklogMoveActor `json:"actor"`
}

func startComposedProductionDispatch(t *testing.T, options scratchDispatchOptions) (*scratchDispatch, *composedTestPerson) {
	t.Helper()
	var person *composedTestPerson
	addressed := options.addressed
	options.addressed = func(base string) []string {
		var env []string
		if addressed != nil {
			env = addressed(base)
		}
		person = startComposedTestPerson(t, base)
		return append(env, person.dispatchEnv(base)...)
	}
	board := startScratchDispatchOn(t, options)
	return board, person
}

func startComposedTestPerson(t *testing.T, base string) *composedTestPerson {
	t.Helper()
	checkout := os.Getenv("WORKFLOW_PRODUCTION_TEST_PERSON_CHECKOUT")
	if !filepath.IsAbs(checkout) || os.Getenv("WORKFLOW_PRODUCTION_TEST_PERSON_REF") != composedTestPersonRef {
		t.Fatal("the production fixture needs the pinned test-person checkout")
	}
	private, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("could not resolve the private test-person directory")
	}
	person := &composedTestPerson{t: t, scripts: filepath.Join(checkout, composedTestPersonDir), private: private}
	var head, dirty string
	person.command("git", []string{"--no-replace-objects", "-C", checkout, "rev-parse", "--verify", "HEAD"}, nil, &head)
	person.command("git", []string{"--no-replace-objects", "-C", checkout, "status", "--porcelain", "--untracked-files=all", "--", composedTestPersonDir}, nil, &dirty)
	if strings.TrimSpace(head) != composedTestPersonRef || dirty != "" {
		t.Fatal("the test-person checkout does not match its pinned source")
	}
	issuerDir := filepath.Join(person.private, "issuer")
	var issuer struct {
		Issuer           string `json:"issuer"`
		ClientID         string `json:"client_id"`
		ClientSecretFile string `json:"client_secret_file"`
		Group            string `json:"group"`
		Provider         string `json:"provider"`
		PID              int    `json:"pid"`
	}
	person.command(filepath.Join(person.scripts, "start-issuer.sh"), []string{issuerDir},
		[]string{"TEST_PERSON_CALLBACKS=" + base + "/auth/callback"}, &issuer)
	if issuer.PID > 1 {
		process, err := os.FindProcess(issuer.PID)
		if err != nil {
			t.Fatal("the test-person issuer returned an invalid process")
		}
		t.Cleanup(func() {
			defer process.Release()
			if err := process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Error("could not stop the test-person issuer")
			}
		})
	}
	endpoint, err := url.Parse(issuer.Issuer)
	secretFile := filepath.Join(issuerDir, "client-secret")
	if err != nil || !composedLoopbackURL(endpoint) || endpoint.Path == "" || issuer.PID <= 1 ||
		issuer.Provider != "testpool" || issuer.ClientID != "dispatch" || issuer.Group == "" || issuer.ClientSecretFile != secretFile {
		t.Fatal("the test-person issuer returned an invalid scratch configuration")
	}
	secret, err := os.ReadFile(secretFile)
	if err != nil || len(secret) == 0 {
		t.Fatal("the test-person issuer did not supply its client secret")
	}
	person.issuer, person.clientID, person.secret, person.group = issuer.Issuer, issuer.ClientID, string(secret), issuer.Group
	issuerFile := filepath.Join(person.private, "issuer.json")
	person.person = filepath.Join(person.private, "person.json")
	var enrolled struct {
		Email    string `json:"email"`
		Login    string `json:"login"`
		Username string `json:"username"`
		Issuer   string `json:"issuer"`
		InGroup  bool   `json:"in_group"`
	}
	person.command(filepath.Join(person.scripts, "enrol-person.sh"), []string{issuerFile, composedTestPersonLogin}, nil, &enrolled)
	if enrolled.Email != composedTestPersonLogin || enrolled.Login != composedTestPersonLogin ||
		enrolled.Username != issuer.Provider+"_"+enrolled.Email || enrolled.Issuer != issuer.Issuer || !enrolled.InGroup {
		t.Fatal("the test-person issuer did not enrol the dedicated workflow person")
	}
	return person
}

func (person *composedTestPerson) dispatchEnv(base string) []string {
	return []string{
		"DISPATCH_IDENTITY=cookie", "DISPATCH_IDENTITY_HEADER_TRUSTED=", "DISPATCH_DEV_SIGNIN=", "DISPATCH_INSECURE_COOKIE=1",
		"DISPATCH_SIGNIN_ISSUER=" + person.issuer, "DISPATCH_SIGNIN_CLIENT_ID=" + person.clientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET=" + person.secret, "DISPATCH_SIGNIN_GROUP=" + person.group,
		"DISPATCH_SERVER_URL=" + base,
	}
}

func composedLoopbackURL(endpoint *url.URL) bool {
	return endpoint != nil && endpoint.Scheme == "http" && endpoint.Hostname() == "127.0.0.1" && endpoint.Port() != "" &&
		endpoint.User == nil && endpoint.RawQuery == "" && endpoint.Fragment == ""
}

func (person *composedTestPerson) moveBacklog(board *scratchDispatch, issue string, credential func(*http.Request)) (scratchIssue, composedTestPersonMove) {
	person.t.Helper()
	t := person.t
	endpoint, err := url.Parse(board.base)
	if err != nil || !composedLoopbackURL(endpoint) || endpoint.Path != "" {
		t.Fatal("the browser move requires the isolated scratch Dispatch origin")
	}
	issuePath := "/api/v1/issues/" + url.PathEscape(issue)
	read := func() scratchIssue {
		var result scratchIssue
		status, body := dispatchAnswerWith(t, board.base, http.MethodGet, issuePath, nil, credential)
		if status != http.StatusOK || json.Unmarshal(body, &result) != nil || result.Key != issue {
			t.Fatal("could not read the target issue from scratch Dispatch")
		}
		return result
	}
	before := read()
	if before.Status == "backlog" || before.LastSeq <= 0 {
		t.Fatal("the browser move requires a fresh issue outside Backlog")
	}
	evidence, err := os.MkdirTemp(person.private, "move-")
	if err != nil {
		t.Fatal("could not create private browser evidence directory")
	}
	var browser composedBrowserBacklogMove
	person.command("bun", []string{filepath.Join(person.scripts, "driver.ts"), "move", issue, "status", "backlog"}, []string{
		"TEST_PERSON_DISPATCH_URL=" + board.base, "TEST_PERSON_FILE=" + person.person,
		"TEST_PERSON_EVIDENCE=" + evidence,
	}, &browser)
	moved := read()
	if browser.Step != "move" || browser.Issue != issue || browser.AnsweredStatus != http.StatusOK ||
		browser.BeforeHead <= 0 || browser.Event.ID <= browser.BeforeHead ||
		browser.BeforeSeq < before.LastSeq || browser.Event.Seq <= browser.BeforeSeq ||
		moved.Status != "backlog" || moved.LastSeq < browser.Event.Seq || !sameComposedParent(before.Parent, moved.Parent) {
		t.Fatal("the browser did not move the original issue to Backlog at a newer sequence")
	}
	tokenFile := filepath.Join(evidence, "dispatch-agent-token")
	if board.token == "" || os.WriteFile(tokenFile, []byte(board.token), 0o600) != nil {
		t.Fatal("could not prepare the scratch Dispatch event reader")
	}
	defer os.Remove(tokenFile)
	var checked struct {
		Pass       bool   `json:"pass"`
		EventID    int64  `json:"event_id"`
		Issue      string `json:"issue"`
		BeforeHead int64  `json:"head_before"`
		Event      struct {
			composedBacklogMoveEvent
			Issue  string `json:"issue_key"`
			Status string `json:"status"`
		} `json:"event"`
	}
	person.command(filepath.Join(person.scripts, "check-event.sh"),
		[]string{fmt.Sprint(browser.Event.ID), issue, fmt.Sprint(browser.BeforeHead), composedTestPersonLogin, "backlog"},
		[]string{"TEST_PERSON_DISPATCH_URL=" + board.base, "TEST_PERSON_AGENT_TOKEN_FILE=" + tokenFile}, &checked)
	event := checked.Event.composedBacklogMoveEvent
	event.Payload.Status = checked.Event.Status
	if !checked.Pass || checked.Issue != issue || checked.Event.Issue != issue || checked.BeforeHead != browser.BeforeHead ||
		checked.EventID != browser.Event.ID || event.ID != browser.Event.ID || browser.Event.Type != event.Type ||
		!event.provesPersonMove(composedTestPersonLogin, browser.BeforeSeq, browser.Event.Seq) {
		t.Fatal("the committed Backlog event did not prove the signed-in test person")
	}
	return moved, composedTestPersonMove{
		Issue: issue, EventID: event.ID, EventSeq: event.Seq, BeforeSeq: browser.BeforeSeq, BeforeHead: browser.BeforeHead, CommittedSeq: browser.Event.Seq,
		EventType: event.Type, Status: moved.Status, OIDCCookie: true, Actor: event.Actor,
	}
}

func readComposedBacklogEvent(t *testing.T, base, issue string, seq int64, credential func(*http.Request)) composedBacklogMoveEvent {
	t.Helper()
	if seq <= 0 {
		t.Fatal("the Backlog event needs the committed issue sequence")
	}
	status, body := dispatchAnswerWith(t, base, http.MethodGet,
		fmt.Sprintf("/api/v2/issues/%s/events?after=%d&limit=50", url.PathEscape(issue), seq-1), nil, credential)
	var events struct {
		Items []composedBacklogMoveEvent `json:"items"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &events) != nil {
		t.Fatal("could not read the Backlog event from scratch Dispatch")
	}
	for _, event := range events.Items {
		if event.Seq == seq && event.Type == "issue.updated" && event.Payload.Status == "backlog" && event.ID > 0 {
			return event
		}
	}
	t.Fatal("Dispatch did not retain the exact Backlog event")
	return composedBacklogMoveEvent{}
}

func premergeComposedBacklogMove(rig *personHandoverRig, issue string) scratchIssue {
	t := rig.t
	t.Helper()
	before := rig.issue(issue)
	moved := rig.setStatus(issue, "backlog")
	event := readComposedBacklogEvent(t, rig.baseURL, issue, moved.LastSeq, signedInAsThePerson)
	if event.Seq <= before.LastSeq || event.Actor.Kind != "user" || event.Actor.ID != "smoke" {
		t.Fatal("the pre-merge control did not observe a fresh smoke-header Backlog event")
	}
	if event.provesPersonMove(composedTestPersonLogin, before.LastSeq, moved.LastSeq) {
		t.Fatal("the smoke-header Backlog event passed the signed-in person assertion")
	}
	return moved
}

func (person *composedTestPerson) command(program string, args, extra []string, into any) {
	person.t.Helper()
	ctx, cancel := context.WithTimeout(person.t.Context(), 8*time.Minute)
	defer cancel()
	diagnostics, err := os.CreateTemp(person.private, "helper-stderr-")
	if err != nil {
		person.t.Fatal("could not create private test-person diagnostics")
	}
	defer diagnostics.Close()
	command := exec.CommandContext(ctx, program, args...)
	command.Dir, command.Stderr = person.private, diagnostics
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "XDG_CACHE_HOME", "TEST_PERSON_ARCHIVES", "TEST_PERSON_CHROMIUM", "PLAYWRIGHT_BROWSERS_PATH"} {
		if value, exists := os.LookupEnv(name); exists {
			command.Env = append(command.Env, name+"="+value)
		}
	}
	command.Env = append(command.Env, extra...)
	out, err := command.Output()
	if err != nil {
		person.t.Fatalf("test-person %s failed: %v", filepath.Base(program), err)
	}
	if text, ok := into.(*string); ok {
		*text = string(out)
		return
	}
	if filepath.Base(program) == "start-issuer.sh" || filepath.Base(program) == "enrol-person.sh" {
		file := "issuer.json"
		if filepath.Base(program) == "enrol-person.sh" {
			file = "person.json"
		}
		if err := os.WriteFile(filepath.Join(person.private, file), out, 0o600); err != nil {
			person.t.Fatal("could not write the private test-person configuration")
		}
	}
	decoder := json.NewDecoder(strings.NewReader(string(out)))
	if decoder.Decode(into) != nil || decoder.Decode(new(any)) != io.EOF {
		person.t.Fatalf("test-person %s did not return exactly one JSON receipt", filepath.Base(program))
	}
}
