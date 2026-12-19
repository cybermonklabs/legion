package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
)

// `legion issue status <issue> <status>` is the operator's: without --operator-token-file it is a
// usage error naming the flag, and the daemon is never reached — no grant is read from the
// environment.
func TestStatusIssueRequiresTheOperatorTokenFile(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	d := legiontest.NewControllerDaemon(t)
	t.Setenv("LEGION_DAEMON_URL", d.URL)
	code, out, errb := issueStatus(t, "LEGION-208", "todo")
	if want := "legion issue status: --operator-token-file is required"; code != 2 || out != "" || !strings.Contains(errb, want) {
		t.Fatalf("legion issue status = %d, stdout %q, stderr %q; want a usage error saying %q", code, out, errb, want)
	}
	if n := len(d.Requests()); n != 0 {
		t.Fatalf("%d requests reached the daemon, want none", n)
	}
}

// issueStatus runs `legion issue status <args>` and holds it to the rule every run keeps: the
// operator token is in neither stream.
func issueStatus(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "issue", "status"}, args...), &out, &errb)
	for name, stream := range map[string]string{"stdout": out.String(), "stderr": errb.String()} {
		if strings.Contains(stream, legiontest.ControllerOperatorToken) {
			t.Fatalf("legion issue status %v printed the operator token on %s: %q", args, name, stream)
		}
	}
	return code, out.String(), errb.String()
}

// From an operator shell, the operator's bearer buys a controller grant through the grants
// route's operator form, and the grant sets the status: two requests, the bearer on the first
// only.
func TestStatusWithTheOperatorTokenFileMintsAGrantAndSetsTheStatus(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	d := legiontest.NewControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", legiontest.ControllerOperatorToken+"\n")
	t.Setenv("LEGION_DAEMON_URL", "http://127.0.0.1:1")

	code, out, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.Port), "--sequence", "5")
	if code != 0 || errb != "" {
		t.Fatalf("legion issue status = %d, stderr %q; want 0", code, errb)
	}
	if out != "{}\n" {
		t.Errorf("stdout = %q, want the daemon's answer", out)
	}
	requests := d.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests reached the daemon, want the grant and the status", len(requests))
	}
	grant, status := requests[0], requests[1]
	if grant.Method != http.MethodPost || grant.Path != "/legion/v1/grants" || grant.Authorization != "Bearer "+legiontest.ControllerOperatorToken ||
		string(grant.Body) != "{}" || grant.Status != http.StatusOK {
		t.Fatalf("grant request = %s %s auth %q body %q → %d", grant.Method, grant.Path, grant.Authorization, grant.Body, grant.Status)
	}
	var minted api.GrantResponse
	if err := json.Unmarshal(grant.Answer, &minted); err != nil || minted.GrantID == "" {
		t.Fatalf("grant answer %s: %v", grant.Answer, err)
	}
	var sent api.IssueStatusRequest
	decodeStrict(t, status.Body, &sent)
	if status.Path != "/legion/v1/issues/status" || status.Authorization != "" ||
		sent != (api.IssueStatusRequest{GrantID: minted.GrantID, Issue: "LEGSMOKE-3", Status: "backlog", ExpectedSequence: 5}) {
		t.Fatalf("status request = %s auth %q body %+v; want the minted grant, no bearer", status.Path, status.Authorization, sent)
	}
	if got := d.Dispatch.Writes; !slices.Equal(got, []string{"LEGSMOKE-3=backlog"}) {
		t.Fatalf("Dispatch was asked for %v, want LEGSMOKE-3=backlog", got)
	}
	if got := d.Dispatch.Sequences; !slices.Equal(got, []int64{5}) {
		t.Fatalf("Dispatch was asked to write at the sequences %v, want 5", got)
	}
}

// --config finds the daemon the way `legion state --config` does.
func TestStatusWithTheOperatorTokenFileFindsTheDaemonFromTheConfiguration(t *testing.T) {
	t.Parallel()
	d := legiontest.NewControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", legiontest.ControllerOperatorToken+"\n")
	code, _, errb := issueStatus(t, "LEGSMOKE-3", "icebox", "--operator-token-file", tokenFile, "--config", legiontest.LegionConfig(t, "DEMO", d.Port), "--sequence", "5")
	if code != 0 {
		t.Fatalf("legion issue status = %d, stderr %q", code, errb)
	}
	if got := d.Dispatch.Writes; !slices.Equal(got, []string{"LEGSMOKE-3=icebox"}) {
		t.Fatalf("Dispatch was asked for %v, want LEGSMOKE-3=icebox", got)
	}
}

