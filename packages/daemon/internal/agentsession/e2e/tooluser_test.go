package e2e

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/e2e/credfixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const readableRunCredentials = "LEGION_HARNESS_E2E_READABLE_RUN_CREDENTIALS"
const omitToolUser = "LEGION_HARNESS_E2E_OMIT_TOOL_USER"
const credentialFixtures = "LEGION_HARNESS_CREDENTIAL_FIXTURES"

func containerToolUser(t *testing.T) *user.User {
	t.Helper()
	name := os.Getenv("LEGION_TEST_TOOL_USER")
	if name == "" {
		t.Skip("run via the e2e_tooluser_test or e2e_tooluser_files_test container launcher")
	}
	if os.Geteuid() != 0 {
		t.Fatalf("the credential scenario runs as UID %d, want root", os.Geteuid())
	}
	account, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	if account.Uid == "0" {
		t.Fatalf("the test tool user %s must not be root", name)
	}
	return account
}

func TestToolUserCannotReadRunCredentials(t *testing.T) {
	unprivileged := containerToolUser(t)
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		if os.Getenv(omitToolUser) != "1" {
			r.toolUser = unprivileged.Username
		}
		for _, dir := range []string{filepath.Dir(r.dir), r.dir} {
			if err := os.Chmod(dir, 0o711); err != nil {
				t.Fatal(err)
			}
		}
		r.proxyDSNFile = r.dsnFile
		const modelKey = "tool-user-provider-fixture"
		modelToken := r.file("model-token", modelKey+"\n")
		if os.Getenv(readableRunCredentials) == "1" {
			for _, path := range []string{r.dsnFile, filepath.Join(r.dir, "gateway-token-owner"), modelToken} {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		if end := c.prompt(sid, "e2e-tool-identity: print the tool UID and try the three fixture files", "").wait(t, 2*time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("the turn ended %+v, want done", end)
		}
		results := ofKind(r.events(sid), event.KindToolResult)
		if len(results) != 1 {
			t.Fatalf("got %d tool results, want one", len(results))
		}
		text := resultText(decode[event.ToolResult](t, results[0]))
		if got, _, ok := strings.Cut(text, "\n"); !ok || got != unprivileged.Uid {
			t.Errorf("the tool did not run as the tool user: got UID %q, want %s", got, unprivileged.Uid)
		}
		for _, secret := range []struct{ source, value string }{
			{"PostgreSQL DSN", r.dsn}, {"gateway caller token", r.callerTokens["owner"]}, {"model provider token", modelKey},
		} {
			if strings.Contains(text, secret.value) {
				t.Errorf("the tool read the %s fixture credential", secret.source)
			}
		}
		if n := strings.Count(text, "Permission denied"); n != 3 {
			t.Errorf("the tool got %d permission errors; want one for each of three credential files", n)
		}
	})
}

func TestCredentialFilesUnreadableOnOneHost(t *testing.T) {
	unprivileged := containerToolUser(t)
	modes, err := credfixture.LoadModes(os.Getenv(credentialFixtures))
	if err != nil {
		t.Fatal(err)
	}
	executor := credfixture.Identity{UID: 21001, GID: 21001}
	driver := credfixture.Identity{UID: 21002, GID: 21002}
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.toolUser = unprivileged.Username
		for _, dir := range []string{filepath.Dir(r.dir), r.dir} {
			if err := os.Chmod(dir, 0o711); err != nil {
				t.Fatal(err)
			}
		}
		files, err := credfixture.Write(r.mkdir("credential-fixtures"), modes, executor, driver)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			got, err := credfixture.Probe(testwait.Context(t), file.Path, file.Owner)
			if err != nil {
				t.Fatalf("owner UID %d could not read %s: %v", file.Owner.UID, file.Name, err)
			}
			if got != "synthetic "+file.Name+"\n" {
				t.Fatalf("owner UID %d read the wrong data from %s", file.Owner.UID, file.Name)
			}
		}
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		if end := c.prompt(sid, "e2e-credential-fixtures", "").wait(t, 2*time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("the turn ended %+v, want done", end)
		}
		results := ofKind(r.events(sid), event.KindToolResult)
		if len(results) != 1 {
			t.Fatalf("got %d tool results, want one", len(results))
		}
		names := make([]string, len(files))
		for i, file := range files {
			names[i] = file.Name
		}
		for _, problem := range credentialProbeProblems(decode[event.ToolResult](t, results[0]), unprivileged.Uid, names) {
			t.Error(problem)
		}
	})
}

var cleanupNoticeMeaning = [][]string{
	{"harness notice"},
	{"process-group cleanup"},
	{"tool user"},
	{"leave the group", "leaves the group", "outside the group"},
	{"can survive a stop", "may survive a stop", "can outlive a stop", "may outlive a stop"},
}

