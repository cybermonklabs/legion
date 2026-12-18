package raw

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A raw directory names where it holds each signal nowhere of its own: the window records a
// signal over the span of the inputs that signal is read from. The daemon's own lines carry the
// idle share, the merge queues' wait and the asks of the project, which the collection gathers
// over the window's whole reach; the launcher's lines carry the memory guard's kills; and the
// provider's minutes carry its headroom, each minute of its own.
func TestAWindowRecordsEachSignalOverTheInputsItIsReadFrom(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawLauncherFile: jsonLines(
			`{"time":"2001-03-05T10:24:59Z","pod":"legion-acme-acme-1","text":"launcher: memory guard: ended pid=4242 role=implementer rss=4GiB"}`,
		),
		RawProviderFile: jsonLines(
			`{"minute":"2001-03-05T10:00:00Z","uncached":100000,"limit":6000000,"limit_source":"deployment-log","limit_scope":"Claude","own":0,"provider":0}`,
			`{"minute":"2001-03-05T10:01:00Z","uncached":120000,"limit":6000000,"limit_source":"deployment-log","limit_scope":"Claude","own":0,"provider":0}`,
		),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	reach := window.Span{From: mustAt(t, "2001-03-05T09:00:00Z"), To: mustAt(t, "2001-03-05T12:00:00Z")}
	want := map[string][]window.Span{
		"idle":      {reach},
		"queue":     {reach},
		"approvals": {reach},
		"kills":     {reach},
		"provider":  {{From: mustAt(t, "2001-03-05T10:00:00Z"), To: mustAt(t, "2001-03-05T10:02:00Z")}},
	}
	if got := w.Signals.Recorded; !reflect.DeepEqual(got, want) {
		t.Errorf("the window records the signals over\n  %+v\nwant\n  %+v", got, want)
	}
}

// A raw directory with no launcher file and no provider minutes records neither the kills nor the
// provider's headroom: a signal with no input of its own is held nowhere, and a rule that admits
// by it reads nothing.
func TestAWindowRecordsNoSignalItHoldsNoInputOf(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{RawLogFile: jsonLines(bootLine)})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, name := range []string{"kills", "provider"} {
		if spans := w.Signals.Recorded[name]; len(spans) > 0 {
			t.Errorf("the window records %s over %+v; the raw directory holds no input of it", name, spans)
		}
	}
}

// A raw directory whose manifest lists a missing ancestor and a refused ruleset history among the
// inputs it lacks — as every collection before this reading wrote them — holds each of them once
// in the window, with the detail the reader's own entry carries.
func TestAMissingAncestorAndARefusedHistoryAreListedOnce(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	manifest.MissingAncestors = []string{"ACME-9"}
	manifest.Unread = []window.UnreadableInput{
		{Kind: "ancestor", Subject: "ACME-9", Reason: "not-found",
			Detail: "Dispatch has no such issue, so the priority it resolves is not known"},
		{Kind: "ruleset-history", Subject: "acme/repo-1:main", Reason: "http-403",
			Detail: `{"message":"Resource not accessible by integration"}`},
	}
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawRulesetsDir + "/acme__repo-1/main.json": `{"readAt":"2001-03-05T12:00:00Z",` +
			`"branchRules":[{"type":"merge_queue","ruleset_id":100,"parameters":{"merge_method":"SQUASH",` +
			`"max_entries_to_build":5,"min_entries_to_merge":1,"max_entries_to_merge":4,` +
			`"min_entries_to_merge_wait_minutes":5,"grouping_strategy":"ALLGREEN","check_response_timeout_minutes":60}}],` +
			`"historyRefusal":"HTTP/2.0 403 Forbidden\r\n\r\n{\"message\":\"Resource not accessible by integration\"}"}`,
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	counted := map[string]int{}
	for _, entry := range w.Unreadable {
		counted[entry.Kind+" "+entry.Subject]++
	}
	for _, named := range []string{"ancestor ACME-9", "ruleset-history acme/repo-1:main"} {
		if counted[named] != 1 {
			t.Errorf("the window lists %q %d times among the inputs it lacks, want once:\n  %+v",
				named, counted[named], w.Unreadable)
		}
	}
	held := slices.ContainsFunc(w.Unreadable, func(entry window.UnreadableInput) bool {
		return entry.Kind == "ancestor" && entry.Reason == "missing-history"
	})
	if !held {
		t.Errorf("the window lists no ancestor as missing-history, which is the reader's own entry:\n  %+v", w.Unreadable)
	}
}

