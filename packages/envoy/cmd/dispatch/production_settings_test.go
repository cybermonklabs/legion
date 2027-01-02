package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const productionGitHubLoopsFile = "testdata/production-github-loops.env"

var gitHubLoopGroupAnchors = []string{"DISPATCH_APP_ID", "DISPATCH_APP_SLUG", "DISPATCH_GITHUB_API_BASE", "DISPATCH_REDELIVERY_HOOK", "DISPATCH_VERDICT_APP_ID", "DISPATCH_CANCEL_APP_ID", "DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_BROKER_URL"}

var notGitHubLoopSettings = map[string]string{
	"DISPATCH_GITHUB_WEB_ORIGIN":         "the GitHub account link's web origin: a person's link request reads it, no loop",
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":  "the GitHub account link's callback: a person's link request reads it, no loop",
	"DISPATCH_GITHUB_LINK_CLIENT_SECRET": "the GitHub account link's client secret: a person's link request reads it, no loop",
	"DISPATCH_DEV_SIGNIN":                "a loopback dev server's sign-in, refused beside production's sign-in",
	"DISPATCH_DEPLOY_RECORDER_ORIGIN":    "the repository whose Apply receipts a deploy recorder's post may carry: that post reads it, no loop",
	gitHubReadProfileSetting:             "the broker reader's profile, which the server refuses beside an App; production's loops run with one",
	gitHubReadRepositorySetting:          "the broker reader's repository, which the server refuses beside an App; production's loops run with one",
	gitHubReadServiceSetting:             "the broker reader's service identity, which the server refuses beside an App; production's loops run with one",
	"DISPATCH_VERIFICATION":              "GET /api/v2/verification alone reads it; it reads Dispatch's records, no GitHub loop",
}

var testSuppliedSettings = map[string]string{
	"DISPATCH_APP_PEM_B64":             "the App's private key, a secret",
	"DISPATCH_CANCEL_APP_PEM_B64":      "the cancel App's private key, a secret",
	"DISPATCH_GITHUB_API_BASE":         "the URL of the test's stand-in for GitHub's API",
	"DISPATCH_MERGE_WINDOW_WORKER_URL": "the URL of the conflict worker, a private in-cluster host in production",
}

