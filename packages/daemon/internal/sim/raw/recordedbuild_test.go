package raw

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

const (
	recordedA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	recordedB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	recordedC = "cccccccccccccccccccccccccccccccccccccccc"
)

func recordedFixture(t *testing.T) (RawManifest, map[string]string) {
	t.Helper()
	root := rawFixture("recorded-facts")
	body, err := os.ReadFile(filepath.Join(root, RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest RawManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string)
	for name := range manifest.Files {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(body)
	}
	return manifest, files
}

func recordedPull(t *testing.T, repo *window.Repository, number int) *window.PullRequest {
	t.Helper()
	for i := range repo.PullRequests {
		if repo.PullRequests[i].Number == number {
			return &repo.PullRequests[i]
		}
	}
	t.Fatalf("pull request #%d is absent", number)
	return nil
}

// Each row names a consumer-visible fact and a value worked out from the raw
// history. In particular an unread prefix must not become an empty clean fact.
func TestBuildCarriesTheRecordedFactsAndTheirLimits(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("recorded-facts"), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil {
		t.Fatal("repository absent")
	}
	pull, other := recordedPull(t, repo, 10), recordedPull(t, repo, 20)
	moment := func(clock string) time.Time { return mustAt(t, "2001-03-05T"+clock+"Z") }
	for _, row := range []struct {
		name  string
		check func(*testing.T)
	}{
		{"recorded kinds", func(t *testing.T) {
			var kinds []string
			for _, fact := range repo.RecordedFacts {
				kinds = append(kinds, fact.Kind)
				if !fact.From.Equal(w.From) || !fact.To.Equal(w.To) {
					t.Errorf("coverage = %+v", fact)
				}
			}
			if !slices.Equal(kinds, []string{"base", "checks", "draft", "head", "required-checks", "reviewer-permission", "stack", "statuses"}) {
				t.Errorf("kinds = %v", kinds)
			}
		}},
		{"draft course both directions and inverse ready event", func(t *testing.T) {
			want := []window.DraftAt{{At: moment("10:00:00")}, {At: moment("10:10:00"), Draft: true}, {At: moment("10:15:00")}}
			if !reflect.DeepEqual(pull.Drafts, want) {
				t.Errorf("drafts = %+v; want %+v", pull.Drafts, want)
			}
			if draft, read := other.DraftAt(moment("10:02:00")); !read || !draft {
				t.Errorf("before ready = %v, %v", draft, read)
			}
			if draft, read := other.DraftAt(moment("10:12:00")); !read || draft {
				t.Errorf("at ready = %v, %v", draft, read)
			}
		}},
		{"head ref and force push before and after", func(t *testing.T) {
			if pull.HeadRef != "legion/ACME-1" || len(pull.Heads) != 2 {
				t.Fatalf("head ref=%q heads=%+v", pull.HeadRef, pull.Heads)
			}
			if pull.HeadAt(moment("10:19:59")) != recordedA || pull.HeadAt(moment("10:20:00")) != recordedB {
				t.Errorf("head course = %+v", pull.Heads)
			}
			if pull.Heads[1].Before != recordedA || pull.Heads[1].From != GitHeadForcePush {
				t.Errorf("force push = %+v", pull.Heads[1])
			}
		}},
		{"base names and old-reader change time", func(t *testing.T) {
			want := []window.BaseAt{{At: moment("10:00:00"), Name: "main"}, {At: moment("10:25:00"), Name: "release"}}
			if !reflect.DeepEqual(pull.Bases, want) || !reflect.DeepEqual(pull.BaseChanges, []time.Time{moment("10:25:00")}) {
				t.Errorf("bases=%+v changes=%v", pull.Bases, pull.BaseChanges)
			}
		}},
		{"stack added and removed with trunk and unread trunk", func(t *testing.T) {
			for _, step := range []struct {
				clock  string
				number int
				trunk  string
				unread bool
			}{
				{"10:00:00", 0, "", false}, {"10:30:00", 7, "main", false}, {"10:40:00", 0, "", false},
				{"10:45:00", 8, "", true}, {"10:50:00", 0, "", false},
			} {
				place, read := pull.StackAt(moment(step.clock))
				if !read || place.Number != step.number || place.Trunk != step.trunk || repo.UnreadAt("stack", "#10", moment(step.clock)) != step.unread {
					t.Errorf("stack at %s = %+v, read %v; spans=%+v", step.clock, place, read, repo.UnreadSpans)
				}
			}
			if !slices.ContainsFunc(repo.UnreadSpans, func(span window.UnreadSpan) bool {
				return span.Kind == "stack" && strings.Contains(span.Why, "stack no longer exists")
			}) {
				t.Error("stack refusal lost")
			}
		}},
		{"check runs and statuses stay on their heads", func(t *testing.T) {
			if len(pull.CheckRuns) != 3 || len(pull.Statuses) != 4 {
				t.Fatalf("checks=%+v statuses=%+v", pull.CheckRuns, pull.Statuses)
			}
			if got := pull.CheckRunsAt(recordedA, moment("10:05:00")); len(got) != 1 || got[0].AppID != 7 || got[0].AppSlug != "legion-reviewer" || got[0].Conclusion != "success" {
				t.Errorf("first-head checks=%+v", got)
			}
			if got := pull.CheckRunsAt(recordedB, moment("10:22:00")); len(got) != 2 || got[0].Conclusion != "" || got[1].Conclusion != "skipped" {
				t.Errorf("pushed-head checks=%+v", got)
			}
			if got := pull.StatusesAt(recordedA, moment("10:05:00")); len(got) != 1 || got[0].State != "failure" {
				t.Errorf("first-head statuses=%+v", got)
			}
			if got := pull.StatusesAt(recordedB, moment("10:23:00")); len(got) != 2 || got[1].State != "success" {
				t.Errorf("pushed-head statuses=%+v", got)
			}
		}},
		{"empty statuses are read and a refused head is named", func(t *testing.T) {
			if !repo.RecordedAt("statuses", moment("10:10:00")) || repo.UnreadAt("statuses", "#20", moment("10:10:00")) || len(other.Statuses) != 0 {
				t.Errorf("empty statuses=%+v spans=%+v", other.Statuses, repo.UnreadSpans)
			}
			if !repo.UnreadAt("checks", "#20", moment("10:10:00")) || !slices.ContainsFunc(repo.UnreadSpans, func(span window.UnreadSpan) bool {
				return span.Kind == "checks" && span.Subject == "#20" && strings.Contains(span.Why, "403 check runs refused")
			}) {
				t.Errorf("refused head not named: %+v", repo.UnreadSpans)
			}
		}},
		{"required contexts undo rulesets and name an unread branch prefix", func(t *testing.T) {
			for _, step := range []struct {
				branch, clock string
				read          bool
				contexts      []string
			}{
				{"main", "10:00:00", true, []string{"ci/old", "classic"}},
				{"main", "11:00:00", true, []string{"ci/new", "classic"}},
				{"queue-only", "10:00:00", true, []string{"ci/old"}},
				{"queue-only", "11:00:00", true, []string{"ci/new"}},
				{"release", "10:19:59", false, nil},
				{"release", "10:20:00", true, []string{"ci/old"}},
				{"release", "11:00:00", true, []string{"ci/new"}},
			} {
				contexts, read := repo.RequiredContextsAt(step.branch, moment(step.clock))
				if read != step.read || !slices.Equal(contexts, step.contexts) {
					t.Errorf("%s at %s = %v, %v; want %v, %v", step.branch, step.clock, contexts, read, step.contexts, step.read)
				}
			}
			if !repo.UnreadAt("required-checks", "release", moment("10:00:00")) || repo.UnreadAt("required-checks", "main", moment("10:00:00")) {
				t.Errorf("branch unread spans=%+v", repo.UnreadSpans)
			}
		}},
		{"reviewer permission spans and unread reviewer", func(t *testing.T) {
			for _, step := range []struct {
				login, clock, level string
				read                bool
			}{
				{"alice", "10:59:59", "read", true}, {"alice", "11:00:00", "write", true},
				{"bob", "10:29:59", "", false}, {"bob", "10:30:00", "none", true},
				{"carol", "10:10:00", "write", true}, {"legion-reviewer[bot]", "10:10:00", "write", true},
			} {
				level, read := repo.PermissionAt(step.login, moment(step.clock))
				if level != step.level || read != step.read {
					t.Errorf("%s at %s = %q, %v; want %q, %v", step.login, step.clock, level, read, step.level, step.read)
				}
			}
			if !slices.ContainsFunc(repo.UnreadSpans, func(span window.UnreadSpan) bool {
				return span.Kind == "reviewer-permission" && span.Subject == "bob" && strings.Contains(span.Why, "previous grant")
			}) {
				t.Error("unread reviewer reason lost")
			}
		}},
		{"linked issues retain other-project priority and rank courses", func(t *testing.T) {
			if pull.Issue != "ACME-1" || pull.LinkedIssue != "ACME-1" || other.Issue != "" || other.LinkedIssue != "OTHERA-1" || other.OtherProject {
				t.Errorf("bindings: own=%+v other=%+v", pull, other)
			}
			issue := w.Issues["OTHERA-1"]
			if issue == nil {
				t.Fatal("linked other-project issue absent")
			}
			if issue.Project != "OTHERA" || !reflect.DeepEqual(issue.Rank, []window.RankAt{{At: moment("10:00:00"), Rank: "a2"}, {At: moment("11:00:00"), Rank: "a1"}}) || !reflect.DeepEqual(issue.Priority, []window.PriorityAt{{At: moment("10:00:00"), Priority: "P1"}, {At: moment("11:00:00"), Priority: "P0"}}) || len(issue.ResolvedPriority) != 2 {
				t.Errorf("linked issue=%+v", issue)
			}
		}},
	} {
		t.Run(row.name, row.check)
	}
}

// Removing an entire optional source category makes its kinds not collected,
// even if stale manifest coverage still claims them. No empty course replaces it.
func TestBuildDoesNotClaimAnAbsentRecordedInput(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		directory string
		kinds     []string
	}{
		{RawPullFactsDir, []string{"draft", "head", "base", "stack"}},
		{RawChecksDir, []string{"checks"}}, {RawStatusesDir, []string{"statuses"}},
		{RawRulesDir, []string{"required-checks"}}, {RawGrantsDir, []string{"reviewer-permission"}},
		{RawAuditDir, []string{"required-checks", "reviewer-permission"}},
	} {
		t.Run(row.directory, func(t *testing.T) {
			manifest, files := recordedFixture(t)
			for name := range files {
				if strings.HasPrefix(name, row.directory+"/") {
					delete(files, name)
				}
			}
			w, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			repo := w.Repositories["acme/repo-1"]
			for _, kind := range row.kinds {
				if repo.RecordedAt(kind, w.From) {
					t.Errorf("absent %s input is recorded", kind)
				}
				switch kind {
				case "required-checks":
					if len(repo.RequiredChecks) != 0 {
						t.Errorf("absent rules supplied %+v", repo.RequiredChecks)
					}
				case "reviewer-permission":
					if len(repo.Permissions) != 0 {
						t.Errorf("absent grants supplied %+v", repo.Permissions)
					}
				default:
					for _, pull := range repo.PullRequests {
						if (kind == "draft" && len(pull.Drafts) != 0) || (kind == "base" && len(pull.Bases) != 0) || (kind == "stack" && len(pull.Stacks) != 0) || (kind == "head" && pull.HeadRef != "") || (kind == "checks" && len(pull.CheckRuns) != 0) || (kind == "statuses" && len(pull.Statuses) != 0) {
							t.Errorf("absent %s supplied a fact: %+v", kind, pull)
						}
					}
				}
			}
		})
	}
}

