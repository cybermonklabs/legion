package classify

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type GateFact struct {
	Kind           DesignGateEventKind
	Version        int
	Mark           record.EventMark
	Read           bool
	Latest         int
	DigestOwed     *bool
	Verdict        *bool
	VerdictMark    record.EventMark
	Digest         string
	ApprovedSHA256 string
}

type GateFactResult struct {
	Gate       record.DesignGate
	SeedWanted bool
	Settled    bool
}

func ApplyGateFact(gate record.DesignGate, fact GateFact) GateFactResult {
	carriesDigest := fact.DigestOwed != nil || fact.Kind == DesignGateDigest
	review := fact.review()
	switch {
	case gate.Verdict == nil && !carriesDigest:
		return GateFactResult{Gate: ApplyDesignGateEvent(gate, fact.Kind, fact.Version, fact.Mark)}
	case gate.Verdict != nil && !carriesDigest && !review:
		return versionModeAgain(gate, fact)
	case SeedWanted(gate, fact):
		return GateFactResult{Gate: gate, SeedWanted: true}
	}
	entering := gate.Verdict == nil
	if entering {
		gate = enteredHashMode(gate)
	}
	prior := gate
	switch {
	case fact.Read:
		gate = readApplied(gate, fact, entering)
	case fact.Kind == DesignGateDigest:
		gate = digestApplied(gate, fact, entering)
	case review:
		gate = reviewApplied(gate, fact)
	default:
		gate.LatestVersion = max(gate.LatestVersion, fact.Version)
	}
	raised := (fact.Read || fact.Kind == DesignGateDigest) && gate.LatestVersion > prior.LatestVersion
	settled := (record.DigestOwed(prior) || raised) && !record.DigestOwed(gate)
	if settled {
		gate = basisEnded(prior, gate)
	}
	gate = pendingAnswered(prior, gate)
	sameVersion := func(a, b record.PersonApproval) bool { return a.Version == b.Version }
	if !samePointer(prior.ApprovedByPerson(), gate.ApprovedByPerson(), sameVersion) {
		gate.ApprovedDigest = ""
	}
	var toldChanges record.EventMark
	if fact.Kind == DesignGateChangesRequested {
		toldChanges = fact.Mark
	}
	gate = verdictAfterReviews(gate, toldChanges)
	gate.ToldOpen = record.ToldOpenAfter(record.ToldStanding(prior), gate)
	return GateFactResult{Gate: gate, Settled: settled}
}

func SeedWanted(gate record.DesignGate, fact GateFact) bool {
	return gate.Verdict != nil && fact.review() && fact.Version < gate.LatestVersion
}

func (f GateFact) review() bool {
	return !f.Read && (f.Kind == DesignGateApproved || f.Kind == DesignGateChangesRequested)
}

func versionModeAgain(gate record.DesignGate, fact GateFact) GateFactResult {
	if !fact.Read && fact.Version <= gate.LatestVersion {
		return GateFactResult{Gate: gate}
	}
	prior := gate
	owed := record.DigestOwed(gate)
	gate.Verdict, gate.ApprovedDigest, gate.ToldOpen = nil, "", nil
	gate = ApplyDesignGateEvent(gate, fact.Kind, fact.Version, fact.Mark)
	if owed {
		gate = basisEnded(prior, gate)
	}
	return GateFactResult{Gate: gate, Settled: owed}
}

func enteredHashMode(gate record.DesignGate) record.DesignGate {
	own, told := record.GateOpen(record.CloseBasis(gate)), record.GateOpen(gate)
	mark, _, _ := LatestReview(gate)
	gate.Verdict = &record.GateVerdict{Version: gate.LatestVersion, Current: own, Mark: mark}
	gate.ToldOpen = &told
	return gate
}

