package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Decision is the review a sender is about to name. Older notices may omit the reviewed
// artifact or version. Basis allows a legacy approval notice to name an ancestor's approval
// without reading it as a person's review of this issue's own document.
type Decision struct {
	Kind     record.DecisionKind
	Step     record.DesignStep
	Artifact string
	Version  int
	Mark     record.EventMark
	Basis    bool
}

// Approval identifies the version a person reviewed.
type Approval struct {
	Version int
}

// Supersession says a notice's decision no longer stands. By is nil if the row has no
// replacement approval by a person. An inherited approval is not a replacement.
type Supersession struct {
	By *Approval
}

// SupersedingApproval checks legacy gate rows before a sender tells an architect or controller
// about a review. It does not decide whether work starts.
//
// A newer draft does not erase a person's review of an older version. A changes request
// is superseded by a later approval of the same document, ordered by Dispatch's review
// versions and marks rather than by the time the daemon received the events.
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

// A basis can name a document version no person approved directly.
func personApproval(gate record.DesignGate) *Approval {
	approved := gate.ApprovedByPerson()
	if approved == nil {
		return nil
	}
	return &Approval{Version: approved.Version}
}

// StepApprovalStands checks a recorded approval before reusing it in a notice.
func StepApprovalStands(gates map[record.DesignStep]record.DesignGate, step record.DesignStep,
	artifact string, to int, basis bool) bool {
	d := Decision{Kind: record.DecisionDesignApproved, Step: step, Artifact: artifact, Version: to, Basis: basis}
	return SupersedingApproval(gateOf(gates, step), true, d) == nil
}

// RefSuperseded resolves the reviewed step for callers that hold a Dispatch reference
// rather than a step. An ask or comment reference does not name a document review.
func RefSuperseded(gates map[record.DesignStep]record.DesignGate, steps []record.DesignStep, issue, ref string, d Decision) *Supersession {
	step, named := refStep(issue, ref)
	if !named {
		return nil
	}
	d.Step = step
	return SupersedingApproval(gateOf(gates, step), record.TakesStep(steps, step), d)
}

// A queued notice can survive a later approval of the same document.
func CurrentNoticeSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, gates map[record.DesignStep]record.DesignGate,
	steps []record.DesignStep, issue string, notice record.Notice, kind record.DecisionKind) (*Supersession, error) {
	return currentRefSuperseded(ctx, tx, store, gates, steps, issue, notice.Ref, Decision{Kind: kind,
		Artifact: notice.Artifact, Version: notice.Version, Mark: notice.Review})
}

func currentRefSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, gates map[record.DesignStep]record.DesignGate,
	steps []record.DesignStep, issue, ref string, d Decision) (*Supersession, error) {
	step, named := refStep(issue, ref)
	if !named || !record.TakesStep(steps, step) {
		return nil, nil
	}
	if d.Kind == record.DecisionDesignChangesRequested && d.Artifact != "" && d.Version > 0 {
		version, err := store.SupersedingDesignApproval(ctx, tx, issue, d.Artifact, step, d.Version, d.Mark)
		if err != nil {
			return nil, err
		}
		if version > 0 {
			return &Supersession{By: &Approval{Version: version}}, nil
		}
	}
	d.Step = step
	return SupersedingApproval(gateOf(gates, step), true, d), nil
}

// gateOf is the gate gates holds for step, nil where it holds none: the gate SupersedingApproval asks
// of a decision on step's document.
func gateOf(gates map[record.DesignStep]record.DesignGate, step record.DesignStep) *record.DesignGate {
	gate, ok := gates[step]
	if !ok {
		return nil
	}
	return &gate
}
