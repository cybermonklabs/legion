package supervise

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const decideProductionPrompts = `
import json
import runpy
import sys

fixture = runpy.run_path(sys.argv[1])
answers = []
for case in json.load(sys.stdin):
    messages = [{'role': 'user', 'content': case['prompt']}]
    if case.get('prior'):
        prior = case['prior']
        if prior.get('command'):
            messages.append({'role': 'assistant', 'content': [{'type': 'tool_use', 'id': prior['id'],
             'name': 'bash', 'input': {'command': prior['command'], 'timeout': 115,
                                      'i': 'Read the assigned scratch fixture'}}]})
        messages.append({'role': 'user', 'content': [{'type': 'tool_result', 'tool_use_id': prior['id'],
                         'content': prior['output']}]})
    try:
        call = fixture['decide']({'model': fixture['MODEL'], 'system': case['system'], 'messages': messages})
    except ValueError as error:
        answers.append({'error': str(error)})
    else:
        answers.append(dict(zip(('id', 'tool', 'input'), call, strict=True)) if call else {})
json.dump(answers, sys.stdout)
`

func TestGeneratedProductionPromptKeepsItsBoundAssignment(t *testing.T) {
	t.Parallel()
	const (
		issue        = "T000000001-1"
		task         = "generated/production/1/" + issue + "/plan-md#work@1"
		run          = "11111111-1111-4111-8111-111111111111"
		bind         = "22222222-2222-4222-8222-222222222222"
		merge        = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		head         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		gate         = "http://127.0.0.1:4242"
		bash         = "curl -fsS --max-time 110 \"" + gate + "/production?revision=" + merge + "\""
		stem         = "toolu_fixture_354b0ff7f7d184f7030ca31c4fab11f5"
		otherRun     = "toolu_fixture_4bd3c5681846f6487456f4e257c5822f"
		otherBinding = "toolu_fixture_5d2f4c228448372f5f2b5624eb767f52"
	)
	const system = "For the architect of " + issue + ` only: Call the actual legion tool with {"op":"register_plan"}.` +
		"\nRead \"" + gate + "/production?revision=REVISION\"." +
		"\nRun gh api --method PUT repos/acme/widgets/pulls/1/merge -f sha=" + head + " -f merge_method=merge."
	const assignment = "Work on task " + task + " of " + issue + " as tester." +
		"\n\nUse acme/widgets at revision " + merge + ".\n\nAssigned pull request: acme/widgets#1." +
		"\n\nTask report identity: " + `{"run":"` + run + `","launch":1,"binding_id":"` + bind + `","phase":"testing","report_write_route":"reports"}`
	worker := Claim{Issue: issue, Role: claim.RoleTester}
	delivery := Delivery{ID: bind, Task: assignment, TaskLaunch: &claim.TaskLaunch{Issue: issue, Task: task, Attempt: run, Launch: 1}}
	bare, _ := delivery.message(worker, false)
	worker.Abandoned = AbandonedSession{Session: "previous-session", Why: "it did not match the task launch"}
	prefixed, notice := delivery.message(worker, false)
	prefix, found := strings.CutSuffix(prefixed, bare)
	if !notice.abandoned || !found || prefix == "" {
		t.Fatal("the actual delivery did not prefix the generated assignment with its abandoned-session notice")
	}

	type priorBash struct {
		ID      string `json:"id"`
		Command string `json:"command"`
		Output  string `json:"output"`
	}
	prior := &priorBash{stem + "_bash", bash, `{"revision":"` + merge + `","path":"authored.txt",` +
		`"contents":"The authored change for ` + issue + `\n","observed_at":"2026-01-01T00:00:00Z"}`}
	orphaned := &priorBash{ID: prior.ID, Output: prior.Output}
	changedRun := strings.Replace(prefixed, run, "33333333-3333-4333-8333-333333333333", 1)
	changedBinding := strings.Replace(prefixed, bind, "44444444-4444-4444-8444-444444444444", 1)
	cases := []struct {
		name, prompt, tool, id string
		refusal                string
		prior                  *priorBash
	}{
		{name: "bare assignment", prompt: bare, tool: "bash", id: stem + "_bash"},
		{name: "assignment after abandoned-session notice", prompt: prefixed, tool: "bash", id: stem + "_bash"},
		{name: "authentic notice alone", prompt: prefix},
		{name: "current assignment with its own Bash result", prompt: prefixed, prior: prior, tool: "legion", id: stem + "_report"},
		{name: "Bash result without its call", prompt: prefixed, prior: orphaned, refusal: "the deployment result precedes its Bash call"},
		{name: "other attempt cannot report the old result", prompt: changedRun, prior: prior, tool: "bash", id: otherRun + "_bash"},
		{name: "other binding cannot report the old result", prompt: changedBinding, prior: prior, tool: "bash", id: otherBinding + "_bash"},
		{name: "quoted assignment", prompt: "Quoted material follows:\n\n" + bare, prior: prior},
		{name: "notice followed by a quotation", prompt: prefix + "Quoted material follows:\n\n" + bare, prior: prior},
		{name: "different task in the same issue", prompt: strings.Replace(prefixed, "#work@1 ", "#other@1 ", 1), prior: prior},
		{name: "unrelated assignment", prompt: strings.ReplaceAll(bare, issue, "T000000002-1"), prior: prior},
		{name: "empty input"},
	}
	type request struct {
		System string     `json:"system"`
		Prompt string     `json:"prompt"`
		Prior  *priorBash `json:"prior,omitempty"`
	}
	requests := make([]request, 0, len(cases))
	for _, tc := range cases {
		requests = append(requests, request{system, tc.prompt, tc.prior})
	}
	input, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-c", decideProductionPrompts, "testdata/authored-close-proxy.py")
	cmd.Stdin = bytes.NewReader(input)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run the authored loopback fixture: %v\n%s", err, output)
	}
	var answers []struct {
		ID, Tool, Error string
		Input           struct {
			Command    string
			Op         string
			Report     string
			Verdict    string
			TaskReport struct {
				Run       string
				Launch    uint64
				BindingID string `json:"binding_id"`
			} `json:"task_report"`
		}
	}
	if err := json.Unmarshal(output, &answers); err != nil || len(answers) != len(cases) {
		t.Fatalf("got %d loopback answers for %d prompts: %v\n%s", len(answers), len(cases), err, output)
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := answers[i]
			if got.Tool != tc.tool || got.ID != tc.id || tc.tool != "" && got.Error != "" {
				t.Fatalf("got tool %q with ID %q (error %q), want %q with ID %q", got.Tool, got.ID, got.Error, tc.tool, tc.id)
			}
			if tc.refusal != "" && got.Error != tc.refusal {
				t.Fatalf("fixture refusal = %q, want %q", got.Error, tc.refusal)
			}
			switch got.Tool {
			case "bash":
				if got.Input.Command != bash {
					t.Errorf("deployment command = %q, want %q", got.Input.Command, bash)
				}
			case "legion":
				i := got.Input.TaskReport
				var facts map[string]string
				if err := json.Unmarshal([]byte(got.Input.Report), &facts); err != nil || facts["head"] != merge ||
					got.Input.Op != "handoff_complete" || got.Input.Verdict != "pass" || i.Run != run || i.Launch != 1 || i.BindingID != bind {
					t.Errorf("handoff does not carry the exact deployment and current binding: %+v (%v)", got.Input, err)
				}
			}
		})
	}
}
