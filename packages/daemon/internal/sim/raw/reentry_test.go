package raw

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func historicalReentryManifest(t *testing.T) RawManifest {
	t.Helper()
	return shortWindow(t)
}

func reentryEvent(key string, seq int, at, status, parent, actor, labels string) string {
	kind := "issue.updated"
	if seq == 1 {
		kind = "issue.created"
	}
	return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":%q,"project":"ACME","type":%q,"actor":%s,"created_at":"2001-03-05T%sZ","payload":{"status":%q,"parent":%q,"labels":%s,"changed":["status","labels"]}}`,
		seq, seq, key, kind, actor, at, status, parent, labels) + "\n"
}

const reentryPerson = `{"kind":"user","id":"person-1"}`
const reentryDaemon = `{"kind":"session","id":"legion-daemon:ACME"}`

func reentryState(seq int, at, status string) string {
	return reentryEvent("ACME-1", seq, at, status, "", reentryPerson, `["legion"]`)
}

var reentryCommits = map[string]string{
	"legion-v19.49.1": "e9be5bb3107353332a0e10aa504a1638e8be8448",
	"legion-v19.57.3": "9542c6fbbecd184ccee73523ab3defa39d6cf23a",
	"legion-v20.25.1": "52b3cf5c002a2ac004ba7563b5004edba05c846e",
	"legion-v20.42.5": "958173da0ea4cd03290a1964edf9eb92e6685200",
	"legion-v22.14.1": "bafd3618eb58722419c77f34174c1b77525c891b",
	"legion-v22.16.2": "2d3d73331b16e133ba445a8d79097122fce38cec",
}

func reentryOptions(t *testing.T, spans string) BuildOptions {
	t.Helper()
	var opts BuildOptions
	// JSON keeps these consumer regressions runnable against the original
	// BuildOptions too: an old reader ignores the new input, rather than failing
	// to compile before the behavioral assertion can run.
	if err := json.Unmarshal([]byte(`{"ReleaseRecord":`+spans+`}`), &opts); err != nil {
		t.Fatal(err)
	}
	return opts
}

func reentryWindow(t *testing.T, m RawManifest, events map[string]string, lines ...string) window.Window {
	t.Helper()
	commit := reentryCommits[m.Parts[0].Release]
	opts := reentryOptions(t, fmt.Sprintf(`[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":%q}],"evidence":["synthetic deployment record"]}]`, commit))
	return reentryWindowWithOptions(t, m, opts, events, lines...)
}

func reentryWindowWithOptions(t *testing.T, m RawManifest, opts BuildOptions, events map[string]string, lines ...string) window.Window {
	t.Helper()
	m.Parts = slices.Clone(m.Parts)
	for i := range m.Parts {
		m.Parts[i].Commit = reentryCommits[m.Parts[i].Release]
	}
	files := map[string]string{RawLogFile: jsonLines(append([]string{bootLine}, lines...)...)}
	for key, evs := range events {
		files[RawEventsDir+"/"+key+".jsonl"] = evs
	}
	w, err := Build(writeRawDir(t, m, files), opts)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func requireReentry(t *testing.T, w window.Window, key, at string) {
	t.Helper()
	entries := w.Issues[key].Timeline.Entries
	if len(entries) != 2 || !entries[1].Reopen || !entries[1].At.Equal(mustAt(t, "2001-03-05T"+at+"Z")) {
		t.Fatalf("entries = %+v; want the original run and a new run at %s", entries, at)
	}
}

func reentryUnread(w window.Window, key, fact string) bool {
	return slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
		return u.Subject == key && strings.Contains(u.Kind, "reentry") && strings.Contains(u.Reason+" "+u.Detail, fact)
	})
}

