package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// verdictOperator is an operator of the merge bot other than Legion: the tests give verdict-time
// its repository, branch and App and expect every answer to follow them.
type verdictOperator struct {
	repo, branch string
	app          int64
}

var verdictWidgets = verdictOperator{repo: "acme/widgets", branch: "release/stable", app: 903}

func (op verdictOperator) target() []string {
	return []string{"--branch", op.branch, "--merge-bot-app-id", strconv.FormatInt(op.app, 10)}
}

// The label writer's day: the held label goes on at heldAt and comes off at freedAt, each a
// write of the bot's App that the journal decided right after, and the peer-read gaps of #13 and
// #14 leave the label alone.
const (
	verdictHeldAt  = "2026-12-07T09:59:50Z"
	verdictFreedAt = "2026-12-07T17:19:50Z"
)

func verdictLabelWriterDay(t *testing.T, name string) (map[string]any, verdictSourceManifest) {
	t.Helper()
	fixture := readFixture[map[string]any](t, "verdict-time", name)
	manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
	held, err := time.Parse(time.RFC3339, verdictHeldAt)
	if err != nil {
		t.Fatal(err)
	}
	freed, err := time.Parse(time.RFC3339, verdictFreedAt)
	if err != nil {
		t.Fatal(err)
	}
	pull := fixture["pull_requests"].([]any)[0].(map[string]any)
	for _, raw := range pull["issue_events"].([]any) {
		event := raw.(map[string]any)
		switch event["event"] {
		case "labeled":
			event["created_at"] = verdictHeldAt
		case "unlabeled":
			event["created_at"] = verdictFreedAt
		}
	}
	for i := range manifest.Events {
		event := &manifest.Events[i]
		switch event.Kind {
		case "labeled":
			event.At, event.Head = held, "h12a"
		case "unlabeled":
			event.At = freed
		}
	}
	for _, raw := range fixture["decisions"].([]any) {
		row := raw.(map[string]any)
		switch row["kind"] {
		case "labeled":
			row["event_at"], row["decided_at"], row["head"] = verdictHeldAt, "2026-12-07T10:00:02Z", "h12a"
		case "unlabeled":
			row["event_at"], row["decided_at"] = verdictFreedAt, "2026-12-07T17:20:01Z"
		}
		number := row["number"].(float64)
		if (number == 13 && name != "free-to-unread" || number == 14) && row["verdict"] == "free" {
			at, err := time.Parse(time.RFC3339, row["decided_at"].(string))
			if err != nil {
				t.Fatal(err)
			}
			row["verdict"], row["peer_read_until"] = "unread", at.Add(10*time.Second)
		}
	}
	if name == "free-to-unread" {
		addFreeToUnreadLabelEvidence(fixture, &manifest)
	}
	return fixture, manifest
}

