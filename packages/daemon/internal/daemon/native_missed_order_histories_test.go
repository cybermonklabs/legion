package daemon

import (
	"encoding/json"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type missedIssue struct {
	status    string
	parent    string
	title     string
	priority  int
	labeled   bool
	stopped   bool
	verified  bool
	cancelled bool
	closedAt  int64
	failed    string
	results   int
	notices   int64
}

type missedKind struct {
	name  string
	stop  bool
	rare  bool
	write func(seq int64, at missedIssue) (json.RawMessage, missedIssue, bool)
}

type missedLimit struct {
	name       string
	takenFirst bool
	listed     bool
	unheld     bool
}

var missedNamedLimits = []struct {
	limit     missedLimit
	histories []string
}{
	{limit: missedLimit{name: "a missed todo and a missed close under the hold of a walk"}, histories: []string{
		"a child a walk holds: a person's todo, a verified close, the daemon's move to in_progress, a stop notice",
		"a child a walk holds: a person's todo, a verified close, the daemon's move to in_progress, a stop notice, a comment",
		"a child a walk holds: a person's todo, a verified close, the daemon's own todo, a stop notice",
		"a child a walk holds: a person's todo, a verified close, the daemon's own todo, a stop notice, a comment",
	}},
	{limit: missedLimit{name: "a missed close of a child that had moved to another parent"}, histories: []string{
		"a child reopened after its failed check: a move under another parent, a verified close, a person's todo, a person's park",
		"a child reopened after its failed check: a move under another parent, a verified close, a person's todo, a person's park, a comment",
		"a child reopened after its failed check: a move under another parent, a verified close, a person's todo, a person's park, a withdrawal",
		"a child reopened after its failed check: a move under another parent, a verified close, a person's todo, a stop notice",
		"a child reopened after its failed check: a move under another parent, a verified close, a person's todo, a stop notice, a comment",
		"a child reopened after its failed check: a move under another parent, a verified close, a person's todo, a stop notice, a withdrawal",
		"a child reopened after its failed check: a move under another parent, a verified close, another session's todo, a person's park",
		"a child reopened after its failed check: a move under another parent, a verified close, another session's todo, a person's park, a comment",
		"a child reopened after its failed check: a move under another parent, a verified close, another session's todo, a person's park, a withdrawal",
		"a child reopened after its failed check: a move under another parent, a verified close, another session's todo, a stop notice",
		"a child reopened after its failed check: a move under another parent, a verified close, another session's todo, a stop notice, a comment",
		"a child reopened after its failed check: a move under another parent, a verified close, another session's todo, a stop notice, a withdrawal",
	}},
	{limit: missedLimit{name: "the removal of the parent after the stop of a child that no task binds"}, histories: []string{
		"a child no task binds: a cancelled close, a person's park, the removal of the parent",
		"a child no task binds: a close that nothing verified, a person's park, the removal of the parent",
		"a child no task binds: a close that nothing verified, the managing session's plain park, the removal of the parent",
		"a child no task binds: a fold, a person's park, the removal of the parent",
	}},
	{limit: missedLimit{name: "one missed stop that a listing takes", listed: true}, histories: []string{
		"a child no task binds: a person's park",
		"a child no task binds: a person's park under another parent",
		"a child no task binds: the managing parent's park",
		"a child no task binds: the managing session's plain park",
		"a child reopened after its failed check: a person's park",
		"a child reopened after its failed check: a person's park under another parent",
		"a child reopened after its failed check: the managing session's plain park",
		"an open child: a person's park",
		"an open child: a person's park under another parent",
		"an open child: the managing parent's park",
		"an open child: the managing session's plain park",
	}},
	{limit: missedLimit{name: "one missed removal of the label that a listing passes", listed: true, unheld: true}, histories: []string{
		"a child no task binds: the removal of the label",
		"a child reopened after its failed check: the removal of the label",
		"an open child: the removal of the label",
	}},
	{limit: missedLimit{name: "a missed todo that changed nothing before the stop that was taken first", takenFirst: true}, histories: []string{
		"a child no task binds: a stop notice, the controller's todo, a stop notice, a comment",
		"a child no task binds: another source's stop notice, the controller's todo, a stop notice, a comment",
		"a child no task binds: the removal of the label, the controller's todo, another source's stop notice, a move under another parent",
		"a child reopened after its failed check: a session's move to in_progress, another session's todo, a stop notice, a session's move to in_progress",
	}},
}

func missedLimits(history string, start missedStart, missed []string, lastStop int) []missedLimit {
	free, parked, closed := len(start.taken) == 0 || slices.Contains(start.taken, "a person's todo"), false, false
	for _, name := range missed[:lastStop] {
		reopens := false
		switch name {
		case "a person's todo", "a person's todo under another parent":
			reopens = true
		case "the controller's todo":
			reopens = !start.unbound
		case "the managing session's todo":
			reopens = !start.unbound && (free || parked)
		case "another session's todo":
			reopens = !start.unbound && free
		case "a verified close", "a fold", "a cancelled close":
			closed = true
		case "a close that nothing verified":
			closed = closed || start.unbound
		case "the managing session's plain park":
			parked = parked || free && !closed
			free = free && closed
		case "the removal of the label", "a person's todo without the label":
			free = false
		case "a person's park", "a person's park under another parent", "the daemon's own park", "a stop notice", "another source's stop notice",
			"a stop notice with no source":
			free = free && closed
		}
		if reopens {
			free, parked, closed = true, false, false
		}
	}
	var limits []missedLimit
	for _, named := range missedNamedLimits {
		if slices.Contains(named.histories, history) {
			limits = append(limits, named.limit)
		}
	}
	if strings.Contains(missed[lastStop], "stop notice") {
		if parked {
			limits = append(limits, missedLimit{name: "a session's missed park before the stop that was taken first", takenFirst: true})
		}
		if closed {
			limits = append(limits, missedLimit{name: "a missed close that no todo reopened before the stop that was taken first", takenFirst: true})
		}
	}
	asked := slices.IndexFunc(missed, func(name string) bool {
		return name == "the controller's todo" || name == "the managing session's todo" || name == "another session's todo"
	})
	if removed := slices.Index(missed, "the removal of the parent"); asked >= 0 && removed > asked && !slices.Contains(missed[removed:], "a move back under its parent") {
		limits = append(limits, missedLimit{name: "a missed todo of a session or the controller before the removal of the parent"})
	}
	return limits
}

type missedStart struct {
	name    string
	taken   []string
	unbound bool
	walked  bool
}

func missedStarts() []missedStart {
	return []missedStart{
		{name: "an open child"},
		{name: "a closed child", taken: []string{"a verified close"}},
		{name: "a child its own park holds", taken: []string{"a person's park"}},
		{name: "a child a stop holds", taken: []string{"a stop notice"}},
		{name: "a child a walk holds", taken: []string{"a stop notice"}, walked: true},
		{name: "a child no task binds", unbound: true},
		{name: "a closed child its own park holds", taken: []string{"a person's park", "a verified close"}},
		{name: "a closed child a stop holds", taken: []string{"a stop notice", "a verified close"}},
		{name: "a closed child with its failed check", taken: []string{"a verified close", "a failed check"}},
		{name: "a child reopened after its failed check", taken: []string{"a verified close", "a failed check", "a person's todo"}},
	}
}

func missedPatch(seq int64, actor dispatch.Actor, before, after missedIssue, fields map[string]any) json.RawMessage {
	eventType, changed := "issue.updated", []string{}
	for _, field := range []struct {
		name  string
		moved bool
	}{
		{"title", before.title != after.title},
		{"status", before.status != after.status},
		{"closed_at", (before.closedAt == 0) != (after.closedAt == 0)},
		{"parent", before.parent != after.parent},
		{"labels", before.labeled != after.labeled},
		{"resolved_priority", before.priority != after.priority},
	} {
		if field.moved {
			changed = append(changed, field.name)
		}
	}
	payload := map[string]any{"key": writeChild, "title": after.title, "status": after.status, "rank": "B", "resolved_repo": "acme/widgets",
		"changed": changed, "labels": []string{}, "parent": nil, "closed_at": nil}
	if after.labeled {
		payload["labels"] = []string{dispatch.LegionLabel}
	}
	if after.parent != "" {
		payload["parent"] = after.parent
	}
	if after.closedAt != 0 {
		payload["closed_at"] = missedReopenAt(after.closedAt)
	}
	if after.priority != 0 {
		payload["resolved_priority"], payload["priority_from"] = after.priority, writeRoot
	}
	if before.closedAt == 0 && after.closedAt != 0 {
		eventType = "issue.closed"
	}
	switch {
	case before.labeled && !after.labeled:
		payload["legion_label_change"] = "removed"
	case !before.labeled && after.labeled:
		payload["legion_label_change"] = "added"
	}
	maps.Copy(payload, fields)
	return issueEvent(writeChild, seq, eventType, actor, payload)
}

func missedKinds() []missedKind {
	var (
		person     = listedProofPerson
		manager    = nativeManager
		other      = dispatch.Actor{Kind: "session", ID: "ses-other"}
		daemon     = dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
		controller = map[string]any{"status_role": string(claim.RoleController)}
	)
	patch := func(name string, actor dispatch.Actor, fields map[string]any, change func(*missedIssue) bool) missedKind {
		return missedKind{name: name, write: func(seq int64, at missedIssue) (json.RawMessage, missedIssue, bool) {
			after := at
			if !change(&after) {
				return nil, at, false
			}
			proven := actor.Kind != "session" || fields["status_role"] == string(claim.RoleController)
			if at.closedAt != 0 && (at.title != after.title || at.parent != after.parent || at.labeled != after.labeled || at.cancelled && !proven) {
				return nil, at, false
			}
			switch {
			case after.status != record.DoneStatus:
				after.closedAt, after.verified, after.cancelled = 0, false, false
			case at.status != record.DoneStatus:
				after.closedAt = seq
			}
			return missedPatch(seq, actor, at, after, fields), after, true
		}}
	}
	move := func(status string) func(*missedIssue) bool {
		return func(at *missedIssue) bool {
			moved := at.status != status
			at.status = status
			return moved
		}
	}
	under := func(parent string) func(*missedIssue) bool {
		return func(at *missedIssue) bool {
			moved := at.parent != parent
			at.parent = parent
			return moved
		}
	}
	unlabel := func(at *missedIssue) bool {
		moved := at.labeled
		at.labeled = false
		return moved
	}
	label := func(at *missedIssue) bool {
		moved := !at.labeled
		at.labeled = true
		return moved
	}
	both := func(changes ...func(*missedIssue) bool) func(*missedIssue) bool {
		return func(at *missedIssue) bool {
			return !slices.ContainsFunc(changes, func(change func(*missedIssue) bool) bool { return !change(at) })
		}
	}
	closing := func(name string, actor dispatch.Actor, disposition any, closed func(*missedIssue)) missedKind {
		return patch(name, actor, map[string]any{"close": disposition}, func(at *missedIssue) bool {
			closed(at)
			return move(record.DoneStatus)(at)
		})
	}
	verify := func(at *missedIssue) { at.verified = true }
	cancel := func(at *missedIssue) { at.cancelled = true }
	notice := func(name, source string, first int64) missedKind {
		return missedKind{name: name, stop: true, write: func(seq int64, at missedIssue) (json.RawMessage, missedIssue, bool) {
			if at.closedAt != 0 || at.parent == "" {
				return nil, at, false
			}
			after := at
			after.notices++
			payload := map[string]any{"cause": "backlog"}
			if source != "" {
				payload["by"], payload["by_seq"] = source, first+at.notices
			}
			return issueEvent(writeChild, seq, intake.StopReachedEventType, person, payload), after, true
		}}
	}
	stops := func(kind missedKind) missedKind {
		kind.stop = true
		return kind
	}
	rare := func(kind missedKind) missedKind {
		kind.rare = true
		return kind
	}
	const request = "a45df778-7cbd-44bf-88a8-904d3f019d26"
	return []missedKind{
		patch("a person's todo", person, nil, move("todo")),
		patch("the controller's todo", other, controller, move("todo")),
		patch("the managing session's todo", manager, nil, move("todo")),
		patch("another session's todo", other, nil, move("todo")),
		patch("the daemon's own todo", daemon, nil, move("todo")),
		patch("the daemon's todo with the label", daemon, nil, both(move("todo"), label)),
		patch("a session's move to in_progress", other, nil, move("in_progress")),
		patch("the daemon's move to in_progress", daemon, nil, move("in_progress")),
		stops(patch("a person's park", person, nil, move("backlog"))),
		stops(patch("the managing session's plain park", manager, nil, move("backlog"))),
		stops(patch("the managing parent's park", manager, map[string]any{"status_role": "managing_parent"}, func(at *missedIssue) bool {
			working := at.parent != "" && at.status == "in_progress"
			at.status = "backlog"
			return working
		})),
		stops(patch("the daemon's own park", daemon, nil, func(at *missedIssue) bool { return move("backlog")(at) && at.stopped })),
		stops(patch("the removal of the label", person, nil, unlabel)),
		notice("a stop notice", listedProofSource, 9),
		notice("another source's stop notice", "CAPTURE-861", 5),
		notice("a stop notice with no source", "", 0),
		closing("a verified close", daemon, map[string]any{"disposition": "verified", "request_id": request}, verify),
		closing("a fold", manager, map[string]any{"disposition": "cancelled", "folded_into": writeRoot, "request_id": nil,
			"reason": "The parent carries the remaining work.", "actor": map[string]any{"kind": manager.Kind, "id": manager.ID, "proven": true}}, cancel),
		closing("a cancelled close", manager, map[string]any{"disposition": "cancelled", "reason": "Nothing is left to do.", "request_id": request}, cancel),
		closing("a close that nothing verified", manager, nil, func(*missedIssue) {}),
		{name: "a failed check", write: func(seq int64, at missedIssue) (json.RawMessage, missedIssue, bool) {
			results := []string{missedReopenFirstResult, missedReopenSecondResult}
			if !at.verified || at.results == len(results) {
				return nil, at, false
			}
			after := at
			after.failed, after.results = results[at.results], at.results+1
			return missedReopenFailure(seq, after.failed), after, true
		}},
		{name: "a withdrawal", write: func(seq int64, at missedIssue) (json.RawMessage, missedIssue, bool) {
			after := at
			after.failed = ""
			return issueEvent(writeChild, seq, "result.retracted", person, map[string]any{"issue": writeChild, "check_issue": writeChild,
				"result_id": at.failed, "check_block_id": "verify-doc", "commit_sha": missedReopenHead}), after, at.failed != ""
		}},
		patch("a move under another parent", person, nil, under(missedReopenOtherParent)),
		patch("a person's todo under another parent", person, nil, both(move("todo"), under(missedReopenOtherParent))),
		stops(patch("a person's park under another parent", person, nil, both(move("backlog"), under(missedReopenOtherParent)))),
		stops(patch("a person's todo without the label", person, nil, both(move("todo"), unlabel))),
		patch("a new title", person, nil, func(at *missedIssue) bool {
			at.title += "'"
			return true
		}),
		patch("a new priority", person, nil, func(at *missedIssue) bool {
			at.priority++
			return at.closedAt != 0
		}),
		{name: "a comment", write: func(seq int64, at missedIssue) (json.RawMessage, missedIssue, bool) {
			return issueEvent(writeChild, seq, "comment.created", person, map[string]any{"body": "A note."}), at, true
		}},
		rare(patch("the label set again", person, nil, label)),
		rare(patch("the removal of the parent", person, nil, under(""))),
		rare(patch("a move back under its parent", person, nil, under(writeRoot))),
		rare(patch("Dispatch's own reopening", dispatch.Actor{Kind: "system", ID: "parent-status-rule"}, nil, func(at *missedIssue) bool {
			closed := at.closedAt != 0
			at.status = "in_progress"
			return closed
		})),
	}
}

type missedSet struct {
	least, most int
	kinds       []string
	tails       []string
	everyTail   bool
}

var (
	missedShortSet = missedSet{most: 1, everyTail: true}
	missedCoreSet  = missedSet{least: 2, most: 3, tails: []string{"a comment", "a withdrawal"}, kinds: []string{
		"a person's todo", "another session's todo", "the daemon's own todo", "the daemon's move to in_progress", "a person's park", "a stop notice",
		"a verified close", "a cancelled close", "a close that nothing verified", "a failed check", "a withdrawal", "a move under another parent",
	}}
	missedPeriodSet = missedSet{least: 2, most: 4, kinds: []string{
		"a person's todo", "a verified close", "a failed check", "a person's park", "a stop notice", "another source's stop notice",
	}}
	missedHiddenSet = missedSet{least: 1, most: 3, kinds: []string{
		"a person's todo", "another session's todo", "a verified close", "a person's park", "a stop notice", "a stop notice with no source",
	}}
	missedLateTodoSet = missedSet{least: 2, most: 2, tails: []string{"a comment", "a move under another parent", "a session's move to in_progress"}, kinds: []string{
		"another session's todo", "the controller's todo", "a session's move to in_progress", "a stop notice", "another source's stop notice", "the removal of the label",
	}}
)

func (set missedSet) histories() []missedOrderCase {
	kinds := missedKinds()
	var cases []missedOrderCase
	for _, start := range missedStarts() {
		add := func(at missedIssue, kind missedKind, tc missedOrderCase) (missedIssue, missedOrderCase, bool) {
			seq := int64(len(tc.whole)) + 1
			raw, after, ok := kind.write(seq, at)
			if !ok {
				return at, tc, false
			}
			tc.whole = append(slices.Clip(tc.whole), raw)
			if after.verified && !at.verified && at.parent != writeRoot {
				tc.leaves = []string{missedOrderOutbox, missedOrderFailure, missedOrderTaken}
			}
			return after, tc, true
		}
		emit := func(missed []missedKind, tc missedOrderCase, last string) {
			names := make([]string, len(missed))
			for i, kind := range missed {
				names[i] = kind.name
			}
			tc.name = start.name + ": " + strings.Join(names, ", ")
			stopped := len(names) - 1
			if last != "" {
				stopped--
			}
			tc.limits = missedLimits(tc.name, start, names, stopped)
			tc.grows = last != ""
			tc.owed = last != "" && !slices.Contains([]string{"a new title", "a new priority", "a comment", "a withdrawal"}, last)
			cases = append(cases, tc)
		}
		var grow func(at missedIssue, missed []missedKind, tc missedOrderCase)
		grow = func(at missedIssue, missed []missedKind, tc missedOrderCase) {
			long := func(kind missedKind) bool {
				return len(missed) > 1 && (kind.rare || slices.ContainsFunc(missed, func(taken missedKind) bool { return taken.rare }))
			}
			for _, kind := range kinds {
				if long(kind) || set.kinds != nil && !slices.Contains(set.kinds, kind.name) {
					continue
				}
				after, longer, ok := add(at, kind, tc)
				if !ok {
					continue
				}
				taken := append(slices.Clip(missed), kind)
				if kind.stop && len(missed) >= set.least {
					longer.lastStop = int64(len(longer.whole))
					emit(taken, longer, "")
					for _, tail := range kinds {
						if tail.stop || long(tail) || !set.everyTail && !slices.Contains(set.tails, tail.name) {
							continue
						}
						if ended, longest, ok := add(after, tail, longer); ok && ended.closedAt == 0 {
							emit(append(slices.Clip(taken), tail), longest, tail.name)
						}
					}
				}
				if len(missed) < set.most {
					grow(after, taken, longer)
				}
			}
		}
		at := missedIssue{status: "in_progress", parent: writeRoot, title: writeChild, labeled: true}
		tc := missedOrderCase{open: true, unbound: start.unbound, walked: start.walked, generated: true, whole: []json.RawMessage{missedOrderBegin()}}
		for _, name := range start.taken {
			index := slices.IndexFunc(kinds, func(kind missedKind) bool { return kind.name == name })
			at, tc, _ = add(at, kinds[index], tc)
			at.stopped = at.stopped || kinds[index].stop
		}
		tc.taken = len(tc.whole)
		if start.walked {
			tc.taken--
		}
		grow(at, nil, tc)
	}
	return cases
}

func missedSample(cases []missedOrderCase, size int) []missedOrderCase {
	sample := slices.Clone(cases)
	rand.New(rand.NewPCG(8526, 1)).Shuffle(len(sample), func(i, j int) { sample[i], sample[j] = sample[j], sample[i] })
	return sample[:min(size, len(sample))]
}

func TestAMissedHistoryBeyondEachKnownLimitStartsNoWork(t *testing.T) {
	t.Parallel()
	limits := map[string]string{
		"an open child: the managing session's plain park, a stop notice":                                  "a session's missed park before the stop that was taken first",
		"an open child: the managing session's plain park, a stop notice, a person's todo":                 "a session's missed park before the stop that was taken first",
		"an open child: a verified close, the daemon's own todo, a stop notice":                            "a missed close that no todo reopened before the stop that was taken first",
		"a closed child: the managing session's todo, the removal of the label, the removal of the parent": "a missed todo of a session or the controller before the removal of the parent",
	}
	built := slices.Concat(missedShortSet.histories(), missedCoreSet.histories(), missedLateTodoSet.histories())
	for _, named := range missedNamedLimits {
		limits[named.histories[0]] = named.limit.name
		for _, history := range named.histories {
			if !slices.ContainsFunc(built, func(tc missedOrderCase) bool { return tc.name == history }) {
				t.Errorf("premise: the history %q is not built", history)
			}
		}
	}
	cases := slices.DeleteFunc(built, func(tc missedOrderCase) bool { return limits[tc.name] == "" })
	if len(cases) != len(limits) {
		t.Fatalf("premise: %d of the %d histories are built", len(cases), len(limits))
	}
	for _, tc := range cases {
		if !slices.ContainsFunc(tc.limits, func(limit missedLimit) bool { return limit.name == limits[tc.name] }) {
			t.Fatalf("premise: %s stands beyond %v, want %s", tc.name, tc.limits, limits[tc.name])
		}
	}
	requireEachOrderSettlesAlike(t, cases)
}

func TestEachShortMissedHistorySettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	sample := missedSample(slices.Concat(missedShortSet.histories(), missedCoreSet.histories(), missedPeriodSet.histories(), missedHiddenSet.histories()), 24)
	for i := range sample {
		sample[i].brief = i%4 != 0
	}
	requireEachOrderSettlesAlike(t, sample)
}
