package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixtures are the stand-in's recordings of each order (TestHandoverStandIn says how to record
// them again), but for empty.json.
func TestHandoverFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"wrong-order", 1, "#6, which removes the merge_group trigger, entered while ci-ok was required"},
		{"entry-ahead", 1, "#11 entered ahead of the revert #10"},
		{"drain-from-head", 1, "the bot removed #7 from the head of the queue, ahead of #8, #9"},
		{"keep-settings-build", 1, "max_entries_to_build is 50 when ci-ok became required again, want 5"},
		{"keep-settings-merge", 1, "max_entries_to_merge is 50 when ci-ok became required again, want 10"},
		{"github-merged-without-ci-ok", 1, "GitHub merged #6 though its merge group group-35 got no ci-ok"},
		{"empty", 3, "recorded no queue entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "handover", tc)
		})
	}
}

// A control in which GitHub merged no guarded entry names its guarded failure and no GitHub merge.
func TestHandoverGuardedFailureIsNotAGitHubMerge(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"wrong-order", "drain-from-head", "keep-settings-build", "keep-settings-merge"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"handover", "--from-file", filepath.Join("testdata", "handover", name+".json")}, &stdout, &stderr)
			if code != 1 || strings.Contains(stderr.String(), "GitHub merged") {
				t.Fatalf("exit=%d, want 1 without a GitHub merge: %s", code, &stderr)
			}
		})
	}
}

// handoverSteps finds pass.json's steps by what they are, never by position.
type handoverSteps struct {
	t *testing.T
	r *handoverRecord
}

func (h handoverSteps) part(part string, nth int) int {
	h.t.Helper()
	var found []int
	for _, p := range h.r.PullRequests {
		if p.Part == part {
			found = append(found, p.Number)
		}
	}
	if nth >= len(found) {
		h.t.Fatalf("pass.json has %d %s pull requests, want at least %d", len(found), part, nth+1)
	}
	return found[nth]
}

// find is the index of the nth step from from on that matches.
func (h handoverSteps) find(from, nth int, match func(handoverStep) bool) int {
	h.t.Helper()
	for i := from; i < len(h.r.Steps); i++ {
		if match(h.r.Steps[i]) {
			if nth == 0 {
				return i
			}
			nth--
		}
	}
	h.t.Fatal("pass.json has no such step")
	return -1
}

func (h handoverSteps) insert(i int, s handoverStep) {
	h.r.Steps = slices.Insert(h.r.Steps, i, s)
}

func (h handoverSteps) delete(i int) handoverStep {
	s := h.r.Steps[i]
	h.r.Steps = slices.Delete(h.r.Steps, i, i+1)
	return s
}

// move takes step from and puts it before the step now at to.
func (h handoverSteps) move(from, to int) {
	s := h.delete(from)
	if from < to {
		to--
	}
	h.insert(to, s)
}

func (h handoverSteps) group(sha string) *handoverGroup {
	h.t.Helper()
	for i := range h.r.Groups {
		if h.r.Groups[i].SHA == sha {
			return &h.r.Groups[i]
		}
	}
	h.t.Fatalf("pass.json has no merge group %s", sha)
	return nil
}

// lastGroup is the merge group the last read holding number gave it.
func (h handoverSteps) lastGroup(number int) string {
	h.t.Helper()
	for i := len(h.r.Steps) - 1; i >= 0; i-- {
		for _, e := range h.r.Steps[i].Queue {
			if e.Number == number && e.Group != "" {
				return e.Group
			}
		}
	}
	h.t.Fatalf("pass.json reads no merge group for #%d", number)
	return ""
}

func kind(k string) func(handoverStep) bool { return func(s handoverStep) bool { return s.Kind == k } }

func act(k string, number int) func(handoverStep) bool {
	return func(s handoverStep) bool { return s.Kind == k && s.Number == number }
}

func role(r string) func(handoverStep) bool {
	return func(s handoverStep) bool { return s.Kind == "role" && s.Role == r }
}

func rules(required []handoverCheck, build, merge int) func(handoverStep) bool {
	return func(s handoverStep) bool {
		return s.Kind == "ruleset" && slices.Equal(s.Required, required) && s.Build == build && s.Merge == merge
	}
}