// One missing subject does not erase other subjects' successful reads. Partial
// paging and snapshot refusals name the affected subjects, never a clean default.
func TestBuildNamesIncompleteRecordedReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, subject string
		edit                func(*RawManifest, map[string]string)
	}{
		{"missing pull", "draft", "#20", func(_ *RawManifest, files map[string]string) { delete(files, "prfacts/acme__repo-1/20.json") }},
		{"missing check head", "checks", "#10", func(_ *RawManifest, files map[string]string) {
			delete(files, "checks/acme__repo-1/"+recordedA+".jsonl")
		}},
		{"missing status head", "statuses", "#10", func(_ *RawManifest, files map[string]string) {
			delete(files, "statuses/acme__repo-1/"+recordedA+".jsonl")
		}},
		{"whole pull refusal", "draft", "#10", func(_ *RawManifest, files map[string]string) {
			files["prfacts/acme__repo-1/10.json"] = `{"refusal":"403 pull facts refused"}`
		}},
		{"partial paging", "draft", "#10", func(_ *RawManifest, files map[string]string) {
			files["prfacts/acme__repo-1/10.json"] = strings.Replace(files["prfacts/acme__repo-1/10.json"], `"hasNextPage": false`, `"hasNextPage": true`, 1)
		}},
		{"classic refusal", "required-checks", "main", func(_ *RawManifest, files map[string]string) {
			files["rules/acme__repo-1.json"] = `{"readAt":"2001-03-05T13:00:00Z","repositoryId":1,"defaultBranch":"main","rulesets":[],"classic":{"main":{"refusal":"403 protection refused"},"release":{"none":true}}}`
		}},
		{"organization rules refusal", "required-checks", "release", func(_ *RawManifest, files map[string]string) {
			files["rules/acme__repo-1.json"] = `{"readAt":"2001-03-05T13:00:00Z","repositoryId":1,"defaultBranch":"main","rulesets":[],"organizationRulesetsRefusal":"403 organization rules refused","classic":{"main":{"none":true},"release":{"none":true}}}`
		}},
		{"grant piece refusal", "reviewer-permission", "alice", func(_ *RawManifest, files map[string]string) {
			files["grants/acme__repo-1.json"] = `{"readAt":"2001-03-05T13:00:00Z","refusals":{"collaborators":"403 collaborators refused"}}`
		}},
		{"selected installation reach unread", "reviewer-permission", "legion-reviewer[bot]", func(_ *RawManifest, files map[string]string) {
			files["grants/acme__repo-1.json"] = strings.ReplaceAll(files["grants/acme__repo-1.json"], `"repository_selection":"all"`, `"repository_selection":"selected"`)
		}},
		{"audit family absent", "reviewer-permission", "carol", func(manifest *RawManifest, _ map[string]string) {
			for i := range manifest.Recorded {
				if manifest.Recorded[i].Kind == "audit" {
					manifest.Recorded[i].Families = []string{"repository_ruleset", "protected_branch"}
				}
			}
		}},
		{"audit ends before snapshot", "required-checks", "main", func(manifest *RawManifest, _ map[string]string) {
			for i := range manifest.Recorded {
				if manifest.Recorded[i].Kind == "audit" {
					manifest.Recorded[i].To = manifest.To
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			manifest, files := recordedFixture(t)
			row.edit(&manifest, files)
			w, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			repo := w.Repositories["acme/repo-1"]
			if !repo.RecordedAt(row.kind, w.From) || !repo.UnreadAt(row.kind, row.subject, w.From.Add(5*time.Minute)) {
				t.Errorf("kind=%s subject=%s recorded=%+v unread=%+v", row.kind, row.subject, repo.RecordedFacts, repo.UnreadSpans)
			}
			if row.kind == "required-checks" {
				if contexts, read := repo.RequiredContextsAt(row.subject, w.From.Add(5*time.Minute)); read || len(contexts) != 0 {
					t.Errorf("unread contexts became clean: %v, %v", contexts, read)
				}
			}
			if row.kind == "reviewer-permission" {
				if level, read := repo.PermissionAt(row.subject, w.From.Add(5*time.Minute)); read || level != "" {
					t.Errorf("unread permission became clean: %s, %v", level, read)
				}
			}
			if row.kind == "draft" {
				number := 10
				if row.subject == "#20" {
					number = 20
				}
				if len(recordedPull(t, repo, number).Drafts) != 0 {
					t.Error("incomplete timeline supplied an initial draft")
				}
			}
		})
	}
}

func TestBuildRefusesMalformedRecordedFilesWithTheirPathAndLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ path, content, line string }{
		{"checks/acme__repo-1/" + recordedA + ".jsonl", "{\"total_count\":0,\"check_runs\":[]}\n{\n", "line 2"},
		{"checks/acme__repo-1/" + recordedA + ".jsonl", "", "line 1"},
		{"statuses/acme__repo-1/" + recordedA + ".jsonl", "[]\n{}\n", "line 2"},
		{"audit/acme.jsonl", "{\"@timestamp\":983786400000,\"action\":\"repo.add_member\"}\n{}\n", "line 2"},
		{"prfacts/acme__repo-1/10.json", "{\n\"isDraft\":\n}\n", "line 3"},
		{"rules/acme__repo-1.json", "{\n\"readAt\":\n}\n", "line 3"},
		{"grants/acme__repo-1.json", "{\n\"readAt\":\n}\n", "line 3"},
	} {
		t.Run(row.path, func(t *testing.T) {
			manifest, files := recordedFixture(t)
			files[row.path] = row.content
			_, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
			if err == nil || !strings.Contains(err.Error(), row.path) || !strings.Contains(err.Error(), row.line) {
				t.Fatalf("Build = %v; want %s and %s", err, row.path, row.line)
			}
		})
	}
}