func reentryNumber(at, key, tree string, gen int) string {
	return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"admission: an issue waits for the Dispatch children under it","issue":%q,"tree":%q,"generation":%d,"children":0}`, at, key, tree, gen)
}

func TestAnExitBeforeTheReachEndsItsRunAtThatEvent(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"legion-v19.49.1", "legion-v19.57.3", "legion-v20.25.1", "legion-v20.42.5", "legion-v22.14.1", "legion-v22.16.2"} {
		for _, status := range []string{"backlog", "icebox", "triage", "done"} {
			t.Run(release+"/"+status, func(t *testing.T) {
				m := historicalReentryManifest(t)
				m.Parts[0].Release, m.Parts[0].Rule = release, release
				w := reentryWindow(t, m, map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
					reentryState(2, "07:15:00", "in_progress") + reentryState(3, "07:30:00", status) + reentryState(4, "08:00:00", "todo")})
				requireReentry(t, w, "ACME-1", "08:00:00")
				leaves := w.Issues["ACME-1"].Timeline.Leaves
				if len(leaves) != 1 || !leaves[0].At.Equal(mustAt(t, "2001-03-05T07:30:00Z")) || leaves[0].Status != status {
					t.Fatalf("leaves = %+v; want the Dispatch exit at 07:30", leaves)
				}
				encoded, err := json.Marshal(w.Issues["ACME-1"].Timeline)
				if err != nil || !strings.Contains(string(encoded), `"source":"dispatch"`) {
					t.Fatalf("Dispatch transition provenance is absent: %s (%v)", encoded, err)
				}
			})
		}
	}
	t.Run("same-second sequence, not ID order", func(t *testing.T) {
		first := strings.Replace(reentryState(1, "07:00:00", "todo"), `"id":1,`, `"id":101,`, 1)
		out := strings.Replace(reentryState(2, "07:30:00", "backlog"), `"id":2,`, `"id":902,`, 1)
		back := strings.Replace(reentryState(3, "07:30:00", "todo"), `"id":3,`, `"id":103,`, 1)
		w := reentryWindow(t, shortWindow(t), map[string]string{"ACME-1": back + first + out})
		requireReentry(t, w, "ACME-1", "07:30:00")
	})
}

func TestASetBackMoveBeforeTheReachChangesNothing(t *testing.T) {
	t.Parallel()
	events := reentryState(1, "07:00:00", "todo") + reentryState(2, "07:10:00", "in_progress") +
		reentryEvent("ACME-1", 3, "07:20:00", "backlog", "", `{"kind":"session","id":"worker"}`, `["legion"]`) +
		reentryEvent("ACME-1", 4, "07:21:00", "in_progress", "", reentryDaemon, `["legion"]`) +
		reentryState(5, "07:30:00", "todo") + reentryState(6, "08:00:00", "icebox") + reentryState(7, "08:10:00", "todo")
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": events})
	requireReentry(t, w, "ACME-1", "08:10:00")
	leaves := w.Issues["ACME-1"].Timeline.Leaves
	if len(leaves) != 1 || leaves[0].Status != "icebox" {
		t.Fatalf("the set-back write split a run: %+v", leaves)
	}
	// The session's backlog is a set-back write, not an undecided session move.
	if reentryUnread(w, "ACME-1", "2001-03-05T07:20:00Z") {
		t.Fatalf("the set-back write was refused instead of recognized: %+v", w.Unreadable)
	}
}

func TestARootTodoWithItsLabelWhileItStandsDoneOpensItsNextRun(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
		reentryState(2, "07:15:00", "in_progress") + reentryState(3, "08:00:00", "todo")},
		`{"time":"2001-03-05T07:30:00Z","msg":"workflow: tree lingers","tree":"ACME-1","generation":4,"until":"2001-03-06T07:30:00Z"}`)
	requireReentry(t, w, "ACME-1", "08:00:00")
}

func TestALabelAddedToATodoRootThatStandsDoneOpensItsNextRun(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
		reentryEvent("ACME-1", 2, "07:20:00", "todo", "", reentryPerson, `[]`) + reentryState(3, "08:00:00", "todo")},
		`{"time":"2001-03-05T07:30:00Z","msg":"workflow: tree lingers","tree":"ACME-1","generation":4,"until":"2001-03-06T07:30:00Z"}`)
	requireReentry(t, w, "ACME-1", "08:00:00")
}

func TestAChildTodoUnderALiveTreeOpensItsNextRun(t *testing.T) {
	t.Parallel()
	for _, prior := range []string{"in_progress", "backlog", "icebox", "triage", "done"} {
		t.Run(prior, func(t *testing.T) {
			w := reentryWindow(t, historicalReentryManifest(t), map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 2, "07:30:00", prior, "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 3, "08:00:00", "todo", "ACME-8", reentryPerson, `[]`),
			})
			requireReentry(t, w, "ACME-1", "08:00:00")
			if got := w.Issues["ACME-1"].Timeline.Entries[1].Tree; got != "ACME-9" {
				t.Fatalf("new run's tree = %s; want its recorded tree, not the Dispatch reparent", got)
			}
		})
	}
}

func TestAnOrphanByLabelArrivalBecomesARootOfItsOwn(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	}, `{"time":"2001-03-05T07:30:00Z","msg":"workflow: linger closed the tree","tree":"ACME-9","generation":1,"issues":2}`)
	requireReentry(t, w, "ACME-1", "08:00:00")
	if got := w.Issues["ACME-1"].Timeline.Entries[1].Tree; got != "ACME-1" {
		t.Fatalf("orphan's tree = %s; want ACME-1", got)
	}
}

func TestAnAdoptionOpensTheMembersNextRun(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, shortWindow(t), map[string]string{"ACME-1": reentryState(11, "09:30:00", "todo")},
		`{"time":"2001-03-05T10:00:00Z","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":6}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	encoded, err := json.Marshal(entries)
	if err != nil || len(entries) != 1 || len(entries[0].Trees) != 1 ||
		entries[0].Trees[0].Tree != "ACME-9" || !strings.Contains(string(encoded), `"generation":6`) {
		t.Fatalf("adoption = %s (%v); want its new generation beside the tree move, without another workflow entry", encoded, err)
	}
}

func TestAMembersLineNamesNoGenerationOfItsTree(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, shortWindow(t), map[string]string{
		"ACME-9": reentryEvent("ACME-9", 11, "07:00:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "07:30:00", "todo", "ACME-9", reentryPerson, `[]`),
	}, `{"time":"2001-03-05T10:00:00Z","msg":"outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake","issue":"ACME-1","tree":"ACME-9","generation":3,"bundle":0}`,
		`{"time":"2001-03-05T10:01:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-9-architect","generation":99}`)
	root, child := w.Issues["ACME-9"].Timeline.Entries[0], w.Issues["ACME-1"].Timeline.Entries[0]
	if root.Generation != 0 || child.Generation != 3 || !reentryUnread(w, "ACME-9", "unanchored") {
		t.Fatalf("root = %+v, child = %+v, unreadable = %+v; want an unanchored root and native child generation 3", root, child, w.Unreadable)
	}
}

func TestARunCountedAcrossAnUnprovedHistoryIsUnanchored(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(11, "07:00:00", "todo") +
		reentryState(12, "07:30:00", "backlog") + reentryState(13, "08:00:00", "todo")},
		reentryNumber("10:00:00", "ACME-1", "ACME-1", 7))
	requireReentry(t, w, "ACME-1", "08:00:00")
	entries := w.Issues["ACME-1"].Timeline.Entries
	if entries[0].Generation != 0 || entries[1].Generation != 7 || !reentryUnread(w, "ACME-1", "unanchored") {
		t.Fatalf("entries = %+v, unreadable = %+v; no counting across missing pre-reach adoption/hand-over history", entries, w.Unreadable)
	}
}

func TestANativeGenerationThatDisagreesWithTheCountIsAnError(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, shortWindow(t), map[string]string{"ACME-1": reentryState(1, "09:30:00", "todo") +
		reentryState(2, "10:10:00", "backlog") + reentryState(3, "10:30:00", "todo")},
		reentryNumber("10:00:00", "ACME-1", "ACME-1", 4),
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
		reentryNumber("10:40:00", "ACME-1", "ACME-1", 8))
	requireReentry(t, w, "ACME-1", "10:30:00")
	if got := w.Issues["ACME-1"].Timeline.Entries[1].Generation; got != 0 || !reentryUnread(w, "ACME-1", "disagree") {
		t.Fatalf("generation = %d, unreadable = %+v; want no chosen generation and a disagreement error", got, w.Unreadable)
	}
}

// With no release record, or inside a span whose daemon state no record bounds
// (`"daemon": "unknown"`), the release in force is unknown: the first window
// part is never extended backward, and the transition stays incomplete. An
// unknown span may list the image candidates the applies around it select, for
// its readers; a read build among them decides nothing there.
func TestATransitionBeforeAnyRecordedPartKeepsItsInputsIncomplete(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]BuildOptions{
		"no release record":   {},
		"unknown daemon span": reentryOptions(t, `[{"from":"2001-03-05T06:00:00.000000000Z","to":"2001-03-05T09:00:00.000000000Z","daemon":"unknown","builds":[],"evidence":["no record bounds this span"]}]`),
		"unknown daemon span with candidates": reentryOptions(t, `[{"from":"2001-03-05T06:00:00.000000000Z","to":"2001-03-05T09:00:00.000000000Z","daemon":"unknown",`+
			`"builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["the applies around this span select this image; no native line shows a daemon ran"]}]`),
	} {
		t.Run(name, func(t *testing.T) {
			w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
				reentryState(2, "07:30:00", "backlog") + reentryState(3, "08:00:00", "todo")})
			if !reentryUnread(w, "ACME-1", "release in force") {
				t.Fatalf("unreadable = %+v; want the missing historical release, not the first part extended backward", w.Unreadable)
			}
			if got := w.Issues["ACME-1"].Timeline.Leaves; len(got) != 0 {
				t.Fatalf("unknown release applied a leave: %+v", got)
			}
		})
	}
}

