package daemon

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The check c-daemon-texts-are-facts, third test, at this head: each list of a daemon text names
// whole each item its reader acts on, names by key alone each item the reader needs to know of and
// does not act on, and, of items it does not act on that a command lists in full, names the first
// 20 in that command's order, then counts the rest and gives the command (R3).
//
// listRules gives that rule for each list field of each kind on the one list (texts.Entries). Each
// list field a kind's record declares, at any depth, as encoding/json reads it (listFieldsOf), fails
// where listRules gives it no rule, and each rule fails where the record declares no such list, so
// a kind added later with a list field fails until it has a rule. A record of each kind that has a
// list is built by reflection (listFill), each list at every depth holding 25 items and each value
// set and of its own, then published as its form is published (listPublished) and read back
// through the fields it states (goldenFieldsOf):
//
//   - each whole list names all 25 items, at every depth, each item with every field set at the
//     value set; so does each list a source outside the daemon's texts cuts (a launcher's report,
//     the workspace read's answer, the intake's give-up notice), whose record holds the count of
//     what that source left out, and where listRules names the daemon's code that reads the
//     source, that code, given 25 items, names the first 20 in the order given and counts the
//     other 5 (listCutHolds);
//   - each list of keys is a list of strings, and names all 25, each at its value;
//   - each bounded list's record holds, beside the list, the count of the rest (an integer) and the
//     command that lists them all (a string), and the daemon's own builder of it, given 25 items,
//     names the first 20 in the order given, counts the other 5 and gives a command (listCutHolds).
//
// The samples of the golden file (goldenSamples), read through the fields they state, hold the
// lists of the daemon's builders over real inputs:
//
//   - A catch-up, of a root's architect and of a child's own architect
//     alike, over a tree of 60 issues: the 20 recorded issues that are not done with their fields
//     and the 5 children not yet released whole, which are the 25 that are not done; the 35 done
//     ones by key alone; and the 3 waiting in accepting for this architect's acceptance, in the
//     catch-up's accepting list. The record has no reason (texts.CatchUpRecord): the accepting
//     list is where an earlier release's reason named them.
//   - The children-first notice names all 30 open children.
//   - A tick names its held and blocked lists and its 30 silent workers whole.
//   - The CI settlement, the review-stuck reason of a head GitHub will not merge, and the
//     settlement wake of a role the settlement woke (workflow.SettlementWake) each name the 25
//     checks that failed or were cancelled, each by GitHub's word for its run where the settlement
//     carried one, name the 5 that GitHub skipped in a list of their own under the key that says
//     a skipped check ran nothing (dispatch://INFRA-4135's R1), and name `gh pr checks` with the
//     pull request and its repository; the settlement and the wake name the phase. Of the 30
//     checks that succeeded, the first rendering's settlement gives 15 GitHub's word neutral: a
//     neutral check ran and proved no pass, so each text names those 15 in a list of their own
//     and counts as passed only the 15 with the word success. The second rendering's settlement
//     carries no word, and each text counts all 30 as passed. The head also carries 30 commit
//     statuses, 3 of them in state failure or error: each text names the 3 with their states and
//     counts the other 27 apart from the checks that passed.
//   - The awaiting-children notice of a parent with 30 open children, the 25th blocked by an issue
//     above it on its own parent chain, names all 30 with their statuses and that child with its
//     block. Over a tester's completion of a 3,000-character summary and a handoff record, it
//     carries the summary cut to its first 1,000 with the count of the rest, 2000, in its words
//     object, and the handoff's phase, version and commit; over a completion that names no handoff
//     record, it carries a summary of 1,500 characters whole, with no count and no handoff. The
//     phase-ended message to the worker of that parent names the first 20 of those children in
//     the order the hold names them, each with its status, the count of the other 10 and the
//     command that lists them all (`dispatch issues --project <PROJECT> --parent <KEY> --all`),
//     and its held reason names none of them.
//   - An update round ask, and an update-stalled notice of that round, name the image by a short
//     digest and each of the 30 settings by its key, with no value.
func TestEveryListNamesWhatNeedsAction(t *testing.T) {
	t.Parallel()
	listRulesHold(t, goldenRenderings[0])

	samples := goldenSamples(t)
	fieldsOf := func(kind texts.Kind, variant string, n int) goldenFields {
		t.Helper()
		for i := range samples {
			s := &samples[i]
			if s.Kind == kind && s.Variant == variant && s.Sample == n {
				entry, _ := texts.Lookup(kind)
				fields, problems := goldenFieldsOf(s, entry)
				for _, problem := range problems {
					t.Errorf("%s: %s", s.id(), problem)
				}
				return fields
			}
		}
		t.Fatalf("no sample %s/%s#%d", kind, variant, n)
		return goldenFields{}
	}
	list := func(values map[string]string, key string) []string {
		n, _ := strconv.Atoi(values[key+"#"])
		items := make([]string, n)
		for i := range n {
			items[i] = values[fmt.Sprintf("%s[%d]", key, i)]
		}
		return items
	}
	keysOf := func(values map[string]string, key, field string) []string {
		n, _ := strconv.Atoi(values[key+"#"])
		keys := make([]string, n)
		for i := range n {
			keys[i] = values[fmt.Sprintf("%s[%d].%s", key, i, field)]
		}
		return keys
	}

	for _, r := range goldenRenderings {
		for _, variant := range []string{"root", "child"} {
			tree := goldenTreeOf(r, variant)
			values := fieldsOf(texts.CatchUp, variant, r.n).values
			issues := keysOf(values, "catch_up.issues", "key")
			if !slices.Equal(issues, tree.notDone) {
				t.Errorf("%s catch-up #%d names the issues %v, want the %d not done %v", variant, r.n, issues, len(tree.notDone), tree.notDone)
			}
			titles := map[string]string{}
			for _, member := range tree.members {
				titles[member.Key] = member.Title
			}
			for i, key := range issues {
				for _, field := range []string{"title", "phase", "status"} {
					if values[fmt.Sprintf("catch_up.issues[%d].%s", i, field)] == "" {
						t.Errorf("%s catch-up #%d names %s with no %s", variant, r.n, key, field)
					}
				}
				if got := values[fmt.Sprintf("catch_up.issues[%d].title", i)]; got != titles[key] {
					t.Errorf("%s catch-up #%d names %s with the title %q, want its whole title", variant, r.n, key, goldenCut(got))
				}
			}
			unreleased := keysOf(values, "catch_up.unreleased", "key")
			if !slices.Equal(unreleased, tree.unreleased) {
				t.Errorf("%s catch-up #%d names the children not released %v, want %v", variant, r.n, unreleased, tree.unreleased)
			}
			for i := range unreleased {
				if values[fmt.Sprintf("catch_up.unreleased[%d].parent", i)] == "" || values[fmt.Sprintf("catch_up.unreleased[%d].status", i)] == "" {
					t.Errorf("%s catch-up #%d names the child %s not whole", variant, r.n, unreleased[i])
				}
			}
			if n := len(issues) + len(unreleased); n != 25 {
				t.Errorf("%s catch-up #%d names %d issues that are not done, want 25", variant, r.n, n)
			}
			done := list(values, "catch_up.done")
			if !slices.Equal(done, tree.done) || len(done) != 35 {
				t.Errorf("%s catch-up #%d names the done issues %v, want the 35 %v by key", variant, r.n, done, tree.done)
			}
			// A done issue is named by its key alone: no field of the catch-up is a field of an
			// item of its done list.
			for path := range values {
				if strings.HasPrefix(path, "catch_up.done[") && strings.Contains(path, "].") {
					t.Errorf("%s catch-up #%d names a done issue with a field, %s, want each by its key alone", variant, r.n, path)
				}
			}
			if accepting := list(values, "catch_up.accepting"); !slices.Equal(accepting, tree.accepting) || len(accepting) != 3 {
				t.Errorf("%s catch-up #%d names %v waiting for acceptance, want the 3 %v", variant, r.n, accepting, tree.accepting)
			}
		}

		wait := goldenChildWait(r)
		var open []string
		for _, child := range wait.Open {
			open = append(open, child.Key)
		}
		values := fieldsOf(texts.ChildrenFirst, "open-children", r.n).values
		if got := keysOf(values, "children", "key"); !slices.Equal(got, open) || len(got) != 30 {
			t.Errorf("children-first #%d names %v, want all 30 open children %v", r.n, got, open)
		}

		held, blocked, silent := goldenTickLists(r)
		values = fieldsOf(texts.Tick, "tick", r.n).values
		goldenWhole(t, fmt.Sprintf("tick #%d held", r.n), values, "held", held, func(i int, h record.HeldIssue) map[string]string {
			return map[string]string{"issue": h.Issue, "reason": string(h.Reason), "heldBy": strings.Join(h.HeldBy, ",")}
		})
		goldenWhole(t, fmt.Sprintf("tick #%d blocked", r.n), values, "blocked", blocked, func(i int, b record.BlockedIssue) map[string]string {
			return map[string]string{"issue": b.Issue, "blockedBy": strings.Join(b.BlockedBy, ",")}
		})
		goldenWhole(t, fmt.Sprintf("tick #%d silent", r.n), values, "silent", silent, func(i int, s record.SilentIssue) map[string]string {
			return map[string]string{"issue": s.Issue, "role": string(s.Role), "silent": s.Silent}
		})
		if len(blocked) != 173 || len(silent) != 30 {
			t.Fatalf("the tick's lists hold %d blocked and %d silent, want 173 and 30", len(blocked), len(silent))
		}

		for _, settled := range []struct {
			kind       texts.Kind
			variant    string
			label      string
			number     int
			phase      bool
			conclusion bool
		}{
			{texts.CISettled, "settled", "settled", 1000 + r.n, true, true},
			{texts.ReviewStuck, "merge-state", "stuck", 800 + r.n, false, true},
			{texts.PodWake, "checks", "wake", 500 + r.n, true, true},
		} {
			checks := goldenChecks(r, settled.label)
			values := fieldsOf(settled.kind, settled.variant, r.n).values
			named := keysOf(values, "not_passed", "check")
			if !slices.Equal(named, checks.notPassed) || len(named) != 25 {
				t.Errorf("%s #%d names the checks %v that did not pass, want the 25 %v", settled.kind, r.n, named, checks.notPassed)
			}
			for i, name := range named {
				want := checks.conclusionOf[name]
				if got := values[fmt.Sprintf("not_passed[%d].conclusion", i)]; got != want {
					t.Errorf("%s #%d names %q %s, want %s", settled.kind, r.n, name, got, want)
				}
			}
			statuses := keysOf(values, "not_passed_statuses", "context")
			if !slices.Equal(statuses, checks.notPassedStatuses) || len(statuses) != 3 {
				t.Errorf("%s #%d names the commit statuses %v that did not pass, want the 3 %v", settled.kind, r.n, statuses, checks.notPassedStatuses)
			}
			for i, context := range statuses {
				want := string(checks.stateOf[context])
				if got := values[fmt.Sprintf("not_passed_statuses[%d].state", i)]; got != want {
					t.Errorf("%s #%d names the commit status %q %s, want %s", settled.kind, r.n, context, got, want)
				}
			}
			if skipped := list(values, "skipped"); !slices.Equal(skipped, checks.skipped) || len(skipped) != 5 {
				t.Errorf("%s #%d names the checks %v skipped, want the 5 %v", settled.kind, r.n, skipped, checks.skipped)
			}
			if values["each_skipped_check"] != texts.RanNothing {
				t.Errorf("%s #%d says of each skipped check %q, want %q once beside the list", settled.kind, r.n, values["each_skipped_check"], texts.RanNothing)
			}
			passed, neutral := 30, 0
			if r.n == 1 {
				passed, neutral = 15, 15
			}
			if got := list(values, "neutral"); !slices.Equal(got, checks.neutral) || len(got) != neutral {
				t.Errorf("%s #%d names the checks %v neutral, want the %d %v", settled.kind, r.n, got, neutral, checks.neutral)
			}
			if values["passed"] != strconv.Itoa(passed) || values["passed_statuses"] != "27" || checks.passed != passed || checks.statusesPassed != 27 {
				t.Errorf("%s #%d counts %s checks and %s commit statuses that passed, want the %d checks and, apart, the 27 commit statuses",
					settled.kind, r.n, values["passed"], values["passed_statuses"], passed)
			}
			if want := fmt.Sprintf("gh pr checks %d --repo %s", settled.number, r.repo); values["list_passed"] != want {
				t.Errorf("%s #%d lists them with %q, want %q", settled.kind, r.n, values["list_passed"], want)
			}
			if settled.phase && values["phase"] == "" {
				t.Errorf("%s #%d names no phase", settled.kind, r.n)
			}
		}

		parent, thirty := r.key(320), goldenThirtyOpen(r)
		long := r.words("awaiting/long", 3000)
		values = fieldsOf(texts.AwaitingChildren, "thirty-open", r.n).values
		goldenWhole(t, fmt.Sprintf("awaiting-children #%d children", r.n), values, "children", thirty, func(i int, c record.OpenChild) map[string]string {
			return map[string]string{"key": c.Key, "status": c.Status, "released": strconv.FormatBool(c.Released), "cycle": c.Cycle}
		})
		if thirty[24].Cycle != r.key(321) || values["children[24].cycle"] != r.key(321) {
			t.Errorf("awaiting-children #%d names the 25th child %s blocked by %q, want %s above it on its parent chain", r.n, thirty[24].Key, values["children[24].cycle"], r.key(321))
		}
		if values["summary"] != long[:texts.Summary] || values["words.summary.rest"] != "2000" || values["words.summary.by"] != string(claim.RoleTester) {
			t.Errorf("awaiting-children #%d carries the summary %q by %q with the rest %q, want the first %d of the 3,000 characters, by the tester, with the rest 2000",
				r.n, goldenCut(values["summary"]), values["words.summary.by"], values["words.summary.rest"], texts.Summary)
		}
		if values["handoff_phase"] != "test" || values["handoff_version"] != strconv.Itoa(2+r.n) || values["handoff_commit"] != r.sha("awaiting/commit") {
			t.Errorf("awaiting-children #%d names the handoff %q version %q at %q, want test, %d and %s", r.n,
				values["handoff_phase"], values["handoff_version"], values["handoff_commit"], 2+r.n, r.sha("awaiting/commit"))
		}
		values = fieldsOf(texts.AwaitingChildren, "whole-summary", r.n).values
		if values["summary"] != r.words("awaiting/whole", 1500) {
			t.Errorf("awaiting-children #%d carries the summary %q of a completion that names no handoff record, want its 1,500 characters whole", r.n, goldenCut(values["summary"]))
		}
		for _, key := range []string{"words.summary.rest", "handoff_phase", "handoff_version", "handoff_commit"} {
			if got, named := values[key]; named {
				t.Errorf("awaiting-children #%d over a completion that names no handoff record names %s = %q, want no such field", r.n, key, got)
			}
		}

		values = fieldsOf(texts.PhaseEnded, "thirty-open", r.n).values
		goldenWhole(t, fmt.Sprintf("phase-ended #%d children", r.n), values, "children", thirty[:20], func(i int, c record.OpenChild) map[string]string {
			return map[string]string{"key": c.Key, "status": c.Status}
		})
		if want := "dispatch issues --project " + r.prefix + " --parent " + parent + " --all"; values["more_children"] != "10" || values["list_children"] != want {
			t.Errorf("phase-ended #%d counts %q more children and lists them with %q, want 10 and %q", r.n, values["more_children"], values["list_children"], want)
		}
		for path, value := range values {
			for _, child := range thirty[20:] {
				if strings.Contains(value, child.Key) {
					t.Errorf("phase-ended #%d names %s, the child that the count of the rest holds, at %s", r.n, child.Key, path)
				}
			}
			for _, child := range thirty[:20] {
				if path == "held_reason" && strings.Contains(value, child.Key) {
					t.Errorf("phase-ended #%d names %s in its held reason, want the children in their own fields", r.n, child.Key)
				}
			}
		}

		drift := goldenDrift(r)
		var settings []string
		for _, item := range drift[1:] {
			settings = append(settings, item.Key)
		}
		for _, round := range []struct {
			kind    texts.Kind
			variant string
			prefix  string
		}{{texts.UpdateAsk, "drift", ""}, {texts.UpdateStalled, "drift", "update."}} {
			values := fieldsOf(round.kind, round.variant, r.n).values
			images := list(values, round.prefix+"images")
			if len(images) != 1 || images[0] != texts.ShortDigest(drift[0].Image) || len(images[0]) != 12 {
				t.Errorf("%s #%d names the images %v, want the new image by its short digest %s", round.kind, r.n, images, texts.ShortDigest(drift[0].Image))
			}
			if got := list(values, round.prefix+"settings"); !slices.Equal(got, settings) || len(got) != 30 {
				t.Errorf("%s #%d names the settings %v, want the 30 keys %v", round.kind, r.n, got, settings)
			}
			for path, value := range values {
				if strings.Contains(value, drift[0].Image) {
					t.Errorf("%s #%d names the image's whole reference at %s", round.kind, r.n, path)
				}
			}
		}
	}
}

