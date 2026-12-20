package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// GithubCheckRun is the GitHub event of a check run.
const GithubCheckRun = "check_run"

// GithubCheckSuite is the GitHub event of a check suite.
const GithubCheckSuite = "check_suite"

// githubCIToken is the kind token of the GitHub lane's CI subjects,
// notifications.github.<owner>.<repo>.ci.…, which Dispatch's durable dispatch-ci reads.
const githubCIToken = "ci"

// GithubCIRepair is the token after githubCIToken on the subject Dispatch publishes its repair and
// backfill answers on (GithubCIRepairSubject): one subject for every reason, under the filter of
// Dispatch's durable, beside the GitHub events' notifications.github.<owner>.<repo>.ci.<event>.<action>.
const GithubCIRepair = "repair"

// GithubCIRepairSubject is the subject of every repair message of the repository owner/repo:
// notifications.github.<owner>.<repo>.ci.repair, each name made one subject token as the GitHub
// lane makes them (GithubRepositoryPrefix).
func GithubCIRepairSubject(owner, repo string) string {
	return GithubSubject(owner, repo, githubCIToken) + "." + GithubCIRepair
}

// dispatchCIEvents names the copy kinds Dispatch applies or parks until a handler is available.
var dispatchCIEvents = []string{GithubWorkflowJob, GithubWorkflowRun, GithubCheckRun, GithubCheckSuite, GithubStatusKind}

// DispatchCIFilterSubjects are the filter subjects of Dispatch's durable dispatch-ci on the
// notification stream (bus.DispatchCIDurableConfig): notifications.github.*.*.ci.<event>.> for each
// event of dispatchCIEvents, then every repository's repair subject (GithubCIRepairSubject). The CI
// intake refuses a message under none of them. Each call returns a fresh slice.
func DispatchCIFilterSubjects() []string {
	prefix := GithubTopicPrefix + "*.*." + githubCIToken + "."
	filters := make([]string, 0, len(dispatchCIEvents)+1)
	for _, event := range dispatchCIEvents {
		filters = append(filters, prefix+event+".>")
	}
	return append(filters, prefix+GithubCIRepair)
}

// CIRepairSource is the envelope source of every repair message (GithubCIRepairEnvelope).
const CIRepairSource = "dispatch-repair"

// The reasons of a repair message. Every one but RepairReplay is a read of GitHub, which the intake
// applies as a read answer: RepairOverdue, RepairUnresolved and RepairSuiteShort are the repair's own
// reads, RepairBodyOmitted the read of an object the lane carried as a marker, RepairReadFailed a read
// GitHub answered with no body, and RepairColdStart the backfill's. RepairReplay is no read: it is a
// message Dispatch parked, published again so a handler that holds messages can hold it.
const (
	RepairOverdue     = "overdue"
	RepairBodyOmitted = "body_omitted"
	RepairUnresolved  = "unresolved"
	RepairSuiteShort  = "suite_short"
	RepairReadFailed  = "read_failed"
	RepairColdStart   = "cold_start"
	RepairReplay      = "replay"
)

// The phases of a read: RepairPhaseToken where minting the installation's token failed, so GitHub
// was never asked for the object; RepairPhaseObject otherwise.
const (
	RepairPhaseObject = "object"
	RepairPhaseToken  = "token"
)

// The results a suite_runs listing's last message carries (CIRepair.ListingResult).
const (
	ListingChanged    = "changed"
	ListingNothingNew = "nothing_new"
	ListingFailed     = "failed"
)

// Cut is one string W1-D's marker repair shortened to fit the hub: its path relative to the body and
// its length in bytes before the cut.
type Cut struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}

// ReplayOf names the parked message a RepairReplay message stands for: its publish time, and its
// stream epoch (microseconds since the Unix epoch of the stream's created time) and sequence, which
// the rows the replay writes keep.
type ReplayOf struct {
	PublishedAt time.Time `json:"published_at"`
	StreamEpoch int64     `json:"stream_epoch"`
	StreamSeq   uint64    `json:"stream_seq"`
}