// Inside the reach native lines are authoritative: a leave line and a later
// todo count the next run with no release record at all.
func TestAnInReachReopenCountsWithoutAReleaseRecord(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(1, "09:30:00", "todo") +
		reentryState(2, "10:10:00", "backlog") + reentryState(3, "10:30:00", "todo")},
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	encoded, err := json.Marshal(entries)
	if err != nil || len(entries) != 2 || entries[0].Generation != 1 || entries[1].Generation != 2 ||
		strings.Contains(string(encoded), `"generationState"`) {
		t.Fatalf("entries = %+v; want generations 1 and 2 counted across native lines", entries)
	}
}

func TestNativeActivityAfterAnExitBeforeTheReachKeepsTheRunOpen(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
		reentryState(2, "07:30:00", "backlog") + reentryState(3, "08:00:00", "todo")},
		`{"time":"2001-03-05T07:45:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"design","version":1,"open":false}`)
	in := w.Issues["ACME-1"].Timeline
	if len(in.Entries) != 1 || len(in.Leaves) != 0 || !reentryUnread(w, "ACME-1", "native activity") {
		t.Fatalf("timeline = %+v, unreadable = %+v; want an open run and a contrary-native-evidence refusal", in, w.Unreadable)
	}
}

func TestAHeldRootTodoAndAMoveToInProgressOpenNoRun(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
		reentryState(2, "07:15:00", "in_progress") + reentryState(3, "08:00:00", "todo") + reentryState(4, "08:30:00", "in_progress")},
		`{"time":"2001-03-05T07:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"held","trigger":"gate_opened","status":"in_progress"}`)
	if got := w.Issues["ACME-1"].Timeline.Entries; len(got) != 1 {
		t.Fatalf("held retry or in_progress opened a run: %+v", got)
	}
}

func TestANativeLeaveLineTakesPrecedenceOverTheDispatchExitTime(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
		reentryState(2, "07:30:00", "backlog") + reentryState(3, "08:00:00", "todo")},
		`{"time":"2001-03-05T07:45:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`)
	requireReentry(t, w, "ACME-1", "08:00:00")
	leaves := w.Issues["ACME-1"].Timeline.Leaves
	if len(leaves) != 1 || !leaves[0].At.Equal(mustAt(t, "2001-03-05T07:45:00Z")) {
		t.Fatalf("leaves = %+v; want only native application at 07:45", leaves)
	}
}

func TestAReleaseRecordSpanAppliesItsBuildsTransitions(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{
		"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf",
		"e54a89b1463084ef27492ced2b7266734d94b5df",
		"9689e2c547a23abe6d5794ef46c7630a639e5db8",
		// The six builds of six-builds.md: each one's event path applies an exit.
		"e614c109000b3bf0239611d341fa3a0d5175ced7",
		"59214edf47fc9d450657d7247736e856c4c2b0c5",
		"7d025708ed70fbd9727c8be898de46878a6e267a",
		"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e",
		"356d642dfea1e65c556633e8d7ce95d927739820",
		"8298fc7103233dade49e90a1a2ecc1ac920be64f",
	} {
		t.Run(commit, func(t *testing.T) {
			opts := reentryOptions(t, fmt.Sprintf(`[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:00:00Z","daemon":"running","builds":[{"commit":%q,"release":"informational-only","image":"example/daemon:build"}],"evidence":["synthetic apply"]}]`, commit))
			w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
				reentryState(2, "07:30:00", "backlog") + reentryState(3, "08:00:00", "todo")})
			requireReentry(t, w, "ACME-1", "08:00:00")
			if got := w.Issues["ACME-1"].Timeline.Leaves; len(got) != 1 {
				t.Fatalf("release record applied no leave: %+v", got)
			}
		})
	}
}

func TestCandidateBuildsThatDifferKeepTheTransitionIncomplete(t *testing.T) {
	t.Parallel()
	opts := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:00:00Z","daemon":"running","builds":[{"commit":"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf"},{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["synthetic rolling-image uncertainty"]}]`)
	w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "07:30:00", "in_progress", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	},
		`{"time":"2001-03-05T06:45:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`,
		`{"time":"2001-03-05T07:10:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T07:20:00Z","msg":"admission: slot released","issue":"ACME-9","slots":0,"cap":4}`)
	if len(w.Issues["ACME-1"].Timeline.Entries) != 1 || !reentryUnread(w, "ACME-1", "candidate builds disagree") {
		t.Fatalf("candidates chose a transition: entries=%+v unreadable=%+v", w.Issues["ACME-1"].Timeline.Entries, w.Unreadable)
	}
	for _, commit := range []string{"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf", "958173da0ea4cd03290a1964edf9eb92e6685200"} {
		if !reentryUnread(w, "ACME-1", commit) {
			t.Errorf("the refusal names no candidate %s: %+v", commit, w.Unreadable)
		}
	}
}

func TestEventsWhileTheDaemonWasStoppedTakeEffectByTheRecordedCatchUp(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"replay", "snapshot", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			opts := reentryOptions(t, fmt.Sprintf(`[
				{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T07:00:00Z","daemon":"running","builds":[{"commit":"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf"}],"evidence":["daemon before stop"]},
				{"from":"2001-03-05T07:00:00Z","to":"2001-03-05T08:30:00Z","daemon":"stopped","catchUp":%q,"builds":[],"evidence":["daemon down"]},
				{"from":"2001-03-05T08:30:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["restart and its catch-up path"]}
			]`, mode))
			w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{"ACME-1": reentryState(1, "06:30:00", "todo") +
				reentryState(2, "06:45:00", "in_progress") + reentryState(3, "07:30:00", "backlog") +
				reentryState(4, "08:00:00", "todo")})
			in := w.Issues["ACME-1"].Timeline
			if mode == "replay" {
				requireReentry(t, w, "ACME-1", "08:30:00")
				if len(in.Leaves) != 1 || !in.Leaves[0].At.Equal(mustAt(t, "2001-03-05T08:30:00Z")) {
					t.Fatalf("replay did not apply the leave at restart: %+v", in.Leaves)
				}
			} else if len(in.Entries) != 1 || len(in.Leaves) != 0 {
				t.Fatalf("%s applied intermediate stopped-daemon writes: %+v", mode, in)
			}
			if mode == "unknown" && !reentryUnread(w, "ACME-1", "catch-up") {
				t.Fatalf("unknown catch-up was treated as complete: %+v", w.Unreadable)
			}
			if got := w.Issues["ACME-1"].Status; len(got) != 4 || !got[3].At.Equal(mustAt(t, "2001-03-05T08:00:00Z")) {
				t.Fatalf("catch-up rewrote or dropped the saved Dispatch history: %+v", got)
			}
		})
	}
}

