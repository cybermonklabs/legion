package texts

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// This file holds the records of the notices of an issue's pod and its disk: the volume that a
// sweep left near full, and the pod that the daemon kept or took for its workspace. Each is one
// record.Notice on the wire, as every notice to an architect is, so the rules of records_notice.go
// hold here too.

// VolumeNearFullRecord is the notice that a sweep of the issue pod's volume left that volume above
// its low mark, or that the pod's cache trimmer switched itself off (workflow's volumeNearFull):
// the sweep as the pod's launcher reported it, with the pod it was of (VolumeSweep). Its readers'
// prompt says how to read the sweep's fields.
// Its builder is workflow's VolumeNearFullNotice.
type VolumeNearFullRecord struct {
	NoticeHead
	Volume *VolumeSweep `json:"volume,omitempty"`
}

// VolumeSweep is one sweep of an issue pod's volume as the cache trimmer in the pod's launcher
// reported it (record.VolumeNearFull is this type): the pod; the trimmer's identifier, its
// episode and what raised the episode; the bytes used and free at the sweep's last reading and the
// bytes the sweep freed (negative where the used bytes grew while it ran); why the sweep stopped,
// in the trimmer's own words; the /proc reads the kernel refused; the sizes of the size walk
// (VolumeSize) with the time they were measured, whether a cut ended the walk early and the
// targets it did not measure (VolumeMissing); the faults the trimmer recovered from; and whether
// the trimmer switched itself off. Each Omitted count is how many entries the launcher's bound
// left out of a list. The keys are the shape an earlier release kept in its outbox rows. SizesAt is
// left out where it is zero, since then no walk measured the sizes, as in the report of a trimmer
// that switched itself off: a row an earlier release queued, which writes the zero time, reads back as
// zero all the same.
type VolumeSweep struct {
	PodUID              string          `json:"podUid"`
	Trimmer             string          `json:"trimmer"`
	Episode             int             `json:"episode"`
	RaisedBy            string          `json:"raisedBy"`
	UsedBytes           int64           `json:"usedBytes"`
	FreeBytes           int64           `json:"freeBytes"`
	FreedBytes          int64           `json:"freedBytes"`
	StopReason          string          `json:"stopReason"`
	RefusedReads        []string        `json:"refusedReads,omitempty"`
	RefusedReadsOmitted int             `json:"refusedReadsOmitted,omitempty"`
	Sizes               []VolumeSize    `json:"sizes"`
	SizesOmitted        int             `json:"sizesOmitted,omitempty"`
	SizesAt             time.Time       `json:"sizesAt,omitzero"`
	SizesPartial        bool            `json:"sizesPartial,omitempty"`
	SizesMissing        []VolumeMissing `json:"sizesMissing,omitempty"`
	SizesMissingOmitted int             `json:"sizesMissingOmitted,omitempty"`
	Faults              []string        `json:"faults,omitempty"`
	FaultsOmitted       int             `json:"faultsOmitted,omitempty"`
	SwitchedOff         bool            `json:"switchedOff,omitempty"`
}

// MarshalJSON keeps sizes an array on the wire, empty rather than null, as UpdateRound keeps
// waiting one: the plugin's strict reader refuses a null.
func (v VolumeSweep) MarshalJSON() ([]byte, error) {
	type wire VolumeSweep
	out := wire(v)
	if out.Sizes == nil {
		out.Sizes = []VolumeSize{}
	}
	return json.Marshal(out)
}

// VolumeSize is one target of the trimmer's size walk (record.VolumeSize is this type): its path,
// the bytes of the regular files at or under it, and of those the bytes more than an hour old and
// more than a day old. Refused names the first read under the path that the walk did not make, and
// Refusals counts such reads: a size that carries them is a lower bound.
type VolumeSize struct {
	Path          string `json:"path"`
	Bytes         int64  `json:"bytes"`
	BytesOverHour int64  `json:"bytesOverHour"`
	BytesOverDay  int64  `json:"bytesOverDay"`
	Refused       string `json:"refused,omitempty"`
	Refusals      int    `json:"refusals,omitempty"`
}

// VolumeMissing is one target the size walk measured none of, or a part of the volume it did not
// list in full (record.VolumeMissing is this type), with the kernel's answer where a read was
// refused.
type VolumeMissing struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

// ClaimState is one claim of an issue that a notice of its pod names: its role and its state.
type ClaimState struct {
	Role  claim.Role `json:"role"`
	State string     `json:"state"`
}

// WorkFound is what a read of an issue's workspace found that no branch or tag on origin holds,
// as a notice of its pod names it: whether the working copy holds a change (Changed) with the
// commit it sits on (Head), the count of the commits on a working copy or a bookmark that origin
// does not hold (Commits) and their ids (CommitIDs), the first ones the read names, with the count
// of the others where the read named fewer than the count (MoreCommitIDs). A read that failed
// names none of them and gives its error (ReadError, the far side's text, bounded and quoted).
type WorkFound struct {
	Changed       bool     `json:"changed,omitempty"`
	Head          string   `json:"head,omitempty"`
	Commits       int      `json:"commits,omitempty"`
	CommitIDs     []string `json:"commit_ids,omitempty"`
	MoreCommitIDs int      `json:"more_commit_ids,omitempty"`
	ReadError     string   `json:"read_error,omitempty"`
}