// RepairInput is what GithubCIRepairEnvelope builds one repair message from. Repo is owner/repo. For
// a read, Boundary and BoundaryEpoch are the stream's last sequence and epoch when the read began,
// ReadAt the read's time, Status GitHub's HTTP status (0 for a parked answer), and Body GitHub's
// answer, which the envelope leaves out for RepairReadFailed, TooLarge and RepairPhaseToken.
// Delivery and Cut are W1-D's marker repair's (Reason RepairBodyOmitted). ListingResult is set on a
// listing's last message alone (ListingLast). BackfillStartedAt is the backfill run's start, which
// names its RepairColdStart answers. A RepairReplay message carries only Kind, Repo, Delivery (the
// original X-GitHub-Delivery), ReplayOf and Body (the original delivery's body). OutputDigest is a
// check run answer's CheckRunOutputDigest of GitHub's whole output, taken before the publisher cut
// the body (its output.text), "" where unknown.
type RepairInput struct {
	Kind              string
	Repo              string
	ObjectID          int64
	ObjectName        string
	Attempt           int
	Need              string
	HeadSHA           string
	Reason            string
	Boundary          uint64
	BoundaryEpoch     int64
	ReadAt            time.Time
	Status            int
	Phase             string
	TooLarge          bool
	ListingLast       bool
	ListingResult     string
	Delivery          string
	Cut               []Cut
	ReplayOf          *ReplayOf
	BackfillStartedAt time.Time
	Body              json.RawMessage
	OutputDigest      string
	EventID           string
	TraceID           string
}

// CIRepair is a repair message's payload as DecodeCIRepair reads it: every member of every form.
// Body is GitHub's answer (or, for RepairReplay, the original delivery's body) as raw JSON, nil
// where the message carries none.
type CIRepair struct {
	Repair        bool            `json:"repair"`
	Kind          string          `json:"kind"`
	Repo          string          `json:"repo"`
	ObjectID      int64           `json:"object_id"`
	ObjectName    string          `json:"object_name"`
	Attempt       int             `json:"attempt"`
	Need          string          `json:"need"`
	HeadSHA       string          `json:"head_sha"`
	Reason        string          `json:"reason"`
	Boundary      uint64          `json:"boundary"`
	BoundaryEpoch int64           `json:"boundary_epoch"`
	ReadAt        time.Time       `json:"read_at"`
	Status        int             `json:"status"`
	Phase         string          `json:"phase"`
	TooLarge      bool            `json:"too_large"`
	ListingLast   bool            `json:"listing_last"`
	ListingResult string          `json:"listing_result"`
	Delivery      string          `json:"delivery"`
	Cut           []Cut           `json:"cut"`
	ReplayOf      *ReplayOf       `json:"replay_of"`
	Body          json.RawMessage `json:"body"`
	OutputDigest  string          `json:"output_digest"`
}

// IsRead reports whether the message is a read of GitHub, every reason but RepairReplay.
func (r CIRepair) IsRead() bool { return r.Reason != RepairReplay }

// repairRead is the payload of a read: the ordinary read's members, always present, with body where
// GitHub answered one that fits, listing_result on a listing's last message alone, and W1-D's
// delivery and cut on its marker repair alone.
type repairRead struct {
	Repair        bool            `json:"repair"`
	Kind          string          `json:"kind"`
	Repo          string          `json:"repo"`
	ObjectID      int64           `json:"object_id"`
	ObjectName    string          `json:"object_name"`
	Attempt       int             `json:"attempt"`
	Need          string          `json:"need"`
	HeadSHA       string          `json:"head_sha"`
	Reason        string          `json:"reason"`
	Boundary      uint64          `json:"boundary"`
	BoundaryEpoch int64           `json:"boundary_epoch"`
	ReadAt        time.Time       `json:"read_at"`
	Status        int             `json:"status"`
	Phase         string          `json:"phase"`
	TooLarge      bool            `json:"too_large"`
	ListingLast   bool            `json:"listing_last"`
	ListingResult string          `json:"listing_result,omitempty"`
	Delivery      string          `json:"delivery,omitempty"`
	Cut           []Cut           `json:"cut,omitempty"`
	Body          json.RawMessage `json:"body,omitempty"`
	OutputDigest  string          `json:"output_digest,omitempty"`
}

