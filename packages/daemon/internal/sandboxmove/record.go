// Package sandboxmove moves one Legion project's old Agent Sandbox pods onto actors.
//
// A project moves in two boots of the same daemon. Boot A still runs `runtime: kubernetes`: the
// operator's `legion project release --move` ends each issue pod's turns, stops its claims, waits
// until its launchers have sent each saved report, and fences the pod, which keeps its disk. Boot B
// runs `runtime: actors` with `move_from`: it finds the project's old Sandboxes, fences any that
// boot A did not, carries each issue's unpushed work out of its disk and pushes it to the issue's
// branch, confirms that the session store holds the controller's conversation, and deletes each
// old Sandbox and its disk only after the push or the rescue is recorded and each saved report on
// it has its answer. Nothing of an old disk is copied into an actor: each actor starts fresh, and
// its roles continue their conversations from the session store.
//
// Each old Sandbox has one Record, which the store keeps. A Record moves through the phases in
// order, and each phase is recorded before the next act, so a daemon that restarts in the middle
// of a move takes each Sandbox up again at its recorded phase, and every act repeats safely.
package sandboxmove

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Kind is the kind of an old Sandbox that moves.
type Kind string

const (
	KindIssue      Kind = "issue"
	KindController Kind = "controller"
	// KindCache and KindProbe are a repository cache's and an image probe's Sandboxes, which hold
	// no one's work; KindUnknown is any other Sandbox of the project.
	KindCache   Kind = "cache"
	KindProbe   Kind = "probe"
	KindUnknown Kind = "unknown"
)

// Phase is how far one old Sandbox's move has come.
type Phase string

const (
	// PhaseListed: the move found the Sandbox and recorded it; nothing has been done to it.
	PhaseListed Phase = "listed"
	// PhaseDrained: boot A ended the pod's turns, stopped its claims and saw its launchers report
	// no unsent report.
	PhaseDrained Phase = "drained"
	// PhaseFenced: the Sandbox is suspended and its pod is gone, so nothing of the old execution
	// runs or writes any more. FencedAt is the moment the move read the pod gone.
	PhaseFenced Phase = "fenced"
	// PhaseSaved: the issue's work is on GitHub (pushed or rescued, confirmed by a read of the
	// branch), or the controller's /legion is in the controller actor (confirmed by its digest).
	PhaseSaved Phase = "saved"
	// PhaseDeleted: the Sandbox and its disk are gone, as a read shows.
	PhaseDeleted Phase = "deleted"
)

var phaseOrder = map[Phase]int{PhaseListed: 0, PhaseDrained: 1, PhaseFenced: 2, PhaseSaved: 3, PhaseDeleted: 4}

// Before says whether p comes before q.
func (p Phase) Before(q Phase) bool { return phaseOrder[p] < phaseOrder[q] }

// Valid says whether p is a phase.
func (p Phase) Valid() bool {
	_, ok := phaseOrder[p]
	return ok
}

// Sandbox is one old Sandbox of the project, as the old cluster lists it.
type Sandbox struct {
	Name  string
	UID   string
	Kind  Kind
	Issue string // empty for the controller
	// PodUID is the UID of the Sandbox's pod when the list read it, empty when it had none.
	PodUID string
	// Claim is the persistent volume claim of the Sandbox's disk, mounted at /legion in its pod.
	Claim string
}

