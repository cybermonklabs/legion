package record

import (
	"encoding/json"
	"time"
)

// Assignment is what one unit ran one experiment under: the arm drawn for it, the mode in force
// when it was drawn and the instant, and how the issue drawn is done where the arm says so (Plan),
// recorded once for that unit and never changed
// (Store.PutAssignments). It is the declared experiments' record, and the only one: the four
// issues.memory_* columns the single hard-coded experiment was kept in are written by nothing
// from this release on, are read by nothing this release's daemon runs but the back-fill of
// 20261111045636_experiment_assignments, and by the copy by hand an operator runs on a roll
// forward (docs/kubernetes.md), and Issue carries none of them. A project declares as many
// experiments as it likes (config.Project.ExperimentsDeclared), so each answer is a row named by
// its experiment rather than a column named after it.
//
// The unit the row belongs to is the issue it is keyed by, read as that issue's tree where Unit is
// `tree` — the key is then the tree's root — and as that issue alone where Unit is `issue`.
type Assignment struct {
	// Experiment is the name the project declares the experiment under (config.Experiment.Name).
	Experiment string
	// Unit is what the draw covered, a config.ExperimentUnit word: `tree` or `issue`. It is taken
	// as a string because internal/config imports this package itself (the design gate's steps are
	// record.DesignStep), so an import of config here would close a cycle.
	Unit string
	// Variant is the arm drawn (config.Variant.Name), "" for no variant: an experiment at mode
	// off, which gives every new unit no arm, and the answer a hand-over settles a child at for
	// an experiment the tree it left held no row for.
	Variant string
	// Mode is the experiment's mode when the draw was made (a config.ExperimentMode word), "" where
	// a hand-over settled the row and the old tree held none, so no draw was ever made under any
	// mode.
	Mode string
	// DrawnAt is when the draw was made, nil where a hand-over settled the row with no draw.
	DrawnAt *time.Time
	// Carried marks a row a hand-over wrote rather than a draw: the answer this unit took from the
	// tree it left, whether that answer was an arm or no arm at all (Store.CarryAssignments).
	Carried bool
	// Plan is how the issue drawn is done, a config.PlanGroup word taken as a string for the
	// reason Unit is: `owner` or `default`, the `plan` of the arm drawn, and "" where the arm
	// names none, the draw was made under mode off, a hand-over wrote the row, or the row was
	// drawn before the column existed. The loader refuses `owner-alone`, so no draw writes it. An
	// issue keeps it for its whole life, whatever the project's file says later
	// (internal/experiment's GroupOf reads it).
	Plan string
}

// DeclaredExperiment is one experiment a hand-over settles a child at: the name the project
// declares it under and the unit it covers, which together are the whole of what the settling
// write records (Store.CarryAssignments). A settled row carries no arm, no mode and no instant
// by construction, so there is no field here to pass one in.
type DeclaredExperiment struct {
	Experiment string
	Unit       string
}

// RepoNote is what the daemon last said on a Dispatch issue about its repository: the resolved
// repository the issue showed then ("" for none) and the note posted, so an event that resolves the
// same way posts nothing again.
type RepoNote struct {
	Issue        string
	ResolvedRepo string
	Note         string
	PostedAt     time.Time
}

// Slot is an active admission slot.
type Slot struct {
	Issue      string
	Index      int
	AdmittedAt time.Time
	// WaitsSince is when the holder began to wait on another issue while it keeps the slot
	// (blockers.KeptWaits), and nil while it waits on none or where the record holds no such
	// time. The admission pass writes it when the holder's waits go from none to some and clears
	// it when they end (Store.MarkSlotWait), on a row of slot_waits that goes with the slot's.
	// PutSlot never writes it.
	WaitsSince *time.Time
}

// OutboxRow is one effect that has not yet been completed. A claimed row carries a non-empty
// lease token and its expiry; callers must present that exact token to finish or retry it.
type OutboxRow struct {
	ID   int64
	Kind OutboxKind
	// Issue is the issue the effect belongs to. A project-level row carries the bare project key
	// instead — the deployment's gated-steps publish, which belongs to no issue, and a project
	// pause's stop of a claim of another project's issue (SuperviseRequest.Issue) — and the same
	// split_part(issue, '-', 1) that scopes an issue's row to its own daemon answers that key
	// itself, since a project key holds no hyphen.
	Issue      string
	Payload    json.RawMessage
	Attempts   int
	NextAt     time.Time
	LastError  string
	CreatedAt  time.Time
	LeaseToken string
	LeaseUntil *time.Time
	// HeldByPause is the id of the project pause that held the row, and 0 for a row no pause
	// held. The resume writes it, in its own transaction, on every row the pause it ends holds
	// (Postgres.MarkPauseHeldRows), whatever the row's kind or due time, and nothing else writes it:
	// a row that runs after the resume carries it, so the wake the row takes of a released role
	// is that pause's held wake (internal/daemon's wakeForDelivery, store.Store.TakePodWake).
	HeldByPause int64
	// AwaitsPodSince is the row's awaits_pod_since: where the row's last try ended in a wait for
	// the issue's pod, the moment the first try of that wait ended, and nil otherwise
	// (Postgres.RetryOutbox writes it, pods.StartWaitsForPodSQL reads it).
	AwaitsPodSince *time.Time
	// StateSeq, StateAt and StateTx are a state row's sequence, time and transaction (LaneState),
	// which the row takes when the transaction that inserted it commits (the commit trigger of
	// migration 20261126163320_state_events): the project's next sequence, the time every state
	// row of that transaction shares, and that transaction's id. They are zero on a row of any
	// other kind, and on a state row read inside the transaction that inserted it.
	StateSeq int64
	StateAt  time.Time
	StateTx  int64
}