// repairReplay is the payload of a RepairReplay message: exactly these seven members.
type repairReplay struct {
	Repair   bool            `json:"repair"`
	Kind     string          `json:"kind"`
	Repo     string          `json:"repo"`
	Reason   string          `json:"reason"`
	Delivery string          `json:"delivery"`
	ReplayOf ReplayOf        `json:"replay_of"`
	Body     json.RawMessage `json:"body"`
}

// GithubCIRepairEnvelope is the CI-lane envelope of one repair message on the repository's repair
// subject, under its message id (RepairMessageID) as both source event id and dedupe key, so a
// publish sent again within the stream's duplicate window stores one copy.
func GithubCIRepairEnvelope(in RepairInput) Envelope {
	owner, repo, _ := strings.Cut(in.Repo, "/")
	id := RepairMessageID(in)
	var payload []byte
	var summary string
	if in.Reason == RepairReplay {
		replayOf := ReplayOf{}
		if in.ReplayOf != nil {
			replayOf = *in.ReplayOf
			replayOf.PublishedAt = replayOf.PublishedAt.UTC()
		}
		// A struct of strings, numbers and raw JSON encodes unless the raw JSON is invalid, which the
		// caller's body, a delivery's or GitHub's answer, never is.
		payload, _ = json.Marshal(repairReplay{
			Repair: true, Kind: in.Kind, Repo: in.Repo, Reason: in.Reason, Delivery: in.Delivery,
			ReplayOf: replayOf, Body: rawObject(in.Body),
		})
		summary = fmt.Sprintf("replay %s %s stream_seq %d", in.Kind, in.Repo, replayOf.StreamSeq)
	} else {
		read := repairRead{
			Repair: true, Kind: in.Kind, Repo: in.Repo, ObjectID: in.ObjectID, ObjectName: in.ObjectName,
			Attempt: in.Attempt, Need: in.Need, HeadSHA: in.HeadSHA, Reason: in.Reason, Boundary: in.Boundary,
			BoundaryEpoch: in.BoundaryEpoch, ReadAt: in.ReadAt.UTC(), Status: in.Status, Phase: in.Phase,
			TooLarge: in.TooLarge, ListingLast: in.ListingLast,
		}
		if in.ListingLast {
			read.ListingResult = in.ListingResult
		}
		if in.Reason == RepairBodyOmitted {
			read.Delivery, read.Cut = in.Delivery, in.Cut
		}
		if in.Reason != RepairReadFailed && !in.TooLarge && in.Phase != RepairPhaseToken {
			read.Body, read.OutputDigest = rawObject(in.Body), in.OutputDigest
		}
		payload, _ = json.Marshal(read)
		object := in.ObjectName
		if object == "" {
			object = fmt.Sprint(in.ObjectID)
		}
		summary = fmt.Sprintf("repair %s %s %s %s status %d", in.Kind, in.Repo, object, in.Reason, in.Status)
		if in.Attempt > 0 {
			summary += fmt.Sprintf(" attempt %d", in.Attempt)
		}
	}
	return Envelope{
		EventID:        in.EventID,
		Source:         CIRepairSource,
		SourceEventID:  id,
		Topic:          GithubCIRepairSubject(owner, repo),
		DedupeKey:      id,
		IssuedAt:       NowMillis(),
		PayloadSummary: OneLineSummary(summary),
		Payload:        string(payload),
		TraceID:        in.TraceID,
	}
}

// rawObject is body as the payload embeds it: nil (no member) where it holds nothing, so an empty
// answer is never written as an empty raw message, which encoding/json refuses.
func rawObject(body json.RawMessage) json.RawMessage {
	if len(body) == 0 {
		return nil
	}
	return body
}

