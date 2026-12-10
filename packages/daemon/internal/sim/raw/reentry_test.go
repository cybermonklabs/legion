package raw

import (
	"cmp"
	"crypto/sha256"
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

// Candidate builds that agree on each re-entry question read the transition, and the window counts
// each such reading once (window.Window.AgreedReadings). a4afc224 and 9689e2c5 both record the tree
// an orphan left (noFormerTreeAt) and read ACME-9's liveness at ACME-1's labelled todo at 08:00
// from its slot lines:
//   - with ACME-9's slot released at 07:20 both find it not live, so ACME-1 re-enters as its own
//     root; the five readings they agree on are that liveness, that record, ACME-9's liveness at
//     ACME-1's first record at 07:00 (storedTreeLiveAt), and two slot questions: ACME-9's slot in
//     planning at 07:10 and ACME-1's in admitted at 08:00;
//   - with ACME-9 still holding its slot both find it live, so ACME-1 re-enters under it; the three
//     readings they agree on are that record, which no hand-over mark reads here, that liveness, and
//     ACME-1's slot in admitted at 08:00.
func TestCandidateBuildsThatAgreeReadTheTransitionAndCountIt(t *testing.T) {
	t.Parallel()
	released := `{"time":"2001-03-05T07:20:00Z","msg":"admission: slot released","issue":"ACME-9","slots":0,"cap":4}`
	for _, row := range []struct {
		name   string
		lines  []string
		tree   string
		agreed int
	}{
		{name: "a tree that is not live", lines: []string{released}, tree: "ACME-1", agreed: 5},
		{name: "a tree that is live", tree: "ACME-9", agreed: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:00:00Z","daemon":"running","builds":[{"commit":"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf"},{"commit":"9689e2c547a23abe6d5794ef46c7630a639e5db8"}],"evidence":["synthetic rolling-image uncertainty"]}]`)
			w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 2, "07:30:00", "in_progress", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 3, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
			}, append([]string{
				`{"time":"2001-03-05T06:45:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`,
				`{"time":"2001-03-05T07:10:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			}, row.lines...)...)
			in := w.Issues["ACME-1"].Timeline
			refused := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Subject == "ACME-1" && (strings.Contains(u.Reason, "candidate builds disagree") || strings.Contains(u.Reason, "orphan former tree incomplete"))
			})
			if len(in.Entries) != 2 || in.Entries[1].Tree != row.tree || refused || w.AgreedReadings != row.agreed {
				t.Fatalf("entries = %+v, agreed readings = %d, unreadable = %+v; want ACME-1 re-entered under %s at 08:00 and %d readings agreed",
					in.Entries, w.AgreedReadings, w.Unreadable, row.tree, row.agreed)
			}
		})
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

// lingerClosed is the close line of ACME-1's linger at generation 1 at clock.
func lingerClosed(clock string) string {
	return `{"time":"2001-03-05T` + clock + `Z","msg":"workflow: linger closed the tree","tree":"ACME-1","generation":1,"issues":1}`
}

// A linger whose `workflow: tree lingers` line falls before the reach still bounds the run its
// close names. The close writes its line only while that generation lingers (lingerExpired,
// v22.14.1 workflow/linger.go:449-480), and only leave begins a linger (:70-100, :216, :307-333):
// the linger stands from the run's applied exit, else from the reach at the latest, and from the
// reach too where an undecided transition follows that exit. The unknown span ends there; the
// slot a pass gives back and the pod and claims the close-down releases and suspends during the
// linger stay, and a later todo re-admits the root, which stands done (record.Issue.Readmittable).
func TestALingerCloseBoundsTheRunItClosesWhenItsLingerOpenedBeforeTheReach(t *testing.T) {
	t.Parallel()
	start := reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress")
	for _, row := range []struct {
		name, events, from string
		// span is where the unknown history before the reach starts, "" for none.
		span string
		// slot carries the root's grant to the reach and gives it back at 09:05. It goes with
		// the undecided todo only: carried and in-reach slot lines are native activity against
		// an earlier Dispatch exit (beforeReach).
		slot bool
	}{
		{name: "with no exit the record applied", events: start + reentryState(3, "08:00:00", "todo") + reentryState(4, "10:30:00", "todo"),
			from: "09:00:00", span: "08:00:00", slot: true},
		{name: "after an applied exit", events: start + reentryState(3, "08:00:00", "done") + reentryState(4, "10:30:00", "todo"),
			from: "08:00:00"},
		{name: "after an applied exit and an undecided todo", events: start + reentryState(3, "08:00:00", "done") +
			reentryEvent("ACME-1", 4, "08:30:00", "todo", "", `{"kind":"session","id":"worker"}`, `["legion"]`) + reentryState(5, "10:30:00", "todo"),
			from: "09:00:00", span: "08:30:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lines := []string{bootLine, lingerClosed("10:00:00")}
			files := map[string]string{RawEventsDir + "/ACME-1.jsonl": row.events}
			if row.slot {
				lines = slices.Insert(lines, 1, `{"time":"2001-03-05T09:05:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
					`{"time":"2001-03-05T09:06:00Z","msg":"outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake","issue":"ACME-1","tree":"ACME-1","generation":1,"bundle":0}`,
					`{"time":"2001-03-05T09:07:00Z","msg":"supervise: suspended","claim":"legion-acme-acme-1-architect","by":"the daemon","reason":"the tree of ACME-1 lingers"}`)
				files[slotCarryTestFile] = jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T07:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`))
			}
			files[RawLogFile] = jsonLines(lines...)
			w := reentryFiles(t, files)
			in := w.Issues["ACME-1"].Timeline
			want := []window.Linger{{At: mustAt(t, "2001-03-05T"+row.from+"Z"), Closed: mustAt(t, "2001-03-05T10:00:00Z")}}
			if !slices.Equal(in.Lingers, want) || slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == "unplaced-linger" }) {
				t.Fatalf("lingers = %+v, unreadable = %+v; want %+v read from the close", in.Lingers, w.Unreadable, want)
			}
			requireReentry(t, w, "ACME-1", "10:30:00")
			if row.slot && (len(in.Slots) != 1 || !in.Slots[0].End.Equal(mustAt(t, "2001-03-05T09:05:00Z"))) {
				t.Fatalf("slots = %+v; want the carried slot kept, given back at 09:05 during the linger", in.Slots)
			}
			bounded := row.span != "" && slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
				return span.Field == window.WorkflowReentryField && span.From.Equal(mustAt(t, "2001-03-05T"+row.span+"Z")) &&
					span.To.Equal(mustAt(t, "2001-03-05T09:00:00Z"))
			})
			if bounded != (row.span != "") || slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool { return span.To.IsZero() }) {
				t.Fatalf("workflow = %+v; want only the undecided history before the reach unknown, from %q", in.Workflow, row.span)
			}
		})
	}
}

// Retained activity that a lingering tree cannot show refutes a linger standing at the reach:
// beginLinger sets the root's phase to done and suspends every claim of the tree, root included
// (v22.14.1 workflow/linger.go:313-327), so any native line of the root inside the reach before
// the close does, but for those the close-down itself writes. A carried phase of the run
// excludes a linger before the reach (lingerExcluded). The close then stays unplaced and bounds
// nothing.
func TestActivityALingeringTreeCannotShowKeepsAnUnplacedLingerClose(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		line  string
		phase bool
	}{
		{name: "a phase move inside the reach", line: `{"time":"2001-03-05T09:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`},
		{name: "a slot taken inside the reach", line: `{"time":"2001-03-05T09:30:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`},
		{name: "a turn started inside the reach", line: `{"time":"2001-03-05T09:30:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`},
		{name: "a gate registration inside the reach", line: `{"time":"2001-03-05T09:30:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`},
		{name: "a pod start inside the reach", line: `{"time":"2001-03-05T09:30:00Z","msg":"supervise: started a role's process in its issue pod","claim":"legion-acme-acme-1-architect","generation":1,"pod":"legion-acme-acme-1"}`},
		{name: "a carried phase of the run", phase: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lines := []string{bootLine}
			if row.line != "" {
				lines = append(lines, row.line)
			}
			files := map[string]string{
				RawLogFile:                     jsonLines(append(lines, lingerClosed("10:00:00"))...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress"),
			}
			if row.phase {
				files[phaseCarryTestFile] = jsonLines(phaseCarryRecord(`{"time":"2001-03-05T07:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`))
			}
			w := reentryFiles(t, files)
			if got := w.Issues["ACME-1"].Timeline.Lingers; len(got) != 0 || !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == "unplaced-linger" && u.Subject == "ACME-1"
			}) {
				t.Fatalf("lingers = %+v, unreadable = %+v; want the close unplaced against contrary activity", got, w.Unreadable)
			}
		})
	}
}

// A done root's leave opens its production check while its tree lingers, and the close waits
// for that check (v22.14.1 workflow/linger.go:91-100, :449-462; workflow/check.go:60-123).
// Its check lines refute neither the done exit nor the linger. The build chooses the claim role:
// tester in v19.49.1 onward (check.go:111, config/stage3.go:280-292), implementer at a4afc224
// (check.go:107). Another role's turn still refutes both.
func TestAMergedRootsProductionCheckKeepsItsLingerBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, commit, role, extra string
		bound                     bool
	}{
		{name: "a check look inside the reach", commit: reentryCommits["legion-v20.42.5"], role: "tester", bound: true},
		{name: "a4afc224 uses implementer", commit: "a4afc2242b0c126fe578487d9f277bc9fdf4b7cf", role: "implementer", bound: true},
		{name: "a4afc224 tester is not its check", commit: "a4afc2242b0c126fe578487d9f277bc9fdf4b7cf", role: "tester"},
		{name: "a build with no production check", commit: "e614c109000b3bf0239611d341fa3a0d5175ced7", role: "tester"},
		{name: "another role's turn beside it", commit: reentryCommits["legion-v20.42.5"], role: "tester",
			extra: `{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			check := []string{
				`{"time":"2001-03-05T09:10:00Z","msg":"workflow: production check look started","issue":"ACME-1","mergeCommit":"abc","look":1,"role":"tester","cause":"merge","detail":"abc","last":false}`,
				`{"time":"2001-03-05T09:11:00Z","msg":"supervise: launched","claim":"legion-acme-acme-1-tester","generation":1,"incarnation":"00000000-0000-4000-8000-000000000001/1","resumed":true}`,
				`{"time":"2001-03-05T09:12:00Z","msg":"supervise: started a role's process in its issue pod","claim":"legion-acme-acme-1-tester","generation":1,"pod":"legion-acme-acme-1"}`,
				`{"time":"2001-03-05T09:13:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":1}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-tester","generation":1}`,
				`{"time":"2001-03-05T09:30:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
			}
			for i := range check {
				check[i] = strings.ReplaceAll(check[i], "tester", row.role)
			}
			lines := append([]string{bootLine}, check...)
			if row.extra != "" {
				lines = append(lines, row.extra)
			}
			m := shortWindow(t)
			m.Parts[0].Commit, m.Parts[0].Release, m.Parts[0].Rule = row.commit, "read-build", "read-build"
			opts := reentryOptions(t, fmt.Sprintf(`[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":%q}],"evidence":["synthetic deployment record"]}]`, row.commit))
			w, err := Build(writeRawDir(t, m, map[string]string{
				RawLogFile: jsonLines(append(lines, lingerClosed("10:00:00"))...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") +
					reentryState(3, "08:00:00", "done"),
			}), opts)
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			unplaced := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == "unplaced-linger" && u.Subject == "ACME-1" })
			want := []window.Linger{{At: mustAt(t, "2001-03-05T08:00:00Z"), Closed: mustAt(t, "2001-03-05T10:00:00Z")}}
			if row.bound && (!slices.Equal(in.Lingers, want) || unplaced || len(in.Leaves) != 1 ||
				!in.Leaves[0].At.Equal(want[0].At) || in.Leaves[0].Status != "done" || in.Leaves[0].Source != "dispatch") {
				t.Fatalf("timeline = %+v, unreadable = %+v; want the done exit and its check's linger from 08:00: %+v", in, w.Unreadable, want)
			}
			if !row.bound && (len(in.Lingers) != 0 || !unplaced || len(in.Leaves) != 0) {
				t.Fatalf("timeline = %+v, unreadable = %+v; want activity outside the build's check role to refute the exit and linger", in, w.Unreadable)
			}
		})
	}
}

// orphanFixture builds ACME-2, a child filed under ACME-9 before the reach, whose native leave at
// 09:30:05 names the tree the daemon recorded it in (ACME-5, which no Dispatch parent gives), then
// the given Dispatch events and lines.
func orphanFixture(t *testing.T, events string, lines ...string) window.Window {
	t.Helper()
	return reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-8": reentryEvent("ACME-8", 1, "07:05:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-2": reentryEvent("ACME-2", 1, "07:10:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-2", 2, "09:30:00", "backlog", "ACME-9", reentryPerson, `[]`) + events,
	}, append([]string{`{"time":"2001-03-05T09:30:05Z","msg":"workflow: issue left the workflow","issue":"ACME-2","tree":"ACME-5","status":"backlog"}`}, lines...)...)
}

// orphanUnplaced says whether ACME-2's orphan is incomplete input of the kind a run refuses
// (sim's admissionInputError).
func orphanUnplaced(w window.Window) bool {
	return slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
		return u.Kind == window.UnplacedQueuedRootInput && u.Subject == "ACME-2"
	})
}

// The leave line names the record's tree at its instant (leave, v22.14.1 workflow/linger.go:70-71,
// with the record dispatchIssue read, workflow/engine.go:326, :455). Only readmit and adoption
// change that tree before the orphan reads it (admit/admit.go:1226-1242, :1318, :1336-1342;
// workflow/adopt.go:255-277), so the orphan's hand-over comes from that tree, whatever tree the
// Dispatch parents gave either run. The leave says nothing of the run before it: that run keeps
// the tree its entry has.
func TestAnOrphanTakesItsFormerTreeFromTheNativeLeaveAtItsInstant(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, parent string }{
		{name: "a leave naming a tree no parent gives", parent: "ACME-9"},
		{name: "parents that conflict with the leave and with each other", parent: "ACME-8"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := orphanFixture(t, reentryEvent("ACME-2", 3, "09:40:00", "todo", row.parent, reentryPerson, `["legion"]`),
				`{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-2","parent":"`+row.parent+`"}`)
			in := w.Issues["ACME-2"].Timeline
			want := []handoverProjection{{At: mustAt(t, "2001-03-05T09:40:05Z"), From: "ACME-5"}}
			if got := projectHandovers(t, in); !reflect.DeepEqual(got, want) || orphanUnplaced(w) {
				t.Fatalf("handovers = %+v, unreadable = %+v; want the hand-over from the leave's tree %+v", got, w.Unreadable, want)
			}
			if len(in.Entries) != 2 || in.Entries[0].Tree != "ACME-9" || len(in.Entries[0].Trees) != 0 || in.Entries[1].TreeAt(w.From) != "ACME-2" {
				t.Fatalf("entries = %+v; want the earlier run's tree untouched and the orphan a root of its own", in.Entries)
			}
		})
	}
}

