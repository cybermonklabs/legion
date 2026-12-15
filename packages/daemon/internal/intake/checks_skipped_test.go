package intake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checksFixtureSettlement is the settlement a fixture of packages/contracts/fixtures/checks-settlement
// says Envoy's listener publishes: each check's run with the word GitHub gave it, and the names
// each group of the settlement holds.
type checksFixtureSettlement struct {
	CheckRuns []struct {
		Name       fixtureName     `json:"name"`
		ID         int64           `json:"id"`
		Conclusion json.RawMessage `json:"conclusion"`
	} `json:"check_runs"`
	Failed    []fixtureName `json:"failed"`
	Cancelled []fixtureName `json:"cancelled"`
	Skipped   []fixtureName `json:"skipped"`
}

// fixtureSettlement is the settlement the shared fixture named file holds.
func fixtureSettlement(t *testing.T, file string) checksFixtureSettlement {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", file))
	if err != nil {
		t.Fatalf("read the shared fixture %s: %v", file, err)
	}
	var fixture struct {
		Settlement checksFixtureSettlement `json:"settlement"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture %s: %v", file, err)
	}
	return fixture.Settlement
}

// fixtureNames is the names list holds, each built as the fixture writes it.
func fixtureNames(list []fixtureName) []string {
	out := make([]string, 0, len(list))
	for _, name := range list {
		out = append(out, string(name))
	}
	return out
}

// checkGroup is names as the listener writes one group of a settlement: {count, checks}.
func checkGroup(names []string) map[string]any {
	return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
}

// byName is runs sorted by name, the order the decoder gives a settlement's runs in.
func byName(runs []record.AttemptRun) []record.AttemptRun {
	sorted := slices.Clone(runs)
	slices.SortFunc(sorted, func(a, b record.AttemptRun) int { return strings.Compare(a.Name, b.Name) })
	return sorted
}

// runNamed is the run of runs named name, failing the test when there is none.
func runNamed(t *testing.T, runs []record.AttemptRun, name string) record.AttemptRun {
	t.Helper()
	i := slices.IndexFunc(runs, func(run record.AttemptRun) bool { return run.Name == name })
	if i < 0 {
		t.Fatalf("the decoded runs %+v hold no run of %s", runs, name)
	}
	return runs[i]
}

// The listener names each check run's word as GitHub gave it (check_runs[].conclusion) and the
// checks GitHub concluded skipped in a group of their own (skipped, {count, checks}). The daemon
// keeps each word on its run, display only, and makes each run the skipped group names skipped
// (record.RunSkipped), the one conclusion it puts on a run at decode; every other run is left to
// the lists, as before. On both shared fixtures, as the listener's own tests publish them: on the
// head of this repository whose held-back suites skipped, the 28 runs GitHub concluded skipped are
// skipped with their word and every other run carries its word, success, with no conclusion; on
// the fixture of the listener's rules, docs is skipped, advice is skipped with its word neutral,
// since the listener groups a neutral run skipped, and future carries a word GitHub may add later,
// passed on as it is.
//
// A word is kept only when it is lower-case letters and underscores, one to 32 of them, as each
// of GitHub's words and the one it may add later are; anything else, which no listener writes, is
// dropped from its run and named in the unread list the consumer logs, and so is a skipped group
// that cannot be read, which then names no run skipped: neither costs the settlement anything
// else, so the fact stands with every run. An absent or null word is no word and nothing unread,
// and a name the skipped group gives with no run changes nothing.
func TestDecodeChecksReadsTheSkippedGroupAndEachConclusionWord(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"held-back-suites-skip.json", "listener-rules.json"} {
		t.Run(file, func(t *testing.T) {
			settlement := fixtureSettlement(t, file)
			failed, cancelled, skipped := fixtureNames(settlement.Failed), fixtureNames(settlement.Cancelled), fixtureNames(settlement.Skipped)
			entries := make([]map[string]any, 0, len(settlement.CheckRuns))
			words := make(map[string]string, len(settlement.CheckRuns))
			for _, run := range settlement.CheckRuns {
				var word string
				if err := json.Unmarshal(run.Conclusion, &word); err != nil || word == "" {
					t.Fatalf("the fixture gives the run of %s the word %s, want a word on every run", run.Name, run.Conclusion)
				}
				words[string(run.Name)] = word
				// The entry as the fixture writes it, its word byte for byte, as the listener does.
				entries = append(entries, map[string]any{"name": string(run.Name), "id": run.ID, "conclusion": run.Conclusion})
			}
			payload := settlementPayload(nil, failed, cancelled)
			payload["check_runs"], payload["skipped"] = entries, checkGroup(skipped)
			decoded := decodeSettlement(t, payload)
			checks := settledChecks(t, decoded)
			if len(decoded.Unread) != 0 || !reflect.DeepEqual(checks.Failing, failed) || !reflect.DeepEqual(checks.Cancelled, cancelled) {
				t.Fatalf("the fixture's settlement decoded failing %v, cancelled %v, reported %q; want its %v and %v and nothing unread",
					checks.Failing, checks.Cancelled, decoded.Unread, failed, cancelled)
			}
			if len(checks.CheckRuns) != len(entries) {
				t.Fatalf("the fixture's settlement decoded %d runs, want its %d", len(checks.CheckRuns), len(entries))
			}
			for _, run := range checks.CheckRuns {
				want := record.AttemptRun{Name: run.Name, ID: run.ID, GitHubConclusion: words[run.Name]}
				if slices.Contains(skipped, run.Name) {
					want.Conclusion = record.RunSkipped
				}
				if run != want {
					t.Fatalf("the run of %s decoded to %+v, want %+v", run.Name, run, want)
				}
			}

			switch file {
			case "held-back-suites-skip.json":
				var concludedSkipped []string
				for _, run := range checks.CheckRuns {
					if words[run.Name] == "skipped" {
						concludedSkipped = append(concludedSkipped, run.Name)
					}
					wantConclusion := record.RunConclusion("")
					if words[run.Name] == "skipped" {
						wantConclusion = record.RunSkipped
					}
					if run.Conclusion != wantConclusion || run.GitHubConclusion != words[run.Name] {
						t.Fatalf("the run of %s, which GitHub concluded %s, decoded to %+v, want the conclusion %q and its word",
							run.Name, words[run.Name], run, wantConclusion)
					}
				}
				if len(concludedSkipped) != 28 || !reflect.DeepEqual(concludedSkipped, slices.Sorted(slices.Values(skipped))) {
					t.Fatalf("the runs GitHub concluded skipped are %v, want the 28 the skipped group names, %v", concludedSkipped, skipped)
				}
			case "listener-rules.json":
				for _, want := range []record.AttemptRun{
					{Name: "docs", ID: 117, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
					{Name: "advice", ID: 118, Conclusion: record.RunSkipped, GitHubConclusion: "neutral"},
					{Name: "future", ID: 115, GitHubConclusion: "a_conclusion_github_adds_later"},
				} {
					if got := runNamed(t, checks.CheckRuns, want.Name); got != want {
						t.Fatalf("the run of %s decoded to %+v, want %+v", want.Name, got, want)
					}
				}
			}
		})
	}

	// Each of GitHub's words as the listener passes it on, one it may add later, and the longest a
	// word may be, each kept on its run.
	kept := []struct{ name, word string }{
		{"lint", "success"}, {"advice", "neutral"}, {"docs", "skipped"}, {"image", "cancelled"}, {"unit", "failure"},
		{"timeout", "timed_out"}, {"approval", "action_required"}, {"boot", "startup_failure"}, {"old", "stale"},
		{"future", "a_conclusion_github_adds_later"}, {"longest", strings.Repeat("a", 32)},
	}
	failed := []string{"approval", "boot", "future", "old", "timeout", "unit"}
	cancelled := []string{"image"}
	wordedRuns := func() ([]map[string]any, []record.AttemptRun) {
		entries := make([]map[string]any, 0, len(kept))
		runs := make([]record.AttemptRun, 0, len(kept))
		for i, run := range kept {
			id := int64(100 + i)
			entries = append(entries, map[string]any{"name": run.name, "id": id, "conclusion": run.word})
			runs = append(runs, record.AttemptRun{Name: run.name, ID: id, GitHubConclusion: run.word})
		}
		return entries, runs
	}

	t.Run("each word, beside what is no word", func(t *testing.T) {
		entries, want := wordedRuns()
		// What is no word, each dropped from its run and named in the unread list.
		dropped := []struct {
			name string
			word any
		}{
			{"numbered", 7}, {"overlong", strings.Repeat("a", 33)}, {"object", map[string]any{"word": "success"}},
			{"capitals", "SUCCESS"}, {"spaced", "timed out"}, {"empty", ""},
		}
		for i, run := range dropped {
			id := int64(200 + i)
			entries = append(entries, map[string]any{"name": run.name, "id": id, "conclusion": run.word})
			want = append(want, record.AttemptRun{Name: run.name, ID: id})
		}
		// No word: none named, and none written as null.
		entries = append(entries, map[string]any{"name": "unworded", "id": 300}, map[string]any{"name": "nulled", "id": 301, "conclusion": nil})
		want = append(want, record.AttemptRun{Name: "unworded", ID: 300}, record.AttemptRun{Name: "nulled", ID: 301})

		payload := settlementPayload(nil, failed, cancelled)
		payload["check_runs"] = entries
		// A skipped group whose count and list disagree, read as no group.
		payload["skipped"] = map[string]any{"count": 2, "checks": []string{"docs"}}
		decoded := decodeSettlement(t, payload)
		checks := settledChecks(t, decoded)
		if !reflect.DeepEqual(checks.CheckRuns, byName(want)) || !reflect.DeepEqual(checks.Failing, failed) || !reflect.DeepEqual(checks.Cancelled, cancelled) {
			t.Fatalf("decoded runs %+v, failing %v, cancelled %v; want every run, %+v, each word kept and none other, and %v and %v",
				checks.CheckRuns, checks.Failing, checks.Cancelled, byName(want), failed, cancelled)
		}
		wantUnread := make([]string, 0, len(dropped)+1)
		for _, run := range dropped {
			wantUnread = append(wantUnread, "check_runs["+run.name+"].conclusion ")
		}
		wantUnread = append(wantUnread, "skipped ")
		if len(decoded.Unread) != len(wantUnread) {
			t.Fatalf("reported %q, want one line for each of %q", decoded.Unread, wantUnread)
		}
		for i, prefix := range wantUnread {
			if !strings.HasPrefix(decoded.Unread[i], prefix) {
				t.Fatalf("unread line %d is %q, want it to name %q", i, decoded.Unread[i], prefix)
			}
		}
		if line := decoded.Unread[len(decoded.Unread)-1]; !strings.Contains(line, statusesHead) {
			t.Fatalf("the skipped group's line %q names no head, want %s", line, statusesHead)
		}
		if strings.Contains(strings.Join(decoded.Unread, "\n"), strings.Repeat("a", 33)) {
			t.Fatalf("reported %q, want an overlong word counted rather than quoted", decoded.Unread)
		}
	})

	for _, tc := range []struct {
		name  string
		group any
		// skipped is the name the group makes skipped, "" for a group read as none.
		skipped string
	}{
		{"a group naming docs and a check with no run", checkGroup([]string{"docs", "ghost"}), "docs"},
		{"a null group", nil, ""},
		{"an empty group", checkGroup(nil), ""},
		{"a group with an empty name", checkGroup([]string{"docs", ""}), ""},
		{"a group with a negative count", map[string]any{"count": -1, "checks": []string{}}, ""},
		{"a group that is a list", []string{"docs"}, ""},
		{"a group that is a string", "docs", ""},
		{"a group whose names are no strings", map[string]any{"count": 1, "checks": []int{7}}, ""},
	} {
		t.Run("skipped: "+tc.name, func(t *testing.T) {
			entries, want := wordedRuns()
			for i := range want {
				if want[i].Name == tc.skipped {
					want[i].Conclusion = record.RunSkipped
				}
			}
			payload := settlementPayload(nil, failed, cancelled)
			payload["check_runs"], payload["skipped"] = entries, tc.group
			decoded := decodeSettlement(t, payload)
			if got := settledChecks(t, decoded); !reflect.DeepEqual(got.CheckRuns, byName(want)) {
				t.Fatalf("decoded runs %+v, want %+v", got.CheckRuns, byName(want))
			}
			// A group read whole, a null one among them, is nothing unread; any other is named.
			read := tc.skipped != "" || tc.group == nil || reflect.DeepEqual(tc.group, checkGroup(nil))
			if read && len(decoded.Unread) != 0 {
				t.Fatalf("reported %q, want nothing unread", decoded.Unread)
			}
			if !read && (len(decoded.Unread) != 1 || !strings.HasPrefix(decoded.Unread[0], "skipped ")) {
				t.Fatalf("reported %q, want the skipped group named once", decoded.Unread)
			}
		})
	}
}

// A listener of an earlier release names no word on a run and, at its oldest, no skipped group;
// another names the group empty or null. Each decodes as it did before the daemon read either:
// every run with its name and id alone, no conclusion and no word, the failing and cancelled
// names as given, and nothing unread.
func TestDecodeChecksReadsASettlementWithNoSkippedGroupOrConclusionWordAsToday(t *testing.T) {
	t.Parallel()
	runs := []record.AttemptRun{{Name: "unit", ID: 12}, {Name: "build", ID: 11}, {Name: "docs", ID: 13}}
	want := PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: statusesHead, CheckRuns: byName(runs), Generation: 3,
		Snapshot: "snapshot-3", Failing: []string{"unit"}, Cancelled: []string{}}
	for _, tc := range []struct {
		name  string
		group any
	}{
		{"no skipped group", nil},
		{"a null skipped group", json.RawMessage("null")},
		{"an empty skipped group", checkGroup(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload(runs, []string{"unit"}, []string{})
			delete(payload, "skipped")
			if tc.group != nil {
				payload["skipped"] = tc.group
			}
			for _, entry := range payload["check_runs"].([]map[string]any) {
				if _, worded := entry["conclusion"]; worded {
					t.Fatalf("the old listener's entry %v names a word", entry)
				}
			}
			decoded := decodeSettlement(t, payload)
			if got := settledChecks(t, decoded); !reflect.DeepEqual(got, want) || len(decoded.Unread) != 0 {
				t.Fatalf("decoded %#v, reported %q; want %#v and nothing unread", got, decoded.Unread, want)
			}
		})
	}
}

// sharedNameStep is one step's settlement of the shared fixture
// packages/contracts/fixtures/checks-settlement/shared-name-apps.json, which Envoy's listener test
// writes from its fold: whose summary loop published it (settledBy: listener, or the build before
// the listener's) and its payload, each field as the listener wrote it.
type sharedNameStep struct {
	SettledBy  string                     `json:"settledBy"`
	Settlement map[string]json.RawMessage `json:"settlement"`
}

// sharedNameSteps is every step of the shared-name fixture, in order.
func sharedNameSteps(t *testing.T) []sharedNameStep {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "shared-name-apps.json"))
	if err != nil {
		t.Fatalf("read the shared fixture: %v", err)
	}
	var fixture struct {
		Steps []sharedNameStep `json:"steps"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture: %v", err)
	}
	if len(fixture.Steps) == 0 {
		t.Fatal("the shared fixture holds no step")
	}
	return fixture.Steps
}

