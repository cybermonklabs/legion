package record

import (
	"slices"
	"time"
)

func (g DesignGate) OnBasis() bool {
	return g.Basis != nil && g.Basis.Pending == nil
}

func (g DesignGate) PendingOnBasis() bool {
	return g.Basis != nil && g.Basis.Pending != nil
}

func (g DesignGate) WaitsOnSeed(seed PendingBasisSeed) bool {
	return g.PendingOnBasis() && g.ArtifactID == seed.ArtifactID && g.Basis.ArtifactID == seed.BasisArtifactID &&
		g.Basis.Version == seed.BasisVersion && g.Basis.Pending.Ask == seed.Ask && g.Basis.RegisteredAt.Equal(seed.RegisteredAt)
}

func (g DesignGate) ApprovedByPerson() *PersonApproval {
	if g.OnBasis() {
		if g.KeptPerson == nil {
			return nil
		}
		kept := *g.KeptPerson
		return &kept
	}
	if g.ApprovedVersion == nil {
		return nil
	}
	return &PersonApproval{Version: *g.ApprovedVersion, Mark: g.ApprovedMark}
}

func (g DesignGate) RestsOnIssue(ancestor string) bool {
	return ancestor != "" && (slices.Contains(g.RestsOn, ancestor) || g.Basis != nil && g.Basis.Issue == ancestor)
}

func (g DesignGate) openedAt() time.Time {
	if g.OnBasis() {
		return g.Basis.RegisteredAt
	}
	return g.ApprovedMark.At
}

func OpenOnBasis(gate DesignGate, basis GateBasis) DesignGate {
	if heldByPerson(gate) {
		return gate
	}
	if !gate.OnBasis() {
		gate.KeptPerson = gate.ApprovedByPerson()
	}
	basis.Pending = nil
	if basis.RootVersion == 0 {
		basis.RootVersion = gate.LatestVersion
	}
	gate.Basis = &basis
	registered := basis.RootVersion
	gate.ApprovedVersion, gate.ApprovedMark = &registered, EventMark{}
	if !slices.Contains(gate.RestsOn, basis.Issue) {
		gate.RestsOn = append(slices.Clip(gate.RestsOn), basis.Issue)
	}
	return gate
}

func PendOnBasis(gate DesignGate, basis GateBasis, ask string) DesignGate {
	if heldByPerson(gate) {
		return gate
	}
	gate = CloseBasis(gate)
	if GateOpen(gate) {
		return gate
	}
	basis.Approval, basis.Approver = EventMark{}, ""
	basis.Pending = &PendingBasis{Ask: ask}
	basis.RootVersion = gate.LatestVersion
	gate.Basis = &basis
	return gate
}

func OpenPendingBasis(gate DesignGate, approval EventMark, approver string) DesignGate {
	if !gate.PendingOnBasis() {
		return gate
	}
	basis := *gate.Basis
	basis.Approval, basis.Approver = approval, approver
	return OpenOnBasis(gate, basis)
}

func CloseBasis(gate DesignGate) DesignGate {
	if !gate.OnBasis() {
		return gate
	}
	gate.ApprovedVersion, gate.ApprovedMark = nil, EventMark{}
	if kept := gate.KeptPerson; kept != nil {
		version := kept.Version
		gate.ApprovedVersion, gate.ApprovedMark = &version, kept.Mark
	}
	gate.Basis, gate.KeptPerson = nil, nil
	return gate
}

func EndPendingBasis(gate DesignGate) DesignGate {
	if gate.PendingOnBasis() {
		gate.Basis = nil
	}
	return gate
}

func RegisteredRootVersion(gate DesignGate) int {
	switch {
	case gate.OnBasis() && gate.ApprovedVersion != nil:
		return *gate.ApprovedVersion
	case gate.Basis != nil && gate.Basis.RootVersion > 0:
		return gate.Basis.RootVersion
	case gate.Verdict == nil:
		return gate.LatestVersion
	}
	return gate.Verdict.Version
}

func heldByPerson(gate DesignGate) bool {
	switch {
	case gate.OnBasis():
		return false
	case gate.Verdict == nil:
		return GateOpen(gate)
	}
	return gate.Verdict.Current
}

func basisAsWritten(gate DesignGate) DesignGate {
	switch {
	case gate.PendingOnBasis() && (approvedAtLatest(gate) || GateOpen(gate)):
		gate.Basis = nil
	case !gate.OnBasis():
	case gate.ApprovedVersion == nil, gate.ApprovedMark != (EventMark{}):
		gate.Basis, gate.KeptPerson = nil, nil
	case *gate.ApprovedVersion != gate.LatestVersion && !DigestOwed(gate):
		gate = CloseBasis(gate)
	}
	return gate
}
