package taskway

import (
	"bytes"
	"encoding/json"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestTheShownReportCommandSendsAnImplementersReportThatDispatchTakes(t *testing.T) {
	t.Parallel()
	const fence = "```"
	parts := strings.Split(ReportSection, fence)
	if len(parts) != 3 || !strings.HasPrefix(parts[1], "sh\n"+ReportCommand+" --body ") {
		t.Fatalf("the section shows %d code blocks, want one shell block that starts with %q:\n%s", len(parts)/2, ReportCommand+" --body", ReportSection)
	}
	program, operation, _ := strings.Cut(ReportCommand, " ")
	shell := exec.Command("sh", "-c", program+`() { test "$#:$1:$2" = "3:`+operation+`:--body" && printf %s "$3"; }`+strings.TrimPrefix(parts[1], "sh"))
	body, err := shell.CombinedOutput()
	if err != nil {
		t.Fatalf("the shell refuses the shown command: %v\n%s", err, body)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("the shown body is no JSON object: %v\n%s", err, body)
	}
	for _, name := range []string{"launch", "binding_id", "session", "start"} {
		if _, ok := fields[name]; ok {
			t.Errorf("the shown body holds %s, which the command or the login gives", name)
		}
		if strings.Contains(ReportSection, "`"+name+"`") {
			t.Errorf("the section asks for %s", name)
		}
	}
	fields["launch"], fields["binding_id"] = json.RawMessage(`3`), json.RawMessage(`"binding-9"`)
	sent, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(sent))
	decoder.DisallowUnknownFields()
	var submission report.Submission
	if err := decoder.Decode(&submission); err != nil {
		t.Fatalf("Dispatch's report type refuses the shown body: %v\n%s", err, sent)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Errorf("the shown body goes on after its object: %v", err)
	}
	facts := submission.Facts
	if refusal := report.Validate("implementer", false, facts); refusal != nil {
		t.Errorf("Dispatch's rules refuse the shown report: %+v", refusal)
	}
	if !commitid.Valid(facts.Commit) || commitid.Zero(facts.Commit) {
		t.Errorf("the shown commit %q is no full commit ID", facts.Commit)
	}
	if pull := facts.PullRequest; pull == nil || pull.Repository == "" || pull.Number < 1 || pull.RepositoryID < 1 || pull.PullID < 1 || pull.MergeCommit != "" {
		t.Errorf("the shown pull request is %+v, want an opened one with its repository, number and both IDs", pull)
	}
	if want := (report.Facts{Summary: facts.Summary, Commit: facts.Commit, Body: facts.Body, PullRequest: facts.PullRequest}); !reflect.DeepEqual(facts, want) {
		t.Errorf("the shown report is %+v, want only the fields of an implementer", facts)
	}
	for name := range fields {
		if name != "launch" && name != "binding_id" && !strings.Contains(parts[2], "- `"+name+"`: ") {
			t.Errorf("the section does not say what %s holds", name)
		}
	}
}
