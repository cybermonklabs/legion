//go:build testhooks

package api

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone: on the part rig
// (newPartCIGateRig), whose checks name branches, the gate's read at #70's head selects c1's three
// open heads, and the ordinary read then places the checks. Each step of the ordinary read that can
// fail, failed in turn (GateReader.faults), answers an error that carries the planted one, in the
// step's own words, with CIHeads 3 and nothing else, as the failed carry of the owner's acceptance
// does (TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails): the read itself, its comparison, the
// resolve of the issue's repository and the issue's attributed heads.
func TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	r := newPartCIGateRig(t)
	checks := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks); err != nil || !got.Read || got.CIHeads != 3 {
		t.Fatalf("with no step failed the gate answers %+v (%v); want a read with CIHeads 3", got, err)
	}
	for _, row := range []struct {
		step string
		// says is what the step's error says: the planted error's words, and the step's own where it
		// has an error of its own.
		says string
	}{
		{step: "ordinary read", says: "the planted failure of the ordinary read"},
		{step: "comparison", says: "read the checks of " + r.issue + ": the ordinary read answered no comparison\nthe planted failure of the comparison"},
		{step: "resolve", says: "read the repository of " + r.issue + ": the resolve did not answer\nthe planted failure of the resolve"},
		{step: "attributed heads", says: "the planted failure of the attributed heads"},
	} {
		planted := errors.New("the planted failure of the " + row.step)
		r.gate.faults = map[string]error{row.step: planted}
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
		if want := (mergebot.IssueResults{CIHeads: 3}); !errors.Is(err, planted) || err.Error() != row.says || !reflect.DeepEqual(got, want) {
			t.Errorf("with the %s failed the gate answers %+v (%v); want an error that says %q, with %+v", row.step, got, err, row.says, want)
		}
	}
}