// apply moves a recorded day onto the operator: its branch's pushes, rulesets that select its
// branch by name and require merge-bot from its App, a merge-bot run of its App on #12, and the
// held label written by its App.
func (op verdictOperator) apply(t *testing.T, fixture map[string]any) {
	t.Helper()
	recordedBranch := ""
	for _, raw := range fixture["activity"].([]any) {
		entry := raw.(map[string]any)
		if entry["activity_type"] == "pr_merge" {
			recordedBranch = entry["ref"].(string)
		}
	}
	if recordedBranch == "" {
		t.Fatal("the fixture records no merge onto its branch")
	}
	for _, raw := range fixture["activity"].([]any) {
		if entry := raw.(map[string]any); entry["ref"] == recordedBranch {
			entry["ref"] = "refs/heads/" + op.branch
		}
	}
	for _, raw := range fixture["rulesets"].([]any) {
		for _, version := range raw.(map[string]any)["versions"].([]any) {
			state := version.(map[string]any)["state"].(map[string]any)
			state["conditions"] = map[string]any{"ref_name": map[string]any{"include": []any{"refs/heads/" + op.branch}, "exclude": []any{}}}
			for _, rule := range state["rules"].([]any) {
				if rule := rule.(map[string]any); rule["type"] == "required_status_checks" {
					parameters := rule["parameters"].(map[string]any)
					parameters["required_status_checks"] = append(parameters["required_status_checks"].([]any),
						map[string]any{"context": "merge-bot", "integration_id": op.app})
				}
			}
		}
	}
	for _, raw := range fixture["pull_requests"].([]any) {
		pull := raw.(map[string]any)
		if pull["number"] == float64(12) {
			pull["check_runs"] = append(pull["check_runs"].([]any), map[string]any{
				"id": 9031, "name": "merge-bot", "status": "completed", "conclusion": "success",
				"completed_at": "2026-12-07T10:50:00Z", "head_sha": "h12b", "app": map[string]any{"id": op.app}})
		}
		for _, raw := range pull["issue_events"].([]any) {
			event := raw.(map[string]any)
			label, _ := event["label"].(map[string]any)
			if app, ok := event["performed_via_github_app"].(map[string]any); ok && label != nil && label["name"] == "merge-window:held" {
				app["id"] = op.app
			}
		}
	}
}

// heldLabelByPerson leaves the held label to a person: no App writes it on the day.
func heldLabelByPerson(fixture map[string]any) {
	for _, raw := range fixture["pull_requests"].([]any) {
		for _, raw := range raw.(map[string]any)["issue_events"].([]any) {
			event := raw.(map[string]any)
			if label, _ := event["label"].(map[string]any); label != nil && label["name"] == "merge-window:held" {
				delete(event, "performed_via_github_app")
			}
		}
	}
}

// operatorGateway serves the stand-in and records the repository of every GitHub read.
func operatorGateway(t *testing.T, fixture map[string]any, shape standInShape) (*httptest.Server, func() []string) {
	t.Helper()
	var byEnded atomic.Int64
	standIn := verdictTimeStandIn(t, fixture, shape, &byEnded)
	var mu sync.Mutex
	var repos []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/"); ok {
			parts := strings.SplitN(rest, "/", 3)
			if len(parts) >= 2 {
				mu.Lock()
				repos = append(repos, parts[0]+"/"+parts[1])
				mu.Unlock()
			}
		}
		standIn.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gateway.Close)
	t.Setenv("DISPATCH_URL", gateway.URL)
	return gateway, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), repos...)
	}
}

func runVerdict(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"verdict-time"}, args...), &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func wantVerdict(t *testing.T, what string, code int, output string, wantCode int, wants ...string) {
	t.Helper()
	if code != wantCode {
		t.Fatalf("%s: exit %d, want %d: %s", what, code, wantCode, output)
	}
	for _, want := range wants {
		if !strings.Contains(output, want) {
			t.Fatalf("%s: exit %d, output does not name %q: %s", what, code, want, output)
		}
	}
}