// A native leave stands only for the run it ended, as the orphan's former tree: where the reader
// cannot hold the leave to the run directly before the entry the orphan's own handing-over
// observation opened, with no membership move since, the former tree is unknown and the input
// stays incomplete. An adoption after the leave moves the record (moveIntoTree, v22.14.1
// workflow/adopt.go:274), so the orphan leaves the tree it joined.
func TestANativeLeaveResolvesNoOrphanOutsideTheRunItEnded(t *testing.T) {
	t.Parallel()
	noLabels := `{"id":3,"seq":3,"issue_key":"ACME-2","project":"ACME","type":"issue.updated","actor":` + reentryPerson +
		`,"created_at":"2001-03-05T09:40:00Z","payload":{"status":"todo","parent":"ACME-9","changed":["status"]}}` + "\n"
	orphan := func(clock string) string {
		return `{"time":"2001-03-05T` + clock + `Z","msg":"admission orphan","issue":"ACME-2","parent":"ACME-9"}`
	}
	for _, row := range []struct {
		name   string
		events string
		lines  []string
		from   string
	}{
		{name: "a re-entry between the leave and the orphan", events: reentryEvent("ACME-2", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-2", 4, "10:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`), lines: []string{orphan("10:00:05")}},
		{name: "a handing-over observation without its labels", events: noLabels, lines: []string{orphan("09:40:05")}},
		{name: "an adoption after the leave", events: reentryEvent("ACME-2", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
			lines: []string{`{"time":"2001-03-05T09:35:00Z","msg":"workflow: a closed tree's member joined a live tree","issue":"ACME-2","tree":"ACME-7","from":"ACME-5","generation":3}`,
				orphan("09:40:05")}, from: "ACME-7"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := orphanFixture(t, row.events, row.lines...)
			got := projectHandovers(t, w.Issues["ACME-2"].Timeline)
			if row.from == "" && (len(got) != 0 || !orphanUnplaced(w)) {
				t.Fatalf("handovers = %+v, unreadable = %+v; want the former tree unknown and the input incomplete", got, w.Unreadable)
			}
			if row.from != "" && (len(got) != 1 || got[0].From != row.from || orphanUnplaced(w)) {
				t.Fatalf("handovers = %+v, unreadable = %+v; want the hand-over from %s", got, w.Unreadable, row.from)
			}
		})
	}
}

// An unchanged edit after the observation that handed the issue over, a todo with the label after
// one, hands nothing over: orphan reads a stored todo already handed over as no change (v22.14.1
// admit/admit.go:1227). The orphan still takes its former tree from the leave.
func TestAnUnchangedEditAfterTheHandingOverKeepsTheLeavesFormerTree(t *testing.T) {
	t.Parallel()
	w := orphanFixture(t, reentryEvent("ACME-2", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`)+
		reentryEvent("ACME-2", 4, "09:40:02", "todo", "ACME-9", reentryPerson, `["legion","edited"]`),
		`{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-2","parent":"ACME-9"}`)
	want := []handoverProjection{{At: mustAt(t, "2001-03-05T09:40:05Z"), From: "ACME-5"}}
	if got := projectHandovers(t, w.Issues["ACME-2"].Timeline); !reflect.DeepEqual(got, want) || orphanUnplaced(w) {
		t.Fatalf("handovers = %+v, unreadable = %+v; want the hand-over from the leave's tree %+v", got, w.Unreadable, want)
	}
}

// A native leave naming a tree other than the one its run was sighted in before may follow an
// adoption whose line no collected log holds, which raises the generation (AdoptMember, v22.14.1
// workflow/adopt.go:264 and :341-342): the next run is not counted across it. The leave's tree
// stays apart from the run's trees.
func TestALeaveNamingAnotherTreeAfterASightingBreaksTheCount(t *testing.T) {
	t.Parallel()
	w := reentryWindowWithOptions(t, shortWindow(t), BuildOptions{}, map[string]string{"ACME-1": reentryState(11, "09:30:00", "todo") +
		reentryState(12, "10:10:00", "backlog") + reentryState(13, "10:30:00", "todo")},
		reentryNumber("09:35:00", "ACME-1", "ACME-1", 4),
		`{"time":"2001-03-05T10:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`)
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 2 || entries[0].Generation != 4 || len(entries[0].Trees) != 0 || entries[1].Generation != 0 ||
		entries[1].GenerationState != "unanchored" {
		t.Fatalf("entries = %+v; want the run after the leave's other tree unanchored, not counted 5", entries)
	}
}

// The six early builds' readmit records no tree the issue left, since their record.Issue has no
// HandedOverFrom (e614c109, 59214edf and 7d025708 admit/admit.go:617-690; 3bab1a8a, 356d642d and
// 8298fc71 :620-693), unlike every later read build's (v20.42.5 :1333, v22.14.1 :1341). A pre-reach
// orphan under one leaves no hand-over mark. Candidates that differ on whether readmit records the
// tree the orphan left (noFormerTreeAt) decide the orphan on the stored tree and the entry's tree:
// where those are the same tree, both open the same run and only the mark is incomplete, as for
// 3bab1a8a with a4afc224 and for 8298fc71 with 571f729b, both in force for 34 seconds on 2026-10-29;
// where ACME-1 was recorded as its own root while its entry's tree is ACME-9, the re-entry is
// incomplete. Under a live tree both open the child's run under it, and no mark is read.
func TestAPreReachOrphanUnderAnEarlyBuildLeavesNoHandOverMark(t *testing.T) {
	t.Parallel()
	const (
		early, later = `{"commit":"e614c109000b3bf0239611d341fa3a0d5175ced7"}`, `{"commit":"958173da0ea4cd03290a1964edf9eb92e6685200"}`
		mixed        = `{"commit":"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e"},{"commit":"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf"}`
		closed       = `{"time":"2001-03-05T07:30:00Z","msg":"workflow: linger closed the tree","tree":"ACME-9","generation":1,"issues":2}`
	)
	recorded := reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`)
	returned := reentryEvent("ACME-1", 2, "07:30:00", "in_progress", "ACME-9", reentryPerson, `[]`) +
		reentryEvent("ACME-1", 3, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`)
	for _, row := range []struct {
		name, builds, child, tree, refused string
		lines                              []string
		mark, markUnread                   bool
	}{
		{name: "an early build", builds: early, lines: []string{closed}, tree: "ACME-1"},
		{name: "a later build", builds: later, lines: []string{closed}, tree: "ACME-1", mark: true},
		{name: "candidates that disagree", builds: mixed, lines: []string{closed}, tree: "ACME-1", markUnread: true},
		{name: "the two builds of 2026-10-29 that disagree", lines: []string{closed}, tree: "ACME-1", markUnread: true,
			builds: `{"commit":"8298fc7103233dade49e90a1a2ecc1ac920be64f"},{"commit":"571f729be5e11f625281fa8a9e076f29adfb855c"}`},
		{name: "candidates that disagree where the stored tree is not the entry's", builds: mixed,
			child: reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`) + returned,
			lines: []string{
				`{"time":"2001-03-05T06:40:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`,
				`{"time":"2001-03-05T06:45:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
				`{"time":"2001-03-05T06:50:00Z","msg":"admission: slot released","issue":"ACME-9","slots":0,"cap":4}`,
				closed},
			refused: "orphan former tree incomplete: candidate builds disagree on whether readmit records no former tree of ACME-1: " +
				"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e, a4afc2242b0c126fe578487d9f277bc9fdf4b7cf, and the stored tree ACME-1 is not the entry's tree ACME-9"},
		{name: "candidates that disagree where the stored tree is unproved", builds: mixed,
			lines: []string{
				`{"time":"2001-03-05T06:45:00Z","msg":"workflow: phase changed","issue":"ACME-9","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
				closed},
			refused: "orphan former tree incomplete: candidate builds disagree on whether readmit records no former tree of ACME-1: " +
				"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e, a4afc2242b0c126fe578487d9f277bc9fdf4b7cf, and the stored tree is unproved: " +
				"missing tree liveness at the child record of ACME-1"},
		{name: "candidates that disagree under a live tree", builds: mixed, child: recorded + returned, tree: "ACME-9"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			child := row.child
			if child == "" {
				child = recorded + reentryEvent("ACME-1", 2, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`)
			}
			opts := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[`+row.builds+`],"evidence":["synthetic deployment record"]}]`)
			w := reentryWindowWithOptions(t, historicalReentryManifest(t), opts, map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-1": child,
			}, row.lines...)
			entries, got := w.Issues["ACME-1"].Timeline.Entries, projectHandovers(t, w.Issues["ACME-1"].Timeline)
			if row.refused != "" {
				if len(entries) != 1 || len(got) != 0 || !reentryUnread(w, "ACME-1", row.refused) {
					t.Fatalf("entries = %+v, handovers = %+v, unreadable = %+v; want the re-entry at 08:00 incomplete: %s",
						entries, got, w.Unreadable, row.refused)
				}
				return
			}
			requireReentry(t, w, "ACME-1", "08:00:00")
			marked := len(got) == 1 && got[0].From == "ACME-9"
			if entries[len(entries)-1].Tree != row.tree || marked != row.mark || len(got) > 1 ||
				reentryUnread(w, "ACME-1", "candidate builds disagree on the hand-over mark") != row.markUnread ||
				reentryUnread(w, "ACME-1", "orphan former tree incomplete") {
				t.Fatalf("entries = %+v, handovers = %+v, unreadable = %+v; want a run under %s, a mark %t and an incomplete mark %t",
					entries, got, w.Unreadable, row.tree, row.mark, row.markUnread)
			}
		})
	}
}

// The parent was recorded under ACME-9, and so was its child. The parent's later Dispatch
// reparent changes neither stored tree (v22.14.1 engine.go:637-649,671,785; admit.go:1262-1287).
func storedOrphanFixture(t *testing.T, release, between string, lines ...string) window.Window {
	t.Helper()
	m := shortWindow(t)
	m.Parts[0].Release, m.Parts[0].Rule = release, release
	return reentryWindow(t, m, map[string]string{
		"ACME-9": reentryEvent("ACME-9", 1, "09:01:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-8": reentryEvent("ACME-8", 1, "09:02:00", "todo", "", reentryPerson, `["legion"]`),
		"ACME-3": reentryEvent("ACME-3", 1, "09:03:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-3", 2, "09:06:00", "todo", "ACME-8", reentryPerson, `[]`),
		"ACME-1": reentryEvent("ACME-1", 1, "09:05:00", "todo", "ACME-3", reentryPerson, `[]`) + between +
			reentryEvent("ACME-1", 3, "09:40:00", "todo", "ACME-8", reentryPerson, `["legion"]`),
	}, append(lines, `{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-1","parent":"ACME-8"}`)...)
}

func requireHandoverSource(t *testing.T, w window.Window, key, tree, source string) {
	t.Helper()
	encoded, err := json.Marshal(w.Issues[key].Timeline.Handovers)
	if err != nil {
		t.Fatal(err)
	}
	var got []struct{ From, Source string }
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].From != tree || got[0].Source != source {
		t.Fatalf("handovers = %s; want former tree %s from %s", encoded, tree, source)
	}
}

func TestAnOrphanUsesItsStoredTreeNotItsLaterDispatchParent(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"legion-v19.49.1", "legion-v19.57.3", "legion-v20.25.1", "legion-v20.42.5", "legion-v22.14.1", "legion-v22.16.2"} {
		t.Run(release, func(t *testing.T) {
			// A same-tree edit is not an adoption or readmission candidate.
			w := storedOrphanFixture(t, release, reentryEvent("ACME-1", 2, "09:15:00", "todo", "ACME-3", reentryPerson, `[]`))
			requireHandoverSource(t, w, "ACME-1", "ACME-9", "stored-tree")
			in := w.Issues["ACME-1"].Timeline
			if len(in.Entries) != 1 || in.Entries[0].Tree != "ACME-9" || in.Entries[0].TreeAt(w.From) != "ACME-1" {
				t.Fatalf("entries = %+v; want the stored tree until the orphan, not a fabricated fresh admission", in.Entries)
			}
			path := filepath.Join(t.TempDir(), "window.json.gz")
			sum, _, err := window.Write(path, w)
			if err != nil {
				t.Fatal(err)
			}
			decoded, _, err := window.Read(path, sum)
			if err != nil {
				t.Fatal(err)
			}
			requireHandoverSource(t, decoded, "ACME-1", "ACME-9", "stored-tree")
		})
	}
}

func TestAnUnresolvedAdoptionCandidateMakesTheOrphansFormerTreeIncomplete(t *testing.T) {
	t.Parallel()
	w := storedOrphanFixture(t, "legion-v22.14.1",
		reentryEvent("ACME-1", 2, "09:15:00", "todo", "ACME-8", reentryPerson, `[]`),
		`{"time":"2001-03-05T09:10:00Z","msg":"workflow: issue left the workflow","issue":"ACME-9","tree":"ACME-9","status":"done"}`,
		`{"time":"2001-03-05T09:11:00Z","msg":"workflow: linger closed the tree","tree":"ACME-9","generation":1,"issues":3}`)
	if len(w.Issues["ACME-1"].Timeline.Handovers) != 0 || !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
		return u.Kind == window.UnplacedQueuedRootInput && u.Subject == "ACME-1" &&
			strings.Contains(u.Reason, "orphan former tree incomplete") && strings.Contains(u.Reason, "adoption")
	}) {
		t.Fatalf("timeline = %+v, unreadable = %+v; want the unresolved adoption reported, not a parent-derived former tree",
			w.Issues["ACME-1"].Timeline, w.Unreadable)
	}
}

func TestANativeMembershipOverridesTheOrphansStoredTree(t *testing.T) {
	t.Parallel()
	w := storedOrphanFixture(t, "legion-v22.14.1",
		reentryEvent("ACME-1", 2, "09:15:00", "todo", "ACME-8", reentryPerson, `[]`),
		`{"time":"2001-03-05T09:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-7","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`)
	requireHandoverSource(t, w, "ACME-1", "ACME-7", "native-line")
}

func TestAnOrphansNativeLeaveSourceIsVisible(t *testing.T) {
	t.Parallel()
	w := orphanFixture(t, reentryEvent("ACME-2", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
		`{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-2","parent":"ACME-9"}`)
	requireHandoverSource(t, w, "ACME-2", "ACME-5", "native-leave")
}

// A gap before the inferred original record may hide an earlier recording. A gap immediately
// before the orphan may hide a readmission or adoption. Neither proves the stored-tree fallback.
func TestAMissingObservationKeepsTheOrphansStoredTreeIncomplete(t *testing.T) {
	t.Parallel()
	for name, events := range map[string]string{
		"before the original record": reentryEvent("ACME-1", 1, "09:03:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "09:05:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 4, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
		"immediately before the orphan": reentryEvent("ACME-1", 1, "09:05:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	} {
		t.Run(name, func(t *testing.T) {
			w := reentryWindow(t, shortWindow(t), map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "09:01:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-1": events,
			}, `{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`)
			if len(w.Issues["ACME-1"].Timeline.Handovers) != 0 || !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == window.UnplacedQueuedRootInput && u.Subject == "ACME-1" && strings.Contains(u.Reason, "missing observation sequence")
			}) {
				t.Fatalf("timeline = %+v, unreadable = %+v; want the missing stored-tree sequence reported",
					w.Issues["ACME-1"].Timeline, w.Unreadable)
			}
		})
	}
}

// An earlier todo the daemon may have recorded as a child under a live tree (v22.14.1
// workflow/engine.go:633-650) leaves the orphan's first-observation reading open: the native
// orphan line is a readmission of that record or a fresh root's (admit/admit.go:955-985). With
// no reader entry for that todo, the input stays incomplete rather than reading a fresh root.
func TestAnEarlierUnenteredTodoKeepsAFreshOrphanRootIncomplete(t *testing.T) {
	t.Parallel()
	w := reentryWindow(t, shortWindow(t), map[string]string{
		"ACME-1": reentryEvent("ACME-1", 1, "09:10:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "09:20:00", "backlog", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	}, `{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`)
	if len(w.Issues["ACME-1"].Timeline.Handovers) != 0 || !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
		return u.Kind == window.UnplacedQueuedRootInput && u.Subject == "ACME-1" &&
			strings.HasPrefix(u.Reason, "orphan former tree incomplete") && strings.Contains(u.Reason, "earlier child recording")
	}) {
		t.Fatalf("timeline = %+v, unreadable = %+v; want the earlier todo to leave the orphan incomplete, not a fresh root",
			w.Issues["ACME-1"].Timeline, w.Unreadable)
	}
}

// A pre-reach orphan's hand-over mark takes the tree the release stored for the child
// (storedTree), with its source, never the reader's Dispatch-inferred entry tree. A re-parent
// between the record and the orphan is an adoption candidate (v22.14.1 workflow/adopt.go:255-277,
// admit/adopt.go:160-245), which leaves the orphan incomplete.
func TestAPreReachOrphanTakesItsMarkFromTheStoredTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, between string
		resolved      bool
	}{
		{name: "a stored tree with no candidate between", resolved: true},
		{name: "a re-parent between the record and the orphan",
			between: reentryEvent("ACME-1", 2, "07:20:00", "todo", "ACME-8", reentryPerson, `[]`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seq := 2
			if row.between != "" {
				seq = 3
			}
			w := reentryWindow(t, historicalReentryManifest(t), map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-8": reentryEvent("ACME-8", 1, "06:35:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) + row.between +
					reentryEvent("ACME-1", seq, "08:00:00", "todo", "ACME-8", reentryPerson, `["legion"]`),
			}, `{"time":"2001-03-05T07:30:00Z","msg":"workflow: linger closed the tree","tree":"ACME-9","generation":1,"issues":2}`)
			if row.resolved {
				requireReentry(t, w, "ACME-1", "08:00:00")
				requireHandoverSource(t, w, "ACME-1", "ACME-9", "stored-tree")
				return
			}
			if got := w.Issues["ACME-1"].Timeline; len(got.Handovers) != 0 || len(got.Entries) != 1 ||
				!reentryUnread(w, "ACME-1", "orphan former tree incomplete") {
				t.Fatalf("timeline = %+v, unreadable = %+v; want the orphan incomplete, not a mark from the inferred tree", got, w.Unreadable)
			}
		})
	}
}

// A line the reader cannot hold to a generation entry is reported under its own kind: a
// hand-over line names its tree, so only an orphan line's missing entry is a missing former tree.
func TestAnUnplacedHandOverAndOrphanAreReportedApart(t *testing.T) {
	t.Parallel()
	for line, prefix := range map[string]string{
		`{"time":"2001-03-05T09:40:05Z","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`:             "orphan former tree incomplete",
		`{"time":"2001-03-05T09:40:05Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`: "hand-over incomplete",
	} {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			w := reentryWindow(t, shortWindow(t), map[string]string{
				"ACME-1": reentryEvent("ACME-1", 1, "09:30:00", "backlog", "ACME-9", reentryPerson, `[]`),
			}, line)
			reasons := []string{}
			for _, u := range w.Unreadable {
				if u.Subject == "ACME-1" && u.Kind == window.UnplacedQueuedRootInput {
					reasons = append(reasons, u.Reason)
				}
			}
			if len(reasons) != 1 || !strings.HasPrefix(reasons[0], prefix+":") {
				t.Fatalf("reasons = %q; want one reason prefixed %q", reasons, prefix)
			}
		})
	}
}