func TestAnIssueOwnedGenerationLineInTheRunAnchorsIt(t *testing.T) {
	t.Parallel()
	m := shortWindow(t)
	opts := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["synthetic deployment record"]}]`)
	files := map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:00:00Z","msg":"outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake","issue":"ACME-1","tree":"ACME-1","generation":2,"bundle":0}`),
		RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo") +
			reentryState(12, "07:45:00", "backlog") + reentryState(13, "08:00:00", "todo") + reentryState(14, "08:40:00", "in_progress"),
		phaseCarryTestFile: jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)),
	}
	w, err := Build(writeRawDir(t, m, files), opts)
	if err != nil {
		t.Fatal(err)
	}
	requireReentry(t, w, "ACME-1", "08:00:00")
	entry := w.Issues["ACME-1"].Timeline.Entries[1]
	encoded, err := json.Marshal(entry)
	if err != nil || entry.Generation != 2 || !strings.Contains(string(encoded), `"nativeLines":1`) ||
		strings.Contains(string(encoded), `"generationState"`) {
		t.Fatalf("own generation line did not anchor the run: %s (%v)", encoded, err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Segments) != 1 || in.Segments[0].Phase != "implementing" ||
		!in.Segments[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) {
		t.Fatalf("numbering changed carried physical work: %+v", in)
	}
	path := filepath.Join(t.TempDir(), "window.json.gz")
	sum, _, err := window.Write(path, w)
	if err != nil {
		t.Fatal(err)
	}
	reread, _, err := window.Read(path, sum)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(reread.Issues["ACME-1"].Timeline.Entries[1])
	if err != nil || string(after) != string(encoded) {
		t.Fatalf("window decoder lost generation provenance: %s (%v), want %s", after, err, encoded)
	}
}

func TestReleaseRecordSpansRejectUnknownFieldsAndOverlaps(t *testing.T) {
	t.Parallel()
	span := `{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:00:00Z","daemon":"running","builds":[],"evidence":["audit"]}`
	for _, row := range []struct{ name, spans, want string }{
		{"unknown span field", strings.TrimSuffix(span, "}") + `,"guessed":true}`, "unknown field"},
		{"overlap", span + "," + span, "overlapping"},
		{"backward", strings.Replace(span, `"2001-03-05T09:00:00Z"`, `"2001-03-05T05:00:00Z"`, 1), "invalid"},
		{"top-level audit fields", span, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			content := []byte(`{"format":1,"project":"ACME","applies":[],"boots":[],"gaps":[],"spans":[` + row.spans + `]}`)
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			sum := fmt.Sprintf("%x", sha256.Sum256(content))
			var opts BuildOptions
			options, err := json.Marshal(map[string]string{"ReleaseRecordPath": path, "ReleaseRecordSHA256": sum})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(options, &opts); err != nil {
				t.Fatal(err)
			}
			w, err := Build("testdata/raw/r2-complete", opts)
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("record error = %v; want %q", err, row.want)
				}
			} else if err != nil || w.RawFiles["release-record"] != sum {
				t.Fatalf("valid audit record failed or lost its digest: %v, %+v", err, w.RawFiles)
			}
		})
	}
}

// reentryFiles builds the short window from files, under a release record of
// legion-v20.42.5 covering the reach's history.
func reentryFiles(t *testing.T, files map[string]string) window.Window {
	t.Helper()
	return reentryFilesWith(t, reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["synthetic deployment record"]}]`), files)
}

// reentryFilesWith builds the short window from files under opts.
func reentryFilesWith(t *testing.T, opts BuildOptions, files map[string]string) window.Window {
	t.Helper()
	m := shortWindow(t)
	m.Parts[0].Commit = reentryCommits[m.Parts[0].Release]
	w, err := Build(writeRawDir(t, m, files), opts)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// The collector keeps exactly the lines it kept before: an unkept line that names
// an issue is still nil to ParseLogLine, a bad generation on it refuses nothing,
// and it moves no boot or down span.
func TestAnUnkeptLineNamingAnIssueChangesNoCollectedLineOrBoot(t *testing.T) {
	t.Parallel()
	if parsed, err := ParseLogLine([]byte(`{"time":"2001-03-05T10:00:01Z","msg":"workflow: an unkept diagnostic","issue":"ACME-1"}`)); parsed != nil || err != nil {
		t.Fatalf("ParseLogLine kept an unkept line: %#v, %v", parsed, err)
	}
	events := map[string]string{"ACME-1": reentryState(1, "09:30:00", "todo")}
	bad := `{"time":"2001-03-05T10:00:01Z","msg":"workflow: an unkept diagnostic","issue":"ACME-1","generation":"not a number"}`
	if _, err := Build(writeRawDir(t, shortWindow(t), map[string]string{RawLogFile: jsonLines(bootLine, bad),
		RawEventsDir + "/ACME-1.jsonl": events["ACME-1"]}), BuildOptions{}); err != nil {
		t.Fatalf("an unkept line's generation refused the build: %v", err)
	}
	boot := []string{bootLine,
		`{"time":"2001-03-05T10:00:00Z","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`,
		`{"time":"2001-03-05T10:00:02Z","msg":"legion workflow boot stage","stage":"prompts"}`,
		`{"time":"2001-03-05T10:00:03Z","msg":"legion daemon started","project":"ACME","admissionCap":4}`}
	without := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, events, boot[1:]...)
	with := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, events, boot[1],
		`{"time":"2001-03-05T10:00:01Z","msg":"workflow: an unkept diagnostic","issue":"ACME-1"}`, boot[2], boot[3])
	if !slices.Equal(with.Boots, without.Boots) || !slices.Equal(with.DownSpans, without.DownSpans) {
		t.Fatalf("an unkept line moved boots or down spans: %+v %+v; want %+v %+v", with.Boots, with.DownSpans, without.Boots, without.DownSpans)
	}
}

