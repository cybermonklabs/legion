package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const productionGitHubLoopsFile = "testdata/production-github-loops.env"

const approvalCheckFile = "testdata/infra-4843-approval-check.env"

var gitHubLoopGroupAnchors = []string{"DISPATCH_APP_ID", "DISPATCH_APP_SLUG", "DISPATCH_GITHUB_API_BASE", "DISPATCH_REDELIVERY_HOOK", "DISPATCH_VERDICT_APP_ID", "DISPATCH_CANCEL_APP_ID", "DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_BROKER_URL"}

var notGitHubLoopSettings = map[string]string{
	"DISPATCH_GITHUB_WEB_ORIGIN":         "the GitHub account link's web origin: a person's link request reads it, no loop",
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":  "the GitHub account link's callback: a person's link request reads it, no loop",
	"DISPATCH_GITHUB_LINK_CLIENT_SECRET": "the GitHub account link's client secret: a person's link request reads it, no loop",
	"DISPATCH_DEV_SIGNIN":                "a loopback dev server's sign-in, refused beside production's sign-in",
	gitHubReadProfileSetting:             "the broker reader's profile, which the server refuses beside an App; production's loops run with one",
	gitHubReadRepositorySetting:          "the broker reader's repository, which the server refuses beside an App; production's loops run with one",
	gitHubReadServiceSetting:             "the broker reader's service identity, which the server refuses beside an App; production's loops run with one",
	"DISPATCH_VERIFICATION":              "GET /api/v2/verification alone reads it; it reads Dispatch's records, no GitHub loop",
	"DISPATCH_BROKER_SERVICE_ACCOUNT":    "the secrets broker's writer identity: this release accepts it and reads none of it, no loop",
}

var testSuppliedSettings = map[string]string{
	"DISPATCH_APP_PEM_B64":             "the App's private key, a secret",
	"DISPATCH_CANCEL_APP_PEM_B64":      "the cancel App's private key, a secret",
	"DISPATCH_GITHUB_API_BASE":         "the URL of the test's stand-in for GitHub's API",
	"DISPATCH_MERGE_WINDOW_WORKER_URL": "the URL of the conflict worker, a private in-cluster host in production",
}

