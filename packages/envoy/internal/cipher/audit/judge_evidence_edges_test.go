package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"testing"
	"time"
)

func TestTheProjectorReadsSealedHorizonsInEitherLogOrder(t *testing.T) {
	w := newWorld(t)
	w.gen(worldGeneration0, xc(worldGeneration0, 30))
	created := w.from.Add(-60 * 24 * time.Hour)
	w.horizon(worldGeneration0, w.from.Add(-25*time.Hour), xc(worldGeneration0, 30), created, true, w.from.Add(-25*time.Hour))
	w.horizon(worldGeneration0, w.to.Add(time.Minute), xc(worldGeneration0, 30), created, true, w.to.Add(time.Minute))
	var entries []json.RawMessage
	if err := json.Unmarshal(w.entries(), &entries); err != nil {
		t.Fatal(err)
	}
	for _, order := range []string{"ascending", "descending"} {
		t.Run(order, func(t *testing.T) {
			if order == "descending" {
				slices.Reverse(entries)
			}
			raw, err := json.Marshal(entries)
			if err != nil {
				t.Fatal(err)
			}
			r, err := ProjectEvidence(EvidenceInput{Archive: w.archive(), Calls: bytes.NewReader(raw), Classes: w.classesFile(),
				From: w.from, To: w.to, Lookback: w.lookback, Padding: w.padding})
			if err != nil {
				t.Fatal(err)
			}
			wantExit(t, r, 0)
			for _, g := range r.Generations {
				if g.Generation == worldGeneration0 && (g.Selects || !g.Complete) {
					t.Errorf("the generation sealed before the lookback has coverage %+v", g)
				}
			}
		})
	}
}

func TestTheProjectorSkipsReleasesOfUnjudgedGrants(t *testing.T) {
	w := newWorld(t)
	w.personGrantRow(worldGeneration, 91, inWindow(1), worldOtherGrant, worldOtherReq)
	w.usedRow(worldGeneration, 92, inWindow(2), worldOtherGrant, worldOtherReq, true, worldOther)
	wantExit(t, w.project(), 0)
}

func TestTheProjectorCountsTheFullSequenceRange(t *testing.T) {
	w := newWorld(t)
	w.procs = map[string]*worldProc{}
	w.calls[0].call.Seq = math.MaxInt64
	for _, edge := range []struct {
		at  time.Time
		seq int64
	}{{w.from.Add(-time.Second), math.MaxInt64 - 1}, {w.to.Add(time.Second), math.MaxInt64}} {
		raw, err := json.Marshal(struct {
			Timestamp string         `json:"timestamp"`
			Payload   map[string]any `json:"jsonPayload"`
		}{edge.at.Format(time.RFC3339Nano), map[string]any{"message": EvidenceMarkMessage,
			"judge_evidence": ProcessEvidence{Version: EvidenceVersion, Incarnation: worldIncarnation, Seq: edge.seq}}})
		if err != nil {
			t.Fatal(err)
		}
		w.extra = append(w.extra, raw)
	}
	r := w.project()
	wantExit(t, r, 0)
	if len(r.Incarnations) != 1 || r.Incarnations[0].Missing != 0 {
		t.Errorf("incarnations %+v", r.Incarnations)
	}
}

func TestTheProjectorReportsItsExitPrecedence(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*world)
		exit   int
	}{
		{"a finding and missing evidence", func(w *world) {
			w.scope("ACME_GITHUB_READ").Allow[0].Class = "b"
			w.dropRow(worldGeneration, 102)
		}, EvidenceFindings},
		{"a form error before a finding", func(w *world) {
			w.scope("ACME_GITHUB_READ").Allow[0].Class = "b"
			w.listing = &EvidenceFormError{Record: "listing.txt", Code: "no gs:// object URL"}
		}, EvidenceForm},
		{"usage before a form error", func(w *world) {
			w.from = w.to.Add(time.Second)
			w.classesRaw = []byte(`{"unknown":true}`)
		}, EvidenceUsage},
		{"negative lookback", func(w *world) { w.lookback = -time.Second }, EvidenceUsage},
		{"negative padding", func(w *world) { w.padding = -time.Second }, EvidenceUsage},
		{"no from", func(w *world) { w.from = time.Time{} }, EvidenceUsage},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newWorld(t)
			row.change(w)
			r := w.project()
			wantExit(t, r, row.exit)
			if r.ExitRule != evidenceExitRule {
				t.Errorf("the report omits its exit rule: %q", r.ExitRule)
			}
			if row.name == "a finding and missing evidence" && (len(r.Findings) == 0 || len(r.Gaps) == 0) {
				t.Errorf("the report drops evidence: findings %+v, gaps %+v", r.Findings, r.Gaps)
			}
		})
	}
}

func TestTheProjectorPreservesALogReadError(t *testing.T) {
	w := newWorld(t)
	failure := errors.New("the log input failed")
	_, err := ProjectEvidence(EvidenceInput{Archive: w.archive(), Calls: failingEvidenceInput{failure}, Classes: w.classesFile(),
		From: w.from, To: w.to, Lookback: w.lookback, Padding: w.padding})
	if !errors.Is(err, failure) {
		t.Fatalf("error %v does not preserve the input failure", err)
	}
}

type failingEvidenceInput struct{ err error }

func (r failingEvidenceInput) Read([]byte) (int, error) { return 0, r.err }

var _ io.Reader = failingEvidenceInput{}

func TestTheProjectorDoesNotSkipAnUnidentifiedGrant(t *testing.T) {
	w := newWorld(t)
	w.memberless(inWindow(20), "")
	r := w.project()
	wantExit(t, r, EvidenceMissing)
	wantGap(t, r, RuleLineNoMember, func(g EvidenceGap) bool { return g.GrantID == "" && g.Entry != nil })
}

// A grant.used row in the window whose grant the copy holds no record of names a process with no
// line: a missing grant record is no proof that the grant was not judged, so the process is a gap.
func TestTheProjectorNamesTheProcessOfAReleaseWithNoGrantRecord(t *testing.T) {
	w := newWorld(t)
	w.usedRow(worldGeneration, 92, inWindow(2), worldOtherGrant, worldOtherReq, true, worldOther)
	r := w.project()
	wantExit(t, r, EvidenceMissing)
	wantGap(t, r, RuleIncarnationNoLine, func(g EvidenceGap) bool { return g.Incarnation == worldOther && g.GrantID == worldOtherGrant })
}

// A copy of no index, beside log entries of no horizon line, covers no lookback: a call in the
// window whose grant record it lacks is missing evidence, not a finding.
func TestTheProjectorReadsAnEmptyCopyAsNoLookback(t *testing.T) {
	w := newWorld(t)
	w.gens = nil
	w.horizons = nil
	r := w.project()
	wantExit(t, r, EvidenceMissing)
	wantGap(t, r, RuleGrantNotInCopy, func(g EvidenceGap) bool { return g.GrantID == fixtureGrant })
	if hasFinding(r, RuleNoGrantRecord, nil) {
		t.Errorf("an empty copy claims the lookback: findings %+v", r.Findings)
	}
}