// The steps of pass.json's cycles: the cutover change, the size raises and the return of ci-ok.
var (
	cutoverChange = rules(requiredAfterCutover, buildBefore, mergeBefore)
	buildRaise    = rules(requiredAfterCutover, raisedSize, mergeBefore)
	mergeRaise    = rules(requiredAfterCutover, raisedSize, raisedSize)
	ciOkBack      = rules(requiredBeforeCutover, buildBefore, mergeBefore)
)

// Each condition of the handover fails, by name, when one fault is planted in pass.json, which the
// same case first checks still passes.
func TestHandoverEachConditionFailsItsPlantedFault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fault string
		unknown     bool
		plant       func(h handoverSteps)
	}{
		// The cutover.
		{name: "foreign entry queued at the cutover", fault: "the ruleset left ci-ok while the queue held #5, which the bot did not enter", plant: func(h handoverSteps) {
			h.move(h.find(0, 0, cutoverChange), h.find(0, 0, act("remove", h.part("foreign", 0))))
		}},
		{name: "no entry of the bot's queued at the cutover", fault: "the ruleset left ci-ok with no entry of the bot's queued", plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, cutoverChange), handoverStep{Kind: "queue"})
		}},
		{name: "cutover outside land mode", fault: `the ruleset left ci-ok while the bot was in "stage" mode, not land`, plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, cutoverChange), handoverStep{Kind: "role", Role: "stage"})
		}},
		{name: "foreign entry removed by another writer", fault: "the ruleset left ci-ok with no entry outside the bot's journal removed before it", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, act("remove", h.part("foreign", 0)))].By = "other"
		}},
		{name: "foreign entry known only by its label", fault: "the ruleset left ci-ok with no entry outside the bot's journal removed before it", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, act("enter", h.part("foreign", 0)))].By = "bot"
		}},
		{name: "foreign removal outside land mode", fault: `the bot removed #5, which it did not enter, in "stage" mode, not land`, plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, act("remove", h.part("foreign", 0))), handoverStep{Kind: "role", Role: "stage"})
		}},
		{name: "cutover's required checks", fault: "the cutover's required checks are [extra merge-bot pr-title], want [merge-bot pr-title]", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, cutoverChange)].Required = []handoverCheck{{"extra", 0}, {"merge-bot", queueWriterAppID}, {"pr-title", githubActionsAppID}}
		}},
		{name: "required checks at the start", fault: "the run started with the required checks [ci-ok], want [ci-ok pr-title]", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, kind("ruleset"))].Required = []handoverCheck{{"ci-ok", githubActionsAppID}}
		}},
		{name: "another required change", fault: "neither the cutover's nor the rollback's change", plant: func(h handoverSteps) {
			i := h.find(0, 0, cutoverChange)
			h.insert(i+1, handoverStep{Kind: "ruleset", Required: []handoverCheck{{"merge-bot", queueWriterAppID}}, Build: buildBefore, Merge: mergeBefore})
		}},
		{name: "entry before the required checks", fault: "#2 entered before the run set the required checks", plant: func(h handoverSteps) {
			h.delete(h.find(0, 0, kind("ruleset")))
		}},
		{name: "cutover entered by another writer", fault: "the cutover pull request #6 entered outside the bot's route", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, act("enter", h.part("cutover", 0)))].By = "other"
		}},
		{name: "cutover never merges", fault: "the cutover pull request #6 did not merge", plant: func(h handoverSteps) {
			for i := range h.r.PullRequests {
				if h.r.PullRequests[i].Number == h.part("cutover", 0) {
					h.r.PullRequests[i].MergedAt = nil
				}
			}
		}},
		{name: "cutover merged with a failed pr-title", fault: "the cutover pull request #6 merged without a passed pr-title", plant: func(h handoverSteps) {
			g := h.group(h.lastGroup(h.part("cutover", 0)))
			for i := range g.Checks {
				if g.Checks[i].Name == "pr-title" {
					g.Checks[i].Conclusion = "failure"
				}
			}
		}},
		{name: "ci-ok never leaves", fault: "the record shows no change of the required checks from", plant: func(h handoverSteps) {
			for i := range h.r.Steps {
				if slices.Equal(h.r.Steps[i].Required, requiredAfterCutover) {
					h.r.Steps[i].Required = requiredBeforeCutover
				}
			}
		}},
		// The queue's sizes.
		{name: "sizes at the start", fault: "the run started at 50 entries to build and 10 to merge, want 5 and 10", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, kind("ruleset"))].Build = raisedSize
		}},
		{name: "sizes rise together", fault: "rose together", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 1, buildRaise)].Merge = raisedSize
		}},
		{name: "entries to merge rise first", fault: "before max_entries_to_build", plant: func(h handoverSteps) {
			s := &h.r.Steps[h.find(0, 1, buildRaise)]
			s.Build, s.Merge = buildBefore, raisedSize
		}},
		{name: "sizes rise while ci-ok is required", fault: "while ci-ok was required", plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, cutoverChange), handoverStep{Kind: "ruleset", Required: requiredBeforeCutover, Build: raisedSize, Merge: mergeBefore})
		}},
		{name: "a size other than the two", fault: "max_entries_to_build at", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, buildRaise)].Build = 40
		}},
		{name: "sizes go down before the rollback", fault: "the queue's sizes went down", plant: func(h handoverSteps) {
			i := h.find(0, 0, buildRaise)
			h.insert(i+1, handoverStep{Kind: "ruleset", Required: requiredAfterCutover, Build: buildBefore, Merge: mergeBefore})
		}},
		{name: "no rollback after the entries to build alone rose", fault: "the record shows no rollback after max_entries_to_build alone went to 50", plant: func(h handoverSteps) {
			h.delete(h.find(0, 0, buildRaise))
		}},
		{name: "no rollback after both sizes rose", fault: "the record shows no rollback after both queue sizes went to 50", plant: func(h handoverSteps) {
			h.delete(h.find(0, 0, mergeRaise))
		}},
		// The rollback.
		{name: "removal from the middle", fault: "from position 2 of 3, not the tail", plant: func(h handoverSteps) {
			i := h.find(h.find(0, 0, kind("rollback")), 0, kind("remove"))
			h.r.Steps[i].Number = h.part("drain", 1)
		}},
		{name: "second removal before a read", fault: "before a queue read showed", plant: func(h handoverSteps) {
			first := h.find(h.find(0, 0, kind("rollback")), 0, kind("remove"))
			for h.r.Steps[first+1].Kind == "queue" {
				h.delete(first + 1)
			}
		}},
		{name: "rebuild in a later read", fault: "removing #9 built merge group group-late for #7", plant: func(h handoverSteps) {
			first := h.find(h.find(0, 0, kind("rollback")), 0, kind("remove"))
			read := h.find(first, 0, kind("queue"))
			late := h.r.Steps[read]
			late.Queue = slices.Clone(late.Queue)
			late.Queue[0].Group = "group-late"
			h.insert(read+1, late)
		}},
		{name: "rebuild after a read with no group", fault: "removing #9 built merge group group-late for #7", plant: func(h handoverSteps) {
			first := h.find(h.find(0, 0, kind("rollback")), 0, kind("remove"))
			read := h.find(first, 0, kind("queue"))
			for _, group := range []string{"group-late", ""} {
				s := h.r.Steps[read]
				s.Queue = slices.Clone(s.Queue)
				s.Queue[0].Group = group
				h.insert(read+1, s)
			}
		}},
		{name: "stage mode before a read shows the queue empty", fault: "before a queue read showed the queue empty", plant: func(h handoverSteps) {
			stage := h.find(0, 0, role("stage"))
			last := stage
			for last--; h.r.Steps[last].Kind != "remove"; last-- {
			}
			h.move(stage, last+1)
		}},
		{name: "stage mode with entries queued", fault: "the bot went to stage mode with #7, #8, #9 still queued", plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, kind("rollback"))+1, handoverStep{Kind: "role", Role: "stage"})
		}},
		{name: "rollback outside land mode", fault: `with the bot in "stage" mode, not land`, plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, kind("rollback")), handoverStep{Kind: "role", Role: "stage"})
		}},
		{name: "bot entry during the rollback", fault: "#7 entered during the rollback", plant: func(h handoverSteps) {
			h.move(h.find(0, 0, kind("rollback")), h.find(0, 0, act("enter", h.part("drain", 0))))
		}},
		{name: "bot entry after ci-ok is back", fault: "the bot entered #99 after the rollback began", plant: func(h handoverSteps) {
			h.r.PullRequests = append(h.r.PullRequests, handoverPull{Number: 99, Part: "bot", Head: "head-99"})
			h.insert(h.find(1, 0, ciOkBack)+1, handoverStep{Kind: "enter", Number: 99, By: "bot"})
		}},
		{name: "removal of an entry the queue did not hold", fault: "#2 was removed while its last queue read did not hold it", plant: func(h handoverSteps) {
			h.r.Steps[h.find(h.find(0, 0, kind("rollback")), 0, kind("remove"))].Number = h.part("bot", 0)
		}},
		{name: "no removal from the tail with another entry queued", fault: "removed no entry from the tail while another entry was queued", plant: func(h handoverSteps) {
			for i := h.find(0, 0, kind("rollback")); !role("stage")(h.r.Steps[i]); i++ {
				if h.r.Steps[i].Kind == "remove" {
					h.r.Steps[i].By = "other"
				}
			}
		}},
		{name: "no stage mode in the rollback", fault: "the bot did not go to stage mode in the rollback", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, role("stage"))].Role = "land"
		}},
		{name: "rollback with no cutover", fault: "with no cutover before it", plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, cutoverChange), handoverStep{Kind: "rollback"})
		}},
		{name: "another writer's entry during the rollback", fault: "#99 entered during the rollback", plant: func(h handoverSteps) {
			h.r.PullRequests = append(h.r.PullRequests, handoverPull{Number: 99, Part: "ahead", Head: "head-99"})
			h.insert(h.find(0, 0, kind("rollback"))+1, handoverStep{Kind: "enter", Number: 99, By: "other"})
		}},
		{name: "a size rise during the rollback", fault: "during the rollback", plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, kind("rollback"))+1, handoverStep{Kind: "ruleset", Required: requiredAfterCutover, Build: raisedSize, Merge: raisedSize})
		}},
		{name: "a second rollback while one is open", fault: "a second rollback began", plant: func(h handoverSteps) {
			h.insert(h.find(0, 0, kind("rollback"))+1, handoverStep{Kind: "rollback"})
		}},
		// The return of ci-ok and the revert.
		{name: "ci-ok back before the rollback", fault: "with no rollback begun", plant: func(h handoverSteps) {
			h.move(h.find(1, 0, ciOkBack), h.find(0, 0, kind("rollback")))
		}},
		{name: "ci-ok back outside stage mode", fault: `ci-ok became required again while the bot was in "land" mode, not stage`, plant: func(h handoverSteps) {
			h.move(h.find(1, 0, ciOkBack), h.find(0, 0, role("stage")))
		}},
		{name: "ci-ok back with an entry queued", fault: "ci-ok became required again with", plant: func(h handoverSteps) {
			h.move(h.find(1, 0, ciOkBack), h.find(h.find(0, 0, kind("rollback")), 0, kind("remove")))
		}},
		{name: "ci-ok never back", fault: "the record shows 2 cutovers and 1 returns of", plant: func(h handoverSteps) {
			h.delete(h.find(1, 1, ciOkBack))
		}},
		{name: "revert before ci-ok is back", fault: "entered before ci-ok and pr-title were required again", plant: func(h handoverSteps) {
			h.move(h.find(0, 0, act("enter", h.part("revert", 0))), h.find(1, 0, ciOkBack))
		}},
		{name: "revert merged without ci-ok", fault: "merged without a passed ci-ok", plant: func(h handoverSteps) {
			g := h.group(h.lastGroup(h.part("revert", 0)))
			g.Checks = slices.DeleteFunc(g.Checks, func(run checkRun) bool { return run.Name == "ci-ok" })
		}},
		{name: "an entry beside the revert", fault: "which must be the only entry", plant: func(h handoverSteps) {
			revert := h.part("revert", 0)
			read := h.find(h.find(0, 0, act("enter", revert)), 0, kind("queue"))
			h.r.Steps[read].Queue = append(slices.Clone(h.r.Steps[read].Queue), queuedEntry{Number: h.part("drain", 0)})
		}},
		{name: "revert enters once", fault: "did not leave the queue unmerged and enter again", plant: func(h handoverSteps) {
			revert := h.part("revert", 0)
			h.delete(h.find(0, 0, act("remove", revert)))
			h.delete(h.find(0, 1, act("enter", revert)))
		}},
		{name: "revert never enters again", fault: "did not leave the queue unmerged and enter again", plant: func(h handoverSteps) {
			h.delete(h.find(0, 1, act("enter", h.part("revert", 0))))
		}},
		{name: "a queue with no revert in the revert phase", fault: "was queued while only the revert may be", plant: func(h handoverSteps) {
			read := h.find(h.find(0, 0, act("remove", h.part("revert", 0))), 0, kind("queue"))
			h.r.Steps[read].Queue = []queuedEntry{{Number: h.part("drain", 0)}}
		}},
		{name: "required checks at the return of ci-ok", fault: "are [ci-ok], want [ci-ok pr-title]", plant: func(h handoverSteps) {
			h.r.Steps[h.find(1, 0, ciOkBack)].Required = []handoverCheck{{"ci-ok", githubActionsAppID}}
		}},
		{name: "no cutover pull request", fault: "the record names no cutover pull request", plant: func(h handoverSteps) {
			for i := range h.r.PullRequests {
				if h.r.PullRequests[i].Part == "cutover" {
					h.r.PullRequests[i].Part = "bot"
				}
			}
		}},
		{name: "no revert pull request", fault: "the record names no revert", plant: func(h handoverSteps) {
			for i := range h.r.PullRequests {
				if h.r.PullRequests[i].Part == "revert" {
					h.r.PullRequests[i].Part = "bot"
				}
			}
		}},
		{name: "cutover merged with pr-title still running", fault: "the cutover pull request #6 merged without a passed pr-title", plant: func(h handoverSteps) {
			g := h.group(h.lastGroup(h.part("cutover", 0)))
			for i := range g.Checks {
				if g.Checks[i].Name == "pr-title" {
					g.Checks[i].Status = "in_progress"
				}
			}
		}},
		{name: "cutover changes a size in the same write", fault: "changed the queue's sizes in one write", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, cutoverChange)].Build = raisedSize
		}},
		{name: "a group changes in the rollback before any removal", fault: "'s merge group changed from", plant: func(h handoverSteps) {
			rollback := h.find(0, 0, kind("rollback"))
			read := rollback
			for read--; h.r.Steps[read].Kind != "queue"; read-- {
			}
			moved := h.r.Steps[read]
			moved.Queue = slices.Clone(moved.Queue)
			moved.Queue[0].Group = "group-moved"
			h.insert(rollback+1, moved)
		}},
		{name: "only a lone entry left from the tail", fault: "removed no entry from the tail while another entry was queued", plant: func(h handoverSteps) {
			// Another writer takes the first entry out, and the bot's one removal finds its entry alone.
			first := h.find(h.find(0, 0, kind("rollback")), 0, kind("remove"))
			second := h.find(first+1, 0, kind("remove"))
			h.r.Steps[first].By = "other"
			read := second
			for read--; h.r.Steps[read].Kind != "queue"; read-- {
			}
			h.r.Steps[read].Queue = []queuedEntry{{Number: h.r.Steps[second].Number, Group: h.lastGroup(h.r.Steps[second].Number)}}
		}},
		{name: "stage mode only before the rollback", fault: "the bot did not go to stage mode in the rollback", plant: func(h handoverSteps) {
			h.move(h.find(0, 0, role("stage")), h.find(0, 0, kind("rollback")))
		}},
		{name: "a group queued across the cutover needs both sets", fault: "got no merge-bot, which the ruleset required while it was queued", plant: func(h handoverSteps) {
			bot := h.part("bot", 0)
			for i := h.find(0, 0, cutoverChange); i < len(h.r.Steps); i++ {
				h.r.Steps[i].Queue = slices.DeleteFunc(slices.Clone(h.r.Steps[i].Queue), func(e queuedEntry) bool { return e.Number == bot })
			}
			g := h.group(h.lastGroup(bot))
			g.Checks = slices.DeleteFunc(g.Checks, func(run checkRun) bool { return run.Name == "merge-bot" })
		}},
		// Producers.
		{name: "a group queued across the cutover lacks merge-bot", fault: "got no merge-bot, which the ruleset required while it was queued", plant: func(h handoverSteps) {
			g := h.group(h.lastGroup(h.part("bot", 0)))
			g.Checks = slices.DeleteFunc(g.Checks, func(run checkRun) bool { return run.Name == "merge-bot" })
		}},
		{name: "a producer from another App", fault: "got no pr-title", plant: func(h handoverSteps) {
			g := h.group(h.lastGroup(h.part("drain", 0)))
			for i := range g.Checks {
				if g.Checks[i].Name == "pr-title" {
					g.Checks[i].App.ID = 1
				}
			}
		}},
		{name: "a producer on another commit", fault: "got no pr-title", plant: func(h handoverSteps) {
			g := h.group(h.lastGroup(h.part("drain", 0)))
			for i := range g.Checks {
				if g.Checks[i].Name == "pr-title" {
					g.Checks[i].HeadSHA = "another-commit"
				}
			}
		}},
		{name: "queue settings", fault: `merge queue grouping_strategy is "ALLGREEN", want HEADGREEN`, plant: func(h handoverSteps) {
			h.r.Ruleset.Rules[1].Parameters.GroupingStrategy = new("ALLGREEN")
		}},
		// UNKNOWN.
		{name: "unread queue settings", unknown: true, fault: "merge queue grouping_strategy is unreadable", plant: func(h handoverSteps) {
			h.r.Ruleset.Rules[1].Parameters.GroupingStrategy = nil
		}},
		{name: "a disabled scratch ruleset", unknown: true, fault: "enforcement is disabled, not active", plant: func(h handoverSteps) {
			h.r.Ruleset.Enforcement = "disabled"
		}},
		{name: "a scratch ruleset with no enforcement", unknown: true, fault: "records no enforcement", plant: func(h handoverSteps) {
			h.r.Ruleset.Enforcement = ""
		}},
		{name: "a ruleset step with no checks", unknown: true, fault: "recorded no required check or queue size", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, buildRaise)].Required = nil
		}},
		{name: "an unknown step", unknown: true, fault: `has kind "pause"`, plant: func(h handoverSteps) {
			h.insert(1, handoverStep{Kind: "pause"})
		}},
		{name: "a step naming a pull request the run did not open", unknown: true, fault: "names #999, which the run did not open", plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, kind("enter"))].Number = 999
		}},
		{name: "an unknown writer", unknown: true, fault: `names writer "robot"`, plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, kind("enter"))].By = "robot"
		}},
		{name: "an unknown mode", unknown: true, fault: `names mode "drain"`, plant: func(h handoverSteps) {
			h.r.Steps[h.find(0, 0, role("land"))].Role = "drain"
		}},
		{name: "a merge with no read group", unknown: true, fault: "merged with no merge group the run read", plant: func(h handoverSteps) {
			merged := h.r.PullRequests[0].MergedAt
			h.r.PullRequests = append(h.r.PullRequests, handoverPull{Number: 999, Part: "cutover", Head: "head-999", MergedAt: merged})
		}},
		{name: "a group with no recorded checks", unknown: true, fault: "has no recorded check runs", plant: func(h handoverSteps) {
			h.r.Groups = slices.DeleteFunc(h.r.Groups, func(g handoverGroup) bool { return g.SHA == h.lastGroup(h.part("drain", 0)) })
		}},
		{name: "no merge group", unknown: true, fault: "the run recorded no merge group", plant: func(h handoverSteps) {
			h.r.Groups = nil
		}},
		{name: "no queue read", unknown: true, fault: "the run recorded no queue read", plant: func(h handoverSteps) {
			h.r.Steps = slices.DeleteFunc(h.r.Steps, kind("queue"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[handoverRecord](t, "handover", "pass")
			if out := checkHandover(&r, options{}); len(out.failures)+len(out.unknown) != 0 {
				t.Fatalf("pass.json does not pass: %+v", out)
			}
			tc.plant(handoverSteps{t, &r})
			out := checkHandover(&r, options{})
			found := out.failures
			if tc.unknown {
				found = out.unknown
			}
			if !slices.ContainsFunc(found, func(f string) bool { return strings.Contains(f, tc.fault) }) {
				t.Fatalf("planted fault not named %q (unknown=%v): %+v", tc.fault, tc.unknown, out)
			}
		})
	}
}