func liveVerdictArgs(t *testing.T, op verdictOperator, gateway string, manifest verdictSourceManifest, record string) []string {
	t.Helper()
	return append([]string{"--repo", op.repo, "--day", manifest.Day, "--github-api", gateway,
		"--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, op.target()...)
}

func editRecord(t *testing.T, path string, edit func(map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	edit(record)
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	edited := filepath.Join(t.TempDir(), "edited.json")
	if err := os.WriteFile(edited, data, 0600); err != nil {
		t.Fatal(err)
	}
	return edited
}

// TestVerdictTimeSecondOperatorLiveAndReplay reads a day of an operator whose branch, merge bot
// App and repository are none of Legion's, records the branch and App it read under, and replays
// the record by them alone.
func TestVerdictTimeSecondOperatorLiveAndReplay(t *testing.T) {
	op := verdictWidgets
	fixture, manifest := verdictLabelWriterDay(t, "pass")
	op.apply(t, fixture)
	gateway, reads := operatorGateway(t, fixture, standInShape{})
	labels := fmt.Sprintf("label decisions on %s: 16 met, 0 missed, 0 unknown", manifest.Day)
	record := filepath.Join(t.TempDir(), "record.json")
	code, output := runVerdict(t, liveVerdictArgs(t, op, gateway.URL, manifest, record)...)
	wantVerdict(t, "live", code, output, 0, labels, "PASS: verdict-time")
	for _, repo := range reads() {
		if repo != op.repo && repo != "fork/widgets" {
			t.Errorf("the live run read GitHub repository %s, which is neither %s nor a head repository of its pull requests", repo, op.repo)
		}
	}
	var recorded map[string]any
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded["branch"] != op.branch || recorded["merge_bot_app_id"] != float64(op.app) {
		t.Fatalf("the record holds branch %v and App %v, want %s and %d", recorded["branch"], recorded["merge_bot_app_id"], op.branch, op.app)
	}
	code, output = runVerdict(t, "--from-file", record)
	wantVerdict(t, "replay", code, output, 0, labels, "PASS: verdict-time")
	code, output = runVerdict(t, append([]string{"--from-file", record}, op.target()...)...)
	wantVerdict(t, "replay with the recorded settings", code, output, 0, labels)
	code, output = runVerdict(t, "--from-file", record, "--branch", "trunk")
	wantVerdict(t, "replay with another branch", code, output, 3, "--branch", "trunk", op.branch)
	code, output = runVerdict(t, "--from-file", record, "--merge-bot-app-id", "904")
	wantVerdict(t, "replay with another App", code, output, 3, "--merge-bot-app-id", "904", strconv.FormatInt(op.app, 10))

	// Controls: each setting decides what is read. Under another App, the operator's own
	// merge-bot run is a check its rules require from an App that is not the bot, so it is a
	// source event the manifest lacks. Under another branch, the operator's rules and the merge
	// onto its branch are not read, so the manifest's check run and push are missing.
	other := op
	other.app = 904
	code, output = runVerdict(t, liveVerdictArgs(t, other, gateway.URL, manifest, filepath.Join(t.TempDir(), "other-app.json"))...)
	wantVerdict(t, "live under another App", code, output, 3, "independent source manifest is missing github check_run of #12")
	other = op
	other.branch = "trunk"
	code, output = runVerdict(t, liveVerdictArgs(t, other, gateway.URL, manifest, filepath.Join(t.TempDir(), "other-branch.json"))...)
	wantVerdict(t, "live under another branch", code, output, 1,
		"source manifest github check_run of #12 at 2026-12-07T10:40:00Z is missing from the timing inputs",
		"source manifest github main_push of #0 at 2026-12-07T11:00:00Z is missing from the timing inputs")
}

// TestVerdictTimeLiveRequiresTheOperatorSettings refuses a live run that does not name the branch
// and the merge bot App, or names them wrongly, before any read.
func TestVerdictTimeLiveRequiresTheOperatorSettings(t *testing.T) {
	t.Parallel()
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a refused run read %s", r.URL)
		http.NotFound(w, r)
	}))
	defer refuse.Close()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no branch", []string{"--merge-bot-app-id", "903"}, "--branch"},
		{"no App", []string{"--branch", "release/stable"}, "--merge-bot-app-id"},
		{"an App of 0", []string{"--branch", "release/stable", "--merge-bot-app-id", "0"}, "--merge-bot-app-id"},
		{"a negative App", []string{"--branch", "release/stable", "--merge-bot-app-id", "-903"}, "--merge-bot-app-id"},
		{"a full ref", []string{"--branch", "refs/heads/release/stable", "--merge-bot-app-id", "903"}, "--branch"},
		{"an empty branch", []string{"--branch", "", "--merge-bot-app-id", "903"}, "--branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", refuse.URL}, tc.args...)
			code, output := runVerdict(t, args...)
			if code != 2 || !strings.Contains(output, tc.want+" ") {
				t.Fatalf("exit %d, want 2 naming %s: %s", code, tc.want, output)
			}
		})
	}
}