// sharedNamePayload is step's settlement as the consumer decodes it, every field as the listener
// wrote it but the head, which is this file's (statusesSubject, statusesHead).
func sharedNamePayload(step sharedNameStep) map[string]any {
	payload := make(map[string]any, len(step.Settlement))
	for field, value := range step.Settlement {
		payload[field] = value
	}
	payload["repo"], payload["number"], payload["sha"] = "sjawhar/legion", "42", statusesHead
	return payload
}

// The daemon reads each settlement of the shared-name fixture, two Apps' runs of one name, a neutral
// run and a pending status newer than a success, settled step by step: every run of check_runs with
// its id and its word, each run the skipped group names skipped (record.RunSkipped), the neutral one
// among them where the listener grouped it skipped and none where the build before grouped it
// passed, the failed and cancelled names, the terminal statuses with their created_at, nothing
// unread and StatusesUnread false, while all_statuses, which the daemon does not read, names a
// pending status. The settlement the listener publishes after the build before's carries the same
// runs at a higher generation. A settlement that names one check twice is refused, naming it.
func TestDecodeChecksReadsTheSharedNameSettlements(t *testing.T) {
	t.Parallel()
	steps := sharedNameSteps(t)
	var previous *PullRequestChecks
	sawPending, sawBuildBefore := false, false
	for i, step := range steps {
		decoded := decodeSettlement(t, sharedNamePayload(step))
		checks := settledChecks(t, decoded)
		var want struct {
			CheckRuns []struct {
				Name       string `json:"name"`
				ID         int64  `json:"id"`
				Conclusion string `json:"conclusion"`
			} `json:"check_runs"`
			Generation  int64                     `json:"generation"`
			Snapshot    string                    `json:"snapshot"`
			Failed      struct{ Checks []string } `json:"failed"`
			Cancelled   struct{ Checks []string } `json:"cancelled"`
			Skipped     struct{ Checks []string } `json:"skipped"`
			Statuses    []record.CommitStatus     `json:"statuses"`
			AllStatuses []struct {
				State string `json:"state"`
			} `json:"all_statuses"`
		}
		encoded, err := json.Marshal(step.Settlement)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &want); err != nil {
			t.Fatalf("step %d: decode the fixture's settlement: %v", i, err)
		}
		runs := make([]record.AttemptRun, 0, len(want.CheckRuns))
		for _, run := range want.CheckRuns {
			wanted := record.AttemptRun{Name: run.Name, ID: run.ID, GitHubConclusion: run.Conclusion}
			if slices.Contains(want.Skipped.Checks, run.Name) {
				wanted.Conclusion = record.RunSkipped
			}
			runs = append(runs, wanted)
		}
		if !reflect.DeepEqual(checks.CheckRuns, byName(runs)) || !slices.Equal(checks.Failing, want.Failed.Checks) || !slices.Equal(checks.Cancelled, want.Cancelled.Checks) ||
			checks.Generation != want.Generation || checks.Snapshot != want.Snapshot || !reflect.DeepEqual(checks.Statuses, want.Statuses) ||
			checks.StatusesUnread || len(decoded.Unread) != 0 {
			t.Fatalf("step %d (%s): decoded %+v, reported %q; want runs %+v, failing %v, cancelled %v, generation %d, snapshot %s, statuses %+v, nothing unread",
				i, step.SettledBy, checks, decoded.Unread, byName(runs), want.Failed.Checks, want.Cancelled.Checks, want.Generation, want.Snapshot, want.Statuses)
		}
		neutral := runNamed(t, checks.CheckRuns, "pi-shared / pi-shared")
		if wantNeutral := map[string]record.RunConclusion{"listener": record.RunSkipped, "build before": ""}[step.SettledBy]; neutral.Conclusion != wantNeutral || neutral.GitHubConclusion != "neutral" {
			t.Fatalf("step %d (%s): the neutral run decoded to %+v, want the conclusion %q and its word", i, step.SettledBy, neutral, wantNeutral)
		}
		for _, status := range want.AllStatuses {
			sawPending = sawPending || status.State == "pending"
		}
		if previous != nil && sawBuildBefore && step.SettledBy == "listener" && steps[i-1].SettledBy == "build before" {
			ids := func(runs []record.AttemptRun) map[string]int64 {
				named := map[string]int64{}
				for _, run := range runs {
					named[run.Name] = run.ID
				}
				return named
			}
			if !reflect.DeepEqual(ids(checks.CheckRuns), ids(previous.CheckRuns)) || checks.Generation <= previous.Generation {
				t.Fatalf("step %d: the listener's settlement after the build before's has runs %+v at generation %d, want %+v at a higher one than %d",
					i, checks.CheckRuns, checks.Generation, previous.CheckRuns, previous.Generation)
			}
		}
		sawBuildBefore = sawBuildBefore || step.SettledBy == "build before"
		previous = &checks
	}
	if !sawPending || !sawBuildBefore {
		t.Fatalf("the shared fixture holds a pending status in all_statuses %t and a settlement of the build before %t, want both", sawPending, sawBuildBefore)
	}

	payload := sharedNamePayload(steps[0])
	var entries []map[string]any
	if err := json.Unmarshal(steps[0].Settlement["check_runs"], &entries); err != nil {
		t.Fatal(err)
	}
	twice := append(slices.Clone(entries), entries[0])
	payload["check_runs"] = twice
	decoded := decodeSettlement(t, payload)
	if want := fmt.Sprintf("check_runs names %q twice", entries[0]["name"]); decoded.Fact != nil || decoded.Refused == nil || decoded.Refused.reason != want {
		t.Fatalf("a settlement naming %s twice decoded %#v, refused %+v; want it refused: %s", entries[0]["name"], decoded.Fact, decoded.Refused, want)
	}
}

