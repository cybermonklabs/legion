package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Decision is a person's review of a design document as a sender holds it when it asks whether
// the review is still the person's word (SupersedingApproval): what the person did (Kind), on which
// step's document (Step), the document itself when the sender knows it (Artifact, "" when it does
// not), the version reviewed when the sender knows it (Version, 0 when it does not: a decision an
// earlier release kept, or a wait it answered), and where Dispatch recorded the review (Mark,
// empty where the sender holds no mark of it). A sender that holds only the review's Dispatch
// reference asks through RefSuperseded, which resolves the step from the reference once.
type Decision struct {
	Kind     record.DecisionKind
	Step     record.DesignStep
	Artifact string
	Version  int
	Mark     record.EventMark
}

// Approval is a person's approval the record holds of a design document
// (record.DesignApproval.ApprovedVersion), by the version approved, which is what a sender names of
// it.
type Approval struct {
	Version int
}

// Supersession is what SupersedingApproval answers for a person's decision that is no longer their
// word. By is the person's approval the record holds in its place, which a sender may name; it is
// nil where the record holds no approval of the document the decision was of. Only a person's
// approval replaces a changes request, so By is always set for one.
type Supersession struct {
	By *Approval
}

// SupersedingApproval is the one place that decides whether a person's recorded decision on a
// design document, a changes request or an approval, is still their word, so a task or a notice
// may name it. It is asked of the record's approval of d.Step's document (approval, nil where the
// record holds none), the cache of Dispatch's approval (record.DesignApproval): the changes notice
// (tellChanges, and the daemon's delivery of it), the relay of a decision nobody in its tree hears
// (the daemon's parkDecision, Engine.refuseHandover), the resume of a root a person answered
// (resumeTask), the decisions kept for an architect's start or catch-up (KeptDecisionsTask) and the
// news of an approved version at each send (StepApprovalStands).
//
// It answers nil while the decision stands, and otherwise what took its place. A decision that is
// no changes request or approval stands, and so does one asked of no record, or of a record of
// another step: nothing in the record can be the person's later word.
//
// An approval stands while the record holds that version of that document approved (d.Artifact,
// or the document the record holds where the sender knows none; d.Version, or the version the
// record holds where the sender knows none); a later approval, or an approval of another document,
// replaced it. A newer draft or a changes request leaves an approval standing: the record moves
// its approved version only on a person's later approval.
//
// A changes request stands where the record holds no approval, or holds another document than the
// one reviewed. Otherwise the approval followed the review where it is of a later version than the
// one reviewed, or of that version marked after the review (record.EventMark.After, which orders
// two of Dispatch's marks by its sequences where both carry one and otherwise by its times). A
// review that names no version is asked at the version approved, so its mark decides.
func SupersedingApproval(approval *record.DesignApproval, d Decision) *Supersession {
	if d.Kind != record.DecisionDesignChangesRequested && d.Kind != record.DecisionDesignApproved {
		return nil
	}
	if approval == nil || approval.Step.OrSpec() != d.Step.OrSpec() {
		return nil
	}
	held := personApproval(*approval)
	if d.Kind == record.DecisionDesignApproved {
		artifact, version := d.Artifact, d.Version
		if artifact == "" {
			artifact = approval.ArtifactID
		}
		if version == 0 && held != nil {
			version = held.Version
		}
		if approval.ArtifactID == artifact && held != nil && held.Version == version {
			return nil
		}
		return &Supersession{By: held}
	}
	if held == nil || d.Artifact != "" && approval.ArtifactID != d.Artifact {
		return nil
	}
	version := d.Version
	if version == 0 {
		version = held.Version
	}
	if held.Version < version || held.Version == version && !approval.ApprovedMark.After(d.Mark) {
		return nil
	}
	return &Supersession{By: held}
}

// personApproval is the person's approval approval records, nil where it records none.
func personApproval(approval record.DesignApproval) *Approval {
	if approval.ApprovedVersion == nil {
		return nil
	}
	return &Approval{Version: *approval.ApprovedVersion}
}

// StepApprovalStands is the predicate's answer for an approval of version to of the document
// artifact on step, asked of the record's approval of step in approvals: whether it is still the
// word that stands on that version. The news of an approved version asks it of each item a send
// of its task tells (the daemon's itemStands); artifact "" is asked of whichever document the
// record holds.
func StepApprovalStands(approvals map[record.DesignStep]record.DesignApproval, step record.DesignStep, artifact string, to int) bool {
	d := Decision{Kind: record.DecisionDesignApproved, Step: step, Artifact: artifact, Version: to}
	return SupersedingApproval(approvalOfStep(approvals, step), d) == nil
}

// RefSuperseded is SupersedingApproval for a sender that holds only the review's Dispatch
// reference, ref on issue (record.ParkedDecision.Ref, record.Notice.Ref): the step whose document
// ref names (refStep) is resolved once here and set as d.Step, and SupersedingApproval is asked of
// the record's approval of that step in approvals, the approvals of issue. A reference that names
// no step's document (an ask's or a comment's) is asked of no record, and stands: nil.
func RefSuperseded(approvals map[record.DesignStep]record.DesignApproval, issue, ref string, d Decision) *Supersession {
	step, named := refStep(issue, ref)
	if !named {
		return nil
	}
	d.Step = step
	return SupersedingApproval(approvalOfStep(approvals, step), d)
}

// NoticeSuperseded is RefSuperseded of the decision of kind a queued notice carries on issue, a
// design decision's notice or the parked-decision relay of one read as the Notice it is: its
// reference, its version, Dispatch's mark of the review (record.Notice.Review) and the document
// reviewed (record.Notice.Artifact). Readers ask through it at the daemon's relay (parkDecision),
// delivery and publish, so each asks the same question of the same notice.
func NoticeSuperseded(approvals map[record.DesignStep]record.DesignApproval, issue string, notice record.Notice, kind record.DecisionKind) *Supersession {
	return RefSuperseded(approvals, issue, notice.Ref, Decision{Kind: kind, Artifact: notice.Artifact, Version: notice.Version, Mark: notice.Review})
}

// approvalOfStep is the record's approval approvals holds for step, nil where it holds none: the
// record SupersedingApproval asks of a decision on step's document.
func approvalOfStep(approvals map[record.DesignStep]record.DesignApproval, step record.DesignStep) *record.DesignApproval {
	approval, ok := approvals[step]
	if !ok {
		return nil
	}
	return &approval
}