// A generation on a line that names an obsolete row or start is not the issue's run.
func TestALineNamingAnObsoleteRowsGenerationNumbersNoRun(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(1, "09:30:00", "todo")},
		`{"time":"2001-03-05T09:40:00Z","msg":"admission: finished a held start whose issue has moved past it","issue":"ACME-1","generation":7}`,
		`{"time":"2001-03-05T09:41:00Z","msg":"outbox catch-up finished without publishing: a newer catch-up supersedes it","issue":"ACME-1","generation":5}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 1 || entries[0].Generation != 1 || reentryUnread(w, "ACME-1", "disagree") {
		t.Fatalf("entries = %+v, unreadable = %+v; want the created run at generation 1", entries, w.Unreadable)
	}
}

// A same-status edit after a Dispatch exit is no transition: the exit's fence
// reaches the native leave line that applied it.
func TestASameStatusEditDoesNotFenceTheExitBeforeItsNativeLeave(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(1, "07:00:00", "todo") +
		reentryState(2, "07:30:00", "backlog") + reentryState(3, "07:31:00", "backlog") + reentryState(4, "08:00:00", "todo")},
		`{"time":"2001-03-05T07:45:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`)
	leaves := w.Issues["ACME-1"].Timeline.Leaves
	if len(leaves) != 1 || !leaves[0].At.Equal(mustAt(t, "2001-03-05T07:45:00Z")) {
		t.Fatalf("leaves = %+v; want only the native leave at 07:45", leaves)
	}
}