// RepairMessageID is the message id of a repair message (D19). A read's is
// repair:<kind>:<owner/repo>:<object id>:<read_at in nanoseconds>, for a status
// repair:status:<owner/repo>:<sha>:<first 16 hex digits of the SHA-256 of the context>:<read_at in
// nanoseconds>, so a publish sent again keeps it and each read is new. The backfill's is
// backfill:<kind>:<owner/repo>:<object>:<first 16 hex digits of the SHA-256 of the answer>:<the run's
// start in nanoseconds>, its object the id, or for a status <sha>:<context digest>. A replay's is
// replay:<kind>:<stream_epoch>:<stream_seq>, the parked message's own pair.
func RepairMessageID(in RepairInput) string {
	object := fmt.Sprint(in.ObjectID)
	if in.Kind == GithubStatusKind {
		object = in.HeadSHA + ":" + digest16([]byte(in.ObjectName))
	}
	switch in.Reason {
	case RepairReplay:
		if in.ReplayOf == nil {
			return fmt.Sprintf("replay:%s:0:0", in.Kind)
		}
		return fmt.Sprintf("replay:%s:%d:%d", in.Kind, in.ReplayOf.StreamEpoch, in.ReplayOf.StreamSeq)
	case RepairColdStart:
		return fmt.Sprintf("backfill:%s:%s:%s:%s:%d", in.Kind, in.Repo, object, digest16(in.Body), in.BackfillStartedAt.UnixNano())
	default:
		return fmt.Sprintf("repair:%s:%s:%s:%d", in.Kind, in.Repo, object, in.ReadAt.UnixNano())
	}
}

// GithubStatusKind is the CI-lane kind of a commit status.
const GithubStatusKind = "status"

func digest16(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// CheckRunOutputDigest is the hex SHA-256 of a check run's whole output, output its output member as
// GitHub sends it: the JSON array of its title, summary, text and annotations_count, in that order,
// null members as "" and 0. It is "" where output is absent, null or no object, so an unknown output
// never equals a known one. A reader compares it to tell whether a run's output changed without
// reading GitHub; the record keeps only a cut title and summary (cievidence.CutOutput).
func CheckRunOutputDigest(output json.RawMessage) string {
	var o struct {
		Title            *string `json:"title"`
		Summary          *string `json:"summary"`
		Text             *string `json:"text"`
		AnnotationsCount *int64  `json:"annotations_count"`
	}
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &o) != nil {
		return ""
	}
	text := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	var count int64
	if o.AnnotationsCount != nil {
		count = *o.AnnotationsCount
	}
	canonical, err := json.Marshal([]any{text(o.Title), text(o.Summary), text(o.Text), count})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// errNotRepair refuses a payload that is no repair message.
var errNotRepair = errors.New("contracts: the payload is no CI-lane repair message")

// DecodeCIRepair reads a repair message's payload. It refuses one whose repair member is not true,
// that names no kind or repository, whose reason is none of the repair reasons, or a replay that
// names no delivery or parked message.
func DecodeCIRepair(payload []byte) (CIRepair, error) {
	var r CIRepair
	if err := json.Unmarshal(payload, &r); err != nil {
		return CIRepair{}, fmt.Errorf("%w: %w", errNotRepair, err)
	}
	if !r.Repair || r.Kind == "" || !strings.Contains(r.Repo, "/") {
		return CIRepair{}, fmt.Errorf("%w: repair %t, kind %q, repo %q", errNotRepair, r.Repair, r.Kind, r.Repo)
	}
	switch r.Reason {
	case RepairOverdue, RepairBodyOmitted, RepairUnresolved, RepairSuiteShort, RepairReadFailed, RepairColdStart:
	case RepairReplay:
		if r.Delivery == "" || r.ReplayOf == nil {
			return CIRepair{}, fmt.Errorf("%w: a replay names no delivery or parked message", errNotRepair)
		}
	default:
		return CIRepair{}, fmt.Errorf("%w: reason %q", errNotRepair, r.Reason)
	}
	if len(r.Body) > 0 && string(r.Body) == "null" {
		r.Body = nil
	}
	return r, nil
}