// TestTheProductionSettingsNameEveryGitHubLoopSetting holds productionGitHubLoopsFile to
// the server's settings table, so a test that boots with that file runs
// each GitHub loop as production does: the delivery reconcile with its CI repair step,
// the webhook redelivery sweep, the merge window and its bot, the merge-group cancel,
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
// names a test-supplied one, names an undeclared or test-only variable,
// or the server's own reader refuses the file: resolveBootConfig and
// loadAppCredentials, as prepareStartup calls them, and the merge bot's check of the App's key.
func TestTheProductionSettingsNameEveryGitHubLoopSetting(t *testing.T) {
	t.Parallel()
	production := readSettingsFile(t, productionGitHubLoopsFile)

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
	for _, line := range production.lines {
		at := production.path + ":" + strconv.Itoa(line.number)
		switch {
		case !declared[line.name]:
			t.Errorf("%s: %s is no setting the server declares (cmd/dispatch/settings_*.go)", at, line.name)
		case strings.HasPrefix(line.name, "DISPATCH_TEST_"):
			t.Errorf("%s: %s is a test-only setting, which the server refuses in production", at, line.name)
		}
		if _, supplied := testSuppliedSettings[line.name]; supplied {
			t.Errorf("%s: %s is left to the test that boots with the file (%s)", at, line.name, testSuppliedSettings[line.name])
		}
	}

	values := settingsFileValues(production)
	for name, value := range suppliedValues(t) {
		values[name] = value
	}
	env := bootEnvironment(values)
	boot, err := resolveBootConfig(env)
	if err != nil {
		t.Fatalf("the server refuses production: %v", err)
	}
	app, _, err := loadAppCredentials(env, t.TempDir())
	if err != nil {
		t.Fatalf("the server refuses the production App: %v", err)
	}
	if err := mergeBotNeedsAppKey(boot, app); err != nil {
		t.Fatalf("the merge bot refuses production: %v", err)
	}
	if app == nil || strconv.FormatInt(app.ID, 10) != values["DISPATCH_APP_ID"] {
		t.Errorf("the App read from production is %+v, want DISPATCH_APP_ID %q", app, values["DISPATCH_APP_ID"])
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
// production's settings build them: a run of a check that Dispatch's or Legion's own processes post
// (checknames.DispatchWritten) is left out whichever App posted it, Dispatch's own App
// (DISPATCH_APP_ID) and the verdict App (DISPATCH_VERDICT_APP_ID) alike, and the results routes'
// SelectionInput keeps neither legion-verdict run; a run of any other name is not left out.
// Mutant: legion-verdict keyed on the verdict App (the legion-verdict run of Dispatch's App counts;
// fails).
func TestTheProductionSettingsExcludeDispatchsOwnRunsFromCIEvidence(t *testing.T) {
	t.Parallel()
	values := settingsFileValues(readSettingsFile(t, productionGitHubLoopsFile))
	for name, value := range suppliedValues(t) {
		values[name] = value
	}
	boot, err := resolveBootConfig(bootEnvironment(values))
	if err != nil {
		t.Fatalf("the server refuses production: %v", err)
	}
	checks := dispatchChecks(boot)
	dispatchApp, err := strconv.ParseInt(values["DISPATCH_APP_ID"], 10, 64)
	if err != nil {
		t.Fatalf("DISPATCH_APP_ID=%q: %v", values["DISPATCH_APP_ID"], err)
	}
	verdictApp, err := strconv.ParseInt(values["DISPATCH_VERDICT_APP_ID"], 10, 64)
	if err != nil || dispatchApp == verdictApp {
		t.Fatalf("DISPATCH_VERDICT_APP_ID=%q, the Dispatch App %d: want two Apps (%v)", values["DISPATCH_VERDICT_APP_ID"], dispatchApp, err)
	}
	const verification = "Legion verification"
	for _, row := range []struct {
		name  string
		app   int64
		holds bool
	}{
		{verification, verdictApp, true},
		{verification, dispatchApp, true},
		{"legion-verdict", dispatchApp, true},
		{"legion-verdict", verdictApp, true},
		{"merge-window", dispatchApp, true},
		{"ci-ok", 15368, false},
	} {
		if got := checks.Written(cievidence.CheckRun{Name: row.name, AppID: row.app}); got != row.holds {
			t.Errorf("Dispatch's own checks %+v write a run %q of App %d: %t, want %t", checks, row.name, row.app, got, row.holds)
		}
	}
	input, _ := cievents.SelectionInput(cievents.Head{Known: true, Runs: []cievidence.CheckRun{
		{ID: 1, Name: "legion-verdict", AppID: verdictApp, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess},
		{ID: 2, Name: "legion-verdict", AppID: dispatchApp, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess},
	}}, checks)
	if len(input.Runs) != 0 {
		t.Errorf("SelectionInput keeps %+v; want no legion-verdict run, whichever App posted it", input.Runs)
	}
}

func TestTheWindowReadsLegionVerificationFromTheRulesPinnedApp(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	const check = "Legion verification"
	readiness := func(app int64) mergewindow.Readiness {
		pr := mergewindow.PullRequest{Number: 7, Head: head, BaseRef: "main"}
		mergewindowtest.SetGitHubInputs(&pr, "base")
		o := pr.GitHubReadiness
		o.Rules.Required = []string{check}
		o.Rules.Checks.CheckApps = map[string][]int64{check: {5341240}}
		o.HeadChecks.Contexts = []mergewindow.GitHubCheckEvidence{{Name: check, App: app, Run: 9, State: "COMPLETED", Conclusion: "SUCCESS"}}
		return mergewindow.GitHubAdmission(pr, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
	}
	if got := readiness(5341240); !got.Ready {
		t.Errorf("a Legion verification success of App 5341240 gives %+v; want ready", got)
	}
	if got := readiness(5341305); got.Ready {
		t.Errorf("a Legion verification success of App 5341305 gives %+v; want the required check to fail", got)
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