// A carried slot grant or phase stands at the reach: it is retained evidence
// that the daemon did not apply a later pre-reach Dispatch exit.
func TestCarriedStateAtTheReachKeepsAnEarlierExitUnapplied(t *testing.T) {
	t.Parallel()
	for name, carried := range map[string][2]string{
		"slot":  {slotCarryTestFile, slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T07:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)},
		"phase": {phaseCarryTestFile, phaseCarryRecord(`{"time":"2001-03-05T07:00:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			w := reentryFiles(t, map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "06:30:00", "todo") + reentryState(2, "07:30:00", "backlog"),
				carried[0]:                     jsonLines(carried[1]),
			})
			if got := w.Issues["ACME-1"].Timeline.Leaves; len(got) != 0 || !reentryUnread(w, "ACME-1", "contrary native activity") {
				t.Fatalf("leaves = %+v, unreadable = %+v; want the exit unapplied and refused", got, w.Unreadable)
			}
		})
	}
}

// A child created under a root's run keeps the root's number only where that
// run ends anchored; the key order of the two issues decides nothing.
func TestACreatedChildOfAnUnanchoredRunIsUnanchored(t *testing.T) {
	t.Parallel()
	for _, keys := range [][2]string{{"ACME-9", "ACME-1"}, {"ACME-1", "ACME-9"}} {
		root, child := keys[0], keys[1]
		t.Run(root+" root", func(t *testing.T) {
			w := reentryWindow(t, historicalReentryManifest(t), map[string]string{
				root: reentryEvent(root, 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`) +
					reentryEvent(root, 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`) +
					reentryEvent(root, 3, "08:00:00", "todo", "", reentryPerson, `["legion"]`),
				child: reentryEvent(child, 1, "08:10:00", "todo", root, reentryPerson, `[]`),
			})
			entries := w.Issues[child].Timeline.Entries
			encoded, err := json.Marshal(entries)
			if err != nil || len(entries) != 1 || entries[0].Generation != 0 || !strings.Contains(string(encoded), `"generationState":"unanchored"`) {
				t.Fatalf("child entries = %s (%v); want no number copied from an unanchored root run", encoded, err)
			}
		})
	}
}

// A hand-over counted from an unanchored run is unanchored, and so is every run
// counted after it.
func TestAMembershipMoveCountedFromAnUnanchoredRunIsUnanchored(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "06:50:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "09:02:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "09:05:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 4, "09:30:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 5, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	},
		`{"time":"2001-03-05T09:02:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
		`{"time":"2001-03-05T09:15:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`,
		`{"time":"2001-03-05T09:30:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	encoded, err := json.Marshal(entries)
	if err != nil || len(entries) != 3 || len(entries[1].Trees) != 1 || entries[1].Trees[0].Generation != 0 ||
		entries[1].Generation != 0 || entries[2].Generation != 0 || strings.Count(string(encoded), `"generationState":"unanchored"`) != 3 {
		t.Fatalf("entries = %s (%v); want the hand-over and the later run unanchored", encoded, err)
	}
}

// Inside the reach an architect's edit between two runs changes no generation.
func TestAnArchitectsEditBetweenTwoRunsKeepsTheCount(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(1, "09:30:00", "todo") +
		reentryEvent("ACME-1", 2, "09:50:00", "todo", "", `{"kind":"session","id":"architect-1"}`, `["legion","edited"]`) +
		reentryState(3, "10:10:00", "backlog") + reentryState(4, "10:30:00", "todo")},
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 2 || entries[1].Generation != 2 || reentryUnread(w, "ACME-1", "unanchored") {
		t.Fatalf("entries = %+v, unreadable = %+v; want the second run counted 2", entries, w.Unreadable)
	}
}

// After a set-back write, Dispatch shows the session's status: an edit at that
// status keeps it (dispatchIssue's keepStatus, v20.42.5 workflow/engine.go:420-422).
func TestAnEditAfterASetBackWriteAppliesNoLeave(t *testing.T) {
	t.Parallel()
	events := reentryState(1, "07:00:00", "todo") + reentryState(2, "07:10:00", "in_progress") +
		reentryEvent("ACME-1", 3, "07:20:00", "backlog", "", `{"kind":"session","id":"worker"}`, `["legion"]`) +
		reentryEvent("ACME-1", 4, "07:21:00", "backlog", "", reentryPerson, `["legion","edited"]`) +
		reentryEvent("ACME-1", 5, "07:22:00", "in_progress", "", reentryDaemon, `["legion"]`)
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": events})
	if got := w.Issues["ACME-1"].Timeline.Leaves; len(got) != 0 {
		t.Fatalf("an edit at the set-back status applied a leave: %+v", got)
	}
}

// A held root's retry before the reach opens no run under a read build when a carried physical
// phase of its run stands at the todo: a linger starts only in leave, whose line fences the carry.
// Without a read release, or without that evidence of the root's linger and done state, the
// input stays incomplete.
func TestAHeldRootRetryBeforeTheReachNeedsAReadReleaseAndACarriedPhaseOfItsRun(t *testing.T) {
	t.Parallel()
	events := reentryState(1, "07:00:00", "todo") + reentryState(2, "07:20:00", "in_progress") + reentryState(3, "08:00:00", "todo")
	phase := jsonLines(phaseCarryRecord(`{"time":"2001-03-05T07:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`))
	record := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["synthetic deployment record"]}]`)
	for _, row := range []struct {
		name    string
		opts    BuildOptions
		carried bool
		want    string
	}{
		{name: "a read release and a carried phase", opts: record, carried: true},
		{name: "no release record", carried: true, want: "release in force"},
		{name: "no evidence of the root's linger or done state", opts: record, want: "missing linger/done state of the root"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{RawLogFile: jsonLines(bootLine), RawEventsDir + "/ACME-1.jsonl": events}
			if row.carried {
				files[phaseCarryTestFile] = phase
			}
			m := shortWindow(t)
			m.Parts[0].Commit = reentryCommits[m.Parts[0].Release]
			w, err := Build(writeRawDir(t, m, files), row.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Issues["ACME-1"].Timeline.Entries; len(got) != 1 {
				t.Fatalf("the held retry opened a run: %+v", got)
			}
			refused := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Subject == "ACME-1" && strings.Contains(u.Kind, "reentry")
			})
			if row.want == "" && refused {
				t.Fatalf("unreadable = %+v; want the retry decided", w.Unreadable)
			}
			if row.want != "" && !reentryUnread(w, "ACME-1", row.want) {
				t.Fatalf("unreadable = %+v; want the input incomplete for %q", w.Unreadable, row.want)
			}
		})
	}
}

// A leave ends the unknown span of its run's undecided history, and an undecided re-entry after
// that leave starts an unknown span of its own: the issue is not settled as out from the leave on.
func TestAnUndecidedReentryAfterAnAppliedLeaveStartsItsOwnUnknownSpan(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{"ACME-1": reentryState(11, "07:00:00", "todo") +
		reentryState(12, "07:30:00", "backlog") +
		reentryEvent("ACME-1", 13, "08:00:00", "todo", "", `{"kind":"session","id":"worker"}`, `["legion"]`)})
	in := w.Issues["ACME-1"].Timeline
	if len(in.Leaves) != 1 || !in.Leaves[0].At.Equal(mustAt(t, "2001-03-05T07:30:00Z")) {
		t.Fatalf("leaves = %+v; want the Dispatch exit at 07:30", in.Leaves)
	}
	reentry := mustAt(t, "2001-03-05T08:00:00Z")
	if !slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowUnknown && span.Field == window.WorkflowReentryField &&
			!span.From.After(reentry) && (span.To.IsZero() || span.To.After(reentry))
	}) {
		t.Fatalf("workflow = %+v; want a re-entry span standing at 08:00 after the 07:30 leave", in.Workflow)
	}
}

// A hand-over counted from the trace's numbers is provisional: a native line of the issue's run
// after it numbers the move, with no disagreement.
func TestANativeLineAfterACountedHandOverNumbersIt(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 11, "09:20:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "09:30:00", "todo", "ACME-9", reentryPerson, `[]`),
	},
		`{"time":"2001-03-05T09:45:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`,
		reentryNumber("10:00:00", "ACME-1", "ACME-1", 3))
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 1 || len(entries[0].Trees) != 1 || entries[0].Trees[0].Generation != 3 ||
		entries[0].Trees[0].NativeLines != 1 || reentryUnread(w, "ACME-1", "disagree") {
		t.Fatalf("entries = %+v, unreadable = %+v; want the hand-over numbered 3 by its native line", entries, w.Unreadable)
	}
}

// A native move is held to the count it follows: a root created at generation 1 that joins a
// live tree is at generation 2 there (moveIntoTree, v20.42.5 workflow/adopt.go:255-276), so a
// line naming 6 on a continuous edge is an error, not a number.
func TestANativeMoveThatDisagreesWithTheCountItFollowsIsAnError(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, shortWindow(t), map[string]string{"ACME-1": reentryState(1, "09:30:00", "todo")},
		`{"time":"2001-03-05T10:00:00Z","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":6}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 1 || entries[0].Generation != 1 || len(entries[0].Trees) != 1 || entries[0].Trees[0].Generation != 0 ||
		entries[0].Trees[0].GenerationState != "error" || !reentryUnread(w, "ACME-1", "disagree") {
		t.Fatalf("entries = %+v, unreadable = %+v; want the native move an error against its count of 2", entries, w.Unreadable)
	}
}

// Backward counting crosses a plain tree move, which a phase or wait line names and which
// changes no generation.
func TestBackwardCountingCrossesAPlainTreeMove(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(11, "09:30:00", "todo") +
		reentryState(12, "10:10:00", "backlog") + reentryState(13, "10:30:00", "todo")},
		`{"time":"2001-03-05T09:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
		reentryNumber("10:40:00", "ACME-1", "ACME-1", 5))
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 2 || len(entries[0].Trees) != 1 || entries[0].Trees[0].Generation != 0 || entries[0].Trees[0].GenerationState != "" ||
		entries[0].Generation != 4 || entries[1].Generation != 5 {
		t.Fatalf("entries = %+v, unreadable = %+v; want generation 4 counted back across the plain move from 5", entries, w.Unreadable)
	}
}

// `workflow: a closed tree's member joined a live tree` is read only on the trace path: the
// collector's parse keeps nothing of it, and the trace records the member's native generation
// beside its tree move (Engine.AdoptMember, v20.42.5 workflow/adopt.go:341-342).
func TestAClosedTreesMemberLineIsReadOnlyOnTheTracePath(t *testing.T) {
	t.Parallel()
	line := `{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: a closed tree's member joined a live tree","issue":"ACME-1","tree":"ACME-9","from":"ACME-3","generation":2}`
	if parsed, err := ParseLogLine([]byte(line)); parsed != nil || err != nil {
		t.Fatalf("the collector's parse kept the line: %#v, %v", parsed, err)
	}
	w := reentryWindow(t, shortWindow(t), map[string]string{"ACME-1": reentryState(11, "09:30:00", "todo")}, line)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 1 || len(entries[0].Trees) != 1 || entries[0].Trees[0].Tree != "ACME-9" ||
		entries[0].Trees[0].Generation != 2 || entries[0].Trees[0].NativeLines != 1 {
		t.Fatalf("entries = %+v; want the member's native generation 2 beside its move into ACME-9", entries)
	}
}

// reentrySpanAt says whether the issue's timeline holds a re-entry span standing at clock.
func reentrySpanAt(t *testing.T, w window.Window, key, clock string) bool {
	t.Helper()
	at := mustAt(t, "2001-03-05T"+clock+"Z")
	return slices.ContainsFunc(w.Issues[key].Timeline.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowUnknown && span.Field == window.WorkflowReentryField &&
			!span.From.After(at) && (span.To.IsZero() || span.To.After(at))
	})
}

// A change of tree after a run's first native sighting of one may be an adoption whose line no
// collected log holds (AdoptMember, v20.42.5 workflow/adopt.go:264 and :341): the next run is
// not counted across it.
func TestALaterChangeOfTreeInsideARunBreaksTheCountForward(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(11, "09:30:00", "todo") +
		reentryState(12, "10:10:00", "backlog") + reentryState(13, "10:30:00", "todo")},
		reentryNumber("09:35:00", "ACME-1", "ACME-1", 4),
		`{"time":"2001-03-05T09:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 2 || entries[0].Generation != 4 || entries[1].Generation != 0 || entries[1].GenerationState != "unanchored" {
		t.Fatalf("entries = %+v; want the run after the later change of tree unanchored, not counted 5", entries)
	}
}

// The same break holds backward: a run whose tree changes after its first native sighting is
// not counted back from the next run's number.
func TestALaterChangeOfTreeInsideARunBreaksTheCountBackward(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(11, "09:30:00", "todo") +
		reentryState(12, "10:10:00", "backlog") + reentryState(13, "10:30:00", "todo")},
		`{"time":"2001-03-05T09:35:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T09:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
		reentryNumber("10:40:00", "ACME-1", "ACME-1", 5))
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 2 || entries[0].Generation != 0 || entries[0].GenerationState != "unanchored" || entries[1].Generation != 5 {
		t.Fatalf("entries = %+v; want the run with the later change of tree unanchored, not counted back to 4", entries)
	}
}