// WorkspaceKeptRecord is the notice that the daemon keeps an issue's pod for its disk, because a
// read of its workspace found work that no branch or tag on origin holds, or could not be made
// (the daemon's keptNotice, roundKeptNotice): what made the read (Keep, a Keep word), the pod, the
// drift the update round was opened for (Drift, absent where the daemon recorded none), what the
// read found (WorkFound), and the state of each claim of the issue (Claims, absent where the
// daemon holds none). It goes to the issue's architect, or to the project's controller where that
// architect will not hold its role again (the daemon's tellControllerOfKeptPod). What ends the
// keep and how the work is pushed are the readers' prompts'.
type WorkspaceKeptRecord struct {
	NoticeHead
	Keep  string `json:"keep"`
	Pod   string `json:"pod,omitempty"`
	Drift string `json:"drift,omitempty"`
	WorkFound
	Claims []ClaimState `json:"claims,omitempty"`
}

// The words of what made the read that kept a pod (WorkspaceKeptRecord.Keep): the pod's launcher,
// since no role process runs in the pod, or an update round, before its replacement.
const (
	KeepLauncher = "launcher"
	KeepRound    = "round"
)

// WorkspaceTakenRecord is the notice that a replacement of an issue's pod took a disk that may
// hold work no branch or tag on origin holds (the daemon's workspaceTakenNotice,
// launchTakenNotice): what made it (TakenBy, a Taken word), the pod, and what the read before it
// found (WorkFound). An update round's replacement names the round and its drift, whether that
// drift breaks the pod (BreaksPod), whether the disk is a kept volume that is still there
// (VolumeKept), and each role that had not answered the round and whose process did not run in the
// pod (NotAnswered). A launch's names the agent whose launch made it (Agent, the slot its claim
// token ends in, which is its role's name for the role's own claim) and why (Why), and, for an act
// that took the issue's kept volume, the Sandbox it deleted (Sandbox) and whether the pod went with
// it (WithPod); the pod is then the last pod known to have used the volume. Repo is the repository
// whose branches and tags the read checked, where it is not the issue's origin now or the daemon
// cannot tell: the repository the round's pod was built from, where the issue's record has moved
// to another (MovedTo, or MovedToUnread where the record could not be read), with the path of its
// workspace on a kept volume (OldWorkspace); and a launch's pod repository. A round's replacement
// that went on, where the read found no path of the pod that could read the workspace, by a
// person's recorded confirmation of the pod's release names that confirmation (Confirmed): its
// id, who confirmed, when, and the Dispatch reference of their answer. It goes to the issue's
// architect, or to the project's controller where that architect will not hold its role again.
// Where the work is and how a role keeps it are the readers' prompts'.
type WorkspaceTakenRecord struct {
	NoticeHead
	TakenBy     string       `json:"taken_by"`
	Pod         string       `json:"pod,omitempty"`
	Round       string       `json:"round,omitempty"`
	Drift       string       `json:"drift,omitempty"`
	BreaksPod   bool         `json:"breaks_pod,omitempty"`
	VolumeKept  bool         `json:"volume_kept,omitempty"`
	NotAnswered []ClaimState `json:"not_answered,omitempty"`
	Agent       claim.Agent  `json:"agent,omitempty"`
	Why         string       `json:"why,omitempty"`
	Sandbox     string       `json:"sandbox,omitempty"`
	WithPod     bool         `json:"with_pod,omitempty"`
	WorkFound
	Repo          string                  `json:"repo,omitempty"`
	MovedTo       string                  `json:"moved_to,omitempty"`
	MovedToUnread bool                    `json:"moved_to_unread,omitempty"`
	OldWorkspace  string                  `json:"old_workspace,omitempty"`
	Confirmed     *PodReleaseConfirmation `json:"confirmed,omitempty"`
}

// The words of what replaced a pod (WorkspaceTakenRecord.TakenBy): an update round, or a launch
// on its own account.
const (
	TakenByRound  = "round"
	TakenByLaunch = "launch"
)

// PodReleaseConfirmation is the recorded person's confirmation that a pod may be taken.
type PodReleaseConfirmation struct {
	ID          int64     `json:"id"`
	ConfirmedBy string    `json:"confirmed_by"`
	Source      string    `json:"source"`
	At          time.Time `json:"at"`
}

// WorkspaceNoReaderRecord names the failed readers and the work a previous read found. Operation
// is the store's pod-release act (idle_release, left_pod_close or update_round), and Case is one
// of the NoReader words. Recovery steps belong to the architect's and controller's prompts.
type WorkspaceNoReaderRecord struct {
	NoticeHead
	Pod          string       `json:"pod,omitempty"`
	Operation    string       `json:"operation,omitempty"`
	ShimRefused  bool         `json:"shim_refused,omitempty"`
	Evidence     []string     `json:"evidence,omitempty"`
	KeptHead     string       `json:"kept_head,omitempty"`
	KeptCommits  int          `json:"kept_commits,omitempty"`
	KeptChanged  bool         `json:"kept_changed,omitempty"`
	Case         string       `json:"case,omitempty"`
	Round        string       `json:"round,omitempty"`
	Drift        string       `json:"drift,omitempty"`
	PostPause    bool         `json:"post_pause,omitempty"`
	WaitingRoles []claim.Role `json:"waiting_roles,omitempty"`
}

const (
	NoReaderKeptWork    = "kept-work"
	NoReaderShimRefused = "shim-refused"
	NoReaderUnasked     = "unasked"
)
