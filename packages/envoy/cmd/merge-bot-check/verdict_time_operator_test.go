package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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

// verdictRecordedDay is a recorded day and the independent source manifest of that day.
func verdictRecordedDay(t *testing.T, name string) (map[string]any, verdictSourceManifest) {
	t.Helper()
	return readFixture[map[string]any](t, "verdict-time", name), readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
}

// apply moves a recorded day onto the operator: its branch, which GitHub names the repository's
// default, its branch's pushes, rulesets that select its branch by name and require merge-bot
// from its App, and a merge-bot run of its App on #12.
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
	fixture["branch"] = op.branch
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
	fixture, manifest := verdictRecordedDay(t, "pass")
	op.apply(t, fixture)
	gateway, reads := operatorGateway(t, fixture, standInShape{})
	record := filepath.Join(t.TempDir(), "record.json")
	code, output := runVerdict(t, liveVerdictArgs(t, op, gateway.URL, manifest, record)...)
	wantVerdict(t, "live", code, output, 0, "PASS: verdict-time")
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
	wantVerdict(t, "replay", code, output, 0, "PASS: verdict-time")
	code, output = runVerdict(t, append([]string{"--from-file", record}, op.target()...)...)
	wantVerdict(t, "replay with the recorded settings", code, output, 0, "PASS: verdict-time")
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
	wantVerdict(t, "live under another App", code, output, 1, "FAIL: independent source manifest is missing github check_run of #12")
	other = op
	other.branch = "trunk"
	code, output = runVerdict(t, liveVerdictArgs(t, other, gateway.URL, manifest, filepath.Join(t.TempDir(), "other-branch.json"))...)
	wantVerdict(t, "live under another branch", code, output, 1,
		"source manifest github check_run of #12 at 2026-12-07T10:40:00Z is missing from the timing inputs",
		"source manifest github main_push of #0 at 2026-12-07T11:00:00Z is missing from the timing inputs")
}

// TestVerdictTimeRunLineReadsTheBranchAndTheAppFromGitHub runs the check as Verification gives
// it, with --repo, --day and --source-manifest alone. The branch is the repository's default
// branch on GitHub, and the bot's App is the one App the branch's rules take merge-bot from.
// Rules that take merge-bot from two Apps, or a repository whose default branch cannot be read,
// leave the day's events unread, so the day fails; the flag that names the value is the control.
func TestVerdictTimeRunLineReadsTheBranchAndTheAppFromGitHub(t *testing.T) {
	op := verdictWidgets
	app := strconv.FormatInt(op.app, 10)
	for _, tc := range []struct {
		name    string
		edit    func(map[string]any)
		shape   standInShape
		code    int
		wants   []string
		control []string
	}{
		{name: "the default branch and one App", code: 0, wants: []string{"PASS: verdict-time"}},
		{name: "rules that take merge-bot from two Apps", edit: func(fixture map[string]any) {
			for _, raw := range fixture["rulesets"].([]any) {
				for _, version := range raw.(map[string]any)["versions"].([]any) {
					for _, rule := range version.(map[string]any)["state"].(map[string]any)["rules"].([]any) {
						if rule := rule.(map[string]any); rule["type"] == "required_status_checks" {
							parameters := rule["parameters"].(map[string]any)
							parameters["required_status_checks"] = append(parameters["required_status_checks"].([]any),
								map[string]any{"context": "merge-bot", "integration_id": 904})
						}
					}
				}
			}
		}, code: 1, wants: []string{"FAIL: ", "take merge-bot from Apps [903 904]", "--merge-bot-app-id"}, control: []string{"--merge-bot-app-id", app}},
		{name: "a repository whose default branch cannot be read", shape: standInShape{refuse: map[string]int{"/repos/acme/widgets": http.StatusNotFound}},
			code: 1, wants: []string{"FAIL: GitHub GET /repos/acme/widgets: HTTP 404"}, control: []string{"--branch", op.branch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, manifest := verdictRecordedDay(t, "pass")
			op.apply(t, fixture)
			if tc.edit != nil {
				tc.edit(fixture)
			}
			gateway, reads := operatorGateway(t, fixture, tc.shape)
			runLine := []string{"--repo", op.repo, "--day", manifest.Day, "--source-manifest", writeTestVerdictManifest(t, manifest), "--github-api", gateway.URL}
			record := filepath.Join(t.TempDir(), "record.json")
			code, output := runVerdict(t, append(runLine, "--record", record)...)
			wantVerdict(t, "the run line", code, output, tc.code, tc.wants...)
			for _, repo := range reads() {
				if repo != op.repo && repo != "fork/widgets" {
					t.Errorf("the run line read GitHub repository %s, which is neither %s nor a head repository of its pull requests", repo, op.repo)
				}
			}
			code, output = runVerdict(t, "--from-file", record)
			wantVerdict(t, "replay", code, output, tc.code, tc.wants...)
			if tc.code == 0 {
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
			}
			if tc.control != nil {
				code, output = runVerdict(t, append(runLine, tc.control...)...)
				wantVerdict(t, "the run line with "+tc.control[0], code, output, 0, "PASS: verdict-time")
			}
		})
	}
}

// TestVerdictTimeLiveRefusesABadBranchOrApp refuses a live run that names the branch or the merge
// bot App wrongly, before any read.
func TestVerdictTimeLiveRefusesABadBranchOrApp(t *testing.T) {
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
// recorded its branch and App. The flag supplies the branch, and without it the replay is
// UNKNOWN. The App is the one the record's rules take merge-bot from, and a flag may name it.
func TestVerdictTimeReplaysARecordWithoutTheSettings(t *testing.T) {
	op := verdictWidgets
	fixture, manifest := verdictRecordedDay(t, "pass")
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
		name     string
		flags    []string
		code     int
		wants    []string
		notWants []string
	}{
		{"no flag", nil, 3, []string{"--branch"}, []string{"--merge-bot-app-id"}},
		{"only the branch", []string{"--branch", op.branch}, 0, []string{"PASS: verdict-time"}, nil},
		{"only the App", []string{"--merge-bot-app-id", app}, 3, []string{"--branch"}, nil},
		{"an App of 0", []string{"--branch", op.branch, "--merge-bot-app-id=0"}, 2, []string{"--merge-bot-app-id must be a positive GitHub App ID"}, nil},
		{"both", op.target(), 0, []string{"PASS: verdict-time"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, output := runVerdict(t, append([]string{"--from-file", older}, tc.flags...)...)
			wantVerdict(t, tc.name, code, output, tc.code, tc.wants...)
			for _, notWant := range tc.notWants {
				if strings.Contains(output, notWant) {
					t.Fatalf("%s: exit %d names %q, which the record's rules give: %s", tc.name, code, notWant, output)
				}
			}
		})
	}
}