// mixedBuildLine is one line of the shared fixture
// packages/contracts/fixtures/checks-settlement/mixed-builds.jsonl: an envelope a listener published
// while both builds, main's and this change's, ran on one NATS server and store, as natstail captured
// it, and the sequence it belongs to: the store it was published on, in whose order the lines of one
// head stand.
type mixedBuildLine struct {
	Sequence string          `json:"sequence"`
	Envelope json.RawMessage `json:"envelope"`
}

// mixedBuildLines is every line of the mixed-build fixture, in its order.
func mixedBuildLines(t *testing.T) []mixedBuildLine {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "mixed-builds.jsonl"))
	if err != nil {
		t.Fatalf("read the mixed-build fixture: %v", err)
	}
	var lines []mixedBuildLine
	for i, text := range strings.Split(strings.TrimSpace(string(encoded)), "\n") {
		if text == "" {
			continue
		}
		var line mixedBuildLine
		if err := json.Unmarshal([]byte(text), &line); err != nil || line.Sequence == "" || len(line.Envelope) == 0 {
			t.Fatalf("line %d of the mixed-build fixture is no sequence and envelope (%v): %s", i+1, err, text)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		t.Fatal("the mixed-build fixture holds no settlement")
	}
	return lines
}

// Every settlement the mixed-build surface published, by main's listener and by this change's,
// decodes as the daemon reads it on the subject it was published on: its pull request at the head
// the payload names, every run of check_runs with its id and its word, each run the skipped group
// names skipped, the failed and cancelled names, the generation, snapshot and terminal statuses,
// nothing unread and StatusesUnread false.
func TestDecodeChecksReadsTheMixedBuildSettlements(t *testing.T) {
	t.Parallel()
	repositories := []ghrepo.Repository{ghrepo.MustParse("cybermonklabs/legion")}
	for i, line := range mixedBuildLines(t) {
		var envelope struct {
			Topic   string `json:"topic"`
			Payload string `json:"payload"`
		}
		var want struct {
			Number    string `json:"number"`
			SHA       string `json:"sha"`
			CheckRuns []struct {
				Name       string `json:"name"`
				ID         int64  `json:"id"`
				Conclusion string `json:"conclusion"`
			} `json:"check_runs"`
			Generation int64                     `json:"generation"`
			Snapshot   string                    `json:"snapshot"`
			Failed     struct{ Checks []string } `json:"failed"`
			Cancelled  struct{ Checks []string } `json:"cancelled"`
			Skipped    struct{ Checks []string } `json:"skipped"`
			Statuses   []record.CommitStatus     `json:"statuses"`
		}
		if err := json.Unmarshal(line.Envelope, &envelope); err != nil || json.Unmarshal([]byte(envelope.Payload), &want) != nil {
			t.Fatalf("line %d (%s): the envelope or its payload does not decode: %v", i+1, line.Sequence, err)
		}
		decoded, err := decodeMessage(envelope.Topic, "CAPTURE", repositories, nil, line.Envelope, nil)
		if err != nil {
			t.Fatalf("line %d (%s): decode %s: %v", i+1, line.Sequence, envelope.Topic, err)
		}
		checks := settledChecks(t, decoded)
		runs := make([]record.AttemptRun, 0, len(want.CheckRuns))
		for _, run := range want.CheckRuns {
			wanted := record.AttemptRun{Name: run.Name, ID: run.ID, GitHubConclusion: run.Conclusion}
			if slices.Contains(want.Skipped.Checks, run.Name) {
				wanted.Conclusion = record.RunSkipped
			}
			runs = append(runs, wanted)
		}
		if checks.HeadSHA != want.SHA || fmt.Sprint(checks.Number) != want.Number || !reflect.DeepEqual(checks.CheckRuns, byName(runs)) ||
			!slices.Equal(checks.Failing, want.Failed.Checks) || !slices.Equal(checks.Cancelled, want.Cancelled.Checks) ||
			checks.Generation != want.Generation || checks.Snapshot != want.Snapshot || !reflect.DeepEqual(checks.Statuses, want.Statuses) ||
			checks.StatusesUnread || len(decoded.Unread) != 0 {
			t.Fatalf("line %d (%s): decoded %+v, reported %q; want #%s at %s, runs %+v, failing %v, cancelled %v, generation %d, snapshot %s, statuses %+v, nothing unread",
				i+1, line.Sequence, checks, decoded.Unread, want.Number, want.SHA, byName(runs), want.Failed.Checks, want.Cancelled.Checks, want.Generation, want.Snapshot, want.Statuses)
		}
	}
}