// A snapshot catch-up under a build whose boot listing records an unrecorded labelled todo child
// as a root of its own (B1) stays incomplete, while that build's event path applies an exit.
func TestASnapshotCatchUpUnderAnEarlyBuildStaysIncomplete(t *testing.T) {
	t.Parallel()
	opts := reentryOptions(t, `[
		{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T07:00:00Z","daemon":"running","builds":[{"commit":"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e"}],"evidence":["daemon before stop"]},
		{"from":"2001-03-05T07:00:00Z","to":"2001-03-05T08:30:00Z","daemon":"stopped","catchUp":"snapshot","builds":[],"evidence":["daemon down"]},
		{"from":"2001-03-05T08:30:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e"}],"evidence":["restart and its boot listing"]}]`)
	w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{"ACME-1": reentryState(1, "06:10:00", "todo") +
		reentryState(2, "06:30:00", "backlog") + reentryState(3, "07:30:00", "todo")})
	in := w.Issues["ACME-1"].Timeline
	if len(in.Leaves) != 1 || !in.Leaves[0].At.Equal(mustAt(t, "2001-03-05T06:30:00Z")) || len(in.Entries) != 1 {
		t.Fatalf("timeline = %+v; want the 06:30 exit applied under the build and no run from the snapshot", in)
	}
	if !reentryUnread(w, "ACME-1", "boot-listing") {
		t.Fatalf("unreadable = %+v; want the snapshot catch-up incomplete", w.Unreadable)
	}
}

// e614c109 has no LeaveUnslotted (six-builds S3): a held root's retry before the reach is still
// held to the carried-phase evidence, which is more incomplete than that build needs and never
// a wrong transition.
func TestAHeldRootRetryUnderABuildWithoutLeaveUnslottedIsIncompleteNotWrong(t *testing.T) {
	t.Parallel()
	opts := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"e614c109000b3bf0239611d341fa3a0d5175ced7"}],"evidence":["synthetic apply"]}]`)
	phase := jsonLines(phaseCarryRecord(`{"time":"2001-03-05T07:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`))
	for _, carried := range []bool{false, true} {
		t.Run(fmt.Sprintf("carried phase=%v", carried), func(t *testing.T) {
			t.Parallel()
			files := map[string]string{RawLogFile: jsonLines(bootLine), RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") +
				reentryState(2, "07:20:00", "in_progress") + reentryState(3, "08:00:00", "todo")}
			if carried {
				files[phaseCarryTestFile] = phase
			}
			w := reentryFilesWith(t, opts, files)
			if got := w.Issues["ACME-1"].Timeline.Entries; len(got) != 1 {
				t.Fatalf("the retry opened a run: %+v", got)
			}
			refused := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Subject == "ACME-1" && strings.Contains(u.Kind, "reentry")
			})
			if carried && refused || !carried && !reentryUnread(w, "ACME-1", "missing linger/done state of the root") {
				t.Fatalf("unreadable = %+v; want the retry decided with the carried phase and incomplete without it", w.Unreadable)
			}
		})
	}
}

// At a root's promotion, reenterStrandedChildren re-enters each recorded todo member of its tree
// that stands done (v20.42.5 admit/admit.go:2016 and :3388-3401, through ReenterChild's
// generation + 1). Inside the reach the promotion's `admission: slot taken` line shows it: the
// root's run began inside the reach and the line is its first grant in that run.
func TestARootsPromotionReentersItsStrandedChild(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "09:05:00", "todo", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-9", 2, "09:25:00", "backlog", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-9", 3, "09:40:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "09:10:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "09:20:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "09:30:00", "todo", "ACME-9", reentryPerson, `[]`),
	},
		`{"time":"2001-03-05T09:12:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`,
		`{"time":"2001-03-05T09:20:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
		`{"time":"2001-03-05T09:25:00Z","msg":"workflow: issue left the workflow","issue":"ACME-9","tree":"ACME-9","status":"backlog"}`,
		`{"time":"2001-03-05T09:25:01Z","msg":"admission: slot released","issue":"ACME-9","slots":0,"cap":4}`,
		`{"time":"2001-03-05T09:50:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 2 || !entries[1].At.Equal(mustAt(t, "2001-03-05T09:50:00Z")) || entries[1].Tree != "ACME-9" ||
		!entries[1].Reopen || entries[1].Source != "promotion" || entries[1].Generation != 2 || entries[1].GenerationState != "" {
		t.Fatalf("entries = %+v, unreadable = %+v; want the stranded child re-entered at 09:50 at generation 2", entries, w.Unreadable)
	}
}