// A manifest that names a file outside the raw directory is refused as the invalid path it is,
// before that file is read: a path that is no local path of the directory names an input of no
// window, however it is spelled.
func TestARawDirectoryRefusesAManifestPathOutsideIt(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{RawLogFile: jsonLines(bootLine)})
	outside := []byte("outside\n")
	if err := os.WriteFile(filepath.Join(dir, "..", "x"), outside, 0o644); err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(dir, RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest RawManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(outside)
	manifest.Files["../x"] = hex.EncodeToString(sum[:])
	manifestBytes, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RawManifestFile), manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Build(dir, BuildOptions{})
	if err == nil || !strings.Contains(err.Error(), `invalid path "../x"`) {
		t.Errorf("Build read the raw directory as %v; want a refusal of the invalid path \"../x\"", err)
	}
}

// A collection wrote a cut history for every branch whose walk reached the bound of GitHub's
// listing, the reach among them. The window drops the entry of a branch whose own merges reach
// back past the window's reach, and keeps the one of a branch whose history truly began inside it.
func TestAFalseCutHistoryIsDropped(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	manifest.Unread = []window.UnreadableInput{
		{Kind: "commits", Subject: "acme/repo-1:main", Reason: "cut-history",
			Detail: "GitHub's listing since 2001-03-05T08:00:00Z lacks the first parent 0000000000000000000000000000000000000009"},
		{Kind: "commits", Subject: "acme/repo-1:release", Reason: "cut-history",
			Detail: "GitHub's listing since 2001-03-05T08:00:00Z lacks the first parent 0000000000000000000000000000000000000008"},
	}
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawMergesDir + "/acme__repo-1.jsonl": jsonLines(
			`{"sha":"0000000000000000000000000000000000000001","at":"2001-03-05T08:30:00Z","committed":"2001-03-05T08:29:00Z","branch":"main","pr":5,"event":true}`,
			`{"sha":"0000000000000000000000000000000000000002","at":"2001-03-05T11:00:00Z","committed":"2001-03-05T10:59:00Z","branch":"main","pr":6,"event":true}`,
			`{"sha":"0000000000000000000000000000000000000003","at":"2001-03-05T11:30:00Z","committed":"2001-03-05T11:29:00Z","branch":"release","pr":7,"event":true}`,
		),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cut := map[string]bool{}
	for _, entry := range w.Unreadable {
		if entry.Reason == "cut-history" {
			cut[entry.Subject] = true
		}
	}
	if cut["acme/repo-1:main"] {
		t.Errorf("the window lists the history of main as cut; its merges reach back to 08:29, before the reach at 09:00:\n  %+v",
			w.Unreadable)
	}
	if !cut["acme/repo-1:release"] {
		t.Errorf("the window lists no cut history of release; its merges begin at 11:29, inside the window:\n  %+v",
			w.Unreadable)
	}
}