// TestTheProductionSettingsNameEveryGitHubLoopSetting holds productionGitHubLoopsFile and
// approvalCheckFile to the server's settings table, so a test that boots the server with them runs
// each GitHub loop as production does: the delivery reconcile with its CI-results repair and CI
// repair step, the webhook redelivery sweep, the merge window and its bot, the merge-group cancel,
// the architecture import and the rate reading.
//
// The table marks no row as a GitHub loop's, so the test derives the loops' settings from how the
// table is declared. Each feature declares its rows in a settings group of its own
// (settings_<feature>.go), and every setting a GitHub loop reads is a row of one of the groups
// gitHubLoopGroupAnchors names: every row of those groups counts, so a row a later change adds to
// one of them counts with no edit here. A row of any other group whose description names GitHub
// counts too, so a loop whose settings come in a new group of their own fails the test until it is
// named. A test-only row (DISPATCH_TEST_*), which only dispatchd-test takes, never counts: the
// loops' intervals and first passes are set only by such rows, so production runs each at its
// built-in pace. notGitHubLoopSettings names the counted rows no loop reads when the server has
// an App, and testSuppliedSettings the ones the file leaves to the test; a name in either that the
// derivation does not count fails the test, so neither list outlives its row.
//
// The test fails naming the setting when productionGitHubLoopsFile leaves out a counted setting or
// names a test-supplied one, when either file names a variable the table does not declare or a
// test-only one, and when the server's own reader refuses the files: resolveBootConfig and
// loadAppCredentials, as prepareStartup calls them, and the merge bot's check of the App's key.
func TestTheProductionSettingsNameEveryGitHubLoopSetting(t *testing.T) {
	t.Parallel()
	production := readSettingsFile(t, productionGitHubLoopsFile)
	approval := readSettingsFile(t, approvalCheckFile)

	counted := gitHubLoopSettings(t)
	for _, excluded := range []map[string]string{notGitHubLoopSettings, testSuppliedSettings} {
		for name := range excluded {
			if _, ok := counted[name]; !ok {
				t.Errorf("%s is listed beside the GitHub loop settings, but the settings table gives no such counted row: remove it from the list", name)
			}
		}
	}
	for name := range testSuppliedSettings {
		if !strings.Contains(production.comments, name) {
			t.Errorf("%s: its top comment does not name %s, a setting the test supplies", production.path, name)
		}
	}
	named := map[string]bool{}
	for _, line := range production.lines {
		named[line.name] = true
	}
	for name, why := range counted {
		if _, notLoop := notGitHubLoopSettings[name]; notLoop {
			continue
		}
		if _, supplied := testSuppliedSettings[name]; supplied {
			continue
		}
		if !named[name] {
			t.Errorf("%s names no %s, a GitHub loop setting (%s): give it production's value, or %s= where production leaves it unset", production.path, name, why, name)
		}
	}

	declared := map[string]bool{}
	for _, row := range settings() {
		declared[row.Name] = true
		if row.File {
			declared[row.fileVariable()] = true
		}
	}
	for _, file := range []settingsFile{production, approval} {
		for _, line := range file.lines {
			at := file.path + ":" + strconv.Itoa(line.number)
			switch {
			case !declared[line.name]:
				t.Errorf("%s: %s is no setting the server declares (cmd/dispatch/settings_*.go)", at, line.name)
			case strings.HasPrefix(line.name, "DISPATCH_TEST_"):
				t.Errorf("%s: %s is a test-only setting, which the server refuses in production", at, line.name)
			}
			if _, supplied := testSuppliedSettings[line.name]; supplied && file.path == production.path {
				t.Errorf("%s: %s is left to the test that boots with the file (%s)", at, line.name, testSuppliedSettings[line.name])
			}
		}
	}

	supplied := suppliedValues(t)
	for _, row := range []struct {
		name  string
		files []settingsFile
	}{
		{"production", []settingsFile{production}},
		{"production with the approval check", []settingsFile{production, approval}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			values := settingsFileValues(row.files...)
			for name, value := range supplied {
				values[name] = value
			}
			env := bootEnvironment(values)
			boot, err := resolveBootConfig(env)
			if err != nil {
				t.Fatalf("the server refuses %s: %v", row.name, err)
			}
			app, _, err := loadAppCredentials(env, t.TempDir())
			if err != nil {
				t.Fatalf("the server refuses the App of %s: %v", row.name, err)
			}
			if err := mergeBotNeedsAppKey(boot, app); err != nil {
				t.Fatalf("the merge bot refuses %s: %v", row.name, err)
			}
			if app == nil || strconv.FormatInt(app.ID, 10) != values["DISPATCH_APP_ID"] {
				t.Errorf("the App read from %s is %+v, want DISPATCH_APP_ID %q", row.name, app, values["DISPATCH_APP_ID"])
			}
			if got, want := boot.MergeWindowApprovalCheck.Name, values["DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"]; got != want {
				t.Errorf("the approval check read from %s is %q, want %q", row.name, got, want)
			}
		})
	}
}

func suppliedValues(t *testing.T) map[string]string {
	t.Helper()
	_, pem := githubtest.Key(t)
	return map[string]string{
		"DISPATCH_APP_PEM_B64":             pem,
		"DISPATCH_CANCEL_APP_PEM_B64":      pem,
		"DISPATCH_GITHUB_API_BASE":         "http://127.0.0.1:9",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
	}
}