// A production-check close retires only that build's check role (startLook: a4afc224
// workflow/check.go:107; v20.42.5 :111 with config/stage3.go:256-268). e614c109 has no check.
// Rule `main`, with or without parameters, starts check.Role (workspace workflow/check.go:371),
// which config limits to tester (config/stage3.go:370-385), at a commit the table does not read.
// Under an unread build the close may or may not retire an open turn: its end stays unknown,
// reported under its own input kind, until the turn's own end line (`supervise: a turn ended`).
// A suspend, a process end or a later turn on the same claim only bounds that end. The rows'
// suspend says the pod had idled for the release period, ten minutes after the last turn
// (assumption 11, sim/assumptions.go:170), so the turn ended by 09:30, not at the 09:40 suspend.
// JSON keeps the check compiling on the old types.
func TestAProductionCheckClosesOnlyItsBuildsCheckTurn(t *testing.T) {
	t.Parallel()
	const unread = "0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct {
		name, commit, rule, role, events, ended string
		extra                                   []string
		retired, unknown                        bool
	}{
		{name: "tester under v20", commit: reentryCommits["legion-v20.42.5"], role: "tester", retired: true},
		{name: "implementer under a4afc224", commit: "a4afc2242b0c126fe578487d9f277bc9fdf4b7cf", role: "implementer", retired: true},
		{name: "tester under a4afc224", commit: "a4afc2242b0c126fe578487d9f277bc9fdf4b7cf", role: "tester"},
		{name: "no check under e614c109", commit: "e614c109000b3bf0239611d341fa3a0d5175ced7", role: "tester"},
		{name: "tester under main at an unread commit", commit: unread, rule: "main+cap=150", role: "tester", retired: true},
		{name: "an unread build leaves the end unknown", commit: unread, role: "tester", unknown: true},
		{name: "a later suspend leaves the end unknown", commit: unread, role: "tester", unknown: true,
			extra: []string{`{"time":"2001-03-05T09:40:00Z","msg":"supervise: suspended","claim":"legion-acme-acme-1-tester","by":"released","reason":"the issue's pod has been idle for the release period"}`}},
		{name: "a later process end leaves the end unknown", commit: unread, role: "tester", unknown: true,
			extra: []string{`{"time":"2001-03-05T09:40:00Z","msg":"supervise: the relaunch ended work the agent had running","claim":"legion-acme-acme-1-tester"}`}},
		{name: "a later run's first turn on the same claim leaves the end unknown", commit: unread, role: "tester", unknown: true,
			events: reentryState(3, "10:00:00", "todo"),
			extra:  []string{`{"time":"2001-03-05T10:40:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":2}`}},
		{name: "the turn's own end line clears the mark", commit: unread, role: "tester", ended: "09:40:00",
			extra: []string{`{"time":"2001-03-05T09:40:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-tester","generation":1}`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rule := cmp.Or(row.rule, "read-build")
			m := shortWindow(t)
			m.Parts[0].Commit, m.Parts[0].Release, m.Parts[0].Rule = row.commit, rule, rule
			lines := append([]string{bootLine,
				`{"time":"2001-03-05T09:20:05Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				fmt.Sprintf(`{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-%s","generation":1}`, row.role),
				`{"time":"2001-03-05T09:30:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`},
				row.extra...)
			w, err := Build(writeRawDir(t, m, map[string]string{
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "09:10:00", "todo") + reentryState(2, "09:20:00", "done") + row.events,
				RawLogFile:                     jsonLines(lines...),
			}), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			turns := w.Issues["ACME-1"].Timeline.Turns
			if len(turns) == 0 {
				t.Fatal("no turn read")
			}
			encoded, err := json.Marshal(turns[0])
			if err != nil {
				t.Fatal(err)
			}
			unknown := strings.Contains(string(encoded), `"endUnknown":true`)
			reported := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == "turn-end" && u.Subject == "ACME-1" && strings.Contains(u.Reason, "unread production-check role: unread build "+unread) &&
					strings.Contains(u.Detail, "tester turn from 2001-03-05T09:25:00Z") && strings.Contains(u.Detail, "close at 2001-03-05T09:30:00Z")
			})
			var end time.Time
			switch {
			case row.retired:
				end = mustAt(t, "2001-03-05T09:30:00Z")
			case row.ended != "":
				end = mustAt(t, "2001-03-05T"+row.ended+"Z")
			}
			anomaly := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == "unplaced-turn" })
			if (turns[0].EndedBy == "retired") != row.retired || !turns[0].End.Equal(end) || unknown != row.unknown || reported != row.unknown || anomaly {
				t.Fatalf("first turn = %s, unreadable = %+v; want retired %t, end %v, an unknown end reported %t, no turn anomaly",
					encoded, w.Unreadable, row.retired, end, row.unknown)
			}
		})
	}
}

// Early-build orphan reads the stored tree (e614c109 admit/admit.go:541-557; :617-690),
// not the Dispatch-inferred entry tree. A native leave observes that record at its own instant;
// its tree can differ without relabelling the earlier entry. A gap after it leaves proof missing.
func TestAnEarlyBuildDecidesAnOrphanOnItsStoredTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, closed, wantTree string
		seq                    int
	}{
		{name: "stored tree closed but entry tree live", closed: "ACME-7", wantTree: "ACME-1", seq: 3},
		{name: "stored tree live but entry tree closed", closed: "ACME-9", wantTree: "ACME-7", seq: 3},
		{name: "stored tree unproved", closed: "ACME-7", seq: 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := reentryOptions(t, `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"e614c109000b3bf0239611d341fa3a0d5175ced7"}],"evidence":["synthetic deployment record"]}]`)
			w := reentryWindowWithOptions(t, shortWindow(t), opts, map[string]string{
				"ACME-9": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-7": reentryEvent("ACME-7", 1, "06:35:00", "todo", "", reentryPerson, `["legion"]`),
				"ACME-1": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 2, "07:20:00", "backlog", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", row.seq, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
			}, `{"time":"2001-03-05T07:20:05Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-7","status":"backlog"}`,
				fmt.Sprintf(`{"time":"2001-03-05T07:30:00Z","msg":"workflow: linger closed the tree","tree":%q,"generation":1,"issues":2}`, row.closed))
			in := w.Issues["ACME-1"].Timeline
			if row.wantTree == "" {
				if len(in.Entries) != 1 || !reentryUnread(w, "ACME-1", "orphan former tree incomplete") {
					t.Fatalf("timeline = %+v, unreadable = %+v; want the unproved stored tree to keep the orphan incomplete", in, w.Unreadable)
				}
				return
			}
			requireReentry(t, w, "ACME-1", "08:00:00")
			if in.Entries[0].Tree != "ACME-9" || in.Entries[1].Tree != row.wantTree || len(in.Handovers) != 0 {
				t.Fatalf("timeline = %+v; want unchanged first entry, next run under %s and no early-build hand-over mark", in, row.wantTree)
			}
		})
	}
}

// A native move into a visit is work at its instant only where the run is shown to have started by
// then: the build in force proves it by the move (startRule.provesStart, workerStart), the rule a
// carried move bounds the start by, or by an earlier move of the same run. Under main, HEAD starts
// a run at arrive's move out of admitted (workflow/engine.go:4251-4252) into whatever first step
// its line holds (table.go:144), while a move into awaiting_children, or back out of it, goes
// through no arrive and marks no start (awaiting_children.go:18-26, 184-253, 1005-1019). Every read
// build's one move out of admitted goes to planning (v20.42.5 workflow/table.go:66), and the builds
// differ in the rows they leave: awaiting_merge at v19.49.1 and not at v20.42.5, production_check
// with no accepting at e614c109.
func TestANativeMoveIsWorkAtItsInstantWhereItsBuildProvesTheRunStarted(t *testing.T) {
	t.Parallel()
	waits := func(clock, from string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":%q,"holds":"planning","children":"ACME-2"}`, clock, from)
	}
	back := `{"time":"2001-03-05T10:00:00Z","msg":"workflow: a parent's open children are finished, so it goes back to the step its return takes","issue":"ACME-1","tree":"ACME-1","held":"planning","to":"planning","merged":false}`
	const (
		head = "0123456789abcdef0123456789abcdef01234567"
		v19  = "e9be5bb3107353332a0e10aa504a1638e8be8448"
		v20  = "958173da0ea4cd03290a1964edf9eb92e6685200"
		v13  = "e614c109000b3bf0239611d341fa3a0d5175ced7"
	)
	for _, row := range []struct {
		name, rule, commit, phase string
		lines                     []string
		work                      bool
	}{
		{name: "main: out of admitted into awaiting_children", rule: "main", commit: head, phase: "awaiting_children",
			lines: []string{waits("10:00:00", "admitted")}},
		{name: "main: out of planning into awaiting_children", rule: "main", commit: head, phase: "awaiting_children",
			lines: []string{moved("09:45:00", "admitted", "planning", "gate_opened"), waits("10:00:00", "planning")}, work: true},
		{name: "main: back out of awaiting_children with no start shown", rule: "main", commit: head, phase: "planning",
			lines: []string{waits("09:50:00", "admitted"), back}},
		{name: "main: back out of awaiting_children after its run started", rule: "main", commit: head, phase: "planning",
			lines: []string{moved("09:45:00", "admitted", "planning", "gate_opened"), waits("09:50:00", "planning"), back}, work: true},
		{name: "main: out of admitted into a first step past planning", rule: "main", commit: head, phase: "implementing",
			lines: []string{moved("10:00:00", "admitted", "implementing", "gate_opened")}, work: true},
		{name: "v20.42.5: out of admitted into implementing", rule: "legion-v20.42.5", commit: v20, phase: "implementing",
			lines: []string{moved("10:00:00", "admitted", "implementing", "gate_opened")}},
		{name: "v19.49.1: out of awaiting_merge", rule: "legion-v19.49.1", commit: v19, phase: "implementing",
			lines: []string{moved("10:00:00", "awaiting_merge", "implementing", "conflict")}, work: true},
		{name: "v20.42.5: out of awaiting_merge", rule: "legion-v20.42.5", commit: v20, phase: "implementing",
			lines: []string{moved("10:00:00", "awaiting_merge", "implementing", "conflict")}},
		{name: "e614c109: out of production_check", rule: "legion-v13.17.0", commit: v13, phase: "implementing",
			lines: []string{moved("10:00:00", "production_check", "implementing", "backward")}, work: true},
		{name: "v20.42.5: out of production_check", rule: "legion-v20.42.5", commit: v20, phase: "implementing",
			lines: []string{moved("10:00:00", "production_check", "implementing", "backward")}},
		{name: "e614c109: out of accepting", rule: "legion-v13.17.0", commit: v13, phase: "retro",
			lines: []string{moved("10:00:00", "accepting", "retro", "sign_off")}},
		{name: "v20.42.5: out of accepting", rule: "legion-v20.42.5", commit: v20, phase: "retro",
			lines: []string{moved("10:00:00", "accepting", "retro", "sign_off")}, work: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := shortWindow(t)
			m.Parts[0].Release, m.Parts[0].Rule, m.Parts[0].Commit = row.rule, row.rule, row.commit
			w, err := Build(writeRawDir(t, m, map[string]string{
				RawLogFile:                     jsonLines(append([]string{bootLine}, row.lines...)...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "09:30:00", "todo"),
			}), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			iss := w.Issues["ACME-1"]
			if iss == nil {
				t.Fatalf("issues = %v; want ACME-1", w.Issues)
			}
			work := slices.ContainsFunc(iss.Timeline.Segments, func(seg window.WorkSegment) bool {
				return seg.Phase == row.phase && seg.Start.Equal(mustAt(t, "2001-03-05T10:00:00Z"))
			})
			if work != row.work {
				t.Fatalf("segments = %+v; want work in %s at the 10:00 move %t", iss.Timeline.Segments, row.phase, row.work)
			}
		})
	}
}

// lateFirstPart is the short window whose first part boots at clock under rule at commit, after the
// reach opens at 09:00, with that boot line: before it, the release record names the build in
// force.
func lateFirstPart(t *testing.T, rule, commit, clock string) (RawManifest, string) {
	t.Helper()
	m := shortWindow(t)
	m.Parts[0].Start = mustAt(t, "2001-03-05T"+clock+"Z")
	m.Parts[0].Release, m.Parts[0].Commit, m.Parts[0].Rule = rule, commit, rule
	return m, fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`, clock)
}

// recordOf is a release record of running spans, each from, to and its candidate commits.
func recordOf(t *testing.T, spans ...[]string) BuildOptions {
	t.Helper()
	encoded := make([]string, len(spans))
	for i, span := range spans {
		builds := make([]string, len(span)-2)
		for j, commit := range span[2:] {
			builds[j] = fmt.Sprintf(`{"commit":%q}`, commit)
		}
		encoded[i] = fmt.Sprintf(`{"from":"2001-03-05T%sZ","to":"2001-03-05T%sZ","daemon":"running","builds":[%s],"evidence":["synthetic deployment record"]}`,
			span[0], span[1], strings.Join(builds, ","))
	}
	return reentryOptions(t, "["+strings.Join(encoded, ",")+"]")
}

func lateBuild(t *testing.T, m RawManifest, opts BuildOptions, files map[string]string) window.Window {
	t.Helper()
	w, err := Build(writeRawDir(t, m, files), opts)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

const (
	untagged9689 = "9689e2c547a23abe6d5794ef46c7630a639e5db8"
	// noFrozenSlotRule is 8298fc71, a build the table reads with no frozen slot rule.
	noFrozenSlotRule = "8298fc7103233dade49e90a1a2ecc1ac920be64f"
)

// moved is ACME-1's `workflow: phase changed` line at clock from from to to by trigger.
func moved(clock, from, to, trigger string) string {
	return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":%q,"to":%q,"trigger":%q,"status":"in_progress"}`,
		clock, from, to, trigger)
}

// Before the window's first part, a native move is work at its instant by the start rule of the
// build the release record names in force there, not by the first part extended back: a slotless
// move out of reviewing into accepting keeps its segment. Where no record span covers that instant
// the segment stays too, and its start is an unreadable input naming the instant and why: it is
// neither dropped nor proved.
func TestAWorkStartBeforeTheFirstPartReadsTheRecordedBuild(t *testing.T) {
	t.Parallel()
	v20 := reentryCommits["legion-v20.42.5"]
	for _, row := range []struct {
		name   string
		record BuildOptions
		unread bool
	}{
		{name: "under a recorded build", record: recordOf(t, []string{"06:00:00", "09:30:00", v20})},
		{name: "under no record of the stretch", record: recordOf(t, []string{"06:00:00", "09:00:00", v20}), unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "09:30:00")
			w := lateBuild(t, m, row.record, map[string]string{
				RawLogFile: jsonLines(boot,
					`{"time":"2001-03-05T09:10:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			})
			seg := segmentOf(w.Issues["ACME-1"], "accepting")
			unread := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == "workflow-start" && u.Subject == "ACME-1" && u.Reason == "unread-build" &&
					strings.Contains(u.Detail, "accepting work at 2001-03-05T09:10:00Z") && strings.Contains(u.Detail, "missing release in force")
			})
			if seg == nil || !seg.Start.Equal(mustAt(t, "2001-03-05T09:10:00Z")) || unread != row.unread {
				t.Fatalf("segments = %+v, unreadable = %+v; want accepting from 09:10, its start unread %t",
					w.Issues["ACME-1"].Timeline.Segments, w.Unreadable, row.unread)
			}
		})
	}
}

// ReadWork reads no release record, so before the window's first part it reads no build: it keeps
// each work start some build would read as work (anyStart), and a slot its rule would infer stays
// unknown and keeps the work it would start. So it reads every stretch end Build reads under a
// record, the moves the collector merges heads at, and only where the record's builds prove no work
// at a move another build would, one end more: an extra merge, never a missing one. A move out of
// admitted into merging, then into done, is such a move: 958173da's run starts only at a move into
// planning, so Build reads no work, while ReadWork keeps the merging work some build starts there.
// Where the stretch ends instead at a move into a worker phase, the move out of testing proves the
// run started, so Build's work begins at that move and it reads the end too. A build whose code has
// no phase a move leaves answers nothing of it (provesStartAt): a move out of awaiting_merge under
// 958173da, which has none, leaves the start unread, an input naming the phase and the build, and
// Build keeps the stretch end there as ReadWork does.
func TestReadWorkReadsEveryStretchEndBuildReadsBeforeTheFirstPart(t *testing.T) {
	t.Parallel()
	v20 := reentryCommits["legion-v20.42.5"]
	for _, row := range []struct {
		name        string
		lines       []string
		built, work []string
		unread      string
	}{
		{name: "a slotless move that ends a stretch", lines: []string{moved("09:20:00", "testing", "implementing", "tester_failed")},
			built: []string{"09:20:00"}, work: []string{"09:20:00"}},
		{name: "a slotless move that ends none", lines: []string{moved("09:20:00", "testing", "reviewing", "tester_passed"),
			moved("10:30:00", "reviewing", "implementing", "review_rejected")},
			built: []string{"10:30:00"}, work: []string{"10:30:00"}},
		{name: "work the record's build starts by a slot it keeps", lines: []string{moved("09:20:00", "held", "merging", "released"),
			moved("09:40:00", "merging", "done", "merged")},
			built: []string{"09:40:00"}, work: []string{"09:40:00"}},
		{name: "work another build would read before the record's build reads any", lines: []string{
			moved("09:20:00", "admitted", "merging", "gate_opened"), moved("09:40:00", "merging", "done", "merged")},
			work: []string{"09:40:00"}},
		{name: "a stretch end the move out of testing shows the start at", lines: []string{
			moved("09:20:00", "admitted", "testing", "gate_opened"), moved("09:40:00", "testing", "implementing", "tester_failed")},
			built: []string{"09:40:00"}, work: []string{"09:40:00"}},
		{name: "a move out of a phase the record's build does not have", lines: []string{
			moved("09:20:00", "awaiting_merge", "implementing", "checks_red")},
			built: []string{"09:20:00"}, work: []string{"09:20:00"},
			unread: "build " + v20 + " in force at 2001-03-05T09:00:00Z has no awaiting_merge phase to answer whether leaving awaiting_merge shows its run started"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:00:00")
			dir := writeRawDir(t, m, map[string]string{
				RawLogFile:                     jsonLines(append([]string{boot}, row.lines...)...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			})
			w, err := Build(dir, recordOf(t, []string{"06:00:00", "10:00:00", v20}))
			if err != nil {
				t.Fatal(err)
			}
			work, err := ReadWork(dir, m)
			if err != nil {
				t.Fatal(err)
			}
			at := func(ends []StretchEnd) []string {
				var clocks []string
				for _, end := range ends {
					clocks = append(clocks, end.Move.At.Format("15:04:05"))
				}
				return clocks
			}
			if built, read := at(StretchEnds(w.Issues["ACME-1"])), at(work.Ends["ACME-1"]); !slices.Equal(built, row.built) || !slices.Equal(read, row.work) {
				t.Fatalf("stretch ends: built %v, work %v; want %v and %v (segments %+v)", built, read, row.built, row.work,
					w.Issues["ACME-1"].Timeline.Segments)
			}
			if row.unread != "" && !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == "workflow-start" && u.Subject == "ACME-1" && strings.HasSuffix(u.Detail, ": "+row.unread)
			}) {
				t.Fatalf("unreadable = %+v; want a work start unread: %s", w.Unreadable, row.unread)
			}
		})
	}
}

// A production check's close before the window's first part retires the check's turn where the
// build the release record names in force there runs the check as that turn's role
// (checkCausedAt), and the turn ends normally.
func TestAProductionCheckCloseBeforeTheFirstPartReadsTheRecordedRole(t *testing.T) {
	t.Parallel()
	v20 := reentryCommits["legion-v20.42.5"]
	m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "09:50:00")
	w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "09:50:00", v20}), map[string]string{
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "09:10:00", "todo") + reentryState(2, "09:20:00", "done"),
		RawLogFile: jsonLines(boot,
			`{"time":"2001-03-05T09:20:05Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
			`{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":1}`,
			`{"time":"2001-03-05T09:30:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`),
	})
	turns := w.Issues["ACME-1"].Timeline.Turns
	if len(turns) == 0 || turns[0].EndedBy != "retired" || !turns[0].End.Equal(mustAt(t, "2001-03-05T09:30:00Z")) || turns[0].EndUnknown ||
		slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == "turn-end" }) {
		t.Fatalf("turns = %+v, unreadable = %+v; want the tester turn retired at the 09:30 close", turns, w.Unreadable)
	}
}