// TestVerdictTimeReplaysARecordWithoutTheSettings replays a record made before verdict-time
// recorded its branch and App: the flags supply them, and without them the replay is UNKNOWN.
func TestVerdictTimeReplaysARecordWithoutTheSettings(t *testing.T) {
	op := verdictWidgets
	fixture, manifest := verdictLabelWriterDay(t, "pass")
	op.apply(t, fixture)
	gateway, _ := operatorGateway(t, fixture, standInShape{})
	record := filepath.Join(t.TempDir(), "record.json")
	code, output := runVerdict(t, liveVerdictArgs(t, op, gateway.URL, manifest, record)...)
	wantVerdict(t, "live", code, output, 0)
	older := editRecord(t, record, func(r map[string]any) {
		delete(r, "branch")
		delete(r, "merge_bot_app_id")
	})
	app := strconv.FormatInt(op.app, 10)
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		wants []string
	}{
		{"no flag", nil, 3, []string{"--branch", "--merge-bot-app-id"}},
		{"only the branch", []string{"--branch", op.branch}, 3, []string{"--merge-bot-app-id"}},
		{"only the App", []string{"--merge-bot-app-id", app}, 3, []string{"--branch"}},
		{"an App of 0", []string{"--branch", op.branch, "--merge-bot-app-id=0"}, 2, []string{"--merge-bot-app-id must be a positive GitHub App ID"}},
		{"both", op.target(), 0, []string{fmt.Sprintf("label decisions on %s: 16 met", manifest.Day)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, output := runVerdict(t, append([]string{"--from-file", older}, tc.flags...)...)
			wantVerdict(t, tc.name, code, output, tc.code, tc.wants...)
		})
	}
}

