package workflow

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/classify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type Decision struct {
	Kind     record.DecisionKind
	Step     record.DesignStep
	Artifact string
	Version  int
	Mark     record.EventMark
	Basis    bool
}

type Approval struct {
	Version int
}

type Supersession struct {
	By *Approval
}

func SupersedingApproval(gate *record.DesignGate, gated bool, d Decision) *Supersession {
	if d.Kind != record.DecisionDesignChangesRequested && d.Kind != record.DecisionDesignApproved {
		return nil
	}
	if gate == nil || gate.Step.OrSpec() != d.Step.OrSpec() || !gated {
		return nil
	}
	held := personApproval(*gate)
	if d.Kind == record.DecisionDesignApproved {
		if d.Basis && gate.OnBasis() {
			held = &Approval{Version: *gate.ApprovedVersion}
		}
		artifact, version := d.Artifact, d.Version
		if artifact == "" {
			artifact = gate.ArtifactID
		}
		if version == 0 && held != nil {
			version = held.Version
		}
		if gate.ArtifactID == artifact && held != nil && held.Version == version {
			return nil
		}
		return &Supersession{By: personApproval(*gate)}
	}
	if held == nil || d.Artifact != "" && gate.ArtifactID != d.Artifact {
		return nil
	}
	version := d.Version
	if version == 0 {
		version = held.Version
	}
	if !classify.ReviewSuperseded(*gate, version, d.Mark) {
		return nil
	}
	return &Supersession{By: held}
}

func personApproval(gate record.DesignGate) *Approval {
	approved := gate.ApprovedByPerson()
	if approved == nil {
		return nil
	}
	return &Approval{Version: approved.Version}
}

func StepApprovalStands(gates map[record.DesignStep]record.DesignGate, step record.DesignStep,
	artifact string, to int, basis bool) bool {
	d := Decision{Kind: record.DecisionDesignApproved, Step: step, Artifact: artifact, Version: to, Basis: basis}
	return SupersedingApproval(gateOf(gates, step), true, d) == nil
}

func RefSuperseded(gates map[record.DesignStep]record.DesignGate, steps []record.DesignStep, issue, ref string, d Decision) *Supersession {
	step, named := refStep(issue, ref)
	if !named {
		return nil
	}
	d.Step = step
	return SupersedingApproval(gateOf(gates, step), record.TakesStep(steps, step), d)
}

func NoticeSuperseded(gates map[record.DesignStep]record.DesignGate, steps []record.DesignStep,
	issue string, notice record.Notice, kind record.DecisionKind) *Supersession {
	return RefSuperseded(gates, steps, issue, notice.Ref, Decision{Kind: kind,
		Artifact: notice.Artifact, Version: notice.Version, Mark: notice.Review})
}

func gateOf(gates map[record.DesignStep]record.DesignGate, step record.DesignStep) *record.DesignGate {
	gate, ok := gates[step]
	if !ok {
		return nil
	}
	return &gate
}