// The wrong bearer is the daemon's refusal, printed as every operator command prints one: the
// grants route's refusal is coded, so its code stands beside the status. No status request
// follows.
func TestStatusWithAWrongOperatorTokenIsRefusedAndSetsNothing(t *testing.T) {
	t.Parallel()
	d := legiontest.NewControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", "not-the-operator-token\n")
	code, _, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.Port), "--sequence", "5")
	if code != 1 || errb != "legion issue status: the daemon answered 403 Forbidden (INVALID_OPERATOR_TOKEN): Invalid operator token\n" {
		t.Fatalf("legion issue status = %d, stderr %q; want the 403 refusal", code, errb)
	}
	if requests := d.Requests(); len(requests) != 1 || requests[0].Path != "/legion/v1/grants" {
		t.Fatalf("requests = %d, want only the refused grant request", len(requests))
	}
	if len(d.Dispatch.Writes) != 0 {
		t.Fatalf("Dispatch was asked for %v", d.Dispatch.Writes)
	}
}

// A status write fenced on a reading that a later event overtook is refused, and the line the
// command prints names the refusal's code beside its status, as it names every coded refusal's: the
// issue stands at last_seq 8 and the operator read it at 7, so the route's read of Dispatch shows
// sequence 8 and it sends no write, the route answers 409 ISSUE_CHANGED naming the issue and the
// sequence, and nothing is written. A script that reads last_seq again and writes again on that
// refusal reads `(ISSUE_CHANGED)` here, and not the sentence, whose words are the route's to change.
func TestIssueStatusAtAnOvertakenSequencePrintsTheRefusalsCode(t *testing.T) {
	t.Parallel()
	d := legiontest.NewControllerDaemon(t)
	d.Dispatch.StandsAt("LEGSMOKE-3", 8)
	tokenFile := writeFile(t, "operator-token", legiontest.ControllerOperatorToken+"\n")
	code, out, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.Port), "--sequence", "7")
	want := "legion issue status: the daemon answered 409 Conflict (ISSUE_CHANGED): The status write of LEGSMOKE-3 at sequence 7 did not land: "
	if code != 1 || out != "" || !strings.HasPrefix(errb, want) || strings.Count(errb, "\n") != 1 || !strings.HasSuffix(errb, "\n") {
		t.Fatalf("legion issue status --sequence 7 = %d, stdout %q, stderr %q; want 1 and one line starting %q", code, out, errb, want)
	}
	if requests := d.Requests(); len(requests) != 2 || requests[1].Path != "/legion/v1/issues/status" || requests[1].Status != http.StatusConflict {
		t.Fatalf("requests = %+v, want the grant and the refused status request", requests)
	}
	if len(d.Dispatch.Writes) != 0 {
		t.Fatalf("Dispatch took the writes %v, want none", d.Dispatch.Writes)
	}
}

// refusal names a code only where the body carries one: a coded body prints its code beside the
// status, and a sentence-only body, a body that is not JSON, one whose members are not the coded
// shape's and an empty one print the status and the sentence or the body alone.
func TestRefusalNamesTheCodeOfACodedBodyAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body string
		want string
	}{
		{"coded", `{"code":"ISSUE_CHANGED","error":"Dispatch refused the status write"}`, "the daemon answered 409 Conflict (ISSUE_CHANGED): Dispatch refused the status write"},
		{"sentence only", `{"error":"resume refused: the claim is launching"}`, "the daemon answered 409 Conflict: resume refused: the claim is launching"},
		{"not JSON", "upstream connect error\n", "the daemon answered 409 Conflict: upstream connect error"},
		{"not the coded shape", `{"code":"ISSUE_CHANGED","error":7}`, `the daemon answered 409 Conflict: {"code":"ISSUE_CHANGED","error":7}`},
		{"empty", "", "the daemon answered 409 Conflict"},
	} {
		if got := clicmd.Refusal(http.StatusConflict, []byte(row.body)); got != row.want {
			t.Errorf("%s: refusal(409, %q) = %q, want %q", row.name, row.body, got, row.want)
		}
	}
}

// A token file it cannot read is refused naming the flag and the system's reason, never the path,
// before the daemon is reached.
func TestStatusRefusesAnOperatorTokenFileItCannotRead(t *testing.T) {
	t.Parallel()
	d := legiontest.NewControllerDaemon(t)
	absent := filepath.Join(t.TempDir(), "absent")
	code, _, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", absent, "--port", strconv.Itoa(d.Port), "--sequence", "5")
	if code != 1 || !strings.Contains(errb, "--operator-token-file names a file that could not be read: it does not exist") || strings.Contains(errb, absent) {
		t.Fatalf("legion issue status = %d, stderr %q", code, errb)
	}
	if n := len(d.Requests()); n != 0 {
		t.Fatalf("%d requests reached the daemon, want none", n)
	}
}