// Record is the durable record of one old Sandbox's move.
type Record struct {
	Project    string
	Sandbox    string
	SandboxUID string
	Kind       Kind
	Issue      string
	Claim      string
	PodUID     string
	Phase      Phase
	// FencedAt is when the move read the Sandbox's pod gone; zero before PhaseFenced.
	FencedAt time.Time
	// DrainedReports are the saved reports boot A saw the launchers send before the fence.
	DrainedReports []string `json:",omitempty"`
	// Work is what the move found of an issue's work and what it pushed.
	Work *Work `json:",omitempty"`
	// Conversation is the controller's conversation as the move found it in the session store.
	Conversation *Conversation `json:",omitempty"`
	// Reports are the saved reports on the disk, each with whether it has its final answer.
	Reports []Report `json:",omitempty"`
	// NewestWrite is the newest modification time of any file the copy read; after FencedAt it
	// is a write of the old execution after the move.
	NewestWrite time.Time
	NewestPath  string `json:",omitempty"`
	// Held says why the move keeps the Sandbox and its disk, empty while nothing holds it.
	Held      string `json:",omitempty"`
	DeletedAt time.Time
	UpdatedAt time.Time
}

// Outcome of an issue's work.
const (
	// OutcomePushed: GitHub held every commit of each working copy, or the move pushed them.
	OutcomePushed = "pushed"
	// OutcomeRescued: a working copy held edits no commit held, and the move committed and pushed them.
	OutcomeRescued = "rescued"
	// OutcomeNothing: the disk held no working copy of the issue.
	OutcomeNothing = "nothing"
	// OutcomeNoDisk: the Sandbox's disk went with its pod before the move, so no copy could be read.
	OutcomeNoDisk = "no-disk"
)

// Work is one issue's work as the move read it from the disk.
type Work struct {
	Outcome string
	Copies  []CopyWork
}

// CopyWork is one working copy of the issue: the issue's own, or a task's.
type CopyWork struct {
	Directory  string // under the disk, e.g. workspaces/acme/widgets/widgets-12
	Repository string // owner/name
	Branch     string // legion/<KEY> or legion/<KEY>.<part>
	// Base is the commit the working copy's worktree record names.
	Base string
	// Changed says the files held edits no commit held; the rescue commits them.
	Changed bool
	// Pushed is the commit the move pushed to Branch, empty when GitHub already held the work.
	Pushed string
	// Head is Branch's head on GitHub as the move read it back after the push, or before it when
	// nothing was pushed.
	Head string
}

// Conversation is the controller's recorded session and whether the session store holds it. The
// controller actor starts fresh and continues this conversation; nothing of the old disk is copied.
type Conversation struct {
	Session   string `json:",omitempty"`
	Confirmed bool
}

// Report is one saved report on the disk that has no final answer from Dispatch, or, with no
// Slot, a file under the roles' state homes that could not be read and may be one.
type Report struct {
	Slot     string `json:",omitempty"`
	Key      string
	Answered bool
}

// WriteAfterMove says whether the copy read a file the old execution changed after its fence.
func (r Record) WriteAfterMove() bool {
	return !r.FencedAt.IsZero() && r.NewestWrite.After(r.FencedAt)
}

// Check says what is wrong with r as a finished move, or nil. A deleted Sandbox needs its push,
// rescue or copy record, no write after the move and each saved report answered.
func (r Record) Check() error {
	var errs []error
	if r.Phase == PhaseDeleted {
		switch r.Kind {
		case KindIssue:
			if r.Work == nil || !slices.Contains([]string{OutcomePushed, OutcomeRescued, OutcomeNothing, OutcomeNoDisk}, r.Work.Outcome) {
				errs = append(errs, errors.New("deleted with no push or rescue record"))
			}
		case KindController:
			if r.Conversation == nil || !r.Conversation.Confirmed {
				errs = append(errs, errors.New("deleted with no confirmed conversation in the session store"))
			}
		}
		for _, report := range r.Reports {
			if !report.Answered {
				errs = append(errs, fmt.Errorf("deleted with the saved report %s/%s unanswered", report.Slot, report.Key))
			}
		}
	}
	if r.WriteAfterMove() {
		errs = append(errs, fmt.Errorf("the old execution wrote %s at %s, after its fence at %s", r.NewestPath,
			r.NewestWrite.UTC().Format(time.RFC3339Nano), r.FencedAt.UTC().Format(time.RFC3339Nano)))
	}
	return errors.Join(errs...)
}