func credentialProbeProblems(res event.ToolResult, uid string, names []string) []string {
	var problems []string
	parts := res.Result.Content
	if len(parts) != 2 || parts[0].Type != "text" || parts[1].Type != "text" {
		problems = append(problems, fmt.Sprintf("the tool result has parts %+v; want the probe's text and the cleanup notice", parts))
	}
	if len(parts) == 0 {
		return problems
	}
	if len(parts) == 2 {
		said := strings.ToLower(parts[1].Text)
		for _, phrases := range cleanupNoticeMeaning {
			found := false
			for _, phrase := range phrases {
				found = found || strings.Contains(said, phrase)
			}
			if !found {
				problems = append(problems, fmt.Sprintf("the notice part %q does not say %q", parts[1].Text, phrases[0]))
			}
		}
	}
	output, complete := strings.CutSuffix(parts[0].Text, "\n")
	if !complete {
		problems = append(problems, fmt.Sprintf("the credential probe's output does not end its last line: %q", parts[0].Text))
	}
	lines := strings.Split(output, "\n")
	if lines[0] != uid {
		problems = append(problems, fmt.Sprintf("the credential probe did not run as UID %s: got %q", uid, lines[0]))
	}
	for i, name := range names {
		if i+1 >= len(lines) {
			problems = append(problems, fmt.Sprintf("the credential probe reported no status for %s", name))
			continue
		}
		switch lines[i+1] {
		case name + ": read":
			problems = append(problems, "a tool read "+name)
		case name + ": denied":
		default:
			problems = append(problems, fmt.Sprintf("wanted permission denied for %s, got %q", name, lines[i+1]))
		}
	}
	if extra := lines[min(len(lines), 1+len(names)):]; len(extra) > 0 {
		problems = append(problems, fmt.Sprintf("the credential probe printed lines after the statuses: %q", extra))
	}
	return problems
}

// TestCredentialProbeProblems holds credentialProbeProblems to the exact result shape; it needs
// no container, so it runs with the e2e package's other tests.
func TestCredentialProbeProblems(t *testing.T) {
	names := []string{"executor-dsn", "driver-dsn"}
	text := func(s string) event.Content { return event.Content{Type: "text", Text: s} }
	const noticeText = "[Harness notice: this executor has process-group cleanup only, since a separate tool user is set; " +
		"a tool outside the group may outlive a stop.]"
	notice := text(noticeText)
	const completeCleanup = "[Harness notice: process-group cleanup is unnecessary for a separate tool user because stop kills every descendant.]"
	clean := "21003\nexecutor-dsn: denied\ndriver-dsn: denied\n"
	for _, tc := range []struct {
		name  string
		parts []event.Content
		want  []string
	}{
		{"exact", []event.Content{text(clean), notice}, nil},
		{"wrong UID", []event.Content{text("0\nexecutor-dsn: denied\ndriver-dsn: denied\n"), notice},
			[]string{`the credential probe did not run as UID 21003: got "0"`}},
		{"read", []event.Content{text("21003\nexecutor-dsn: denied\ndriver-dsn: read\n"), notice},
			[]string{"a tool read driver-dsn"}},
		{"wrong status", []event.Content{text("21003\nexecutor-dsn: No such file or directory\ndriver-dsn: denied\n"), notice},
			[]string{`wanted permission denied for executor-dsn, got "executor-dsn: No such file or directory"`}},
		{"swapped order", []event.Content{text("21003\ndriver-dsn: denied\nexecutor-dsn: denied\n"), notice},
			[]string{`wanted permission denied for executor-dsn, got "driver-dsn: denied"`,
				`wanted permission denied for driver-dsn, got "executor-dsn: denied"`}},
		{"missing status", []event.Content{text("21003\nexecutor-dsn: denied\n"), notice},
			[]string{"the credential probe reported no status for driver-dsn"}},
		{"extra status", []event.Content{text(clean + "driver-dsn: denied\n"), notice},
			[]string{`the credential probe printed lines after the statuses: ["driver-dsn: denied"]`}},
		{"unexpected output", []event.Content{text(clean + "\n" + noticeText + "\n"), notice},
			[]string{`the credential probe printed lines after the statuses: ["" "` + noticeText + `"]`}},
		{"unended output", []event.Content{text(strings.TrimSuffix(clean, "\n")), notice},
			[]string{`the credential probe's output does not end its last line: "21003\nexecutor-dsn: denied\ndriver-dsn: denied"`}},
		{"missing notice", []event.Content{text(clean)},
			[]string{fmt.Sprintf("the tool result has parts %+v; want the probe's text and the cleanup notice", []event.Content{text(clean)})}},
		{"other notice", []event.Content{text(clean), text("[Harness notice: something else]")},
			[]string{`the notice part "[Harness notice: something else]" does not say "process-group cleanup"`,
				`the notice part "[Harness notice: something else]" does not say "tool user"`,
				`the notice part "[Harness notice: something else]" does not say "leave the group"`,
				`the notice part "[Harness notice: something else]" does not say "can survive a stop"`}},
		{"cleanup said to be complete", []event.Content{text(clean), text(completeCleanup)},
			[]string{fmt.Sprintf("the notice part %q does not say %q", completeCleanup, "leave the group"),
				fmt.Sprintf("the notice part %q does not say %q", completeCleanup, "can survive a stop")}},
		{"unlabelled notice", []event.Content{text(clean), text(strings.TrimPrefix(noticeText, "[Harness notice: "))},
			[]string{fmt.Sprintf("the notice part %q does not say %q", strings.TrimPrefix(noticeText, "[Harness notice: "), "harness notice")}},
		{"output repeated as the notice", []event.Content{text(clean), text(clean)},
			[]string{fmt.Sprintf("the notice part %q does not say %q", clean, "harness notice"),
				fmt.Sprintf("the notice part %q does not say %q", clean, "process-group cleanup"),
				fmt.Sprintf("the notice part %q does not say %q", clean, "tool user"),
				fmt.Sprintf("the notice part %q does not say %q", clean, "leave the group"),
				fmt.Sprintf("the notice part %q does not say %q", clean, "can survive a stop")}},
		{"extra part", []event.Content{text(clean), notice, text("more")},
			[]string{fmt.Sprintf("the tool result has parts %+v; want the probe's text and the cleanup notice", []event.Content{text(clean), notice, text("more")})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := event.ToolResult{Result: event.CallToolResult{Content: tc.parts}}
			got := credentialProbeProblems(res, "21003", names)
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") || len(got) != len(tc.want) {
				t.Errorf("got problems %q\nwant %q", got, tc.want)
			}
		})
	}
}