func TestRecordedFactsBuildDeterministically(t *testing.T) {
	t.Parallel()
	var previous []byte
	for range 2 {
		w, err := Build(rawFixture("recorded-facts"), BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "window.json.gz")
		if _, _, err := window.Write(path, w); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if previous != nil && !bytes.Equal(previous, body) {
			t.Fatal("the same raw directory built different gzip bytes")
		}
		previous = body
	}
}

// Binding applies to every external link, not just one link per repository,
// and a head ref can name an issue only when that issue's events were read.
func TestRecordedLinksBindEveryReadProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		linked bool
		edit   func(map[string]string)
	}{
		{"external link", true, func(map[string]string) {}},
		{"head ref without external link", true, func(files map[string]string) {
			files["events/OTHERA-1.jsonl"] = strings.ReplaceAll(files["events/OTHERA-1.jsonl"], `"external_links":[{"url":"https://github.com/acme/repo-1/pull/20"}]`, `"external_links":[]`)
		}},
		{"GraphQL head ref without REST pull", true, func(files map[string]string) {
			delete(files, "pulls/acme__repo-1/20.json")
			files["events/OTHERA-1.jsonl"] = strings.ReplaceAll(files["events/OTHERA-1.jsonl"], `"external_links":[{"url":"https://github.com/acme/repo-1/pull/20"}]`, `"external_links":[]`)
		}},
		{"issue not read", false, func(files map[string]string) { delete(files, "events/OTHERA-1.jsonl") }},
		{"two links of one repository", true, func(files map[string]string) {
			files["events/OTHERA-1.jsonl"] = strings.ReplaceAll(files["events/OTHERA-1.jsonl"], `"external_links":[{"url":"https://github.com/acme/repo-1/pull/20"}]`, `"external_links":[{"url":"https://github.com/acme/repo-1/pull/20"},{"url":"https://github.com/acme/repo-1/pull/30"}]`)
			files["pulls/acme__repo-1/30.json"] = strings.ReplaceAll(strings.ReplaceAll(files["pulls/acme__repo-1/20.json"], `"number":20`, `"number":30`), `legion/OTHERA-1`, `topic/other`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			manifest, files := recordedFixture(t)
			row.edit(files)
			dir := writeRawDir(t, manifest, files)
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			repo := w.Repositories["acme/repo-1"]
			other := recordedPull(t, repo, 20)
			if (other.LinkedIssue == "OTHERA-1") != row.linked || other.OtherProject == row.linked {
				t.Errorf("binding = %+v", other)
			}
			if _, held := files["pulls/acme__repo-1/30.json"]; held && recordedPull(t, repo, 30).LinkedIssue != "OTHERA-1" {
				t.Error("second external link was lost")
			}
			work, err := ReadWork(dir, manifest)
			if err != nil {
				t.Fatal(err)
			}
			if (work.Issues[PullKey{Repo: "acme/repo-1", Number: 20}] == "OTHERA-1") != row.linked {
				t.Errorf("git work's binding differs from the window: %+v", work.Issues)
			}
		})
	}
}