// A repository's merge queue is the queue of one base branch: the window holds each branch's
// settings under that branch's name, with the most groups of that branch's queue at once, and no
// branch's settings stand in another's place.
func TestEachBranchsQueueSettingsAreTheBranchsOwn(t *testing.T) {
	t.Parallel()
	ruleset := func(id, build, merge int, updated string) string {
		params := fmt.Sprintf(`{"merge_method":"SQUASH","max_entries_to_build":%d,"min_entries_to_merge":1,`+
			`"max_entries_to_merge":%d,"min_entries_to_merge_wait_minutes":5,"grouping_strategy":"ALLGREEN",`+
			`"check_response_timeout_minutes":60}`, build, merge)
		return fmt.Sprintf(`{"readAt":"2001-03-05T12:00:00Z","branchRules":[{"type":"merge_queue","ruleset_id":%d,`+
			`"parameters":%s}],"historyVersions":[{"version_id":%d,"updated_at":%q,"state":{"id":%d,"name":"mq",`+
			`"rules":[{"type":"merge_queue","parameters":%s}]}}]}`, id, params, id, updated, id, params)
	}
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawRulesetsDir + "/acme__repo-1/main.json":    ruleset(100, 5, 4, "2001-03-05T08:00:00Z"),
		RawRulesetsDir + "/acme__repo-1/release.json": ruleset(200, 3, 2, "2001-03-05T08:30:00Z"),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil {
		t.Fatal("the window holds no acme/repo-1")
	}
	want := []window.QueueSettings{
		{Branch: "main", From: mustAt(t, "2001-03-05T08:00:00Z"), Source: "history",
			Params: &window.QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: 5, MinEntriesToMerge: 1,
				MaxEntriesToMerge: 4, MinEntriesToMergeWaitMinutes: 5, GroupingStrategy: "ALLGREEN",
				CheckResponseTimeoutMinutes: 60}},
		{Branch: "release", From: mustAt(t, "2001-03-05T08:30:00Z"), Source: "history",
			Params: &window.QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: 3, MinEntriesToMerge: 1,
				MaxEntriesToMerge: 2, MinEntriesToMergeWaitMinutes: 5, GroupingStrategy: "ALLGREEN",
				CheckResponseTimeoutMinutes: 60}},
	}
	if got := repo.QueueSettings; !sameSettings(got, want) {
		t.Errorf("the queue settings are\n  %s\nwant\n  %s", describeSettings(got), describeSettings(want))
	}
}

// A repository's base branch is its default branch, as the pull requests the window records give
// it, and no merge decides it. In stack-branch-first the earliest merge the walk read is the stack
// branch stack-ACME-7's own 5555… at 08:20, before main's first at 08:40, and both pull requests,
// #30 into main and #31 into the stack branch, record main as the repository's default branch: the
// base branch is main, and each branch's queue settings stand under its own name, main's merging
// one entry at a time and the stack branch's two.
//
// main's commit 0…02 stands on both branches, at place 3 as main's and at place 4 as the stack
// branch's copy of it. #30 is a pull request into main, so git's verdict of its head against that
// commit names place 3, a commit of main.
func TestTheBaseBranchIsTheDefaultBranchItsPullRequestsRecord(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("stack-branch-first"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(stack-branch-first): %v", err)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil {
		t.Fatal("the window holds no acme/repo-1")
	}
	if repo.BaseBranch != "main" {
		t.Errorf("the base branch is %q; want main, the default branch both pull requests record", repo.BaseBranch)
	}
	params := func(merge int) *window.QueueParams {
		return &window.QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: 2, MinEntriesToMerge: 1,
			MaxEntriesToMerge: merge, GroupingStrategy: "ALLGREEN", CheckResponseTimeoutMinutes: 60}
	}
	want := []window.QueueSettings{
		{Branch: "main", From: mustAt(t, "2001-03-05T08:00:00Z"), Source: "history", Params: params(1)},
		{Branch: "stack-ACME-7", From: mustAt(t, "2001-03-05T08:00:00Z"), Source: "history", Params: params(2)},
	}
	if got := repo.QueueSettings; !sameSettings(got, want) {
		t.Errorf("the queue settings are\n  %s\nwant\n  %s", describeSettings(got), describeSettings(want))
	}
	var pull *window.PullRequest
	for i := range repo.PullRequests {
		if repo.PullRequests[i].Number == 30 {
			pull = &repo.PullRequests[i]
		}
	}
	if pull == nil || len(pull.Heads) != 1 {
		t.Fatalf("the window holds #30 as %+v; want it with its one head", pull)
	}
	wantVerdicts := []window.HeadVerdict{{Base: 3, Conflict: true, PathCount: 1}}
	if got := pull.Heads[0].Verdicts; !reflect.DeepEqual(got, wantVerdicts) {
		var named []string
		for _, verdict := range got {
			commit := repo.BaseCommits[verdict.Base]
			named = append(named, fmt.Sprintf("place %d (%s of %s)", verdict.Base, commit.SHA, commit.Branch))
		}
		t.Errorf("#30's head holds the verdicts %+v, at %v; want %+v, at main's own commit", got, named, wantVerdicts)
	}
}