func readApplied(gate record.DesignGate, fact GateFact, entering bool) record.DesignGate {
	if fact.Kind == DesignGateApproved || fact.Kind == DesignGateChangesRequested {
		if _, reviewed, ok := LatestReview(gate); !(ok && fact.Version < reviewed) && !StaleReview(gate, fact.Version, fact.Mark) {
			gate = ApplyDesignGateEvent(gate, fact.Kind, fact.Version, fact.Mark)
		}
	}
	latest := max(fact.Latest, fact.Version)
	gate.LatestVersion = max(gate.LatestVersion, latest)
	if fact.DigestOwed != nil && !*fact.DigestOwed {
		verdict := record.GateVerdict{Version: latest, Current: fact.Verdict != nil && *fact.Verdict, Digest: fact.Digest, Mark: fact.VerdictMark}
		if verdictTaken(gate, verdict, entering, true) {
			gate.Verdict = &verdict
		}
	}
	return gate
}

func digestApplied(gate record.DesignGate, fact GateFact, entering bool) record.DesignGate {
	verdict := record.GateVerdict{Version: fact.Version, Current: fact.Verdict != nil && *fact.Verdict, Digest: fact.Digest, Mark: fact.Mark}
	if !verdictTaken(gate, verdict, entering, true) {
		return gate
	}
	gate.LatestVersion = max(gate.LatestVersion, fact.Version)
	gate.Verdict = &verdict
	if fact.ApprovedSHA256 != "" {
		gate.ApprovedDigest = fact.ApprovedSHA256
	}
	return gate
}

func reviewApplied(gate record.DesignGate, fact GateFact) record.DesignGate {
	gate = ApplyDesignGateEvent(gate, fact.Kind, fact.Version, fact.Mark)
	verdict := record.GateVerdict{Version: fact.Version, Current: fact.Kind == DesignGateApproved, Mark: fact.Mark}
	if verdictTaken(gate, verdict, false, false) {
		gate.Verdict = &verdict
	}
	return gate
}

func verdictTaken(gate record.DesignGate, verdict record.GateVerdict, entering, guarded bool) bool {
	held := gate.Verdict
	switch {
	case guarded && verdict.Current && changesRequestStands(gate, verdict.Version):
		return false
	case entering:
		return verdict.Version >= held.Version && (held.Mark == (record.EventMark{}) || !held.Mark.After(verdict.Mark))
	}
	return verdict.Version > held.Version || verdict.Version == held.Version && verdict.Mark.After(held.Mark)
}

func changesRequestStands(gate record.DesignGate, version int) bool {
	if gate.ToldChangesVersion == nil || *gate.ToldChangesVersion != version {
		return false
	}
	approval := gate.ApprovedByPerson()
	return approval == nil || approval.Version != version
}

func basisEnded(prior, gate record.DesignGate) record.DesignGate {
	if gate.Basis == nil || prior.Basis == nil || gate.LatestVersion <= record.RegisteredRootVersion(prior) {
		return gate
	}
	return record.EndPendingBasis(record.CloseBasis(gate))
}

func pendingAnswered(prior, gate record.DesignGate) record.DesignGate {
	if gate.PendingOnBasis() && record.GateOpen(gate) && gate.Verdict.Version >= record.RegisteredRootVersion(prior) {
		return record.EndPendingBasis(gate)
	}
	return gate
}

func verdictAfterReviews(gate record.DesignGate, toldChanges record.EventMark) record.DesignGate {
	for _, review := range [...]record.EventMark{
		reviewMark(gate.ApprovedVersion, gate.ApprovedMark), reviewMark(gate.ToldChangesVersion, gate.ToldChangesMark), toldChanges,
	} {
		if review != (record.EventMark{}) && review.After(gate.Verdict.Mark) {
			verdict := *gate.Verdict
			verdict.Mark = review
			gate.Verdict = &verdict
		}
	}
	return gate
}

func reviewMark(version *int, mark record.EventMark) record.EventMark {
	if version == nil {
		return record.EventMark{}
	}
	return mark
}

func samePointer[T any](a, b *T, sameValue func(T, T) bool) bool {
	if a == nil || b == nil || a == b {
		return a == b
	}
	return sameValue(*a, *b)
}