// Old directories claim none of the optional recorded kinds. Their provenance
// and old fields remain available without regenerating any committed window.
func TestOldRawDirectoriesHaveNoRecordedFacts(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"r2-complete", "removals-and-reviews", "ancestors", "stack-branch-first"} {
		w, err := Build(rawFixture(name), BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for repo := range maps.Values(w.Repositories) {
			if len(repo.RecordedFacts) != 0 || len(repo.RequiredChecks) != 0 || len(repo.Permissions) != 0 {
				t.Errorf("old %s gained facts: %+v", name, repo)
			}
		}
	}
}

// A manifest failure is bounded by both its explicit interval and the moments
// that the named head stood on the pull request. Other subjects remain read.
func TestScopedRecordedFailuresKeepTheirIntervals(t *testing.T) {
	t.Parallel()
	manifest, files := recordedFixture(t)
	from, to := mustAt(t, "2001-03-05T10:04:00Z"), mustAt(t, "2001-03-05T10:06:00Z")
	for _, failure := range []window.UnreadableInput{
		{Repo: "acme/repo-1", Kind: "draft", Subject: "#10", Reason: "draft refused", From: from, To: to},
		{Repo: "acme/repo-1", Kind: "checks", Subject: recordedA, Reason: "head refused", From: from, To: to},
		{Repo: "acme/repo-1", Kind: "required-checks", Subject: "main", Reason: "branch refused", From: from, To: to},
		{Owner: "acme", Kind: "reviewer-permission", Subject: "alice", Reason: "reviewer refused", From: from, To: to},
	} {
		manifest.Unread = append(manifest.Unread, failure)
	}
	w, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo := w.Repositories["acme/repo-1"]
	for _, row := range []struct {
		at     time.Time
		unread bool
	}{
		{from.Add(-time.Nanosecond), false}, {from, true},
		{to.Add(-time.Nanosecond), true}, {to, false},
	} {
		for _, subject := range []struct{ kind, subject string }{
			{"draft", "#10"}, {"checks", "#10"}, {"required-checks", "main"}, {"reviewer-permission", "alice"},
		} {
			if got := repo.UnreadAt(subject.kind, subject.subject, row.at); got != row.unread {
				t.Errorf("%s %s at %s unread = %v; want %v", subject.kind, subject.subject, row.at, got, row.unread)
			}
		}
	}
	if repo.UnreadAt("draft", "#20", from) || repo.UnreadAt("reviewer-permission", "carol", from) {
		t.Error("a failure of one subject made another subject unread")
	}
}

