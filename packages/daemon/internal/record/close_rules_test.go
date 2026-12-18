package record

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// rulesClean is RuleFaults.clean of the close core's Lean model (Cores/Close/Faults/RuleFaults.lean):
// an issue merged as m1 into main of o/r, entered in generation 2 at second 1, whose read of
// generation 2 at second 5 lists no check and holds no approval. Its close waits for nothing.
func rulesClean(t *testing.T) CloseFacts {
	t.Helper()
	return CloseFacts{Repo: "o/r", Merge: Merge{Number: 1, Head: "h1", SHA: "m1", Base: "main", Repo: "o/r"},
		Entered: time.Unix(1, 0), EnteredGeneration: 2, Generation: 2,
		Read: &CheckRead{Generation: 2, ReadAt: time.Unix(5, 0), Answer: rulesAnswer(t, CheckReadAnswer{})}}
}

// rulesAnswer is answer as the close read stores it.
func rulesAnswer(t *testing.T, answer CheckReadAnswer) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// The ten cases of the close core's Cores/Close/RuleCases.lean, each over the Go judge: the facts
// of each Lean case written as record.CloseFacts, and the answer the ruled judge
// (Close.Rules.closeWaitOf) gives them. Each rule case changes the answer of today's judge but
// CL-24's two, which hold that moving the replaced-assessment filter into the production term
// changes nothing.
func TestTheCloseJudgeMeetsTheRuleCases(t *testing.T) {
	t.Parallel()
	block := dispatch.DocumentBlock{ID: "c1", Type: CheckBlockType, Text: "t"}
	unlisted := func(t *testing.T) CloseFacts {
		f := rulesClean(t)
		f.Read.Answer = rulesAnswer(t, CheckReadAnswer{Approval: &CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{block},
			Current: []dispatch.DocumentBlock{block}}})
		return f
	}
	assessments := func(f CloseFacts) CloseFacts {
		closed := time.Unix(6, 0)
		f.ProductionOn = true
		f.Production = []ProductionCheck{
			{Repo: "o/r", Number: f.Merge.Number, MergeSHA: f.Merge.SHA, ClosedAt: &closed, Outcome: CheckRecorded, Generation: 2},
			{Repo: "o/r", Number: 1, MergeSHA: "m1", Generation: 2, RelookSeq: 1},
		}
		return f
	}
	for _, tc := range []struct {
		name  string
		facts func(t *testing.T) CloseFacts
		want  func(t *testing.T, w CloseWait)
	}{
		{name: "case_clean: nothing holds", facts: rulesClean, want: func(t *testing.T, w CloseWait) {
			if !w.Done() {
				t.Fatalf("the wait = %+v, want done", w)
			}
		}},
		{name: "case_unlisted (CL-1): an approved check the answer does not list holds, and is told", facts: unlisted, want: func(t *testing.T, w CloseWait) {
			if w.Done() || !slices.Equal(w.Unlisted, []string{"c1"}) || !slices.Equal(w.Tell, []string{"c1"}) || !slices.Equal(w.Told, []string{"c1"}) {
				t.Fatalf("the wait = %+v, want c1 unlisted, told now and kept told, and the close held", w)
			}
		}},
		{name: "case_unlisted_told (CL-1): told before and still missing, held and not told again", facts: func(t *testing.T) CloseFacts {
			f := unlisted(t)
			f.Told = []string{"c1"}
			return f
		}, want: func(t *testing.T, w CloseWait) {
			if w.Done() || !slices.Equal(w.Unlisted, []string{"c1"}) || len(w.Tell) != 0 || !slices.Equal(w.Told, []string{"c1"}) {
				t.Fatalf("the wait = %+v, want c1 unlisted and kept told, told nothing now", w)
			}
		}},
		{name: "case_null (CL-5): a null answer is unread", facts: func(t *testing.T) CloseFacts {
			f := rulesClean(t)
			f.Read.Answer = json.RawMessage("null")
			return f
		}, want: func(t *testing.T, w CloseWait) {
			if !w.Unread {
				t.Fatalf("the wait = %+v, want unread", w)
			}
		}},
		{name: "case_time_only (CL-18/20): no entry, and a read of another generation, is unread", facts: func(t *testing.T) CloseFacts {
			f := rulesClean(t)
			f.Entered, f.EnteredGeneration, f.Read.Generation = time.Time{}, 0, 1
			return f
		}, want: func(t *testing.T, w CloseWait) {
			if !w.Unread {
				t.Fatalf("the wait = %+v, want unread", w)
			}
		}},
		{name: "case_migrated (CL-18/20): unread with no entry, done once the migration enters it in the generation", facts: func(t *testing.T) CloseFacts {
			f := rulesClean(t)
			f.Entered, f.EnteredGeneration = time.Time{}, 0
			return f
		}, want: func(t *testing.T, w CloseWait) {
			if !w.Unread {
				t.Fatalf("the wait with no entry = %+v, want unread", w)
			}
			f := rulesClean(t)
			f.Entered, f.EnteredGeneration = time.Unix(3, 0), f.Generation
			if stamped := CloseWaitOf(f); !stamped.Done() {
				t.Fatalf("the wait with the migration's entry = %+v, want done", stamped)
			}
		}},
		{name: "case_assessment_open (CL-24): an assessment no corrective merge replaced holds", facts: func(t *testing.T) CloseFacts {
			return assessments(rulesClean(t))
		}, want: func(t *testing.T, w CloseWait) {
			if w.Production != ProductionOpen {
				t.Fatalf("the wait's production term = %q, want %s", w.Production, ProductionOpen)
			}
		}},
		{name: "case_assessment_replaced (CL-24): an assessment of the merge a next change followed, after another merged, is left out", facts: func(t *testing.T) CloseFacts {
			f := rulesClean(t)
			f.Merge = Merge{Number: 2, Head: "h2", SHA: "m2", Base: "main", Repo: "o/r"}
			f.NextChangeFollows, f.NextChangeFollowsRepo = 1, "o/r"
			return assessments(f)
		}, want: func(t *testing.T, w CloseWait) {
			if w.Production != "" {
				t.Fatalf("the wait's production term = %q, want none", w.Production)
			}
		}},
		{name: "case_check_reason (CL-27): an open check row whose check the answer does not list holds", facts: func(t *testing.T) CloseFacts {
			f := rulesClean(t)
			f.Defects = []Defect{{ID: 3, Kind: DefectKindCheck, Check: "c9"}}
			return f
		}, want: func(t *testing.T, w CloseWait) {
			if !slices.Equal(w.Defects, []string{"3"}) {
				t.Fatalf("the wait's defects = %q, want [3]", w.Defects)
			}
		}},
		{name: "case_production_row_off (CL-27): an open production row while production checking is off holds", facts: func(t *testing.T) CloseFacts {
			f := rulesClean(t)
			f.Defects = []Defect{{ID: 4, Kind: DefectKindProduction}}
			return f
		}, want: func(t *testing.T, w CloseWait) {
			if !slices.Equal(w.Defects, []string{"4"}) {
				t.Fatalf("the wait's defects = %q, want [4]", w.Defects)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.want(t, CloseWaitOf(tc.facts(t)))
		})
	}
}