// TestVerdictTimeLabelsRouteAbsent reads a day whose labels route answers 404. The route answers
// the same way for a Dispatch that serves no label-write journal and for one whose journal is
// broken, so --labels-from, the time this Dispatch began to serve it, decides: a day that ended
// before it expects no label write, a later day is unread, and so is a day on which the App
// wrote the held label although the route answers 404. Without the setting the day is unread. A
// record that holds the label writer's pull request, from before, dates the writer and replays
// as it did.
func TestVerdictTimeLabelsRouteAbsent(t *testing.T) {
	op := verdictWidgets
	app := strconv.FormatInt(op.app, 10)
	notKnown := "whether this Dispatch served label writes on 2026-12-07 is not known: --labels-from says from when it does"
	personReversal := "S1: a person could have reversed a label-only change before the decision"
	for _, tc := range []struct {
		name       string
		person     bool
		labelsFrom string
		code       int
		wants      []string
	}{
		{name: "the App wrote the held label", code: 3,
			wants: []string{"the labels route answered 404", "App " + app, "#12", verdictHeldAt}},
		{name: "a person wrote the held label and the setting is absent", person: true, code: 3,
			wants: []string{"the labels route answered 404", "App " + app, notKnown, "UNKNOWN:"}},
		// The human writes leave no App event to rule out a reversal before the decision.
		{name: "the journal serves only after the day", person: true, labelsFrom: "2026-12-08T00:00:00Z", code: 3,
			wants: []string{"serves label writes only from 2026-12-08T00:00:00Z, after 2026-12-07 ended, so no label write is judged", personReversal}},
		{name: "the journal serves the day", person: true, labelsFrom: "2026-12-06T00:00:00Z", code: 3,
			wants: []string{"though this Dispatch serves label writes from 2026-12-06T00:00:00Z, before 2026-12-07 ended", "UNKNOWN:"}},
		// A journal start after the day decides on its own: the App writes the held label
		// whether or not a journal records the write, so its write adds nothing here.
		{name: "the App wrote the held label and the journal serves only after the day", labelsFrom: "2026-12-08T00:00:00Z", code: 0,
			wants: []string{"serves label writes only from 2026-12-08T00:00:00Z, after 2026-12-07 ended", "PASS: verdict-time"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, manifest := verdictLabelWriterDay(t, "pass")
			op.apply(t, fixture)
			if tc.person {
				heldLabelByPerson(fixture)
			}
			gateway, reads := operatorGateway(t, fixture, standInShape{refuse: map[string]int{"/api/v2/merge-window/labels": http.StatusNotFound}})
			record := filepath.Join(t.TempDir(), "record.json")
			args := liveVerdictArgs(t, op, gateway.URL, manifest, record)
			if tc.labelsFrom != "" {
				args = append(args, "--labels-from", tc.labelsFrom)
			}
			code, output := runVerdict(t, args...)
			wantVerdict(t, "live", code, output, tc.code, tc.wants...)
			for _, repo := range reads() {
				if repo != op.repo && repo != "fork/widgets" {
					t.Errorf("the live run read GitHub repository %s, which is neither %s nor a head repository of its pull requests", repo, op.repo)
				}
			}
			code, output = runVerdict(t, "--from-file", record)
			wantVerdict(t, "replay", code, output, tc.code, tc.wants...)
			if tc.labelsFrom != "" {
				// A journal start decides on its own: an older record's open label writer must
				// not suppress either reading the start gives.
				path := editRecord(t, record, func(r map[string]any) {
					r["label_writer"] = map[string]any{"pull_request": 4242, "state": "open", "merged_at": nil}
				})
				code, output := runVerdict(t, "--from-file", path)
				wantVerdict(t, "an older record's open writer under a journal start", code, output, tc.code, tc.wants...)
			}
			if tc.person && tc.labelsFrom == "2026-12-06T00:00:00Z" {
				path := editRecord(t, record, func(r map[string]any) {
					r["label_writer"] = map[string]any{"pull_request": 4242, "state": "open", "merged_at": nil}
				})
				code, output := runVerdict(t, "--from-file", path)
				wantVerdict(t, "an older record's writer on a day the journal serves", code, output, 3,
					"though this Dispatch serves label writes from 2026-12-06T00:00:00Z, before 2026-12-07 ended")
			}
			// An older record's label writer dates the writer only where the run names no
			// journal start: with one, the start decides and the writer is not read.
			if !tc.person || tc.labelsFrom != "" {
				return
			}
			const writer = 4242
			for _, old := range []struct {
				name   string
				writer map[string]any
				code   int
				want   string
			}{
				{"merged before the day ended", map[string]any{"state": "closed", "merged_at": "2026-12-01T00:00:00Z"}, 3,
					fmt.Sprintf("the labels route answered 404, though the label writer, #%d, merged at 2026-12-01T00:00:00Z, before the day ended", writer)},
				// The writer's merge date gives no App evidence about the human label changes.
				{"merged after the day", map[string]any{"state": "closed", "merged_at": "2026-12-09T00:00:00Z"}, 3,
					fmt.Sprintf("the label writer, #%d, had not merged when the day ended, so no label write is judged", writer) + "|" + personReversal},
				// An open writer likewise leaves the day's human changes ambiguous.
				{"open", map[string]any{"state": "open", "merged_at": nil}, 3,
					fmt.Sprintf("the label writer, #%d, had not merged when the day ended, so no label write is judged", writer) + "|" + personReversal},
				{"closed unmerged", map[string]any{"state": "closed", "merged_at": nil}, 3,
					fmt.Sprintf("the label writer's pull request, #%d, is closed unmerged", writer)},
			} {
				path := editRecord(t, record, func(r map[string]any) {
					old.writer["pull_request"] = writer
					r["label_writer"] = old.writer
				})
				code, output := runVerdict(t, "--from-file", path)
				wantVerdict(t, "a record with the label writer "+old.name, code, output, old.code, strings.Split(old.want, "|")...)
			}
		})
	}
}