// The stored-tree record path before the window's first part is read under the builds the release
// record names in force there, each asked its own question (storedTreeLiveAt, noFormerTreeAt), so a
// native orphan line resolves its former tree from the recording observation inside that stretch:
// the unlabelled child recorded under ACME-9 at 09:40 is handed over from that tree at 09:45. Two
// candidates whose whole rules differ read it where they agree on the question asked: 9689e2c5 and
// e9be5bb3 read ACME-9's liveness by different TreeLive rules but find it live, and 8298fc71 and
// 571f729b differ on whether readmit records a former tree, which this path never asks. The window
// counts each reading two builds decided (window.Window.AgreedReadings): that liveness, and under
// 9689e2c5 and e9be5bb3, which both hold a frozen slot rule, ACME-9's slot in admitted at 09:00.
func TestAStoredTreeBeforeTheFirstPartReadsTheRecordedBuild(t *testing.T) {
	t.Parallel()
	v20, e9be := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.49.1"]
	const lateUntagged = "571f729be5e11f625281fa8a9e076f29adfb855c"
	for _, row := range []struct {
		name   string
		builds []string
		agreed int
	}{
		{name: "one build", builds: []string{v20}},
		{name: "builds that read liveness by different rules", builds: []string{untagged9689, e9be}, agreed: 2},
		{name: "builds that differ only on a question not asked", builds: []string{noFrozenSlotRule, lateUntagged}, agreed: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:00:00")
			w := lateBuild(t, m, recordOf(t, append([]string{"06:00:00", "10:00:00"}, row.builds...)), map[string]string{
				RawLogFile: jsonLines(boot,
					`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-9","tree":"ACME-9","generation":5,"children":1}`,
					`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`,
					`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
				RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "09:40:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 2, "09:42:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
			})
			in := w.Issues["ACME-1"].Timeline
			incomplete := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Subject == "ACME-1" && strings.Contains(u.Reason, "orphan former tree incomplete")
			})
			want := []handoverProjection{{At: mustAt(t, "2001-03-05T09:45:00Z"), From: "ACME-9"}}
			if got := projectHandovers(t, in); !reflect.DeepEqual(got, want) || incomplete || w.AgreedReadings != row.agreed {
				t.Fatalf("handovers = %+v, agreed readings = %d, unreadable = %+v; want ACME-9 as the former tree at 09:45 and %d",
					got, w.AgreedReadings, w.Unreadable, row.agreed)
			}
		})
	}
}

// A native line inside a stopped span of the release record is read under the builds of every
// daemon process that may have written it, by the processes' own boundary lines, and only where
// they give the same answer to the question asked; the window counts each such line by its writers
// (window.Window.StoppedSpanLines). The record runs 9542c6fb until the stop, then 958173da from the
// boot after it; the process the log opens with is the old one.
//   - A phase move between the old process's stopping and stopped lines is its line alone, read
//     under 9542c6fb.
//   - An admitted→planning move between the new process's first line and its started line is the
//     new process's alone, read under 958173da.
//   - A move where the old process is still stopping and the new one is already starting has two
//     writers: their builds disagree on whether a slot stays in accepting, so it stays unread,
//     naming the instant, both processes and their builds.
//   - An old process with no stopped line stays a possible writer of a line in the new process's
//     startup interval: read where both builds agree on keeping planning, unread where they
//     disagree on accepting.
//   - A Dispatch event's instant inside the stopped span stays unread, as before.
func TestANativeLineInsideAStoppedSpanIsReadByTheProcessesThatMayHaveWrittenIt(t *testing.T) {
	t.Parallel()
	v20, v19 := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.57.3"]
	line := func(clock, msg string) string {
		return `{"time":"2001-03-05T` + clock + `Z","level":"INFO","msg":"` + msg + `","project":"ACME","admissionCap":4}`
	}
	stopping := func(clock string) string { return line(clock, "legion daemon stopping") }
	stopped := func(clock string) string { return line(clock, "legion daemon stopped") }
	started := func(clock string) string { return line(clock, "legion daemon started") }
	begins := func(clock string) string {
		return `{"time":"2001-03-05T` + clock + `Z","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`
	}
	for _, row := range []struct {
		name, stop, start, asked, unread string
		lines                            []string
		events                           map[string]string
		want                             window.StoppedSpanLines
		// sameBuild runs 958173da before the stop as after it, and wants no reading decided by
		// agreement: two processes that ran one commit give one answer. swapped runs 958173da
		// before the stop and 9542c6fb after it.
		sameBuild, swapped bool
		// only is every kind of unreadable input the window may hold, where the row names them.
		only []string
		// implementerCheck runs a4afc224, whose production check runs as the implementer, after the
		// stop instead of 958173da, whose check runs as the tester; agreed is the number of readings
		// the window must count as decided by agreement, where it is not 0.
		implementerCheck bool
		agreed           int
		// openTurn is the role of a turn the row wants left open at the check's close: not retired
		// there and with its end known.
		openTurn string
	}{
		{name: "a shutdown line", stop: "09:10:00", start: "09:25:00", asked: "09:10:30",
			lines: []string{stopping("09:10:00"), moved("09:10:30", "implementing", "testing", "implementation_ready"),
				stopped("09:11:00"), begins("09:20:00"), started("09:25:00")},
			want: window.StoppedSpanLines{Old: 1}},
		{name: "a boot line", stop: "09:05:00", start: "09:25:00", asked: "09:22:00",
			lines: []string{stopping("09:05:00"), stopped("09:06:00"), begins("09:20:00"),
				moved("09:22:00", "admitted", "planning", "gate_opened"), started("09:25:00")},
			want: window.StoppedSpanLines{New: 1}},
		{name: "an overlap whose builds disagree", stop: "09:10:00", start: "09:25:00", asked: "09:13:00",
			lines: []string{stopping("09:10:00"), begins("09:12:00"), moved("09:13:00", "reviewing", "accepting", "review_approved"),
				stopped("09:14:00"), started("09:25:00")},
			unread: "candidate builds in force at 2001-03-05T09:13:00Z disagree on whether a slot stays in accepting: " +
				v19 + " (old, the process the log opens with), " + v20 + " (new, the process that began at 2001-03-05T09:12:00Z)",
			want: window.StoppedSpanLines{Unread: 1}},
		{name: "an earlier process with no stopped line whose build agrees", stop: "09:05:00", start: "09:25:00", asked: "09:22:00",
			lines: []string{stopping("09:05:00"), begins("09:20:00"), moved("09:22:00", "admitted", "planning", "gate_opened"), started("09:25:00")},
			want:  window.StoppedSpanLines{Several: 1}},
		{name: "an earlier process with no stopped line whose build disagrees", stop: "09:05:00", start: "09:25:00", asked: "09:22:00",
			lines: []string{stopping("09:05:00"), begins("09:20:00"), moved("09:22:00", "reviewing", "accepting", "review_approved"), started("09:25:00")},
			unread: "candidate builds in force at 2001-03-05T09:22:00Z disagree on whether a slot stays in accepting: " +
				v19 + " (old, the process the log opens with), " + v20 + " (new, the process that began at 2001-03-05T09:20:00Z)",
			want: window.StoppedSpanLines{Unread: 1}},
		{name: "a Dispatch event", stop: "09:10:00", start: "09:25:00", asked: "09:10:30",
			lines: []string{stopping("09:10:00"), stopped("09:11:00"), begins("09:20:00"), started("09:25:00"),
				moved("10:45:00", "implementing", "testing", "implementation_ready")},
			events: map[string]string{
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) +
					stateEvent("ACME-1", 2, "09:10:30", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil)},
			unread: "slot rule unread: missing release in force at 2001-03-05T09:10:30Z"},
		{name: "a stop line after the new process's first line", stop: "09:10:00", start: "09:25:00", asked: "09:20:00",
			lines: []string{stopping("09:10:00"), begins("09:12:00"), stopped("09:14:00"),
				moved("09:20:00", "reviewing", "accepting", "review_approved"), started("09:25:00")},
			unread: "candidate builds in force at 2001-03-05T09:20:00Z disagree on whether a slot stays in accepting: " +
				v19 + " (old, the process the log opens with), " + v20 + " (new, the process that began at 2001-03-05T09:12:00Z)",
			want: window.StoppedSpanLines{Unread: 1}},
		// 958173da runs before the stop and gives the slot back for ACME-1's link wait from 09:05, and
		// 9542c6fb after it: the first reading from the reach, which reads no link wait, leaves the
		// move into accepting at 09:13 unread, since the two processes' builds disagree there, but
		// the second, which reads the wait (endReachSlotsAtWaits), ends the slot at 09:05 and never
		// asks at 09:13, so the window drops that unreadable input. No reading answered at 09:13,
		// and no kept input names it, so it counts nowhere.
		{name: "an instant unread only in a discarded reading", stop: "09:10:00", start: "09:25:00", asked: "09:13:00",
			lines: []string{stopping("09:10:00"), begins("09:12:00"), moved("09:13:00", "reviewing", "accepting", "review_approved"),
				stopped("09:14:00"), started("09:25:00")},
			events: map[string]string{
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) +
					stateEvent("ACME-1", 2, "09:05:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil)},
			swapped: true,
			want:    window.StoppedSpanLines{}},
		{name: "a restart on the same build after a process with no stopped line", stop: "09:05:00", start: "09:25:00", asked: "09:22:00",
			lines:     []string{stopping("09:05:00"), begins("09:20:00"), moved("09:22:00", "admitted", "planning", "gate_opened"), started("09:25:00")},
			want:      window.StoppedSpanLines{Several: 1},
			sameBuild: true},
		// In the next three rows the process the log opens with logs no stop line and no started line,
		// so a line at 09:15 has no build to be read by, and each reading there leaves it unread; but
		// no input the window keeps carries that reason, so the line counts nowhere.
		{name: "a start no build would count", stop: "09:10:00", start: "09:25:00", asked: "09:15:00",
			lines: []string{moved("09:15:00", "admitted", "held", "gate_opened"), begins("09:20:00"), started("09:25:00"),
				moved("09:40:00", "held", "merging", "gate_opened")},
			only: []string{"gate-history"}},
		{name: "a start a later visit proves", stop: "09:10:00", start: "09:25:00", asked: "09:15:00",
			lines: []string{`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				moved("09:15:00", "admitted", "implementing", "gate_opened"), begins("09:20:00"), started("09:25:00"),
				`{"time":"2001-03-05T09:30:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:40:00", "implementing", "testing", "implementation_ready")}},
		{name: "a turn's line whose check role no input needs", stop: "09:10:00", start: "09:25:00", asked: "09:15:00",
			lines: []string{`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				begins("09:20:00"), started("09:25:00")}},
		// In the next three rows the line at 09:15 or 09:30 has no build to be read by either, and a
		// kept input carries the reason, so the line counts as unread: the run's start at a move no
		// later visit proves (workflow-start), a production check's close with an open turn
		// (turn-end), and a turn line after an exit before the reach (contrary native activity).
		{name: "a start kept unread by its work's input", stop: "09:10:00", start: "09:25:00", asked: "09:15:00",
			lines: []string{moved("09:15:00", "admitted", "implementing", "gate_opened"), begins("09:20:00"), started("09:25:00"),
				moved("09:40:00", "implementing", "merging", "implementation_ready")},
			unread: "whether the run had started by the implementing work at 2001-03-05T09:15:00Z: no recorded build of the process " +
				"the log opens with, which may have written the line at 2001-03-05T09:15:00Z",
			want: window.StoppedSpanLines{Unread: 1}},
		{name: "a production check's close whose role is unread", stop: "09:10:00", start: "09:45:00", asked: "09:30:00",
			events: map[string]string{RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo") + reentryState(2, "09:20:00", "done")},
			lines: []string{`{"time":"2001-03-05T09:20:05Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":1}`,
				`{"time":"2001-03-05T09:30:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
				begins("09:40:00"), started("09:45:00")},
			unread: "unread production-check role: no recorded build of the process the log opens with, which may have written the line at " +
				"2001-03-05T09:30:00Z",
			want: window.StoppedSpanLines{Unread: 1}},
		// At a close where the old process's 9542c6fb runs the check as the tester and the new one's
		// a4afc224 as the implementer, each open turn is asked whether this close retires it. A
		// planner's turn is retired by neither, so it stays open with no input; its 09:25 line, the
		// close line itself and the question at the close are three readings decided by agreement,
		// at the two instants both processes may have written. An implementer's turn is retired by
		// a4afc224 alone, so its end is unknown, with a turn-end input naming that disagreement.
		{name: "a planner's turn open at a close under builds whose check roles differ", stop: "09:10:00", start: "09:45:00", asked: "09:30:00",
			events: map[string]string{RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo") + reentryState(2, "09:20:00", "done")},
			lines: []string{stopping("09:10:00"), begins("09:12:00"),
				`{"time":"2001-03-05T09:20:05Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-planner","generation":1}`,
				`{"time":"2001-03-05T09:30:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
				stopped("09:35:00"), started("09:45:00")},
			implementerCheck: true, agreed: 3, openTurn: "planner",
			want: window.StoppedSpanLines{Several: 2}},
		{name: "an implementer's turn open at a close under builds whose check roles differ", stop: "09:10:00", start: "09:45:00", asked: "09:30:00",
			events: map[string]string{RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo") + reentryState(2, "09:20:00", "done")},
			lines: []string{stopping("09:10:00"), begins("09:12:00"),
				`{"time":"2001-03-05T09:20:05Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
				`{"time":"2001-03-05T09:25:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				`{"time":"2001-03-05T09:30:00Z","msg":"workflow: production check closed","issue":"ACME-1","mergeCommit":"abc","outcome":"recorded","looks":1}`,
				stopped("09:35:00"), started("09:45:00")},
			implementerCheck: true,
			unread: "unread production-check role: candidate builds in force at 2001-03-05T09:30:00Z disagree on whether a line of the " +
				"implementer is the production check's: " + v19 + " (old, the process the log opens with), " +
				"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf (new, the process that began at 2001-03-05T09:12:00Z)",
			want: window.StoppedSpanLines{Unread: 1}},
		{name: "a turn line an exit's contrary activity rests on", stop: "09:10:00", start: "09:45:00", asked: "09:15:00",
			events: map[string]string{RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "08:50:00", "done")},
			lines: []string{`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				begins("09:40:00"), started("09:45:00")},
			unread: "transition at 2001-03-05T08:50:00Z; the line at 2001-03-05T09:15:00Z may be the production check's, which cannot " +
				"be read: no recorded build of the process the log opens with, which may have written the line at 2001-03-05T09:15:00Z",
			want: window.StoppedSpanLines{Unread: 1}},
		// The old process's 9542c6fb runs the production check as the tester and the new one's
		// a4afc224 as the implementer. Each is asked only whether the turn line at 09:13 is the
		// check's: a planner's turn is no check's under both, so the line is read and decided by
		// agreement; an implementer's turn is the check's under a4afc224 alone, so it stays unread,
		// and the root's done exit before the reach rests on it.
		{name: "a planner's turn under builds whose check roles differ", stop: "09:10:00", start: "09:25:00", asked: "09:13:00",
			lines: []string{stopping("09:10:00"), begins("09:12:00"),
				`{"time":"2001-03-05T09:13:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-planner","generation":1}`,
				stopped("09:14:00"), started("09:25:00")},
			implementerCheck: true, agreed: 1,
			want: window.StoppedSpanLines{Several: 1}},
		{name: "an implementer's turn under builds whose check roles differ", stop: "09:10:00", start: "09:25:00", asked: "09:13:00",
			events: map[string]string{RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "08:50:00", "done")},
			lines: []string{stopping("09:10:00"), begins("09:12:00"),
				`{"time":"2001-03-05T09:13:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				stopped("09:14:00"), started("09:25:00")},
			implementerCheck: true,
			unread: "the line at 2001-03-05T09:13:00Z may be the production check's, which cannot be read: candidate builds in force at " +
				"2001-03-05T09:13:00Z disagree on whether a line of the implementer is the production check's: " + v19 +
				" (old, the process the log opens with), a4afc2242b0c126fe578487d9f277bc9fdf4b7cf (new, the process that began at 2001-03-05T09:12:00Z)",
			want: window.StoppedSpanLines{Unread: 1}},
		// A backlog exit is no check's leave, so the turn line refutes it whatever the role: the
		// exit's input rests on no role, and the line counts nowhere.
		{name: "a turn line after a backlog exit", stop: "09:10:00", start: "09:45:00", asked: "09:15:00",
			events: map[string]string{RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "08:50:00", "backlog")},
			lines: []string{`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				begins("09:40:00"), started("09:45:00")}},
		// The testing work's start rests on both unproved visits of the run, the implementing one at
		// 09:15 and its own at 09:18, so its kept input leaves both lines unread.
		{name: "two unproved visits one start rests on", stop: "09:10:00", start: "09:25:00", asked: "09:15:00",
			lines: []string{moved("09:15:00", "admitted", "implementing", "gate_opened"), moved("09:18:00", "implementing", "testing", "implementation_ready"),
				begins("09:20:00"), started("09:25:00"), moved("09:40:00", "testing", "merging", "tester_passed")},
			unread: "whether the run had started by the testing work at 2001-03-05T09:18:00Z: no recorded build of the process " +
				"the log opens with, which may have written the line at 2001-03-05T09:15:00Z",
			want: window.StoppedSpanLines{Unread: 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
			before, after := v19, v20
			switch {
			case row.sameBuild:
				before = v20
			case row.swapped:
				before, after = v20, v19
			case row.implementerCheck:
				after = "a4afc2242b0c126fe578487d9f277bc9fdf4b7cf"
			}
			record := reentryOptions(t, `[`+
				`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T`+row.stop+`Z","daemon":"running","builds":[{"commit":"`+before+`"}],"evidence":["synthetic deployment record"]},`+
				`{"from":"2001-03-05T`+row.stop+`Z","to":"2001-03-05T`+row.start+`Z","daemon":"stopped","catchUp":"replay","builds":[],"evidence":["synthetic stop"]},`+
				`{"from":"2001-03-05T`+row.start+`Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+after+`"}],"evidence":["synthetic deployment record"]}]`)
			files := map[string]string{
				RawLogFile:                     jsonLines(append(row.lines, boot)...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			}
			for name, content := range row.events {
				files[name] = content
			}
			w := lateBuild(t, m, record, files)
			stamp := "2001-03-05T" + row.asked + "Z"
			names := func(u window.UnreadableInput) bool {
				return strings.Contains(u.Reason, stamp) || strings.Contains(u.Detail, stamp)
			}
			if row.unread == "" && slices.ContainsFunc(w.Unreadable, names) ||
				row.unread != "" && !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
					return strings.Contains(u.Reason, row.unread) || strings.Contains(u.Detail, row.unread)
				}) || w.StoppedSpanLines != row.want || row.sameBuild && w.AgreedReadings != 0 || row.agreed != 0 && w.AgreedReadings != row.agreed ||
				row.only != nil && slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return !slices.Contains(row.only, u.Kind) }) {
				t.Fatalf("stopped span lines = %+v, agreed readings = %d, unreadable = %+v; want %+v and the line at %s %s",
					w.StoppedSpanLines, w.AgreedReadings, w.Unreadable, row.want, row.asked, cmp.Or(row.unread, "read"))
			}
			if row.openTurn != "" {
				turns := w.Issues["ACME-1"].Timeline.Turns
				if !slices.ContainsFunc(turns, func(turn window.Turn) bool {
					return turn.Role == row.openTurn && turn.EndedBy == "open" && !turn.EndUnknown
				}) {
					t.Fatalf("turns = %+v; want the %s turn left open at the check's close", turns, row.openTurn)
				}
			}
		})
	}
}

// A build whose waiting line holds only tree roots (claim.IsTreeRoot), as every untagged build's
// does, gives a member of another issue's tree no slot in any phase, while v19.49.1 and later hold
// a child in the line as a root. ACME-1, filed under ACME-9, which holds its own slot, is carried
// into accepting before the reach and moves back to implementing at 09:40, with no slot line: under
// untagged 9689e2c5, which keeps a root's slot in every phase, it holds no slot from the reach,
// known or unknown, while under e9be5bb3 the slot some line never names stands from the reach.
func TestAReachSlotOfAMemberIsReadByWhetherTheBuildSlotsMembers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, build string
		want        []window.SlotSpan
	}{
		{name: "a build that slots only roots", build: untagged9689},
		{name: "a build that slots members", build: reentryCommits["legion-v19.49.1"],
			want: []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), Before: true, Inferred: true}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", reentryCommits["legion-v20.42.5"], "10:30:00")
			w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "10:30:00", row.build}), map[string]string{
				RawLogFile: jsonLines(boot,
					`{"time":"2001-03-05T09:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"accepting","to":"implementing","trigger":"backward","status":"in_progress"}`),
				RawEventsDir + "/ACME-9.jsonl": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
				RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`),
				slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-9"}, `{"time":"2001-03-05T06:45:00Z","msg":"admission: slot taken","issue":"ACME-9","slots":1,"cap":4}`)),
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"reviewing","to":"accepting","trigger":"review_approved","status":"needs_review"}`)),
			})
			in := w.Issues["ACME-1"].Timeline
			if len(in.Entries) != 1 || in.Entries[0].Tree != "ACME-9" {
				t.Fatalf("entries = %+v; want ACME-1 recorded under ACME-9", in.Entries)
			}
			if !reflect.DeepEqual(in.Slots, row.want) {
				t.Errorf("slots = %+v; want %+v", in.Slots, row.want)
			}
		})
	}
}