// The check runs Dispatch writes itself, which no read counts as CI evidence (dispatchChecks), as
// production's settings build them with the approval check's two settings added. The approval
// check the fixture names, `Legion verification` (DISPATCH_MERGE_WINDOW_APPROVAL_CHECK) by App
// 5341240 (DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID), is one of the checks Dispatch's or Legion's own
// processes post (checknames.DispatchWritten), so a run of that name is left out whichever App
// posted it: by App 5341240, and by App 5341305, Dispatch's own App (DISPATCH_APP_ID, which posts
// the merge window's runs), and the results routes' SelectionInput keeps neither; legion-verdict
// and merge-window are left out by name too. An approval check whose name is on no such list is
// keyed on both settings: with the name team-approval in its place, a run of that name by App
// 5341240 is left out and one by App 5341305 is not, and SelectionInput keeps the second alone.
// Production alone sets neither approval setting, so no approval run is on its list: a
// team-approval run of App 5341240 counts there. Mutants: the approval entry keyed on
// DISPATCH_APP_ID (the 5341240 team-approval run counts; fails); the approval entry keyed on the
// name alone (the 5341305 team-approval run is left out; fails); the list of names left out of
// Written (the 5341305 Legion verification run counts; fails).
func TestTheProductionSettingsListTheLegionVerificationRunAsDispatchs(t *testing.T) {
	t.Parallel()
	production := readSettingsFile(t, productionGitHubLoopsFile)
	const otherApproval = "team-approval"
	checksOf := func(approvalName string, files ...settingsFile) (cievents.DispatchChecks, map[string]string) {
		t.Helper()
		values := settingsFileValues(files...)
		for name, value := range suppliedValues(t) {
			values[name] = value
		}
		if approvalName != "" {
			values["DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"] = approvalName
		}
		boot, err := resolveBootConfig(bootEnvironment(values))
		if err != nil {
			t.Fatalf("the server refuses %s: %v", files[len(files)-1].path, err)
		}
		return dispatchChecks(boot), values
	}
	checks, values := checksOf("", production, readSettingsFile(t, approvalCheckFile))
	approval := values["DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"]
	approvalApp, err := strconv.ParseInt(values["DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"], 10, 64)
	if err != nil || approval != "Legion verification" {
		t.Fatalf("the approval check fixture gives check %q and App %q, want Legion verification: %v", approval, values["DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"], err)
	}
	dispatchApp, err := strconv.ParseInt(values["DISPATCH_APP_ID"], 10, 64)
	if err != nil || dispatchApp == approvalApp {
		t.Fatalf("DISPATCH_APP_ID=%q, the approval App %d: want two Apps", values["DISPATCH_APP_ID"], approvalApp)
	}
	verdictApp, err := strconv.ParseInt(values["DISPATCH_VERDICT_APP_ID"], 10, 64)
	if err != nil {
		t.Fatalf("DISPATCH_VERDICT_APP_ID=%q: %v", values["DISPATCH_VERDICT_APP_ID"], err)
	}
	other, _ := checksOf(otherApproval, production, readSettingsFile(t, approvalCheckFile))
	alone, _ := checksOf("", production)
	for _, row := range []struct {
		settings string
		checks   cievents.DispatchChecks
		name     string
		app      int64
		holds    bool
	}{
		{"the fixture", checks, approval, approvalApp, true},
		{"the fixture", checks, approval, dispatchApp, true},
		{"the fixture", checks, "legion-verdict", verdictApp, true},
		{"the fixture", checks, "merge-window", dispatchApp, true},
		{"the fixture", checks, "ci-ok", 15368, false},
		{"team-approval", other, otherApproval, approvalApp, true},
		{"team-approval", other, otherApproval, dispatchApp, false},
		{"team-approval", other, approval, dispatchApp, true},
		{"production alone", alone, otherApproval, approvalApp, false},
		{"production alone", alone, approval, dispatchApp, true},
	} {
		if got := row.checks.Written(cievidence.CheckRun{Name: row.name, AppID: row.app}); got != row.holds {
			t.Errorf("%s: Dispatch's own checks %+v write a run %q of App %d: %t, want %t", row.settings, row.checks, row.name, row.app, got, row.holds)
		}
	}
	if alone.Approval != (mergewindow.ApprovalCheck{}) {
		t.Errorf("production's settings alone give the approval check %+v, want none", alone.Approval)
	}
	runs := func(name string) []cievidence.CheckRun {
		return []cievidence.CheckRun{
			{ID: 1, Name: name, AppID: approvalApp, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess},
			{ID: 2, Name: name, AppID: dispatchApp, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess},
		}
	}
	if input, _ := cievents.SelectionInput(cievents.Head{Known: true, Runs: runs(approval)}, checks); len(input.Runs) != 0 {
		t.Errorf("SelectionInput keeps %+v of the %q runs; want none", input.Runs, approval)
	}
	if input, _ := cievents.SelectionInput(cievents.Head{Known: true, Runs: runs(otherApproval)}, other); len(input.Runs) != 1 || input.Runs[0].ID != 2 {
		t.Errorf("SelectionInput keeps %+v; want only run 2, the %q run of App %d", input.Runs, otherApproval, dispatchApp)
	}
}