// Successful empty snapshots need no audit events, but still need the completed
// family coverage. Omitting coverage is not the same collection.
func TestEmptyRecordedReadsAreFactsOnlyWithCoverage(t *testing.T) {
	t.Parallel()
	manifest, files := recordedFixture(t)
	files["audit/acme.jsonl"] = ""
	files["grants/acme__repo-1.json"] = `{"readAt":"2001-03-05T13:00:00Z","collaborators":[],"teams":[],"organization":{"default_repository_permission":"none"},"members":{"admin":[],"member":[]},"installations":{"total_count":0,"installations":[]}}`
	files["rules/acme__repo-1.json"] = `{"readAt":"2001-03-05T13:00:00Z","repositoryId":1,"defaultBranch":"main","rulesets":[],"classic":{"main":{"none":true},"release":{"none":true},"queue-only":{"none":true}}}`
	files["checks/acme__repo-1/"+recordedC+".jsonl"] = `{"total_count":0,"check_runs":[]}`
	manifest.Unread = slices.DeleteFunc(manifest.Unread, func(failure window.UnreadableInput) bool {
		return failure.Kind == "checks" && failure.Subject == recordedC
	})
	w, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo := w.Repositories["acme/repo-1"]
	if contexts, read := repo.RequiredContextsAt("main", w.From); !read || len(contexts) != 0 {
		t.Errorf("empty required contexts = %v, %v", contexts, read)
	}
	if level, read := repo.PermissionAt("alice", w.From); !read || level != "none" {
		t.Errorf("empty grants = %q, %v", level, read)
	}
	if pull := recordedPull(t, repo, 20); len(pull.CheckRuns) != 0 || repo.UnreadAt("checks", "#20", w.From.Add(5*time.Minute)) {
		t.Errorf("successful empty checks became unread: %+v", repo.UnreadSpans)
	}
	manifest.Recorded = slices.DeleteFunc(manifest.Recorded, func(record RawRecorded) bool { return record.Kind == "audit" })
	w, err = Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo = w.Repositories["acme/repo-1"]
	if _, read := repo.RequiredContextsAt("main", w.From); read {
		t.Error("empty audit without coverage supplied clean contexts")
	}
	if _, read := repo.PermissionAt("alice", w.From); read {
		t.Error("empty audit without coverage supplied clean permission")
	}
}