// A slot the daemon gives back at a native release is not inferred again from that release while
// the merger's ready mark that gave it back still stands. ACME-1 carries a slot and a move into
// awaiting_merge from before the reach, where 9689e2c5 runs, which gives nothing back at the mark.
// The process that starts under e9be5bb3 releases the slot at 09:30, inside the stopped span of its
// start-up, then writes its started line and the merged close's wait, and a merger's turn follows.
// The mark stands at the release, so whether a slot starts there is asked there, of the process
// that may have written the release, and e9be5bb3 gives the slot back at the mark: ACME-1 holds no
// slot after 09:30, and the release instant is a stopped-span line a new process's reading
// answered (window.Window.StoppedSpanLines).
func TestNoSlotIsInferredFromAReleaseWhileTheReadyMarkStands(t *testing.T) {
	t.Parallel()
	e9be := reentryCommits["legion-v19.49.1"]
	m, boot := lateFirstPart(t, "legion-v19.57.3", reentryCommits["legion-v19.57.3"], "10:30:00")
	record := reentryOptions(t, `[`+
		`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"}],"evidence":["synthetic deployment record"]},`+
		`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"stopped","catchUp":"unknown","builds":[],"evidence":["synthetic stop"]},`+
		`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+e9be+`"}],"evidence":["synthetic deployment record"]}]`)
	w := lateBuild(t, m, record, map[string]string{
		RawLogFile: jsonLines(
			`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"legion daemon stopping","project":"ACME"}`,
			`{"time":"2001-03-05T09:20:01Z","level":"INFO","msg":"legion daemon stopped","project":"ACME"}`,
			`{"time":"2001-03-05T09:25:00Z","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`,
			`{"time":"2001-03-05T09:30:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
			`{"time":"2001-03-05T09:35:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
			`{"time":"2001-03-05T09:36:00Z","msg":"workflow: a merged issue's close waits for the issues beneath it","issue":"ACME-1","tree":"ACME-1","pullRequest":7,"waitingFor":"ACME-2"}`,
			`{"time":"2001-03-05T09:45:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-merger","generation":1}`,
			boot),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
		slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
		phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"merging","to":"awaiting_merge","trigger":"ready","status":"retro"}`)),
	})
	slots := w.Issues["ACME-1"].Timeline.Slots
	release := mustAt(t, "2001-03-05T09:30:00Z")
	if len(slots) != 1 || slots[0].Inferred || !slots[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) || !slots[0].End.Equal(release) {
		t.Errorf("slots = %+v; want only the carried slot, from the reach to its release at 09:30", slots)
	}
	if want := (window.StoppedSpanLines{New: 1}); w.StoppedSpanLines != want {
		t.Errorf("stopped span lines = %+v; want %+v, the release read under the new process", w.StoppedSpanLines, want)
	}
	if slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == window.UnplacedSlotInput }) {
		t.Errorf("unreadable = %+v; want no slot reading left unread", w.Unreadable)
	}
}

// A reparent after the child's record asks every candidate whether readmit records no former tree
// (noFormerTreeAt), since only a build that records one can adopt. ACME-1, recorded under ACME-9 at
// 09:40, moves under ACME-8 at 09:41. Where ACME-8 is a child of ACME-9:
//   - 9689e2c5 and e9be5bb3 both record former trees, so the reader resolves ACME-8's stored tree,
//     ACME-9, keeps ACME-9 as the tree the orphan at 09:45 left, and counts the reading
//     (window.Window.AgreedReadings);
//   - 8298fc71 records none and does not adopt, and 571f729b adopts ACME-1 into ACME-8's stored
//     tree, ACME-9, so both keep ACME-9: the reader reads it, though it counts no agreement on
//     the question.
//
// Where ACME-8 is stored under ACME-7 instead, 571f729b would move ACME-1 to ACME-7 and 8298fc71
// would not, so the stored tree is unread and the orphan's former tree incomplete.
func TestAReparentAfterTheRecordAsksEveryCandidateWhetherReadmitRecordsAFormerTree(t *testing.T) {
	t.Parallel()
	v20, e9be := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.49.1"]
	const lateUntagged = "571f729be5e11f625281fa8a9e076f29adfb855c"
	for _, row := range []struct {
		name, parent string
		builds       []string
		agreed       int
		refused      string
	}{
		// The four readings: that question at 09:41, ACME-9's liveness at ACME-1's record at 09:40
		// and at ACME-8's at 09:10, and the slot in admitted of ACME-9 at 09:00. Whether ACME-8, a
		// member of ACME-9's tree, holds a slot in admitted at 09:10 is no agreement: 9689e2c5's
		// waiting line holds only tree roots and e9be5bb3's holds a child too, so that reading stays
		// unread, and no slot rests on it.
		{name: "builds that agree", parent: "ACME-9", builds: []string{untagged9689, e9be}, agreed: 4},
		// The two readings: ACME-9's liveness at ACME-1's record and at ACME-8's; 8298fc71 has no
		// frozen slot rule, so no slot question is read.
		{name: "builds that differ", parent: "ACME-9", builds: []string{noFrozenSlotRule, lateUntagged}, agreed: 2},
		{name: "builds that differ where the new parent is stored under another tree", parent: "ACME-7",
			builds: []string{noFrozenSlotRule, lateUntagged}, refused: "unresolved adoption candidate in stored-tree history of ACME-1: " +
				"candidate builds disagree on whether readmit records no former tree of ACME-1: " + noFrozenSlotRule + ", " + lateUntagged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:00:00")
			files := map[string]string{
				RawLogFile: jsonLines(boot,
					`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-9","tree":"ACME-9","generation":5,"children":1}`,
					`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-8"}`,
					`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
				RawEventsDir + "/ACME-8.jsonl": reentryEvent("ACME-8", 1, "09:10:00", "todo", row.parent, reentryPerson, `[]`),
				RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "09:40:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 2, "09:41:00", "in_progress", "ACME-8", reentryPerson, `[]`) +
					reentryEvent("ACME-1", 3, "09:42:00", "todo", "ACME-8", reentryPerson, `["legion"]`),
			}
			if row.parent != "ACME-9" {
				files[RawEventsDir+"/"+row.parent+".jsonl"] = stateEvent(row.parent, 1, "09:05:00", "todo", "", nil)
			}
			w := lateBuild(t, m, recordOf(t, append([]string{"06:00:00", "10:00:00"}, row.builds...)), files)
			incomplete := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Subject == "ACME-1" && strings.Contains(u.Reason, "orphan former tree incomplete") &&
					(row.refused == "" || strings.Contains(u.Reason, row.refused))
			})
			got := projectHandovers(t, w.Issues["ACME-1"].Timeline)
			if row.refused != "" {
				if len(got) != 0 || !incomplete {
					t.Fatalf("handovers = %+v, unreadable = %+v; want none and the former tree incomplete because %s", got, w.Unreadable, row.refused)
				}
				return
			}
			want := []handoverProjection{{At: mustAt(t, "2001-03-05T09:45:00Z"), From: "ACME-9"}}
			if !reflect.DeepEqual(got, want) || incomplete || w.AgreedReadings != row.agreed {
				t.Fatalf("handovers = %+v, agreed readings = %d, unreadable = %+v; want ACME-9 as the former tree at 09:45 and %d",
					got, w.AgreedReadings, w.Unreadable, row.agreed)
			}
		})
	}
}

// Before the window's first part the slot rule is the one that reads each build the release record
// names in force there (slotCandidatesAt), whatever rule the first part runs: 9542c6fb under
// legion-v19.57.3 keeps accepting's slot where the first part's legion-v20.42.5 would not; untagged
// 9689e2c5 (keptUntilDone) keeps a slot through awaiting_merge, where its ready mark gives nothing
// back, and gives a root's slot back while it waits on a person. A candidate build with no frozen
// slot rule leaves the slot unknown from the reach until a rule the reader reads gives it back, or a
// slot line, leave or move into done ends it, and the reading an unreadable input naming it. A slot
// line that grants a slot before the slot would have gone back shows the issue held none, so no slot
// is inferred, known or unknown.
func TestASlotRuleBeforeTheFirstPartIsTheRecordedBuilds(t *testing.T) {
	t.Parallel()
	v20, v19 := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.57.3"]
	unread := func(clock string) string {
		return "no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T" + clock + "Z"
	}
	for _, row := range []struct {
		name, rule, commit, boot string
		record                   BuildOptions
		lines                    []string
		slots                    []window.SlotSpan
		unread                   string
	}{
		{name: "a record build another rule reads", rule: "legion-v20.42.5", commit: v20, boot: "09:30:00",
			record: recordOf(t, []string{"06:00:00", "09:30:00", v19}),
			lines:  []string{moved("09:45:00", "accepting", "retro", "sign_off")},
			slots:  []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T09:30:00Z"), Before: true, Inferred: true}}},
		{name: "a slot held through awaiting_merge under 9689e2c5", rule: "legion-v19.57.3", commit: v19, boot: "10:30:00",
			record: recordOf(t, []string{"06:00:00", "10:30:00", untagged9689}),
			lines:  []string{moved("09:20:00", "retro", "merging", "retro_completed"), moved("10:15:00", "merging", "awaiting_merge", "ready")},
			slots:  []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T10:30:00Z"), Before: true, Inferred: true}}},
		{name: "a root waiting on a person under 9689e2c5", rule: "legion-v19.57.3", commit: v19, boot: "10:30:00",
			record: recordOf(t, []string{"06:00:00", "10:30:00", untagged9689}),
			lines: []string{moved("09:30:00", "admitted", "planning", "gate_opened"),
				`{"time":"2001-03-05T09:35:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-planner","generation":1}`,
				`{"time":"2001-03-05T09:40:00Z","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-1","tree":"ACME-1","reason":"question q-1 is awaiting an answer","since_seq":1}`}},
		{name: "a candidate build with no frozen slot rule", rule: "legion-v20.42.5", commit: v20, boot: "09:30:00",
			record: recordOf(t, []string{"06:00:00", "09:00:00", v20}, []string{"09:00:00", "09:30:00", untagged9689, noFrozenSlotRule}),
			lines:  []string{moved("09:45:00", "implementing", "testing", "implementation_ready")},
			slots: []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: " + unread("09:00:00")}},
			unread: unread("09:00:00")},
		{name: "a candidate build with no frozen slot rule, until a leave", rule: "legion-v20.42.5", commit: v20, boot: "09:30:00",
			record: recordOf(t, []string{"06:00:00", "09:00:00", v20}, []string{"09:00:00", "09:30:00", untagged9689, noFrozenSlotRule}),
			lines: []string{moved("09:45:00", "implementing", "testing", "implementation_ready"),
				`{"time":"2001-03-05T09:50:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`},
			slots: []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T09:50:00Z"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: " + unread("09:00:00")}},
			unread: unread("09:00:00")},
		{name: "a candidate build with no frozen slot rule, until a rule the reader reads gives the slot back", rule: "legion-v20.42.5", commit: v20, boot: "09:40:00",
			record: recordOf(t, []string{"06:00:00", "09:40:00", untagged9689, noFrozenSlotRule}),
			lines:  []string{moved("09:20:00", "implementing", "reviewing", "implementation_ready"), moved("09:45:00", "reviewing", "accepting", "review_approved")},
			slots: []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T09:45:00Z"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: " + unread("09:00:00")}},
			unread: unread("09:00:00")},
		{name: "a candidate build with no frozen slot rule, then a slot line that grants one", rule: "legion-v20.42.5", commit: v20, boot: "10:30:00",
			record: recordOf(t, []string{"06:00:00", "10:30:00", untagged9689, noFrozenSlotRule}),
			lines: []string{
				`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:20:00", "planning", "implementing", "planner_completed"),
				`{"time":"2001-03-05T09:30:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
				`{"time":"2001-03-05T10:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`},
			slots:  []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:05:00Z"), End: mustAt(t, "2001-03-05T09:15:00Z")}, {Start: mustAt(t, "2001-03-05T10:40:00Z")}},
			unread: unread("09:20:00")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, row.rule, row.commit, row.boot)
			w := lateBuild(t, m, row.record, map[string]string{
				RawLogFile:                     jsonLines(append([]string{boot}, row.lines...)...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			})
			slots := w.Issues["ACME-1"].Timeline.Slots
			unread := row.unread != "" && slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == "unplaced-slot" && u.Subject == "ACME-1" && strings.Contains(u.Reason, row.unread)
			})
			if len(slots) != len(row.slots) || len(slots) > 0 && !reflect.DeepEqual(slots, row.slots) || unread != (row.unread != "") {
				t.Fatalf("slots = %+v, unreadable = %+v; want %+v, unread %q", slots, w.Unreadable, row.slots, row.unread)
			}
		})
	}
}