// goldenWhole fails unless values names list at key whole: every item, each field of it as want
// gives it.
func goldenWhole[T any](t *testing.T, what string, values map[string]string, key string, list []T, want func(int, T) map[string]string) {
	t.Helper()
	if got := values[key+"#"]; got != strconv.Itoa(len(list)) {
		t.Errorf("%s names %s items, want all %d", what, got, len(list))
		return
	}
	for i, item := range list {
		for field, value := range want(i, item) {
			path := fmt.Sprintf("%s[%d].%s", key, i, field)
			got, ok := values[path]
			if field == "heldBy" || field == "blockedBy" {
				got = strings.Join(goldenListAt(values, path), ",")
				ok = true
			}
			if !ok || got != value {
				t.Errorf("%s: %s = %q, want %q", what, path, got, value)
			}
		}
	}
}

// goldenListAt is the list values holds at path.
func goldenListAt(values map[string]string, path string) []string {
	n, _ := strconv.Atoi(values[path+"#"])
	items := make([]string, n)
	for i := range n {
		items[i] = values[fmt.Sprintf("%s[%d]", path, i)]
	}
	return items
}

// The rules of R3 that a list field follows (listRule.rule).
const (
	// listWhole names every item, each with every field of it.
	listWhole = "whole"
	// listKeys names every item, each a string: a key alone, with no field.
	listKeys = "keys"
	// listBounded names at most listNamed items, in the order given, then the count of the rest
	// (listRule.count) and the command that lists them all (listRule.command). Only a builder cuts
	// such a list (listRule.build).
	listBounded = "bounded"
	// listSource names every item the daemon's source gives, beside the count of the rest that the
	// source's own bound left out (listRule.count): a part outside the daemon's texts cuts it.
	listSource = "source"
)