func TestWhollyRefusedFactsStayNamedWithoutAnInputFile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ kind, subject, lookup string }{
		{"required-checks", "main", "main"},
		{"required-checks", recordedA, recordedA},
		{"checks", recordedA, "#10"},
	} {
		t.Run(row.kind+"/"+row.subject, func(t *testing.T) {
			manifest := shortWindow(t)
			manifest.Unread = []window.UnreadableInput{{Repo: "acme/repo-1", Kind: row.kind, Subject: row.subject, Reason: "read refused"}}
			w, err := Build(writeRawDir(t, manifest, map[string]string{RawLogFile: jsonLines(bootLine)}), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			repo := w.Repositories["acme/repo-1"]
			if repo == nil || repo.RecordedAt(row.kind, w.From) || !repo.UnreadAt(row.kind, row.lookup, w.From) {
				t.Fatalf("wholly refused fact = %+v", repo)
			}
			if len(repo.UnreadSpans) != 1 || !strings.Contains(repo.UnreadSpans[0].Why, "read refused") {
				t.Errorf("refusal reason = %+v", repo.UnreadSpans)
			}
		})
	}
}

// A linked other-project issue needs the same named missing-ancestor evidence
// as the window project's issues before its inherited priority is used.
func TestOtherProjectRankNamesItsMissingPriorityAncestor(t *testing.T) {
	t.Parallel()
	manifest, files := recordedFixture(t)
	events := files["events/OTHERA-1.jsonl"]
	events = strings.ReplaceAll(events, `"priority":1`, `"priority":null`)
	events = strings.ReplaceAll(events, `"priority":0`, `"priority":null`)
	events = strings.ReplaceAll(events, `"parent":null`, `"parent":"OTHERA-99"`)
	files["events/OTHERA-1.jsonl"] = events
	w, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(w.MissingAncestors, "OTHERA-99") || !slices.ContainsFunc(w.Unreadable, func(gap window.UnreadableInput) bool {
		return gap.Kind == "ancestor" && gap.Subject == "OTHERA-99" && strings.Contains(gap.Detail, "OTHERA-1")
	}) {
		t.Errorf("other-project priority ancestor is not named: missing=%v unread=%+v", w.MissingAncestors, w.Unreadable)
	}
}