// An inferred slot ends where a rule the reader reads gives it back before the window's start, as
// after it: at a merger's ready mark under legion-v19.57.3, which gives the slot back there, and
// at the start of a link wait under legion-v20.42.5, which gives it back for one. That holds for a
// known slot and for one no rule decides at the reach, whose span the give-back ends too.
func TestAnInferredSlotEndsAtAGiveBackBeforeTheWindowsStart(t *testing.T) {
	t.Parallel()
	v20, v19 := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.57.3"]
	unread := "slot rule unread: no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T09:00:00Z"
	ready := []string{moved("09:30:00", "merging", "awaiting_merge", "ready")}
	blocked := map[string]string{
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:30:00", "in_progress", "", []string{"ACME-2"}),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
	}
	waiting := []string{moved("10:45:00", "implementing", "testing", "implementation_ready")}
	for _, row := range []struct {
		name, rule, commit string
		record             BuildOptions
		lines              []string
		events             map[string]string
		unknown            string
	}{
		{name: "a known slot and a ready mark", rule: "legion-v19.57.3", commit: v19, lines: ready,
			record: recordOf(t, []string{"06:00:00", "10:30:00", v19})},
		{name: "an unknown slot and a ready mark", rule: "legion-v19.57.3", commit: v19, lines: ready, unknown: unread,
			record: recordOf(t, []string{"06:00:00", "09:10:00", untagged9689, noFrozenSlotRule}, []string{"09:10:00", "10:30:00", v19})},
		{name: "a known slot and a link wait", rule: "legion-v20.42.5", commit: v20, lines: waiting, events: blocked,
			record: recordOf(t, []string{"06:00:00", "10:30:00", v20})},
		{name: "an unknown slot and a link wait", rule: "legion-v20.42.5", commit: v20, lines: waiting, events: blocked, unknown: unread,
			record: recordOf(t, []string{"06:00:00", "09:10:00", untagged9689, noFrozenSlotRule}, []string{"09:10:00", "10:30:00", v20})},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, row.rule, row.commit, "10:30:00")
			files := map[string]string{RawLogFile: jsonLines(append([]string{boot}, row.lines...)...)}
			if row.events == nil {
				files[RawEventsDir+"/ACME-1.jsonl"] = reentryState(1, "08:00:00", "todo")
			}
			for name, content := range row.events {
				files[name] = content
			}
			w := lateBuild(t, m, row.record, files)
			want := []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T09:30:00Z"), Before: true, Inferred: true,
				Unknown: row.unknown != "", Reason: row.unknown}}
			if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
				t.Fatalf("slots = %+v, waits = %+v; want %+v", slots, w.Issues["ACME-1"].Timeline.Waits, want)
			}
		})
	}
}

// An inferred slot's give-backs before the window's start are read in time order, and the first
// one ends the slot: a children wait under legion-v20.42.5 and a person wait under untagged
// 9689e2c5 end a slot from the reach, and a carried ready move under legion-v19.57.3 gives it back at
// the reach itself, leaving none. A rule the slot no longer needs after that give-back leaves it
// known, and no unreadable input names it. A slot given back for a wait before the window's start
// stands again from the wait's end where a worker's turn after it shows a slot taken with no line;
// one whose wait still stands at the window's start, under a rule there that would not give it
// back, stays given back. A rule read only before a give-back that leaves no slot is no unreadable
// input either: a person wait, or a link wait read after the first inference, at the reach, after a
// move before the reach (a line the collector never writes, but one the reader takes); a give-back
// before the window's start that a later reading replaces; one with no turn after its end; and one
// with no end before the window's start. A link wait at that start that the inferred slot's own
// flight brings takes the slot away again where the slot goes back for it, but not where that
// flight rests on the slot being unknown: such a wait is no input to read the answer from. A rule
// the walk back reads is no input where no slot stands, and the rule at the window's start is read
// only where a wait some rule gives the slot back for stands there; where a wait the start slot's
// own flight brings there meets builds that disagree, the slot is unknown. A move into
// awaiting_children where no release is recorded, or under a build with no frozen slot rule, stays
// unread. A slot inferred to start after its visit's entry is a take at that start, so the visit's
// question, the walk back's among them, is asked there: one a later build gives back at a release
// is not inferred again from it, and a rule the reader cannot read at an earlier entry is no input.
// A slot inferred at the reach was taken by its visit's entry and held to the reach, so it stands
// only where every build in force from that entry to the reach keeps it, and is unknown where one
// cannot be read. A ready mark gives the slot back only under a build that reads marks, so a later
// build that reads none takes the slot again after a release.
func TestTheGiveBacksOfAnInferredSlotBeforeTheWindowsStart(t *testing.T) {
	t.Parallel()
	v20, v19, e9be := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.57.3"], reentryCommits["legion-v19.49.1"]
	at := func(clock string) time.Time { return mustAt(t, "2001-03-05T"+clock+"Z") }
	turn := func(clock string) string {
		return `{"time":"2001-03-05T` + clock + `Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`
	}
	person := func(clock string) string {
		return `{"time":"2001-03-05T` + clock + `Z","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-1","tree":"ACME-1","reason":"question q-1 is awaiting an answer","since_seq":1}`
	}
	// released is ACME-1's carried slot from 08:40, which a pass takes back for its link wait on
	// ACME-2 at 09:03.
	released := map[string]string{
		slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:03:00", "in_progress", "", []string{"ACME-2"}),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
	}
	const (
		takenBack    = `{"time":"2001-03-05T09:03:00Z","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"link_wait"}],"passed":null}`
		childrenOpen = `{"time":"2001-03-05T10:20:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"implementing","holds":"implementing","children":"ACME-2"}`
	)
	blockedSince0800 := map[string]string{
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", []string{"ACME-2"}),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
	}
	for _, row := range []struct {
		name, rule, commit string
		record             BuildOptions
		lines              []string
		files              map[string]string
		want               []window.SlotSpan
		unneeded           string
	}{
		{name: "a children wait ends a slot from the reach", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "10:30:00", v20}),
			lines: []string{moved("09:20:00", "planning", "admitted", "backward"),
				`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-1","generation":1,"children":1}`,
				moved("10:45:00", "admitted", "planning", "gate_opened")},
			files: map[string]string{RawEventsDir + "/ACME-2.jsonl": reentryEvent("ACME-2", 1, "09:10:00", "todo", "ACME-1", reentryPerson, `[]`)},
			want:  []window.SlotSpan{{Start: at("09:00:00"), End: at("09:30:00"), Before: true, Inferred: true}}},
		{name: "a person wait ends a slot from the reach", rule: "legion-v19.57.3", commit: v19,
			record: recordOf(t, []string{"06:00:00", "10:30:00", untagged9689}),
			lines: []string{`{"time":"2001-03-05T09:40:00Z","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-1","tree":"ACME-1","reason":"question q-1 is awaiting an answer","since_seq":1}`,
				moved("10:45:00", "planning", "implementing", "planner_completed")},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("09:40:00"), Before: true, Inferred: true}}},
		{name: "a ready mark at the reach leaves no slot from the reach", rule: "legion-v19.57.3", commit: v19,
			record: recordOf(t, []string{"06:00:00", "10:30:00", v19}),
			files:  map[string]string{phaseCarryTestFile: jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"merging","to":"awaiting_merge","trigger":"ready","status":"in_progress"}`))}},
		{name: "a rule read after the give-back leaves the slot known", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "10:05:00", v20}, []string{"10:05:00", "10:30:00", noFrozenSlotRule}),
			lines:  []string{moved("10:10:00", "implementing", "testing", "implementation_ready")},
			files: map[string]string{
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "10:01:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
			},
			want:     []window.SlotSpan{{Start: at("09:00:00"), End: at("10:01:00"), Before: true, Inferred: true}},
			unneeded: "in force at 2001-03-05T10:10:00Z"},
		{name: "a slot given back for a wait and taken again before the window's start", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "10:30:00", v20}),
			lines: []string{moved("09:00:00", "planning", "implementing", "planner_completed"),
				`{"time":"2001-03-05T09:05:00Z","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"link_wait"}],"passed":null}`,
				turn("09:50:00")},
			files: map[string]string{
				slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:05:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil) + stateEvent("ACME-2", 2, "09:40:00", "done", "", nil),
			},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("09:05:00"), Before: true, Reason: "link_wait", ForWait: true},
				{Start: at("09:40:00"), Inferred: true}}},
		{name: "a slot given back for a wait that stands at the window's start", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:50:00", v20}, []string{"09:50:00", "10:30:00", v19}),
			lines: []string{`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:10:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:20:00", "planning", "implementing", "planner_completed"), turn("09:40:00")},
			files: map[string]string{
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:30:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
			},
			want: []window.SlotSpan{{Start: at("09:05:00"), End: at("09:10:00")}}},
		{name: "a slot given back at the reach leaves no input of a rule read before the reach", rule: "legion-v19.57.3", commit: v19,
			record: recordOf(t, []string{"06:00:00", "08:45:00", noFrozenSlotRule}, []string{"08:45:00", "10:30:00", untagged9689}),
			lines: []string{moved("08:30:00", "admitted", "planning", "gate_opened"), person("09:00:00"),
				moved("10:30:00", "planning", "implementing", "planner_completed")},
			unneeded: "in force at 2001-03-05T08:30:00Z"},
		{name: "a link wait that gives the slot back at the reach leaves no input of a rule read before the reach", rule: "legion-v20.42.5", commit: v20,
			record:   recordOf(t, []string{"06:00:00", "08:45:00", noFrozenSlotRule}, []string{"08:45:00", "10:30:00", v20}),
			lines:    []string{moved("08:30:00", "admitted", "planning", "gate_opened"), moved("10:30:00", "planning", "implementing", "planner_completed")},
			files:    blockedSince0800,
			unneeded: "in force at 2001-03-05T08:30:00Z"},
		{name: "a reading a give-back before the window's start discards leaves no input", rule: "legion-v19.57.3", commit: v19,
			record: recordOf(t, []string{"06:00:00", "09:02:00", untagged9689}, []string{"09:02:00", "09:04:00", noFrozenSlotRule}, []string{"09:04:00", "10:30:00", untagged9689}),
			lines: []string{moved("09:01:00", "planning", "implementing", "planner_completed"), takenBack, person("09:10:00"),
				moved("09:30:00", "implementing", "testing", "implementation_ready"),
				`{"time":"2001-03-05T09:40:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-tester","generation":1}`},
			files: released,
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("09:03:00"), Before: true, Reason: "link_wait", ForWait: true},
				{Start: at("09:30:00"), Inferred: true}},
			unneeded: "in force at 2001-03-05T09:03:00Z"},
		{name: "a slot no turn after its give-back shows is read no further", rule: "legion-v19.57.3", commit: v19,
			record: recordOf(t, []string{"06:00:00", "10:05:00", untagged9689}, []string{"10:05:00", "10:30:00", noFrozenSlotRule}),
			lines: []string{moved("09:01:00", "planning", "implementing", "planner_completed"), takenBack, turn("09:05:00"), person("09:10:00"),
				moved("09:30:00", "implementing", "testing", "implementation_ready"), moved("10:10:00", "testing", "reviewing", "tester_passed")},
			files:    released,
			want:     []window.SlotSpan{{Start: at("09:00:00"), End: at("09:03:00"), Before: true, Reason: "link_wait", ForWait: true}},
			unneeded: "in force at 2001-03-05T10:10:00Z"},
		{name: "a reading that ends in no slot before the window's start leaves no input", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:24:00", v20}, []string{"09:24:00", "09:26:00", untagged9689, e9be},
				[]string{"09:26:00", "09:50:00", v20}, []string{"09:50:00", "10:30:00", v19}),
			lines: []string{`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:10:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:20:00", "planning", "implementing", "planner_completed"), person("09:25:00"), turn("09:40:00")},
			files: map[string]string{
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:30:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
			},
			want:     []window.SlotSpan{{Start: at("09:05:00"), End: at("09:10:00")}},
			unneeded: "in force at 2001-03-05T09:25:00Z"},
		{name: "a rule at the window's start no wait there needs is not read", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:58:00", v20}, []string{"09:58:00", "10:02:00", noFrozenSlotRule}, []string{"10:02:00", "10:30:00", v20}),
			lines: []string{`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:10:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:20:00", "planning", "implementing", "planner_completed"), turn("09:40:00")},
			want:     []window.SlotSpan{{Start: at("09:05:00"), End: at("09:10:00")}, {Start: at("09:10:00"), Inferred: true}},
			unneeded: "in force at 2001-03-05T10:00:00Z"},
		{name: "a rule the walk back reads leaves no input where no slot stands", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "08:58:00", v20}, []string{"08:58:00", "09:02:00", noFrozenSlotRule},
				[]string{"09:02:00", "09:50:00", v20}, []string{"09:50:00", "10:30:00", v19}),
			lines: []string{`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:10:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				moved("09:20:00", "planning", "implementing", "planner_completed"), turn("09:40:00")},
			files: map[string]string{
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:30:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
			},
			want:     []window.SlotSpan{{Start: at("09:05:00"), End: at("09:10:00")}},
			unneeded: "in force at 2001-03-05T09:00:00Z"},
		{name: "a slot a link wait at the window's start takes away again", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "10:30:00", v20}),
			lines:  []string{moved("09:20:00", "admitted", "implementing", "gate_opened"), turn("09:40:00")},
			files:  blockedSince0800},
		{name: "a link wait the unknown start slot's own flight brings is no input to take it away", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:18:00", v20}, []string{"09:18:00", "09:22:00", noFrozenSlotRule}, []string{"09:22:00", "10:30:00", v20}),
			lines:  []string{moved("09:20:00", "admitted", "implementing", "gate_opened"), turn("09:40:00")},
			files:  blockedSince0800,
			want: []window.SlotSpan{{Start: at("09:20:00"), Inferred: true,
				Reason: "slot rule unread: no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T09:20:00Z", Unknown: true}}},
		{name: "a move into awaiting_children where no release is recorded stays unread", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "10:10:00", v20}),
			lines:  []string{moved("09:20:00", "planning", "implementing", "planner_completed"), childrenOpen},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("10:20:00"), Before: true, Inferred: true,
				Reason: "slot rule unread: missing release in force at 2001-03-05T10:10:00Z", Unknown: true}}},
		{name: "a move into awaiting_children under a build with no frozen slot rule stays unread", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "10:10:00", v20}, []string{"10:10:00", "10:30:00", noFrozenSlotRule}),
			lines:  []string{moved("09:20:00", "planning", "implementing", "planner_completed"), childrenOpen},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("10:20:00"), Before: true, Inferred: true,
				Reason: "slot rule unread: no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T10:20:00Z", Unknown: true}}},
		{name: "a wait the start slot's flight brings to the window's start makes it unknown where the builds there disagree", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:58:00", v20}, []string{"09:58:00", "10:02:00", v19, v20}, []string{"10:02:00", "10:30:00", v20}),
			lines:  []string{moved("09:20:00", "admitted", "implementing", "gate_opened"), turn("09:40:00")},
			files:  blockedSince0800,
			want: []window.SlotSpan{{Start: at("09:20:00"), Inferred: true,
				Reason: "slot rule unread: candidate builds in force at 2001-03-05T10:00:00Z disagree on whether the slot goes back for a link wait: " + v19 + ", " + v20, Unknown: true}}},
		// A slot inferred to start after its visit's entry is a take at that start, so its move-in
		// question is asked there, of the builds in force there: 958173da, in force from 09:20, keeps
		// no slot in retro, where 9689e2c5, in force at the entry, keeps one, so the slot 958173da
		// gives back at 09:30 is not inferred again from that release, though a worker's turn follows.
		{name: "a slot a later build gives back at a release is not inferred again from it", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:20:00", untagged9689}, []string{"09:20:00", "10:30:00", v20}),
			lines:  []string{`{"time":"2001-03-05T09:30:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`, turn("09:45:00")},
			files: map[string]string{
				slotCarryTestFile:  jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
				phaseCarryTestFile: jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`)),
			},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("09:30:00"), Before: true}}},
		// The same take reads no rule at an entry before it: no question of the visit the slot is
		// taken in, nor of a visit before it, is asked at the entry of either at 09:00, where no frozen
		// slot rule reads 8298fc71, so the slot taken again after the wait at 09:40 is known.
		{name: "a slot taken after its visit's entry reads no rule at that entry", rule: "legion-v20.42.5", commit: v20,
			record: recordOf(t, []string{"06:00:00", "09:02:00", noFrozenSlotRule}, []string{"09:02:00", "10:30:00", v20}),
			lines: []string{moved("09:00:00", "planning", "implementing", "planner_completed"),
				`{"time":"2001-03-05T09:05:00Z","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"link_wait"}],"passed":null}`,
				turn("09:50:00")},
			files: map[string]string{
				slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 2, "09:05:00", "in_progress", "", []string{"ACME-2"}),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil) + stateEvent("ACME-2", 2, "09:40:00", "done", "", nil),
			},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("09:05:00"), Before: true, Reason: "link_wait", ForWait: true},
				{Start: at("09:40:00"), Inferred: true}},
			unneeded: "in force at 2001-03-05T09:00:00Z"},
		// A slot inferred at the reach was taken by its visit's entry and held to the reach, so it
		// stands only under every build whose completed boot falls between that entry and the reach:
		// a build that keeps no slot in the phase gives it back at its boot reconcile, which before
		// the reach no line of the window shows. The phase is asked at the entry and at each
		// completed-boot checkpoint after it. 958173da, booted at 08:45, keeps no slot in retro, so
		// no slot stands at the reach, though 9689e2c5 kept one at the move into retro at 08:30;
		// e9be5bb3 keeps one there, so the slot stands until 958173da boots at 10:30; and a build no
		// frozen slot rule reads, booted at 08:40, leaves it unknown until 958173da boots at 10:30.
		{name: "a slot from the reach a later build before the reach keeps none of is given back", rule: "legion-v20.42.5", commit: v20,
			record: withRecordBoots(recordOf(t, []string{"06:00:00", "08:45:00", untagged9689}, []string{"08:45:00", "10:30:00", v20}), at("08:45:00")),
			lines:  []string{moved("08:30:00", "accepting", "retro", "sign_off"), moved("10:45:00", "retro", "merging", "retro_completed")}},
		{name: "a slot from the reach every build before the reach keeps stands", rule: "legion-v20.42.5", commit: v20,
			record: withRecordBoots(recordOf(t, []string{"06:00:00", "08:45:00", untagged9689}, []string{"08:45:00", "10:30:00", e9be}), at("08:45:00")),
			lines:  []string{moved("08:30:00", "accepting", "retro", "sign_off"), moved("10:45:00", "retro", "merging", "retro_completed")},
			want:   []window.SlotSpan{{Start: at("09:00:00"), End: at("10:30:00"), Before: true, Inferred: true}}},
		{name: "a slot from the reach a build before the reach cannot read is unknown", rule: "legion-v20.42.5", commit: v20,
			record: withRecordBoots(recordOf(t, []string{"06:00:00", "08:40:00", untagged9689}, []string{"08:40:00", "08:50:00", noFrozenSlotRule},
				[]string{"08:50:00", "10:30:00", untagged9689}), at("08:40:00"), at("08:50:00")),
			lines: []string{moved("08:30:00", "accepting", "retro", "sign_off"), moved("10:45:00", "retro", "merging", "retro_completed")},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("10:30:00"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T08:40:00Z"}}},
		// A ready mark gives the slot back only under a build that reads marks: 9542c6fb, in force at
		// the mark at 09:05, does, but untagged 9689e2c5, in force from 09:20, keeps a slot in merging
		// and reads no mark, so after the release at 09:30 a merger's turn shows the slot taken again,
		// until 9542c6fb boots at 10:30 and releases the standing ready mark.
		{name: "a slot a later build that reads no mark takes again after a release", rule: "legion-v19.57.3", commit: v19,
			record: recordOf(t, []string{"06:00:00", "09:20:00", v19}, []string{"09:20:00", "10:30:00", untagged9689}),
			lines: []string{moved("09:05:00", "merging", "awaiting_merge", "ready"),
				`{"time":"2001-03-05T09:30:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				`{"time":"2001-03-05T09:45:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-merger","generation":1}`},
			files: map[string]string{
				slotCarryTestFile:  jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
				phaseCarryTestFile: jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"retro","to":"merging","trigger":"retro_completed","status":"retro"}`)),
			},
			want: []window.SlotSpan{{Start: at("09:00:00"), End: at("09:30:00"), Before: true}, {Start: at("09:30:00"), End: at("10:30:00"), Inferred: true}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, row.rule, row.commit, "10:30:00")
			files := map[string]string{
				RawLogFile:                     jsonLines(append([]string{boot}, row.lines...)...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			}
			for name, content := range row.files {
				files[name] = content
			}
			w := lateBuild(t, m, row.record, files)
			in := w.Issues["ACME-1"].Timeline
			if slots := in.Slots; len(slots) != len(row.want) || len(slots) > 0 && !reflect.DeepEqual(slots, row.want) {
				t.Fatalf("slots = %+v, waits = %+v; want %+v", slots, in.Waits, row.want)
			}
			if row.unneeded != "" && slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == window.UnplacedSlotInput && u.Subject == "ACME-1" && strings.Contains(u.Reason, row.unneeded)
			}) {
				t.Fatalf("unreadable = %+v; want no slot rule input %s, which the slot no longer needs", w.Unreadable, row.unneeded)
			}
		})
	}
}

