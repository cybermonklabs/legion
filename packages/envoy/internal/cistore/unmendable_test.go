package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// A covering read answer, whole or partial, marks a held run no read can make whole: one it returns
// without app.slug, or a held tester run it leaves out, as Dispatch's App rule leaves another App's
// out. One line logs the mark (`ci check run no read can make whole`), three later writes of the
// head ask nothing and log nothing, and the record is not complete; a run of another name the
// answer leaves out is not marked and still asks. An answer whose boundary is below the run's state
// marks nothing, and a run returned whole is never marked. A carried whole tester failure that a
// read leaves out stays in the revision and the pull request's record, unmarked. A later differing
// completion of a marked run makes it unresolved, which asks a read and never passes. A whole
// observation of a marked run ends its mark.
func TestARunNoReadCanMakeWholeAsksNothingAfterItsFirstRead(t *testing.T) {
	type rig struct {
		s    *Store
		w    *Writer
		logs *logtest.Buffer
		o    contracts.CIObservation
	}
	const logged = "ci check run no read can make whole"
	setUp := func(t *testing.T) rig {
		s, w, _ := evidenceRig(t)
		logs := &logtest.Buffer{}
		s.logger = logging.NewWithWriter("listener", logs)
		w.store.logger = logging.NewWithWriter("writer", logs)
		return rig{s: s, w: w, logs: logs, o: capturedEvidenceRun(t)}
	}
	other := func(o contracts.CIObservation, id uint64, name string) contracts.CIObservation {
		o.CheckRunID, o.CheckName = o.CheckRunID+id, name
		return o
	}
	noSlug := func(o contracts.CIObservation) contracts.CIObservation {
		o.AppSlug = ""
		return o
	}
	marks := func(t *testing.T, r rig) []int64 {
		t.Helper()
		return evidenceOf(t, r.s, r.o).Unmendable
	}

	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "a whole answer", true: "a partial answer"}[partial], func(t *testing.T) {
			answer := func(t *testing.T, r rig, boundary uint64, runs ...contracts.CIObservation) {
				t.Helper()
				head := evidenceHead(r.o)
				reply := ReadAnswerOf(head, cievidence.ReadPoint{Boundary: boundary, ReadAt: evidenceReadTime()}, runs, nil)
				var err error
				if partial {
					_, err = r.w.RecordPartialAnswer(t.Context(), reply, "the head's statuses list was not read: 403")
				} else {
					_, _, err = r.w.RecordAnswer(t.Context(), reply)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := r.w.DoneAsking(t.Context(), AskedRead{ReadRequest: cievidence.ReadRequest{Head: head}}, boundary); err != nil {
					t.Fatal(err)
				}
			}
			covering := func(t *testing.T, r rig, runs ...contracts.CIObservation) {
				t.Helper()
				answer(t, r, boundaryOf(t, r.w, evidenceHead(r.o)), runs...)
			}

			for _, row := range []struct {
				name   string
				held   func(o contracts.CIObservation) contracts.CIObservation
				field  string
				answer func(held contracts.CIObservation) []contracts.CIObservation
			}{
				{"a run returned without app.slug", noSlug, "app.slug",
					func(held contracts.CIObservation) []contracts.CIObservation { return []contracts.CIObservation{held} }},
				{"a held tester run left out",
					func(o contracts.CIObservation) contracts.CIObservation {
						o = other(o, 1, "tester")
						o.URL = ""
						return o
					},
					"the run: the read leaves it out",
					func(contracts.CIObservation) []contracts.CIObservation { return nil }},
			} {
				t.Run(row.name, func(t *testing.T) {
					r := setUp(t)
					held := row.held(r.o)
					observeEvidence(t, r.s, held)
					covering(t, r, row.answer(held)...)
					if got := marks(t, r); !slices.Equal(got, []int64{int64(held.CheckRunID)}) {
						t.Fatalf("the answer marked %v, want %d", got, held.CheckRunID)
					}
					lines := loggedLines(r.logs, logged)
					if len(lines) != 1 || lines[0]["repo"] != r.o.Owner+"/"+r.o.Repo || lines[0]["sha"] != r.o.SHA ||
						lines[0]["run"] != float64(held.CheckRunID) || lines[0]["field"] != row.field {
						t.Fatalf("the mark logged %v, want one line naming the repository, the head, run %d and the field %q", lines, held.CheckRunID, row.field)
					}
					for range 3 {
						observeEvidence(t, r.s, held)
						assertEvidenceAsk(t, r.s, r.o, false)
					}
					if lines := loggedLines(r.logs, logged); len(lines) != 1 {
						t.Fatalf("the three later writes logged the mark again: %v", lines)
					}
					if v := evidenceOf(t, r.s, r.o); v.Complete || !v.holdsForRead() {
						t.Fatalf("the record with a run no read can make whole is complete %t, holds for a read %t; want not complete, held", v.Complete, v.holdsForRead())
					}
					lint := other(r.o, 2, "lint")
					lint.URL = ""
					observeEvidence(t, r.s, lint)
					assertEvidenceAsk(t, r.s, r.o, true)
					covering(t, r, row.answer(held)...)
					if v := evidenceOf(t, r.s, r.o); slices.Contains(v.Unmendable, int64(lint.CheckRunID)) || v.AskReason == "" {
						t.Fatalf("an omitted run of another name left the marks %v and the reason %q, want it unmarked and asking", v.Unmendable, v.AskReason)
					}
				})
			}

			t.Run("an answer below the run's boundary", func(t *testing.T) {
				r := setUp(t)
				boundary := boundaryOf(t, r.w, evidenceHead(r.o))
				tester := other(r.o, 1, "tester")
				tester.URL = ""
				observeEvidence(t, r.s, noSlug(r.o))
				observeEvidence(t, r.s, tester)
				answer(t, r, boundary, noSlug(r.o))
				if got := marks(t, r); len(got) != 0 {
					t.Fatalf("an answer whose boundary is below the runs' state marked %v, want nothing", got)
				}
			})

			t.Run("a run returned whole", func(t *testing.T) {
				r := setUp(t)
				observeEvidence(t, r.s, noSlug(r.o))
				covering(t, r, r.o)
				if got := marks(t, r); len(got) != 0 {
					t.Fatalf("an answer that returned the run whole marked %v, want nothing", got)
				}
			})

			t.Run("a carried full tester failure left out", func(t *testing.T) {
				r := setUp(t)
				tester := other(r.o, 1, "tester")
				tester.Conclusion = "failure"
				observeEvidence(t, r.s, tester)
				covering(t, r)
				v := evidenceOf(t, r.s, r.o)
				if len(v.Unmendable) != 0 {
					t.Fatalf("the answer marked %v, want the whole tester run unmarked", v.Unmendable)
				}
				if !slices.ContainsFunc(v.revisionRecord().CheckRuns, func(run cievidence.CheckRun) bool {
					return run.ID == int64(tester.CheckRunID) && run.Conclusion == "failure"
				}) {
					t.Fatalf("the revision dropped the carried tester failure: %+v", v.revisionRecord().CheckRuns)
				}
				if check := getState(t, r.s, tester.Owner, tester.Repo, tester.Number, tester.SHA).Checks["tester"]; check.Conclusion != "failure" {
					t.Fatalf("the pull request's record holds tester as %+v, want its failure", check)
				}
			})

			t.Run("a later conflict of a marked run", func(t *testing.T) {
				r := setUp(t)
				held := noSlug(r.o)
				observeEvidence(t, r.s, held)
				covering(t, r, held)
				assertEvidenceAsk(t, r.s, r.o, false)
				differing := held
				differing.Conclusion = "failure"
				observeEvidence(t, r.s, differing)
				assertEvidenceAsk(t, r.s, r.o, true)
				v := evidenceOf(t, r.s, r.o)
				i := slices.IndexFunc(v.Record.CheckRuns, func(run cievidence.CheckRun) bool { return run.ID == int64(held.CheckRunID) })
				if i < 0 || !v.Record.CheckRuns[i].Unresolved || !v.unmendable(int64(held.CheckRunID)) || v.AskReason != "differing completed observations" {
					t.Fatalf("the conflict left %+v, marks %v and the reason %q; want the marked run unresolved and the conflict asking", v.Record.CheckRuns, v.Unmendable, v.AskReason)
				}
				if check := getState(t, r.s, held.Owner, held.Repo, held.Number, held.SHA).Checks[held.CheckName]; check.Conclusion == "success" {
					t.Fatalf("the pull request's record passes the unresolved run: %+v", check)
				}
			})

			t.Run("a whole observation ends a mark", func(t *testing.T) {
				r := setUp(t)
				held := noSlug(r.o)
				observeEvidence(t, r.s, held)
				covering(t, r, held)
				observeEvidence(t, r.s, r.o)
				if got := marks(t, r); len(got) != 0 {
					t.Fatalf("a whole observation of the marked run left the marks %v, want its mark ended", got)
				}
			})
		})
	}
}