const (
	// listItems is how many items the test gives each list: more than listNamed.
	listItems = 25
	// listNamed is the most items a bounded list names.
	listNamed = 20
)

// listRule is the R3 rule of one list field of one kind.
type listRule struct {
	kind texts.Kind
	// path is the field's path as encoding/json names it: a.b for a field of a nested object, a[].b
	// for a list in each item of list a.
	path string
	// rule is listWhole, listKeys, listBounded or listSource.
	rule string
	// count is the path of the field that counts the items the list leaves out (bounded, source),
	// and command the path of the field that holds the command that lists them all (bounded).
	count, command string
	// build is the record the daemon's own code builds to issue from items items, with those items
	// in the order given: the builder that cuts a bounded list, or the code that reads a source
	// list from the source that cuts it.
	build func(t *testing.T, r goldenRendering, issue string, items int) listBuilt
}

// listBuilt is a record that a builder of the daemon's made, and the items it was given, in the
// order given: each item as the text names it, its fields by their names, or a value at "".
type listBuilt struct {
	rec   any
	items []map[string]string
}

// listRules is the R3 rule of every list field of every kind on the list. A comment gives the
// reason where the field's name does not make the rule plain.
var listRules = []listRule{
	// Each defect a return carries, and each reason a next change carries, is work the task does:
	// the worker acts on every one.
	{kind: texts.PhaseAssignment, path: "carried_defects", rule: listWhole},
	{kind: texts.PhaseAssignment, path: "change_reasons", rule: listWhole},
	// Each check the look reads is one the checking role records a result of.
	{kind: texts.CheckLook, path: "checks", rule: listWhole},
	// Each issue beneath that the close waits for, by its key, which the architect reads in state.
	{kind: texts.CloseWaits, path: "waiting_for", rule: listKeys},
	// Each task of the plan not done or left holds the close of a stopped child set back from done:
	// its owning architect fixes that blocker and writes done again, or a person closes the child
	// (roles/architect.md).
	{kind: texts.CloseWaits, path: "open_tasks", rule: listWhole},
	// Each check with no pass holds the close: an agent runs it and records its result.
	{kind: texts.CloseWaitNoResult, path: "no_pass", rule: listWhole},
	// Each check a person approves before the issue closes, by its block id.
	{kind: texts.ChecksUnapproved, path: "checks", rule: listKeys},
	{kind: texts.CloseWaitStanding, path: "unapproved.checks", rule: listKeys},
	// Each term that still holds the close is one the architect moves or waits out: an issue
	// beneath in the workflow, an open child, a check with no pass, a production check, a pull
	// request of its set, a reason a next change carries.
	{kind: texts.CloseWaitStanding, path: "beneath", rule: listWhole},
	{kind: texts.CloseWaitStanding, path: "open_children", rule: listWhole},
	{kind: texts.CloseWaitStanding, path: "no_pass", rule: listWhole},
	{kind: texts.CloseWaitStanding, path: "production_checks", rule: listWhole},
	{kind: texts.CloseWaitStanding, path: "held_pull_requests", rule: listWhole},
	{kind: texts.CloseWaitStanding, path: "reasons", rule: listWhole},
	// Each check Dispatch said something of is a reason the read does not count, which the architect reads.
	{kind: texts.CloseWaitStanding, path: "unread.said", rule: listWhole},
	// Each reason the change carries is work its steps take.
	{kind: texts.NextChange, path: "reasons", rule: listWhole},
	// The reasons the change that reached the count carries, which the architect weighs to stop the
	// work, and each pull request of the issue's generations, by its key.
	{kind: texts.NextChangeCount, path: "reasons", rule: listWhole},
	{kind: texts.NextChangeCount, path: "pull_requests", rule: listKeys},
	{kind: texts.PhaseAssignment, path: "steps", rule: listWhole},
	{kind: texts.PhaseAssignment, path: "reported", rule: listWhole},
	{kind: texts.PhaseAssignment, path: "not_passed", rule: listWhole},
	{kind: texts.PhaseAssignment, path: "skipped", rule: listWhole},
	// A check GitHub concluded neutral ran and proved no pass: the reader weighs each one as it
	// decides to wait, fix or run again (roles/pod.md), in every text that names a head's checks.
	{kind: texts.PhaseAssignment, path: "neutral", rule: listWhole},
	{kind: texts.PhaseAssignment, path: "not_passed_statuses", rule: listWhole},
	{kind: texts.PhaseAssignment, path: "stopped_tasks", rule: listWhole},
	// Each open linked pull request is one the worker works at its head in its own repository, and
	// each link with a hold is one it leaves to the architect (roles/pod.md).
	{kind: texts.PhaseAssignment, path: "linked_pull_requests", rule: listWhole},
	{kind: texts.PhaseResume, path: "steps", rule: listWhole},
	{kind: texts.PhaseResume, path: "reported", rule: listWhole},
	{kind: texts.PhaseResume, path: "linked_pull_requests", rule: listWhole},
	{kind: texts.RootResume, path: "options", rule: listWhole},
	{kind: texts.RootResume, path: "basis_ended", rule: listWhole},
	{kind: texts.RootResume, path: "with_person", rule: listWhole},
	{kind: texts.RootResume, path: "waiting_on_you", rule: listWhole},
	{kind: texts.ArchitectStart, path: "gates", rule: listWhole},
	{kind: texts.ArchitectStart, path: "gated", rule: listWhole},
	// Each word is an act the architect does first.
	{kind: texts.ArchitectStart, path: "first_act", rule: listWhole},
	// Each word is a condition the architect brings about or waits out before the first phase.
	{kind: texts.ArchitectStart, path: "first_phase_waits_for", rule: listWhole},
	{kind: texts.KeptDecisions, path: "kept", rule: listWhole},
	{kind: texts.PodWake, path: "not_passed", rule: listWhole},
	{kind: texts.PodWake, path: "skipped", rule: listWhole},
	{kind: texts.PodWake, path: "neutral", rule: listWhole},
	{kind: texts.PodWake, path: "not_passed_statuses", rule: listWhole},
	// The phases a move back of the issue reaches, of which a request_backward_move picks one.
	{kind: texts.DesignNews, path: "back", rule: listKeys},
	{kind: texts.DesignNews, path: "items", rule: listWhole},
	{kind: texts.DesignNews, path: "sections", rule: listWhole},
	{kind: texts.DesignNews, path: "blocks", rule: listWhole},
	// Each row says how to read an item: one that stands approved on an ancestor's approval.
	{kind: texts.DesignNews, path: "bases", rule: listWhole},
	// R8 keeps INFRA-175's R5: each issue of the tree with what changed for it, and the item each is
	// owed. The architect answers some of them itself and reads how each other one is told.
	{kind: texts.DesignNews, path: "members", rule: listWhole},
	{kind: texts.DesignNews, path: "owed", rule: listWhole},
	// Each row is the key of a move back of a member, its issue and the phase, of which the
	// architect picks one.
	{kind: texts.DesignNews, path: "member_back", rule: listWhole},
	{kind: texts.ChildrenMerged, path: "merged", rule: listWhole},
	// R8 keeps INFRA-3320's R8: a row for each resting root and each of its steps that rests there.
	{kind: texts.RestingRoots, path: "resting", rule: listWhole},
	{kind: texts.RelaunchNote, path: "stopped", rule: listWhole},
	{kind: texts.WorkerBackgroundStalled, path: "work", rule: listWhole},
	// Each open pull request of the issue's set, and each link holding the close, is one the
	// architect's acceptance covers at its head (roles/architect.md).
	{kind: texts.PhaseFinished, path: "acceptance_pull_requests", rule: listWhole},
	{kind: texts.PRBlocked, path: "children", rule: listWhole},
	// The agents the cap prompted, and the planning and testing agents among them that revise the
	// plan: few of one task, and the architect gives the remedy it chose to each remedy agent.
	{kind: texts.PRBlocked, path: "prompted", rule: listWhole},
	{kind: texts.PRBlocked, path: "remedy", rule: listWhole},
	// Each open pull request the child left in its set is work for the architect above it: the
	// daemon closes none (texts.LeftBehind).
	{kind: texts.ChildClosed, path: "open_pull_requests", rule: listWhole},
	{kind: texts.ChildClosed, path: "under_not_done", rule: listWhole},
	// The issues the child waited on, now done: the architect starts nothing for them.
	{kind: texts.ChildStatus, path: "waited_on", rule: listKeys},
	{kind: texts.ChildStatus, path: "under_not_done", rule: listWhole},
	{kind: texts.ChildStatus, path: "open_pull_requests", rule: listWhole},
	// Each pull request of the set still open keeps the issue out of verifying, and each linked one
	// that holds the close comes with its hold, which the architect removes, has merged or remedies
	// (roles/architect.md).
	{kind: texts.PRClosedOthersOpen, path: "open", rule: listWhole},
	{kind: texts.PRHoldsClose, path: "pull_request_holds", rule: listWhole},
	{kind: texts.ChildrenFirst, path: "children", rule: listWhole},
	// The architect acts on the children, and is told for which repositories GitHub answered.
	{kind: texts.ChildReleaseStalled, path: "repos", rule: listKeys},
	{kind: texts.ChildReleaseStalled, path: "unrecorded", rule: listWhole},
	{kind: texts.ChildReleaseStalled, path: "let_go", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.gates", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.issues", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.done", rule: listKeys},
	{kind: texts.CatchUp, path: "catch_up.unreleased", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.accepting", rule: listWhole},
	// R8 keeps INFRA-3320's R8: a row for each root resting on this architect's approval, with each
	// of its steps that rests there. The architect moves none of them.
	{kind: texts.CatchUp, path: "catch_up.resting", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.resting[].steps", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.kept.decisions", rule: listWhole},
	{kind: texts.CatchUp, path: "catch_up.kept.decisions[].options", rule: listWhole},
	{kind: texts.CatchUp, path: "relaunch.stopped", rule: listWhole},
	{kind: texts.ReviewStuck, path: "not_passed", rule: listWhole},
	{kind: texts.ReviewStuck, path: "skipped", rule: listWhole},
	{kind: texts.ReviewStuck, path: "neutral", rule: listWhole},
	{kind: texts.ReviewStuck, path: "not_passed_statuses", rule: listWhole},
	// The tasks of the plan that need the stopped task and wait for it while each other task goes on.
	{kind: texts.TaskStopped, path: "waiting", rule: listKeys},
	// The models the deployment lists, by name, of which a changed plan names one for the role
	// whose model is no longer listed.
	{kind: texts.TaskStopped, path: "listed_models", rule: listKeys},
	// The architect may give any of those versions again, and the first step deletes their rows,
	// so no command lists them after.
	{kind: texts.PlanNotTaken, path: "not_taken", rule: listWhole},
	// The architect acts on a version, and is told which claims gave it.
	{kind: texts.PlanNotTaken, path: "not_taken[].earlier_givers", rule: listKeys},
	{kind: texts.PlanNotTaken, path: "runs_earlier_givers", rule: listKeys},
	{kind: texts.RetroHeld, path: "waiting_for", rule: listWhole},
	{kind: texts.AwaitingChildren, path: "children", rule: listWhole},
	// R3: the controller's lists in a tick, which its daily report names.
	{kind: texts.Tick, path: "openCapabilities", rule: listWhole},
	{kind: texts.Tick, path: "blocked", rule: listWhole},
	{kind: texts.Tick, path: "blocked[].blockedBy", rule: listWhole},
	{kind: texts.Tick, path: "held", rule: listWhole},
	{kind: texts.Tick, path: "held[].heldBy", rule: listWhole},
	{kind: texts.Tick, path: "silent", rule: listWhole},
	{kind: texts.KeptDecisionNotice, path: "options", rule: listWhole},
	// R3: each changed image by a short digest, and each changed setting by its key.
	{kind: texts.UpdateStalled, path: "update.images", rule: listKeys},
	{kind: texts.UpdateStalled, path: "update.settings", rule: listKeys},
	{kind: texts.UpdateStalled, path: "update.waiting", rule: listWhole},
	// The controller reads it outside the pod, and a read of a disk a pause holds also counts
	// commits only Git holds, which no one command lists: the read's own bound
	// (shimwire.MaxWorkspaceWorkCommits) counts the rest.
	{kind: texts.UpdateStalled, path: "commit_ids", rule: listSource, count: "more_commit_ids"},
	{kind: texts.TreeStalled, path: "members", rule: listWhole},
	{kind: texts.TreeStalled, path: "members[].turns", rule: listWhole},
	{kind: texts.TreeStalled, path: "members[].pull_requests", rule: listWhole},
	{kind: texts.TreeStalled, path: "decide", rule: listWhole},
	// The roles whose start waits for the pod, each waiter with the role, slot or branch the pod
	// lacks, and each claim whose held suspension keeps the pod, which the controller resumes or
	// stops: of one issue they are few, and the daemon reads them whole (pods.IdleView, the start's
	// own row), so the notice names each.
	{kind: texts.PodWaitHeld, path: "waiting_roles", rule: listWhole},
	{kind: texts.PodWaitHeld, path: "pod_waiting", rule: listWhole},
	{kind: texts.PodWaitHeld, path: "suspended", rule: listWhole},
	// R8 keeps INFRA-1575's spec: the notice names at most 100 give-ups (record's giveUpNoticeNames)
	// and counts them all.
	{kind: texts.IntakeGaveUp, path: "giveUps", rule: listSource, count: "count"},
	// The requirements the root's checks serve, and the root's steps that rest there: the architect
	// acts on none of them.
	{kind: texts.BasisChangesRequested, path: "serves", rule: listKeys},
	{kind: texts.RestingRoot, path: "steps", rule: listKeys},
	{kind: texts.RestingRoot, path: "serves", rule: listKeys},
	{kind: texts.CISettled, path: "not_passed", rule: listWhole},
	{kind: texts.CISettled, path: "skipped", rule: listWhole},
	{kind: texts.CISettled, path: "neutral", rule: listWhole},
	{kind: texts.CISettled, path: "not_passed_statuses", rule: listWhole},
	{kind: texts.GateMoved, path: "bases", rule: listWhole},
	{kind: texts.ApprovedRoundStuck, path: "not_passed", rule: listWhole},
	{kind: texts.ApprovedRoundStuck, path: "skipped", rule: listWhole},
	{kind: texts.ApprovedRoundStuck, path: "neutral", rule: listWhole},
	{kind: texts.ApprovedRoundStuck, path: "not_passed_statuses", rule: listWhole},
	{kind: texts.HookPrompt, path: "counts", rule: listWhole},
	// Each agent of the task is one the reader talks to on its role topic, each remedy agent one
	// that agrees the revised plan on Envoy, and each finisher one that finishes the task with the
	// others on Envoy (roles/pod.md).
	{kind: texts.CapPrompt, path: "agents", rule: listWhole},
	{kind: texts.CapPrompt, path: "remedy", rule: listWhole},
	{kind: texts.CapPrompt, path: "finishers", rule: listWhole},
	// R3: each changed image by a short digest and each changed setting by its key, and the fixed
	// words of what goes with the pod: the reader does the round's steps, not an act for each.
	{kind: texts.UpdateAsk, path: "images", rule: listKeys},
	{kind: texts.UpdateAsk, path: "settings", rule: listKeys},
	{kind: texts.UpdateAsk, path: "goes_with_pod", rule: listKeys},
	// The required checks with no pass on the conflicting head, by name: they are why the role is
	// asked or held, and the reader answers with one merge forward, not an act for each check.
	{kind: texts.MergeForwardAsk, path: "checks", rule: listKeys},
	{kind: texts.MergeForwardHold, path: "checks", rule: listKeys},
	// The read's own bound (shimwire.MaxWorkspaceWorkCommits) names the first 20 and counts the
	// rest; the command that lists them all in the reader's workspace is the same in every text of
	// the kind, so R2 puts it in the reader's prompt (roles/pod.md) and not in a field.
	{kind: texts.IdleReleaseDeclined, path: "commit_ids", rule: listSource, count: "more_commit_ids", build: listDeclined},
	{kind: texts.PodKept, path: "commit_ids", rule: listSource, count: "more_commit_ids", build: listPodKept},
	// R3's own bounded case: the worker does nothing with a child.
	{kind: texts.PhaseEnded, path: "children", rule: listBounded, count: "more_children", command: "list_children", build: listPhaseEnded},
	// R8 keeps INFRA-2009's R4: the notice names what the launcher's report carries, and the
	// launcher's own bound counts the rest.
	{kind: texts.VolumeNearFull, path: "volume.refusedReads", rule: listSource, count: "volume.refusedReadsOmitted"},
	{kind: texts.VolumeNearFull, path: "volume.sizes", rule: listSource, count: "volume.sizesOmitted"},
	{kind: texts.VolumeNearFull, path: "volume.sizesMissing", rule: listSource, count: "volume.sizesMissingOmitted"},
	{kind: texts.VolumeNearFull, path: "volume.faults", rule: listSource, count: "volume.faultsOmitted"},
	// Its readers include the controller, outside the pod, and a read of a disk a pause holds also
	// counts commits only Git holds: the read's own bound counts the rest.
	{kind: texts.WorkspaceKept, path: "commit_ids", rule: listSource, count: "more_commit_ids"},
	{kind: texts.WorkspaceKept, path: "claims", rule: listWhole},
	{kind: texts.WorkspaceTaken, path: "not_answered", rule: listWhole},
	// One sentence for each reader of the pod that the runtime could not use, which the architect
	// or the controller quotes in its ask of a person, and the roles whose start waits for the
	// pod's round: of one pod they are few.
	{kind: texts.WorkspaceNoReader, path: "evidence", rule: listWhole},
	{kind: texts.WorkspaceNoReader, path: "waiting_roles", rule: listWhole},
	// The work was on a disk the pod's replacement took, so no command lists it: the read's own
	// bound counts the rest.
	{kind: texts.WorkspaceTaken, path: "commit_ids", rule: listSource, count: "more_commit_ids"},
}

// listPhaseEnded is the phase-ended message the daemon builds (record.PhaseEnded.Record) to the
// worker of issue, a parent whose phase the move into awaiting_children ended, over items open
// children.
func listPhaseEnded(t *testing.T, r goldenRendering, issue string, items int) listBuilt {
	t.Helper()
	children := make([]texts.NotDoneIssue, items)
	named := make([]map[string]string, items)
	for i := range children {
		children[i] = texts.NotDoneIssue{Key: r.key(600 + i), Status: []string{"todo", "in_progress", "in_review"}[i%3]}
		named[i] = map[string]string{"key": children[i].Key, "status": children[i].Status}
	}
	ended := record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
		Reason: r.words("lists/held", 40), Project: r.prefix, Children: children}
	return listBuilt{rec: ended.Record(issue), items: named}
}

// listDeclined is the idle-release-declined message the daemon builds (declinedRecord) over a read
// of issue's workspace that found items work commits (listWorkspaceRead).
func listDeclined(t *testing.T, r goldenRendering, issue string, items int) listBuilt {
	t.Helper()
	work, named := listWorkspaceRead(t, r, issue, items)
	return listBuilt{rec: declinedRecord(issue, work), items: named}
}

// listPodKept is the pod-kept message the daemon builds (podKeptRecord) over a read of issue's
// workspace that found items work commits (listWorkspaceRead).
func listPodKept(t *testing.T, r goldenRendering, issue string, items int) listBuilt {
	t.Helper()
	work, named := listWorkspaceRead(t, r, issue, items)
	return listBuilt{rec: podKeptRecord(issue, "pod-"+r.id("lists/pod"), r.words("lists/drift", 30), work), items: named}
}

// listWorkspaceRead is a read of issue's workspace that found items work commits, as a role's
// shim or the pod's launcher answers it (shimwire.AnswerWorkspaceWork) and the daemon reads that
// answer (runtime.WorkspaceWorkOf), with those commits in the order the read found them.
func listWorkspaceRead(t *testing.T, r goldenRendering, issue string, items int) (runtime.WorkspaceWork, []map[string]string) {
	t.Helper()
	commits := make([]string, items)
	named := make([]map[string]string, items)
	for i := range commits {
		commits[i] = r.sha(fmt.Sprintf("lists/commit/%d", i))
		named[i] = map[string]string{"": commits[i]}
	}
	answer, refused := shimwire.AnswerWorkspaceWork(shimwire.WorkspaceWork{ID: "lists-read", Issue: issue, TimeoutMs: 1000},
		func() (string, bool, []string, error) { return r.sha("lists/head"), true, commits, nil })
	if refused != nil {
		t.Fatalf("the shim refuses the read of %s: %v", issue, refused)
	}
	work, why, err := runtime.WorkspaceWorkOf(answer)
	if err != nil || why != "" {
		t.Fatalf("the daemon reads the answer to a read of %d commits as refused (%q) or malformed (%v)", items, why, err)
	}
	return work, named
}

// listRulesHold is the part of TestEveryListNamesWhatNeedsAction that holds listRules: for each
// kind on the list, every list field its record declares has a rule, every rule names a list field
// of it, and a record of it built by reflection (listFill) and published as its form is publishes
// each list as its rule says, a bounded list through the daemon's own builder of it.
func listRulesHold(t *testing.T, r goldenRendering) {
	t.Helper()
	onList := map[texts.Kind]bool{}
	for _, entry := range texts.Entries() {
		onList[entry.Kind] = true
	}
	ruled := map[string]bool{}
	for _, rule := range listRules {
		if !onList[rule.kind] {
			t.Errorf("listRules gives a rule of %s to kind %s, which is on no list", rule.path, rule.kind)
		}
		if key := string(rule.kind) + " " + rule.path; ruled[key] {
			t.Errorf("listRules gives kind %s two rules of %s", rule.kind, rule.path)
		} else {
			ruled[key] = true
		}
		switch rule.rule {
		case listWhole, listKeys, listBounded, listSource:
		default:
			t.Errorf("listRules gives kind %s the rule %q of %s, which is no rule of R3", rule.kind, rule.rule, rule.path)
		}
	}
	for _, entry := range texts.Entries() {
		t.Run(string(entry.Kind), func(t *testing.T) {
			fields := map[string]reflect.Type{}
			listFieldsOf(reflect.TypeOf(entry.Record), "", fields)
			var lists []string
			for path, typ := range fields {
				if listIsList(typ) {
					lists = append(lists, path)
				}
			}
			slices.Sort(lists)
			rules := map[string]listRule{}
			for _, rule := range listRules {
				if rule.kind != entry.Kind {
					continue
				}
				rules[rule.path] = rule
				if !slices.Contains(lists, rule.path) {
					t.Errorf("listRules gives kind %s a rule of %s, which its record (%T) does not list", entry.Kind, rule.path, entry.Record)
				}
			}
			for _, path := range lists {
				if _, ok := rules[path]; !ok {
					t.Errorf("kind %s lists %s with no R3 rule in listRules", entry.Kind, path)
				}
			}
			if len(lists) == 0 {
				return
			}
			fill := listFill{t: t, r: r, kind: entry.Kind, issue: r.key(900), set: map[string]string{}}
			values, problems := listPublished(t, r, entry, fill.issue, fill.record(entry))
			held := true
			for _, path := range lists {
				if rule, ok := rules[path]; ok && !listRuleHolds(t, r, entry, rule, fields, values, fill.set) {
					held = false
				}
			}
			if !held {
				for _, problem := range problems {
					t.Logf("the %s record built by reflection, as its form publishes it: %s", entry.Kind, problem)
				}
			}
		})
	}
}

// listRuleHolds fails unless the list at rule's path is published as rule says, in values, the
// fields that the record built by reflection states, of which set holds each value it was given,
// and, for a bounded list, unless its record declares the count and the command beside it and its
// builder cuts it. It says whether the rule held.
func listRuleHolds(t *testing.T, r goldenRendering, entry texts.Entry, rule listRule, fields map[string]reflect.Type, values, set map[string]string) bool {
	t.Helper()
	held := true
	fail := func(format string, args ...any) {
		t.Helper()
		held = false
		t.Errorf("kind %s lists %s (%s): %s", entry.Kind, rule.path, rule.rule, fmt.Sprintf(format, args...))
	}
	switch rule.rule {
	case listWhole:
		listNamesAll(rule.path, values, set, fail)
	case listKeys:
		if elem := listElem(fields[rule.path]); elem.Kind() != reflect.String {
			fail("its items are %s, and a key alone is a string", elem)
			return held
		}
		listNamesAll(rule.path, values, set, fail)
	case listSource:
		if typ, ok := fields[rule.count]; !ok || !listIsInteger(typ) {
			fail("its record holds no integer %s that counts what the source left out", rule.count)
		}
		listNamesAll(rule.path, values, set, fail)
		if rule.build != nil {
			listCutHolds(t, r, entry, rule, fail)
		}
	case listBounded:
		if typ, ok := fields[rule.count]; !ok || !listIsInteger(typ) || listParent(rule.count) != listParent(rule.path) {
			fail("its record holds no integer %s beside it that counts the rest", rule.count)
		}
		if typ, ok := fields[rule.command]; !ok || typ.Kind() != reflect.String || listParent(rule.command) != listParent(rule.path) {
			fail("its record holds no string %s beside it for the command that lists them all", rule.command)
		}
		if rule.build == nil {
			fail("listRules names no builder that cuts it")
			return held
		}
		listCutHolds(t, r, entry, rule, fail)
	}
	return held
}

// listCutHolds fails unless the record rule's builder makes from listItems items names the first
// listNamed of them in the order it was given and counts the other ones at rule.count, and, for a
// bounded list, gives the command at rule.command: the cut of a bounded list, which the daemon's
// builder makes, or of a source list, which its source makes before the daemon reads it.
func listCutHolds(t *testing.T, r goldenRendering, entry texts.Entry, rule listRule, fail func(string, ...any)) {
	t.Helper()
	failed := false
	failure := func(format string, args ...any) {
		t.Helper()
		failed = true
		fail(format, args...)
	}
	built := rule.build(t, r, r.key(901), listItems)
	values, problems := listPublished(t, r, entry, r.key(901), built.rec)
	if got := values[rule.path+"#"]; got != strconv.Itoa(listNamed) {
		failure("its builder, given %d items, names %q of them, want the first %d", listItems, got, listNamed)
	} else {
	items:
		for i, item := range built.items[:listNamed] {
			for _, field := range slices.Sorted(goldenKeys(item)) {
				at := fmt.Sprintf("%s[%d]", rule.path, i)
				if field != "" {
					at += "." + field
				}
				if got := values[at]; got != item[field] {
					failure("its builder names %s = %q, want %q, item %d in the order it was given", at, got, item[field], i+1)
					break items
				}
			}
		}
	}
	if got := values[rule.count]; got != strconv.Itoa(listItems-listNamed) {
		failure("its builder, given %d items, counts %q more at %s, want the other %d", listItems, got, rule.count, listItems-listNamed)
	}
	if rule.rule == listBounded && values[rule.command] == "" {
		failure("its builder, given %d items, gives no command at %s that lists them all", listItems, rule.command)
	}
	if failed {
		for _, problem := range problems {
			t.Logf("the %s record its builder made, as its form publishes it: %s", entry.Kind, problem)
		}
	}
}

// listNamesAll fails (fail) unless values names, at each place of path (each item of each list
// above it), all listItems items, each at the value set gave it and with each field set gave it at
// that value. A list deeper in an item is held by its own rule.
func listNamesAll(path string, values, set map[string]string, fail func(string, ...any)) {
	given := slices.Sorted(goldenKeys(set))
	for _, at := range listPlaces(path) {
		if got := values[at+"#"]; got != strconv.Itoa(listItems) {
			fail("%s names %q items of the %d it was given", at, got, listItems)
			return
		}
		for i := range listItems {
			item := fmt.Sprintf("%s[%d]", at, i)
			checked := false
			for _, key := range given {
				if key != item && (!strings.HasPrefix(key, item+".") || strings.Contains(key[len(item)+1:], "[")) {
					continue
				}
				checked = true
				if got, ok := values[key]; !ok || got != set[key] {
					fail("%s = %q, want %q", key, got, set[key])
					return
				}
			}
			if !checked {
				fail("the record built for it set no value of %s that its JSON carries", item)
				return
			}
		}
	}
}

// listPlaces is each place of the list path in a record whose every list holds listItems items:
// path itself, or, for a list in each item of another (a[].b), that list in each item (a[0].b to
// a[24].b).
func listPlaces(path string) []string {
	parts := strings.Split(path, "[]")
	places := []string{parts[0]}
	for _, part := range parts[1:] {
		var next []string
		for _, place := range places {
			for i := range listItems {
				next = append(next, fmt.Sprintf("%s[%d]%s", place, i, part))
			}
		}
		places = next
	}
	return places
}

// listParent is the path of the object that holds the field at path: "" for the record itself.
func listParent(path string) string {
	if at := strings.LastIndex(path, "."); at >= 0 {
		return path[:at]
	}
	return ""
}

// listPublished is rec, a record of entry's kind to issue, published as its form is published, as
// the golden samples publish theirs: a task rendered (goldenBuild.task), a notice queued and
// published (goldenBuild.notice), a role message queued and read back as its record
// (goldenBuild.roleMessage), the hook prompt as its text (texts.HookPromptRecord.Text). It is read
// back through the fields it states (goldenFieldsOf), with the problems of its shape.
func listPublished(t *testing.T, r goldenRendering, entry texts.Entry, issue string, rec any) (map[string]string, []string) {
	t.Helper()
	b := &goldenBuild{t: t}
	reader := entry.Readers[0]
	switch {
	case entry.Form == texts.Task:
		b.task(r, "lists", reader, issue, rec, nil)
	case entry.Form == texts.Notice || entry.Form == texts.ControllerNotice:
		b.notice(r, "lists", reader, rec, nil)
	case entry.Kind == texts.HookPrompt:
		hook := reflect.Indirect(reflect.ValueOf(rec)).Interface().(texts.HookPromptRecord)
		text, err := hook.Text()
		if err != nil {
			t.Fatalf("the hook prompt's text: %v", err)
		}
		b.published(r, entry.Kind, "lists", reader, issue, text, texts.UrgencyOf(entry.Kind, reader, texts.Variant{}),
			goldenWant("issue", hook.Issue, "hook", hook.Hook, "from", hook.From, "to", hook.To, "prompt", hook.Prompt))
	default:
		b.roleMessage(r, "lists", reader, issue, rec, texts.UrgencyOf(entry.Kind, reader, texts.Variant{}), nil)
	}
	fields, problems := goldenFieldsOf(&b.samples[0], entry)
	return fields.values, problems
}

// listFieldsOf adds to fields each field the struct type t declares, at any depth, by its path
// under prefix, as encoding/json reads it: the json name of each field, an embedded struct with no
// json name giving its fields in its place, a field tagged "-" left out, through pointers, nested
// structs (a.b) and the items of lists of structs (a[].b). Each field's type has its pointers taken
// off. A time, a map and the words of a block (texts.Words) hold no field of their own.
func listFieldsOf(t reflect.Type, prefix string, fields map[string]reflect.Type) {
	t = listDeref(t)
	if t.Kind() != reflect.Struct || t == listTimeType || t == listWordsType {
		return
	}
	for i := range t.NumField() {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" && listDeref(field.Type).Kind() == reflect.Struct {
			listFieldsOf(field.Type, prefix, fields)
			continue
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		path, typ := prefix+name, listDeref(field.Type)
		fields[path] = typ
		if listIsList(typ) {
			listFieldsOf(typ.Elem(), path+"[].", fields)
		} else {
			listFieldsOf(typ, path+".", fields)
		}
	}
}

var (
	listTimeType  = reflect.TypeFor[time.Time]()
	listWordsType = reflect.TypeFor[texts.Words]()
	// listValueOf makes a field's path a string value of its own: catch_up.resting[3].steps[7] is
	// v-catch_up-resting-3-steps-7.
	listValueOf = strings.NewReplacer(".", "-", "[", "-", "]", "")
)

// listDeref is t with its pointers taken off.
func listDeref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// listIsList says whether t is a list as encoding/json writes one: a slice or an array of anything
// but bytes.
func listIsList(t reflect.Type) bool {
	t = listDeref(t)
	return (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && t.Elem().Kind() != reflect.Uint8
}

// listElem is the type of the items of the list t, with their pointers taken off.
func listElem(t reflect.Type) reflect.Type {
	return listDeref(listDeref(t).Elem())
}

// listIsInteger says whether t is an integer.
func listIsInteger(t reflect.Type) bool {
	switch listDeref(t).Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

// listValid is the value of a field, by its kind and path, that the publish path refuses any other
// for: a parked-decision relays a decision of a known kind that a person made.
var listValid = map[string]string{
	string(texts.KeptDecisionNotice) + " decision": string(record.DecisionDesignApproved),
	string(texts.KeptDecisionNotice) + " actor":    "user:lists",
}

// listFill builds a record of one kind by reflection: each list, at every depth, holding listItems
// items; each string a value of its own drawn from its path (listValueOf); each number, bool and
// time set, so that omitempty keeps it; each enumerated string type a valid value, and each field
// listValid names its value; the kind the entry's, the issue a key, a claim token a real one, and
// the words object naming each field that carries another author's words. set is each value it
// gave that the record's JSON carries, by the path goldenFieldsOf reads it at.
type listFill struct {
	t     *testing.T
	r     goldenRendering
	kind  texts.Kind
	issue string
	set   map[string]string
	n     int
}

// record is a pointer to a record of entry's kind, built.
func (f *listFill) record(entry texts.Entry) any {
	rec := reflect.New(reflect.TypeOf(entry.Record))
	f.fields(rec.Elem(), "", true)
	if issue := rec.Elem().FieldByName("Issue"); issue.IsValid() && issue.Kind() == reflect.String {
		issue.SetString(f.issue)
		if _, carried := f.set["issue"]; carried {
			f.set["issue"] = f.issue
		}
	}
	if words := rec.Elem().FieldByName("Words"); words.IsValid() && words.Kind() == reflect.Map {
		meta := map[string]texts.WordsMeta{}
		for _, path := range texts.WordsPaths(rec.Interface()) {
			meta[path] = texts.WordsMeta{By: "user:lists", At: f.r.base}
		}
		words.Set(reflect.ValueOf(meta))
	}
	return rec.Interface()
}

// fields sets each field of the struct v, the value at prefix, as value does; carried says whether
// the record's JSON carries v.
func (f *listFill) fields(v reflect.Value, prefix string, carried bool) {
	for i := range v.NumField() {
		field, inner := v.Type().Field(i), v.Field(i)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" && tag != "-" && listDeref(field.Type).Kind() == reflect.Struct {
			if inner.Kind() == reflect.Pointer {
				inner.Set(reflect.New(field.Type.Elem()))
				inner = inner.Elem()
			}
			f.fields(inner, prefix, carried)
			continue
		}
		if !field.IsExported() {
			continue
		}
		if name == "" || tag == "-" {
			name = field.Name
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		f.value(inner, path, carried && tag != "-")
	}
}

// value sets v, the field at path, as listFill says, and keeps in set each value it gave that the
// record's JSON carries.
func (f *listFill) value(v reflect.Value, path string, carried bool) {
	f.n++
	give := func(s string) {
		if carried {
			f.set[path] = s
		}
	}
	given := func(s string) {
		v.SetString(s)
		give(s)
	}
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		f.value(v.Elem(), path, carried)
		return
	}
	if valid, ok := listValid[string(f.kind)+" "+goldenIndex.ReplaceAllString(path, "[]")]; ok && v.Kind() == reflect.String {
		given(valid)
		return
	}
	switch v.Type() {
	case listTimeType:
		at := f.r.at(f.n).UTC()
		v.Set(reflect.ValueOf(at))
		give(at.Format(time.RFC3339Nano))
		return
	case listWordsType:
		return
	case reflect.TypeFor[texts.Kind]():
		given(string(f.kind))
		return
	case reflect.TypeFor[texts.Urgency]():
		given(string(texts.Med))
		return
	case reflect.TypeFor[phase.Phase]():
		given(string(phase.Order[f.n%len(phase.Order)]))
		return
	case reflect.TypeFor[claim.Role]():
		given(string(claim.Roles[f.n%len(claim.Roles)]))
		return
	case reflect.TypeFor[claim.Agent]():
		given(string(claim.Roles[f.n%len(claim.Roles)]))
		return
	case reflect.TypeFor[claim.Token]():
		given(string(f.r.token(f.t, f.issue, claim.Roles[f.n%len(claim.Roles)])))
		return
	}
	switch v.Kind() {
	case reflect.String:
		given("v-" + listValueOf.Replace(path))
	case reflect.Bool:
		v.SetBool(true)
		give("true")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(100 + f.n))
		give(strconv.Itoa(100 + f.n))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(100 + f.n))
		give(strconv.Itoa(100 + f.n))
	case reflect.Float32, reflect.Float64:
		number := float64(100+f.n) + 0.5
		v.SetFloat(number)
		give(strconv.FormatFloat(number, 'f', -1, 64))
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		items := reflect.MakeSlice(v.Type(), listItems, listItems)
		for i := range listItems {
			f.value(items.Index(i), fmt.Sprintf("%s[%d]", path, i), carried)
		}
		v.Set(items)
	case reflect.Array:
		for i := range v.Len() {
			f.value(v.Index(i), fmt.Sprintf("%s[%d]", path, i), carried)
		}
	case reflect.Struct:
		f.fields(v, path, carried)
	}
}