// Before the window's first part each slot question goes to every candidate build the release
// record names (slotReading.ask), and its answer is read where each holds a frozen slot rule, its
// code has the phase asked about, and all give the same answer, whatever their whole rules:
//   - 9689e2c5 and e9be5bb3 read different rules, but both keep a slot in planning and
//     implementing, so the slot from the reach is known and the window counts readings decided by
//     agreement (window.Window.AgreedReadings);
//   - 9542c6fb keeps a slot in accepting and 958173da does not, so a move into accepting stays
//     unread, naming both;
//   - a candidate with no frozen slot rule, 8298fc71, leaves the reading unread;
//   - a4afc224, one of the eleven untagged builds with 9689e2c5's slot code, reads keptUntilDone,
//     and 59214edf, one of the four that keep a slot in every phase but done, reads its own rule:
//     each keeps the slot in planning and implementing and gives it back at a move into done;
//   - a build answers nothing of a phase its code does not have: a move into awaiting_person under
//     59214edf, and into awaiting_children under 9689e2c5 and e9be5bb3, stays unread, naming the
//     phase and the build.
func TestCandidateBuildsAgreeOnTheAnswerToTheQuestionAsked(t *testing.T) {
	t.Parallel()
	v20, v19, e9be := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.57.3"], reentryCommits["legion-v19.49.1"]
	const (
		sharesUntilDone = "a4afc2242b0c126fe578487d9f277bc9fdf4b7cf"
		keepsToDone     = "59214edf47fc9d450657d7247736e856c4c2b0c5"
	)
	at := func(clock string) time.Time { return mustAt(t, "2001-03-05T"+clock+"Z") }
	planned := moved("09:20:00", "planning", "implementing", "planner_completed")
	for _, row := range []struct {
		name   string
		record BuildOptions
		lines  []string
		want   window.SlotSpan
		agreed bool
	}{
		{name: "two different rules that agree on a phase", record: recordOf(t, []string{"06:00:00", "10:30:00", untagged9689, e9be}),
			lines: []string{planned}, want: window.SlotSpan{Start: at("09:00:00"), Before: true, Inferred: true}, agreed: true},
		{name: "a question two rules disagree on", record: recordOf(t, []string{"06:00:00", "10:30:00", v19, v20}),
			lines: []string{moved("09:40:00", "reviewing", "accepting", "review_approved")}, agreed: true,
			want: window.SlotSpan{Start: at("09:00:00"), End: at("10:30:00"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: candidate builds in force at 2001-03-05T09:40:00Z disagree on whether a slot stays in accepting: " + v19 + ", " + v20}},
		{name: "a candidate with no frozen slot rule", record: recordOf(t, []string{"06:00:00", "10:30:00", v20, noFrozenSlotRule}),
			lines: []string{planned}, agreed: true,
			want: window.SlotSpan{Start: at("09:00:00"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T09:00:00Z"}},
		{name: "a build with 9689e2c5's slot code", record: recordOf(t, []string{"06:00:00", "10:30:00", sharesUntilDone}),
			lines: []string{planned, moved("09:40:00", "implementing", "done", "merged")},
			want:  window.SlotSpan{Start: at("09:00:00"), End: at("09:40:00"), Before: true, Inferred: true}},
		{name: "a build that keeps a slot in every phase but done", record: recordOf(t, []string{"06:00:00", "10:30:00", keepsToDone}),
			lines: []string{planned, moved("09:40:00", "implementing", "done", "merged")},
			want:  window.SlotSpan{Start: at("09:00:00"), End: at("09:40:00"), Before: true, Inferred: true}},
		{name: "a move into awaiting_person under a build with no such phase", record: recordOf(t, []string{"06:00:00", "10:30:00", keepsToDone}),
			lines: []string{moved("09:40:00", "planning", "awaiting_person", "gate_opened")},
			want: window.SlotSpan{Start: at("09:00:00"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: build " + keepsToDone + " in force at 2001-03-05T09:40:00Z has no awaiting_person phase to answer whether a slot stays in awaiting_person"}},
		{name: "a move into awaiting_children under builds with no such phase", record: recordOf(t, []string{"06:00:00", "10:30:00", untagged9689, e9be}),
			lines:  []string{planned, `{"time":"2001-03-05T10:20:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"implementing","holds":"implementing","children":"ACME-2"}`},
			agreed: true,
			want: window.SlotSpan{Start: at("09:00:00"), End: at("10:20:00"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: build " + untagged9689 + " in force at 2001-03-05T10:20:00Z has no awaiting_children phase to answer whether a slot stays in awaiting_children"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
			w := lateBuild(t, m, row.record, map[string]string{
				RawLogFile:                     jsonLines(append([]string{boot}, row.lines...)...),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			})
			slots := w.Issues["ACME-1"].Timeline.Slots
			if len(slots) != 1 || !reflect.DeepEqual(slots[0], row.want) {
				t.Fatalf("slots = %+v; want %+v", slots, row.want)
			}
			if row.want.Unknown && !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == window.UnplacedSlotInput && u.Subject == "ACME-1" && u.Reason == row.want.Reason
			}) {
				t.Fatalf("unreadable = %+v; want an input %q", w.Unreadable, row.want.Reason)
			}
			if (w.AgreedReadings > 0) != row.agreed {
				t.Fatalf("agreed readings = %d; want some %t", w.AgreedReadings, row.agreed)
			}
		})
	}
}

// A slot question two candidates agree on counts once (window.Window.AgreedReadings): 9542c6fb
// alone is in force at the reach and from 09:45, and 9689e2c5 and e9be5bb3 only from 09:15 to 09:45,
// where the one reading asked is whether ACME-1's slot goes back for its link wait on ACME-2 from
// 09:30. Neither gives it back, so the slot from the reach is known and the window counts one
// reading decided by agreement.
func TestASlotQuestionTwoCandidatesAgreeOnCountsOnce(t *testing.T) {
	t.Parallel()
	v20, v19, e9be := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v19.57.3"], reentryCommits["legion-v19.49.1"]
	m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
	record := recordOf(t, []string{"06:00:00", "09:15:00", v19}, []string{"09:15:00", "09:45:00", untagged9689, e9be},
		[]string{"09:45:00", "10:30:00", v19})
	w := lateBuild(t, m, record, map[string]string{
		RawLogFile: jsonLines(boot, moved("10:45:00", "implementing", "testing", "implementation_ready")),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil) +
			stateEvent("ACME-1", 2, "09:30:00", "in_progress", "", []string{"ACME-2"}),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "07:00:00", "todo", "", nil),
	})
	if slots := w.Issues["ACME-1"].Timeline.Slots; len(slots) != 1 || slots[0].Unknown || w.AgreedReadings != 1 {
		t.Fatalf("slots = %+v, agreed readings = %d, unreadable = %+v; want a known slot and one agreed reading",
			slots, w.AgreedReadings, w.Unreadable)
	}
}

// Whether a move shows its run started is a question posed to every candidate build too
// (provesStartAt). 958173da and 9689e2c5 have different start rules, but both say leaving
// implementing shows the start, so the implementing work from the reach is read with no start or
// slot input. e614c109 has no accepting, so it answers nothing of leaving it: where it and 59214edf
// are in force, the start stays unread, an unreadable input naming the phase and the build, and
// does not read as no start.
func TestTheStartQuestionGoesToEveryCandidateBuild(t *testing.T) {
	t.Parallel()
	const (
		inOrder         = "958173da0ea4cd03290a1964edf9eb92e6685200"
		productionCheck = "e614c109000b3bf0239611d341fa3a0d5175ced7"
		keepsToDone     = "59214edf47fc9d450657d7247736e856c4c2b0c5"
	)
	for _, row := range []struct {
		name, move, unread string
		builds             []string
	}{
		{name: "two start rules that agree on the question", builds: []string{inOrder, untagged9689},
			move: moved("09:30:00", "implementing", "testing", "implementation_ready")},
		{name: "a build with no such phase", builds: []string{productionCheck, keepsToDone},
			move: moved("09:30:00", "accepting", "retro", "sign_off"),
			unread: "whether the run had started by the accepting work at 2001-03-05T09:00:00Z: build " + productionCheck +
				" in force at 2001-03-05T09:00:00Z has no accepting phase to answer whether leaving accepting shows its run started"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", reentryCommits["legion-v20.42.5"], "10:30:00")
			w := lateBuild(t, m, recordOf(t, append([]string{"06:00:00", "10:30:00"}, row.builds...)), map[string]string{
				RawLogFile:                     jsonLines(boot, row.move),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			})
			if row.unread == "" {
				segments := w.Issues["ACME-1"].Timeline.Segments
				read := !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
					return u.Kind == "workflow-start" || u.Kind == window.UnplacedSlotInput
				})
				if !read || len(segments) == 0 || segments[0].Phase != "implementing" || !segments[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) {
					t.Fatalf("segments = %+v, unreadable = %+v; want implementing work from the reach and no start or slot input", segments, w.Unreadable)
				}
				return
			}
			if !slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
				return u.Kind == "workflow-start" && u.Subject == "ACME-1" && u.Detail == row.unread
			}) {
				t.Fatalf("unreadable = %+v; want a work start unread: %s", w.Unreadable, row.unread)
			}
		})
	}
}

// No two read builds that both have a phase answer differently whether leaving it shows the run's
// start, so the candidates' own answer (startAnswer) is read here from synthetic rules, with no table
// change: two builds whose code both has merging and whose start rules differ both say leaving it
// shows the start, so the answer is read; two whose rules answer differently leave it unread, naming
// both, and give no answer; and one whose code has no merging answers nothing of it.
func TestTheStartAnswerIsReadOnlyWhereEveryCandidateGivesIt(t *testing.T) {
	t.Parallel()
	at := mustAt(t, "2001-03-05T09:00:00Z")
	build := func(name string, phases []Phase, started ...Phase) buildInForce {
		return buildInForce{name: name, rule: historicalRule{started: started, phases: phases}}
	}
	withMerging := []Phase{PhaseAdmitted, PhasePlanning, PhaseMerging, PhaseDone}
	const what = "whether leaving merging shows its run started"
	for _, row := range []struct {
		name   string
		builds []buildInForce
		proves bool
		reason string
	}{
		{name: "two start rules that agree on the question", proves: true,
			builds: []buildInForce{build("a", withMerging, PhasePlanning, PhaseMerging), build("b", withMerging, PhaseMerging)}},
		{name: "two start rules that disagree on the question",
			builds: []buildInForce{build("a", withMerging, PhaseMerging), build("b", withMerging, PhasePlanning)},
			reason: "candidate builds in force at 2001-03-05T09:00:00Z disagree on " + what + ": a, b"},
		{name: "a build with no such phase",
			builds: []buildInForce{build("a", withMerging, PhaseMerging), build("b", []Phase{PhaseAdmitted, PhaseDone}, PhaseMerging)},
			reason: "build b in force at 2001-03-05T09:00:00Z has no merging phase to answer " + what},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			proves, asked, reason := startAnswer(row.builds, true, at, PhaseMerging, PhaseDone)
			if proves != row.proves || asked != what || reason != row.reason {
				t.Fatalf("startAnswer = %t, %q, %q; want %t, %q, %q", proves, asked, reason, row.proves, what, row.reason)
			}
		})
	}
}