// The approval-check fixture names App 5341240, the one Legion App that writes `Legion
// verification`, and the merge window takes approval from that App's success at the head and none
// from a success of App 5341305, the merge window's own App. Mutant: the fixture at 5341305 (fails).
func TestTheApprovalCheckFixtureNamesTheLegionApp(t *testing.T) {
	t.Parallel()
	values := settingsFileValues(readSettingsFile(t, productionGitHubLoopsFile), readSettingsFile(t, approvalCheckFile))
	for name, value := range suppliedValues(t) {
		values[name] = value
	}
	boot, err := resolveBootConfig(bootEnvironment(values))
	if err != nil {
		t.Fatalf("the server refuses production with the approval check: %v", err)
	}
	approval := boot.MergeWindowApprovalCheck
	if approval.Name != "Legion verification" || approval.AppID != 5341240 {
		t.Fatalf("the approval check fixture gives %+v; want Legion verification by App 5341240", approval)
	}
	const head = "1111111111111111111111111111111111111111"
	apps := map[string][]int64{approval.Name: {5341240}}
	readiness := func(app int64) mergewindow.Readiness {
		pr := mergewindow.PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head,
			ApprovalCheck: &mergewindow.ApprovalCheckRun{Head: head, AppID: app, ID: 9, Conclusion: "success", CompletedAt: time.Now()}}
		return mergewindow.ApprovalReadiness(pr, []string{approval.Name}, apps, approval)
	}
	if got := readiness(5341240); !got.Ready {
		t.Errorf("a Legion verification success of App 5341240 gives %+v; want ready", got)
	}
	if got := readiness(5341305); got.Ready {
		t.Errorf("a Legion verification success of App 5341305 gives %+v; want no approval", got)
	}
}

func gitHubLoopSettings(t *testing.T) map[string]string {
	t.Helper()
	counted := map[string]string{}
	anchored := map[int]bool{}
	for _, anchor := range gitHubLoopGroupAnchors {
		found := false
		for index, group := range settingGroups {
			for _, row := range group.Settings {
				if row.Name != anchor {
					continue
				}
				found, anchored[index] = true, true
				for _, member := range group.Settings {
					if !strings.HasPrefix(member.Name, "DISPATCH_TEST_") {
						counted[member.Name] = "a row of the settings group that declares " + anchor
					}
				}
			}
		}
		if !found {
			t.Fatalf("no settings group declares %s, which names a group of GitHub loop settings: name a row of that group's new home in gitHubLoopGroupAnchors", anchor)
		}
	}
	for index, group := range settingGroups {
		if anchored[index] {
			continue
		}
		for _, row := range group.Settings {
			if !strings.HasPrefix(row.Name, "DISPATCH_TEST_") && strings.Contains(row.Description, "GitHub") {
				counted[row.Name] = "its description names GitHub"
			}
		}
	}
	return counted
}

type settingsFile struct {
	path     string
	comments string
	lines    []settingsLine
}

type settingsLine struct {
	number      int
	name, value string
}

var settingName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func readSettingsFile(t testing.TB, path string) settingsFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	file := settingsFile{path: path}
	var comments []string
	first := map[string]int{}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for number := 1; scanner.Scan(); number++ {
		text := scanner.Text()
		switch trimmed := strings.TrimSpace(text); {
		case trimmed == "":
			continue
		case strings.HasPrefix(trimmed, "#"):
			comments = append(comments, trimmed)
			continue
		}
		name, value, ok := strings.Cut(text, "=")
		if !ok || !settingName.MatchString(name) {
			t.Fatalf("%s:%d: want KEY=VALUE or a # comment, got %q", path, number, text)
		}
		if earlier, twice := first[name]; twice {
			t.Fatalf("%s:%d: %s is given again, first at line %d", path, number, name, earlier)
		}
		first[name] = number
		file.lines = append(file.lines, settingsLine{number: number, name: name, value: value})
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	file.comments = strings.Join(comments, "\n")
	return file
}

func settingsFileValues(files ...settingsFile) map[string]string {
	values := map[string]string{}
	for _, file := range files {
		for _, line := range file.lines {
			if line.value == "" {
				delete(values, line.name)
				continue
			}
			values[line.name] = line.value
		}
	}
	return values
}