// A promotion no saved line times (the root re-admitted before the reach) leaves a stranded
// member's state unknown from the readmission, and so does a later promotion line the reader
// cannot hold to the root's whole run.
func TestAPromotionThatCannotBeTimedLeavesAStrandedChildUnknown(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, historicalReentryManifest(t), map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-9", 3, "08:00:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "07:20:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "07:40:00", "todo", "ACME-9", reentryPerson, `[]`),
	}, `{"time":"2001-03-05T09:30:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`)
	if got := w.Issues["ACME-1"].Timeline.Entries; len(got) != 1 {
		t.Fatalf("entries = %+v; want no re-entry chosen", got)
	}
	for _, clock := range []string{"08:00:00", "09:30:00"} {
		if !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
			return u.Subject == "ACME-1" && strings.Contains(u.Reason, "reenterStrandedChildren") && strings.Contains(u.Detail, clock)
		}) {
			t.Errorf("unreadable = %+v; want the stranded child's state unknown at %s", w.Unreadable, clock)
		}
	}
	if !reentrySpanAt(t, w, "ACME-1", "09:30:00") {
		t.Errorf("workflow = %+v; want a re-entry span standing at the promotion", w.Issues["ACME-1"].Timeline.Workflow)
	}
}

// No read applySummary calls orphan (v20.42.5 admit/admit.go:1011-1133): a boot listing's
// labelled todo of a recorded child under a tree that is not live is only recorded.
func TestASnapshotOfALabelledTodoChildUnderAClosedTreeOnlyRecordsIt(t *testing.T) {
	t.Parallel()
	opts := reentryOptions(t, `[
		{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T07:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["daemon before stop"]},
		{"from":"2001-03-05T07:00:00Z","to":"2001-03-05T08:30:00Z","daemon":"stopped","catchUp":"snapshot","builds":[],"evidence":["daemon down"]},
		{"from":"2001-03-05T08:30:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["restart and its boot listing"]}]`)
	w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "06:10:00", "todo", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-9", 2, "06:30:00", "backlog", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "06:20:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "06:40:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "07:30:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	})
	in := w.Issues["ACME-1"].Timeline
	if len(in.Entries) != 1 || len(in.Handovers) != 0 {
		t.Fatalf("timeline = %+v; want the snapshot's todo recorded only, with no orphan run", in)
	}
}

// A root's todo the reader cannot decide may still re-admit the root, whose promotion then
// re-enters each stranded member of its tree: each such member's state is unknown from that
// observation, on every path that leaves the todo undecided.
func TestAnUndecidedRootTodoLeavesItsStrandedMembersUnknown(t *testing.T) {
	t.Parallel()
	whole := `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["synthetic deployment record"]}]`
	worker := `{"kind":"session","id":"worker"}`
	for _, row := range []struct {
		name, spans, rootExit, rootTodo string
	}{
		{name: "missing release in force", rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 3, "08:00:00", "todo", "", reentryPerson, `["legion"]`),
			spans: `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T07:50:00Z","daemon":"running","builds":[{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}],"evidence":["synthetic deployment record"]},` +
				`{"from":"2001-03-05T07:50:00Z","to":"2001-03-05T12:00:00Z","daemon":"unknown","builds":[],"evidence":["no record bounds this span"]}]`},
		{name: "missing label", spans: whole, rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 3, "08:00:00", "todo", "", reentryPerson, `null`)},
		{name: "a session's write", spans: whole, rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 3, "08:00:00", "todo", "", worker, `["legion"]`)},
		{name: "a daemon-authored todo", spans: whole, rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 3, "08:00:00", "todo", "", reentryDaemon, `["legion"]`)},
		{name: "an undecided exit before it", spans: whole, rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", worker, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 3, "08:00:00", "todo", "", reentryPerson, `["legion"]`)},
		{name: "missing actor", spans: whole, rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 3, "08:00:00", "todo", "", `{"kind":"user","id":""}`, `["legion"]`)},
		// The root re-enters at 07:45 and moves to in_progress; its todo over that active status,
		// with no carried phase, cannot tell whether it lingers.
		{name: "missing linger or done state", spans: whole,
			rootExit: reentryEvent("ACME-9", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`) +
				reentryEvent("ACME-9", 3, "07:45:00", "todo", "", reentryPerson, `["legion"]`) +
				reentryEvent("ACME-9", 4, "07:50:00", "in_progress", "", reentryPerson, `["legion"]`),
			rootTodo: reentryEvent("ACME-9", 5, "08:00:00", "todo", "", reentryPerson, `["legion"]`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := reentryWindowWithOptions(t, shortWindow(t), reentryOptions(t, row.spans), map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`) + row.rootExit + row.rootTodo,
				"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 2, "07:20:00", "backlog", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 3, "07:40:00", "todo", "ACME-9", reentryPerson, `[]`),
			})
			if !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Subject == "ACME-1" && strings.Contains(u.Reason, "reenterStrandedChildren") && strings.Contains(u.Detail, "08:00:00")
			}) || !reentrySpanAt(t, w, "ACME-1", "08:00:00") {
				t.Fatalf("unreadable = %+v, workflow = %+v; want the stranded member's state unknown from the root's 08:00 todo",
					w.Unreadable, w.Issues["ACME-1"].Timeline.Workflow)
			}
		})
	}
}

// A slot taken by a root whose run stands at the reach, here from a phase carried to it, may be
// an answered root's resume rather than its promotion: it re-enters no member.
func TestASlotTakenByARootStandingAtTheReachReentersNoMember(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{
		"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-1", 2, "09:20:00", "backlog", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-1", 3, "09:30:00", "todo", "", reentryPerson, `[]`),
	},
		`{"time":"2001-03-05T09:01:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T09:05:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T09:20:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
		`{"time":"2001-03-05T09:50:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`)
	if entries := w.Issues["ACME-1"].Timeline.Entries; len(entries) != 1 {
		t.Fatalf("entries = %+v; want no re-entry at a grant the reader cannot hold to the root's run", entries)
	}
}

// A root that was already running can get an entry inside the reach from its first phase line
// (moved, on an unplaced "moved out of ..." line). A promotion comes before every phase move of
// its run, so a slot taken after such a move is no promotion: it re-enters no member.
func TestASlotTakenAfterTheRootsPhaseMoveReentersNoMember(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "09:10:00", "in_progress", "", reentryPerson, `["legion"]`),
		"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-1", 2, "09:20:00", "backlog", "", reentryPerson, `["legion"]`) +
			reentryEvent("ACME-1", 3, "09:30:00", "todo", "", reentryPerson, `[]`),
	},
		`{"time":"2001-03-05T09:12:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T09:15:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T09:20:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
		`{"time":"2001-03-05T09:50:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`)
	if root := w.Issues["ACME-9"].Timeline.Entries; len(root) != 1 || !root[0].At.Equal(mustAt(t, "2001-03-05T09:10:00Z")) {
		t.Fatalf("root entries = %+v; want the entry at its first Dispatch event inside the reach", root)
	}
	if entries := w.Issues["ACME-1"].Timeline.Entries; len(entries) != 1 {
		t.Fatalf("entries = %+v; want no re-entry at a grant after the root's phase move", entries)
	}
}