// One reader entry can hold two generations after a native adoption (window.TreeAt.Generation), so
// a move inside the later one is work at its instant only where that run's own start shows
// (runFrom): the earlier generation's start proves nothing of it.
func TestAnEarlierGenerationsStartProvesNothingOfALaterOnes(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T09:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T09:45:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"planning","holds":"planning","children":"ACME-2"}`,
			`{"time":"2001-03-05T09:50:00Z","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":2}`,
			`{"time":"2001-03-05T10:00:00Z","msg":"workflow: a parent's open children are finished, so it goes back to the step its return takes","issue":"ACME-1","tree":"ACME-9","held":"planning","to":"planning","merged":false}`),
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "09:30:00", "todo"),
	})
	if slices.ContainsFunc(w.Issues["ACME-1"].Timeline.Segments, func(seg window.WorkSegment) bool {
		return seg.Phase == "planning" && seg.Start.Equal(mustAt(t, "2001-03-05T10:00:00Z"))
	}) {
		t.Fatalf("segments = %+v, entries = %+v; want no work at 10:00 from the earlier generation's start",
			w.Issues["ACME-1"].Timeline.Segments, w.Issues["ACME-1"].Timeline.Entries)
	}
}

// A build-in-force change after a slot's start rechecks every standing phase, merger ready mark
// and wait while it continues, only at completed-boot checkpoints where the new build's boot
// admission reconcile has run (a release-record span's From that is a `legion daemon started`
// line, or a part's `boot.Started`, never an apply start, an earlier `part.From` first line, or a
// paused boot). Crossing an unknown daemon span still records its unread reason unless a later
// unambiguous give-back ends the slot before the window's start.
func TestSlotEndRechecksStandingConditionsAtCompletedBoots(t *testing.T) {
	t.Parallel()
	v19, e9be := reentryCommits["legion-v19.57.3"], reentryCommits["legion-v19.49.1"]
	v20, v22 := reentryCommits["legion-v20.42.5"], reentryCommits["legion-v22.14.1"]
	at := func(clock string) time.Time { return mustAt(t, "2001-03-05T"+clock+"Z") }
	line := func(clock, msg string) string {
		return `{"time":"2001-03-05T` + clock + `Z","level":"INFO","msg":"` + msg + `","project":"ACME","admissionCap":4}`
	}
	stopping := func(clock string) string { return line(clock, "legion daemon stopping") }
	stopped := func(clock string) string { return line(clock, "legion daemon stopped") }
	started := func(clock string) string { return line(clock, "legion daemon started") }
	begins := func(clock string) string {
		return `{"time":"2001-03-05T` + clock + `Z","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`
	}
	t.Run("a standing ready mark after an unreadable stopped-span release ends at the next completed boot", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v19.57.3", v19, "10:30:00")
		record := reentryOptions(t, `[`+
			`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:10:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"}],"evidence":["synthetic"]},`+
			`{"from":"2001-03-05T09:10:00Z","to":"2001-03-05T09:15:00Z","daemon":"stopped","catchUp":"unknown","builds":[],"evidence":["synthetic stop"]},`+
			`{"from":"2001-03-05T09:15:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"}],"evidence":["synthetic"]},`+
			`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"stopped","catchUp":"unknown","builds":[],"evidence":["synthetic stop"]},`+
			`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+e9be+`"}],"evidence":["synthetic"]}]`)
		w := lateBuild(t, m, record, map[string]string{
			RawLogFile: jsonLines(
				stopping("09:10:00"), stopped("09:10:01"),
				// A crash-looping boot attempt with no started and no stopped line stays a
				// possible writer of the 09:30 release inside the later stopped span.
				begins("09:11:00"),
				`{"time":"2001-03-05T09:11:05Z","level":"INFO","msg":"legion workflow boot stage","stage":"store"}`,
				begins("09:14:00"), started("09:15:00"),
				stopping("09:20:00"), stopped("09:20:01"),
				begins("09:25:00"),
				`{"time":"2001-03-05T09:30:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				started("09:35:00"),
				`{"time":"2001-03-05T09:36:00Z","msg":"workflow: a merged issue's close waits for the issues beneath it","issue":"ACME-1","tree":"ACME-1","pullRequest":7,"waitingFor":"ACME-2"}`,
				`{"time":"2001-03-05T09:45:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-merger","generation":1}`,
				boot),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
			slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
			phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"merging","to":"awaiting_merge","trigger":"ready","status":"retro"}`)),
		})
		want := []window.SlotSpan{{Start: at("09:00:00"), End: at("09:30:00"), Before: true}}
		if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
			t.Errorf("slots = %+v; want only the carried slot to its 09:30 release, no unknown slot at the start", slots)
		}
		if slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == window.UnplacedSlotInput }) {
			t.Errorf("unreadable = %+v; want no unplaced-slot input once boot at 09:35 ends the standing mark", w.Unreadable)
		}
	})
	t.Run("a standing phase ended by a later completed boot after start", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
		record := reentryOptions(t, `[`+
			`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"}],"evidence":["synthetic"]},`+
			`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"stopped","catchUp":"unknown","builds":[],"evidence":["synthetic stop"]},`+
			`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+v20+`"}],"evidence":["synthetic"]}]`)
		w := lateBuild(t, m, record, map[string]string{
			RawLogFile: jsonLines(
				stopping("09:20:00"), stopped("09:20:01"),
				begins("09:30:00"), started("09:35:00"),
				moved("10:45:00", "retro", "merging", "retro_completed"),
				boot),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
			phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`)),
		})
		want := []window.SlotSpan{{Start: at("09:00:00"), End: at("09:35:00"), Before: true, Inferred: true}}
		if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
			t.Fatalf("slots = %+v; want %+v", slots, want)
		}
	})
	t.Run("a standing wait ended by a later completed boot after start", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
		record := reentryOptions(t, `[`+
			`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+v19+`"}],"evidence":["synthetic"]},`+
			`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"stopped","catchUp":"unknown","builds":[],"evidence":["synthetic stop"]},`+
			`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+v20+`"}],"evidence":["synthetic"]}]`)
		w := lateBuild(t, m, record, map[string]string{
			RawLogFile: jsonLines(
				stopping("09:20:00"), stopped("09:20:01"),
				begins("09:30:00"), started("09:35:00"),
				boot),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil) +
				stateEvent("ACME-1", 2, "09:10:00", "in_progress", "", []string{"ACME-2"}),
			RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "06:30:00", "todo", "", nil),
			phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)),
		})
		want := []window.SlotSpan{{Start: at("09:00:00"), End: at("09:35:00"), Before: true, Inferred: true}}
		if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
			t.Fatalf("slots = %+v; want %+v", slots, want)
		}
	})
	t.Run("a part boundary waits for legion daemon started rather than firing at part.From", func(t *testing.T) {
		t.Parallel()
		for _, movedBeforeStarted := range []bool{false, true} {
			name := "ends at boot.Started"
			if movedBeforeStarted {
				name = "does not fire before boot.Started when phase exits between part.From and boot.Started"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := shortWindow(t)
				m.Parts = []RawPart{
					{Start: at("09:00:00"), Release: "legion-v19.57.3", Commit: v19, Rule: "legion-v19.57.3"},
					{Start: at("11:00:00"), Release: "legion-v20.42.5", Commit: v20, Rule: "legion-v20.42.5"},
				}
				lines := []string{
					bootLine,
					stopping("10:59:00"), stopped("10:59:01"),
					begins("11:00:00"),
					started("11:00:30"),
				}
				if movedBeforeStarted {
					lines = append(lines, moved("11:00:15", "retro", "implementing", "backward"))
				}
				w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "09:00:05", v19}), map[string]string{
					RawLogFile:                     jsonLines(lines...),
					RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
					phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`)),
				})
				if len(w.Parts) != 2 || !w.Parts[1].From.Equal(at("11:00:00")) {
					t.Fatalf("parts = %+v; want part 2 From at the 11:00:00 first line", w.Parts)
				}
				want := []window.SlotSpan{{Start: at("09:00:00"), End: at("11:00:30"), Before: true, Inferred: true}}
				if movedBeforeStarted {
					want[0].End = time.Time{}
				}
				if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
					t.Fatalf("slots = %+v; want %+v", slots, want)
				}
			})
		}
	})
	t.Run("a completed boot whose candidates disagree leaves the slot unknown", func(t *testing.T) {
		t.Parallel()
		m, boot := lateFirstPart(t, "legion-v19.57.3", v19, "10:30:00")
		record := reentryOptions(t, `[`+
			`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"}],"evidence":["synthetic"]},`+
			`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"stopped","catchUp":"unknown","builds":[],"evidence":["synthetic stop"]},`+
			`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"},{"commit":"`+v20+`"}],"evidence":["synthetic"]}]`)
		w := lateBuild(t, m, record, map[string]string{
			RawLogFile: jsonLines(
				stopping("09:20:00"), stopped("09:20:01"),
				begins("09:30:00"), started("09:35:00"),
				boot),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
			phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`)),
		})
		want := []window.SlotSpan{{Start: at("09:00:00"), Before: true, Inferred: true, Unknown: true,
			Reason: "slot rule unread: candidate builds in force at 2001-03-05T09:35:00Z disagree on whether a slot stays in retro: " + untagged9689 + ", " + v20}}
		if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
			t.Fatalf("slots = %+v; want %+v", slots, want)
		}
	})
	t.Run("a span start at an apply start with no started line is not a checkpoint", func(t *testing.T) {
		t.Parallel()
		for _, beforeReach := range []bool{true, false} {
			name := "after start"
			if beforeReach {
				name = "before reach"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m, boot := lateFirstPart(t, "legion-v19.57.3", v19, "10:30:00")
				files := map[string]string{
					RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
				}
				var record BuildOptions
				var want []window.SlotSpan
				if beforeReach {
					record = recordOf(t, []string{"06:00:00", "08:45:00", untagged9689}, []string{"08:45:00", "10:30:00", untagged9689, v20})
					files[RawLogFile] = jsonLines(moved("08:30:00", "accepting", "retro", "sign_off"), moved("10:45:00", "retro", "merging", "retro_completed"), boot)
					want = []window.SlotSpan{{Start: at("09:00:00"), Before: true, Inferred: true}}
				} else {
					record = recordOf(t, []string{"06:00:00", "09:20:00", untagged9689}, []string{"09:20:00", "10:30:00", untagged9689, v20})
					files[RawLogFile] = jsonLines(boot)
					files[phaseCarryTestFile] = jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`))
					want = []window.SlotSpan{{Start: at("09:00:00"), Before: true, Inferred: true}}
				}
				w := lateBuild(t, m, record, files)
				if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
					t.Fatalf("slots = %+v, unreadable = %+v; want %+v", slots, w.Unreadable, want)
				}
			})
		}
	})
	t.Run("a paused boot does not release a standing slot", func(t *testing.T) {
		t.Parallel()
		m := shortWindow(t)
		m.Parts = []RawPart{
			{Start: at("09:00:00"), Release: "legion-v19.57.3", Commit: v19, Rule: "legion-v19.57.3"},
			{Start: at("11:00:00"), Release: "legion-v22.14.1", Commit: v22, Rule: "legion-v22.14.1"},
		}
		w := lateBuild(t, m, recordOf(t, []string{"06:00:00", "09:00:05", v19}), map[string]string{
			RawLogFile: jsonLines(
				bootLine,
				`{"time":"2001-03-05T10:50:00Z","level":"INFO","msg":"pause: the project is paused","pause":1,"reason":"maintenance"}`,
				stopping("10:59:00"), stopped("10:59:01"),
				begins("11:00:00"), started("11:00:15"),
				`{"time":"2001-03-05T11:10:00Z","level":"INFO","msg":"pause: the project is resumed","pause":1}`),
			RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
			phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`)),
		})
		want := []window.SlotSpan{{Start: at("09:00:00"), Before: true, Inferred: true}}
		if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
			t.Fatalf("slots = %+v; want %+v", slots, want)
		}
	})
	t.Run("crossing an unknown daemon span after start records its unread reason unless a later checkpoint ends it before the start", func(t *testing.T) {
		t.Parallel()
		t.Run("stays unknown when nothing ends it", func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
			record := reentryOptions(t, `[`+
				`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+v20+`"}],"evidence":["synthetic"]},`+
				`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"unknown","builds":[],"evidence":["synthetic gap"]},`+
				`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+v20+`"}],"evidence":["synthetic"]}]`)
			w := lateBuild(t, m, record, map[string]string{
				RawLogFile:                     jsonLines(started("09:35:00"), boot),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)),
			})
			want := []window.SlotSpan{{Start: at("09:00:00"), Before: true, Inferred: true, Unknown: true,
				Reason: "slot rule unread: missing release in force at 2001-03-05T09:20:00Z"}}
			if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
				t.Fatalf("slots = %+v; want %+v", slots, want)
			}
		})
		t.Run("dropped when a later boot checkpoint ends the start slot before the window starts", func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
			record := reentryOptions(t, `[`+
				`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T09:20:00Z","daemon":"running","builds":[{"commit":"`+untagged9689+`"}],"evidence":["synthetic"]},`+
				`{"from":"2001-03-05T09:20:00Z","to":"2001-03-05T09:35:00Z","daemon":"unknown","builds":[],"evidence":["synthetic gap"]},`+
				`{"from":"2001-03-05T09:35:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"`+v20+`"}],"evidence":["synthetic"]}]`)
			w := lateBuild(t, m, record, map[string]string{
				RawLogFile: jsonLines(
					`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
					`{"time":"2001-03-05T09:15:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
					started("09:35:00"), boot),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
				slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"retro"}`)),
			})
			want := []window.SlotSpan{{Start: at("09:00:00"), End: at("09:05:00"), Before: true}}
			if slots := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(slots, want) {
				t.Fatalf("slots = %+v; want %+v", slots, want)
			}
			if slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == window.UnplacedSlotInput }) {
				t.Fatalf("unreadable = %+v; want no unplaced-slot input", w.Unreadable)
			}
		})
	})
}

func withRecordBoots(opts BuildOptions, boots ...time.Time) BuildOptions {
	opts.ReleaseRecordBoots = append(slices.Clone(opts.ReleaseRecordBoots), boots...)
	return opts
}

// A release-record file's top-level boots array supplies the `legion daemon started` instants
// before the window's log reach so pre-reach completed boots act as checkpoints while apply starts
// without a boot entry do not. Each boot entry must name its completed instant in at.
func TestReleaseRecordFileBootsSupplyPreReachCheckpoints(t *testing.T) {
	t.Parallel()
	v20 := reentryCommits["legion-v20.42.5"]
	for _, row := range []struct {
		name, bootField, wantErr string
		want                     []window.SlotSpan
	}{
		{name: "with boots", bootField: `"boots":[{"at":"2001-03-05T08:45:00Z","boot":42}],`},
		{name: "without boots", want: []window.SlotSpan{{
			Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T10:30:00Z"), Before: true, Inferred: true,
		}}},
		{name: "boot without at", bootField: `"boots":[{"boot":42}],`, wantErr: "release-record boot 1 has no at timestamp"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, boot := lateFirstPart(t, "legion-v20.42.5", v20, "10:30:00")
			content := []byte(`{"format":1,"project":"ACME",` + row.bootField + `"spans":[` +
				`{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T08:45:00Z","daemon":"running","builds":[{"commit":"` + untagged9689 + `"}],"evidence":["synthetic"]},` +
				`{"from":"2001-03-05T08:45:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[{"commit":"` + v20 + `"}],"evidence":["synthetic"]}]}`)
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			sum := fmt.Sprintf("%x", sha256.Sum256(content))
			w, err := Build(writeRawDir(t, m, map[string]string{
				RawLogFile:                     jsonLines(moved("08:30:00", "accepting", "retro", "sign_off"), moved("10:45:00", "retro", "merging", "retro_completed"), boot),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "08:00:00", "todo"),
			}), BuildOptions{ReleaseRecordPath: path, ReleaseRecordSHA256: sum})
			if row.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantErr) {
					t.Fatalf("record error = %v; want %q", err, row.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			slots := w.Issues["ACME-1"].Timeline.Slots
			if row.want == nil {
				if len(slots) != 0 {
					t.Fatalf("slots = %+v; want no reach slot once the recorded 08:45 boot of v20.42.5 ended retro", slots)
				}
			} else if !reflect.DeepEqual(slots, row.want) {
				t.Fatalf("slots = %+v; want %+v", slots, row.want)
			}
		})
	}
}