// StatePublication is a project's counter of its state events (state_publication, migration
// 20261126163320_state_events): Seq, the sequence of the newest state row the project's daemon
// committed, and StateID, the id of the store those events are counted in. The commit trigger
// makes StateID once, at the project's first state row, and nothing changes it after; a reader
// applies only the messages that carry its starting point's id (api.DaemonInfo.StateID). Seq is 0
// and StateID empty while the project has no state row.
type StatePublication struct {
	Seq     int64
	StateID string
}

// Handover is a root linger's pending move of one child to an independent tree. It persists from
// the decision until the daemon-authored Dispatch event consumes or rejects it.
type Handover struct {
	Issue      string
	Tree       string
	Generation uint64
	Cancelled  bool
}

// HandOverHolds says whether a hand-over's status write (HandOverStatusRow, write) still holds its
// fence over the records read in one transaction: the child issue still in the tree its hand-over
// record names, that record (handover) uncancelled and of the tree and linger the write names, and
// the tree's root lingering at that generation. A record the read found none of (nil) holds
// nothing. The daemon's executor reads it before the write; intake enforces the durable fence
// again when the write's event arrives.
func HandOverHolds(issue, root *Issue, handover *Handover, write StatusWrite) bool {
	return issue != nil && handover != nil && !handover.Cancelled && root != nil && issue.Tree == handover.Tree &&
		handover.Tree == write.HandOverTree && handover.Generation == write.HandOverLinger && root.LingersAt(handover.Generation)
}

// ReleaseRetry is the bounded wait for a released todo child whose parent event has not reached the
// daemon yet. A changed Dispatch sequence begins a fresh bounded attempt.
type ReleaseRetry struct {
	Issue     string
	Sequence  int64
	Attempts  int
	NextAt    time.Time
	Exhausted bool
}

// HandedOverRoot is a root a hand-over created: the generation at which the child became a root of
// its own, carrying its phase, phase rows and pull request, and whether its old root's gate came
// with them.
type HandedOverRoot struct {
	Issue       string
	Generation  uint64
	GateCarried bool
}

// DispatchIssueRow is one row of the daemon's copy of Dispatch's issues: what the readings of
// Dispatch said about an issue of the project, whether or not the daemon records the issue itself.
// Each of its five values, Status, Parent, Blockers, Labels and Rank, is the one shown by the
// reading of the highest sequence that carried it, the first such reading where two share that
// sequence, and keeps that reading's sequence beside it in the table (PutDispatchIssue); Seq is
// the highest sequence of any reading the row took. Blockers are the keys the issue waits on, in
// Dispatch's own order, Parent the key of its Dispatch parent ("" for none), Labels its labels and
// Rank its board rank. A value no reading has written holds its column's default: "", no parent,
// or no keys or labels. ClaimedBy is who Dispatch showed holding the issue's claim, `<kind>:<id>`
// ("" for nobody), and ClaimSeq the sequence of the reading that showed it, 0 when none has. The
// claim is kept apart from the row, with a fence of its own, since a claim event says nothing of
// the issue's values and may arrive before the issue's first reading (PutDispatchClaim).
type DispatchIssueRow struct {
	Key       string
	Project   string
	Status    string
	Blockers  []string
	Seq       int64
	ClaimedBy string
	ClaimSeq  int64
	Parent    string
	Labels    []string
	Rank      string
}

// Carried is one value a reading of Dispatch carries; its zero value is a value the reading does
// not carry, which the write leaves as the copy holds it.
type Carried[T any] struct {
	Value   T
	Carried bool
}

// Carry is value, carried.
func Carry[T any](value T) Carried[T] { return Carried[T]{Value: value, Carried: true} }

// DispatchReading is one reading of a Dispatch issue at Seq, the sequence Dispatch had run to when
// it was read: the values it carries, and the claim it showed (ClaimSeq above zero). Applied says
// the reading is an issue fact the daemon applies through its handlers — an issue event, or a view
// intake let through — rather than a reading that decides nothing: a listing, the periodic turn's
// re-read, or the release's read of the children it adopts.
type DispatchReading struct {
	Key, Project string
	Seq          int64
	Status       Carried[string]
	Parent       Carried[string] // Value "" is Dispatch showing no parent
	Blockers     Carried[[]string]
	Labels       Carried[[]string]
	Rank         Carried[string]
	ClaimedBy    string
	ClaimSeq     int64
	Applied      bool
}