// CL-27's exceptions and CL-1's mark. An open check row whose check the answer lists, counted and
// passing, holds nothing: the read answers it. So does an open production row while production
// checking is on and its term holds nothing. A read that does not count tells nothing and keeps the
// told mark. Each control beside it holds, so the case can fail.
func TestTheCloseJudgeAnswersARowItsTermAnswers(t *testing.T) {
	t.Parallel()
	passing := dispatch.CheckBlock{BlockID: "c9", When: "after_merge",
		ComparedWith: []dispatch.CheckBasis{{Kind: "branch", Branch: "main", MergeCommit: "m1"}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r1"}, Commit: "m1"}}
	f := rulesClean(t)
	f.Read.Answer = rulesAnswer(t, CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{passing}}})
	f.Defects = []Defect{{ID: 3, Kind: DefectKindCheck, Check: "c9"}}
	if w := CloseWaitOf(f); !w.Done() {
		t.Fatalf("the wait with a passing c9 and its open row = %+v, want done: the read answers the row", w)
	}
	failing := passing
	failing.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail, Results: []string{"r2"}, Commit: "m1"}
	f.Read.Answer = rulesAnswer(t, CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{failing}}})
	if w := CloseWaitOf(f); !slices.Equal(w.Defects, []string{"3"}) {
		t.Fatalf("the wait with a failing c9 and its open row = %+v, want the row held", w)
	}

	closed := time.Unix(6, 0)
	g := rulesClean(t)
	g.ProductionOn = true
	g.Production = []ProductionCheck{{Repo: "o/r", Number: 1, MergeSHA: "m1", ClosedAt: &closed, Outcome: CheckRecorded, Generation: 2}}
	g.Defects = []Defect{{ID: 4, Kind: DefectKindProduction}}
	if w := CloseWaitOf(g); !w.Done() {
		t.Fatalf("the wait with production on, its term empty and an open production row = %+v, want done", w)
	}

	h := rulesClean(t)
	h.Read.Failure, h.Read.Answer, h.Told = "Dispatch answered 503", nil, []string{"c1"}
	if w := CloseWaitOf(h); !w.Unread || len(w.Tell) != 0 || !slices.Equal(w.Told, []string{"c1"}) {
		t.Fatalf("the wait of a failed read with c1 told = %+v, want unread, nothing told now and c1 kept told", w)
	}
}