// A window whose pull requests record no default branch holds no reading of its base branch: the
// base branch is unread, and the window lists it among the inputs it lacks. Its one merge stands
// on main, and still names no base branch, since a merge names the branch the walk read it on and
// not the branch the repository defaults to.
func TestAWindowWhosePullRequestsRecordNoDefaultBranchLeavesItsBaseBranchUnread(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawMergesDir + "/acme__repo-1.jsonl": jsonLines(
			`{"sha":"0000000000000000000000000000000000000001","at":"2001-03-05T09:30:00Z","committed":"2001-03-05T09:29:00Z","branch":"main","pr":5,"event":true}`,
		),
		RawPullsDir + "/acme__repo-1/5.json": `{"number":5,"state":"closed","draft":false,"user":{"login":"person-1"},` +
			`"head":{"ref":"legion/ACME-1","sha":"1111111111111111111111111111111111111111"},` +
			`"base":{"ref":"main","sha":"0000000000000000000000000000000000000009","repo":{"full_name":"acme/repo-1"}},` +
			`"created_at":"2001-03-05T09:00:00Z","closed_at":"2001-03-05T09:30:00Z","merged_at":"2001-03-05T09:30:00Z",` +
			`"merge_commit_sha":"0000000000000000000000000000000000000001"}`,
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil {
		t.Fatal("the window holds no acme/repo-1")
	}
	if repo.BaseBranch != "" {
		t.Errorf("the base branch is %q; want it unread, since no pull request records the default branch", repo.BaseBranch)
	}
	want := window.UnreadableInput{Kind: "base-branch", Subject: "acme/repo-1", Reason: "unrecorded",
		Detail: "no pull request of the repository records its default branch"}
	if !slices.Contains(w.Unreadable, want) {
		t.Errorf("the window's inputs it lacks are %+v; want %+v among them", w.Unreadable, want)
	}
}

// sameSettings compares two readings of a repository's queue settings, their parameters included.
func sameSettings(got, want []window.QueueSettings) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Branch != want[i].Branch || !got[i].From.Equal(want[i].From) || got[i].Source != want[i].Source {
			return false
		}
		if (got[i].Params == nil) != (want[i].Params == nil) {
			return false
		}
		if got[i].Params != nil && *got[i].Params != *want[i].Params {
			return false
		}
	}
	return true
}

// describeSettings is a reading of a repository's queue settings a failure can be read from.
func describeSettings(settings []window.QueueSettings) string {
	var out []string
	for _, each := range settings {
		params := "no parameters"
		if each.Params != nil {
			params = fmt.Sprintf("%+v", *each.Params)
		}
		out = append(out, fmt.Sprintf("%s from %s (%s) %s", each.Branch, each.From.Format(time.RFC3339), each.Source, params))
	}
	return strings.Join(out, "\n  ")
}

// The daemon's own rule keeps a slot in step, the phase a role of the deployment works, as
// record.MainRule's own list of phases does: an issue whose worker runs again after its slot
// went back holds a slot by a path no line shows, and that slot stands while it works in a step
// and goes back where it leaves the phases the rule keeps one in.
func TestAnIssueInAStepKeepsItsSlot(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`,
			`{"time":"2001-03-05T09:12:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"implementing","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"waits"}],"passed":null}`,
			`{"time":"2001-03-05T09:40:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T09:55:00Z","level":"INFO","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"step","trigger":"implementation_ready","status":"in_progress"}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"step","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:05:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.SlotSpan{
		{Start: mustAt(t, "2001-03-05T09:10:00Z"), End: mustAt(t, "2001-03-05T09:20:00Z"), Kind: "queued_root", Reason: "waits"},
		{Start: mustAt(t, "2001-03-05T09:20:00Z"), End: mustAt(t, "2001-03-05T11:00:00Z"), Inferred: true},
	}
	if got := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(got, want) {
		t.Errorf("the slots of ACME-1 are\n  %+v\nwant\n  %+v", got, want)
	}
}