// The operator token file is held to `legion controller start`'s rule: one its group or others
// can read is refused naming the path and the mode, and the daemon is never reached.
func TestStatusRefusesAGroupReadableOperatorTokenFile(t *testing.T) {
	t.Parallel()
	d := legiontest.NewControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", legiontest.ControllerOperatorToken+"\n")
	if err := os.Chmod(tokenFile, 0o640); err != nil {
		t.Fatal(err)
	}
	code, _, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.Port), "--sequence", "5")
	if want := "--operator-token-file " + tokenFile + " is readable by its group or others (mode 0640); chmod 0600 it"; code != 1 || !strings.Contains(errb, want) {
		t.Fatalf("legion issue status = %d, stderr %q; want 1 and %q", code, errb, want)
	}
	if n := len(d.Requests()); n != 0 {
		t.Fatalf("%d requests reached the daemon, want none", n)
	}
}

// Each usage error is its own, not the missing flag's: a status outside the three, a stray
// argument, and a flag without its value are refused with exit 2 even with the token file given.
func TestStatusIssueUsage(t *testing.T) {
	t.Parallel()
	tokenFile := writeFile(t, "operator-token", legiontest.ControllerOperatorToken+"\n")
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"LEGSMOKE-3", "done", "--operator-token-file", tokenFile}, `the status is todo, backlog or icebox, not "done"`},
		{[]string{"LEGSMOKE-3", "backlog", "extra", "--operator-token-file", tokenFile}, "name the issue and its status"},
		{[]string{"LEGSMOKE-3", "backlog", "--operator-token-file"}, "flag needs an argument: --operator-token-file"},
	} {
		code, _, errb := issueStatus(t, tc.args...)
		if code != 2 || !strings.Contains(errb, "legion issue status: "+tc.says) {
			t.Errorf("legion issue status %v = %d, stderr %q; want a usage error saying %q", tc.args, code, errb, tc.says)
		}
	}
}

// The operator's `legion issue status` sends the sequence of the reading it was given, --sequence,
// as the request's expectedSequence, so the daemon writes the status at that sequence and a move
// made since the operator's reading is refused rather than written over. --sequence is required
// and is at least 1: a run with none, or with 0, is a usage error, and the daemon is never
// reached. The request is read as the JSON the daemon took, not as the Go type that encodes it.
func TestIssueStatusSendsTheSequenceItIsGiven(t *testing.T) {
	t.Parallel()
	tokenFile := writeFile(t, "operator-token", legiontest.ControllerOperatorToken+"\n")
	t.Run("--sequence 7", func(t *testing.T) {
		d := legiontest.NewControllerDaemon(t)
		d.Dispatch.StandsAt("LEGSMOKE-3", 7)
		code, _, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.Port), "--sequence", "7")
		if code != 0 || errb != "" {
			t.Fatalf("legion issue status --sequence 7 = %d, stderr %q; want 0", code, errb)
		}
		requests := d.Requests()
		if len(requests) != 2 || requests[1].Path != "/legion/v1/issues/status" {
			t.Fatalf("%d requests reached the daemon, want the grant and the status", len(requests))
		}
		var sent map[string]any
		decoder := json.NewDecoder(bytes.NewReader(requests[1].Body))
		decoder.UseNumber()
		if err := decoder.Decode(&sent); err != nil {
			t.Fatalf("the status request's body %s: %v", requests[1].Body, err)
		}
		if sent["expectedSequence"] != json.Number("7") || sent["issue"] != "LEGSMOKE-3" || sent["status"] != "backlog" {
			t.Fatalf("the status request's body = %s, want expectedSequence 7 for LEGSMOKE-3 backlog", requests[1].Body)
		}
	})
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no --sequence", nil},
		{"--sequence 0", []string{"--sequence", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := legiontest.NewControllerDaemon(t)
			args := append([]string{"LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.Port)}, tc.args...)
			code, out, errb := issueStatus(t, args...)
			if code != 2 || out != "" || !strings.HasPrefix(errb, "legion issue status: ") || !strings.Contains(errb, "--sequence") ||
				strings.Contains(errb, "unknown flag") {
				t.Fatalf("legion issue status %v = %d, stdout %q, stderr %q; want a usage error of the command's own that names --sequence", args, code, out, errb)
			}
			if n := len(d.Requests()); n != 0 {
				t.Fatalf("%d requests reached the daemon, want none", n)
			}
		})
	}
}
