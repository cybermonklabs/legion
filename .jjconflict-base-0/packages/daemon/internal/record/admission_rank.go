package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// RankSetting is how Dispatch compares the ranks of issues in a project.
type RankSetting string

const (
	PriorityFirst  RankSetting = "priority_first"
	BoardRankAlone RankSetting = "board_rank_alone"
)

// RankDecision is Dispatch's ordering of the line it was asked for, and its comparison of that
// line's first issue that waits for a slot with each holder.
type RankDecision struct {
	Project string      `json:"project"`
	Setting RankSetting `json:"rank_order"`
	Bands   []RankBand  `json:"bands"`
	// First is the first key of Waiting in the decision's line, "" where Waiting is empty.
	First        string       `json:"first"`
	Holders      []RankHolder `json:"holders"`
	ReadSet      RankReadSet  `json:"read_set"`
	Revisions    *RankReadSet `json:"rank_revisions,omitempty"`
	HiddenInputs bool         `json:"hidden_inputs"`
	ReadAt       time.Time    `json:"read_at"`
	RequestedAt  time.Time    `json:"requested_at"` // The daemon's clock at the start of the request.
	// Waiting is the keys the request named as waiting for a slot alone, sorted
	// (blockers.SlotWaiters). Dispatch's answer does not repeat it, so the daemon keeps it.
	Waiting []string `json:"waiting"`
}

// CoversHolders reports whether the decision lists each of the project's current holders once.
func (d RankDecision) CoversHolders(slots []Slot) bool {
	if len(d.Holders) != len(slots) {
		return false
	}
	remaining := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		remaining[slot.Issue] = struct{}{}
	}
	for _, holder := range d.Holders {
		if _, found := remaining[holder.Issue]; !found {
			return false
		}
		delete(remaining, holder.Issue)
	}
	return true
}

// CoversWaiting reports whether the decision was read for exactly waiting, the sorted keys of the
// line that wait for a slot alone now.
func (d RankDecision) CoversWaiting(waiting []string) bool {
	return slices.Equal(d.Waiting, waiting)
}

// CoversReturned reports whether the decision's bands rank line's returned keys, and no other,
// each band's in the order line holds them. line is the line as RankLine orders it, whose returned
// entries keep the line's own order within each band; Dispatch keeps the order an ask sends within
// each band, and First depends on it. The order across bands is Dispatch's on both sides.
func (d RankDecision) CoversReturned(line []LineEntry) bool {
	band, next := 0, 0
	for _, entry := range line {
		if entry.Part != PartReturned {
			continue
		}
		for band < len(d.Bands) && next == len(d.Bands[band].Returned) {
			band, next = band+1, 0
		}
		if band == len(d.Bands) || d.Bands[band].Returned[next] != entry.Issue.Key {
			return false
		}
		next++
	}
	for ; band < len(d.Bands); band, next = band+1, 0 {
		if next < len(d.Bands[band].Returned) {
			return false
		}
	}
	return true
}

// Deadline returns the request start time plus HiddenRankTTL for a decision
// with hidden inputs, or zero for a decision without hidden inputs.
func (d RankDecision) Deadline() time.Time {
	if !d.HiddenInputs {
		return time.Time{}
	}
	return d.RequestedAt.Add(HiddenRankTTL)
}

// Expired reports whether the decision has hidden inputs and at is at or past its deadline.
func (d RankDecision) Expired(at time.Time) bool {
	return d.HiddenInputs && !at.Before(d.Deadline())
}

// The band labels outside P0 to P3 (Priority.String) that a decision uses: BandNone is the band
// after P3 under priority first, and BandAll the one band under board rank alone.
const (
	BandAll  = "all"
	BandNone = "none"
)

// RankBand holds the two parts of a band in the decision.
type RankBand struct {
	Band     string   `json:"band"`
	Returned []string `json:"returned"`
	Starting []string `json:"starting"`
}

// RankHolder says whether the decision's First ranks above a holder.
type RankHolder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

// RankReadSet gives a value for each visible issue and project.
type RankReadSet struct {
	Issues   map[string]int64 `json:"issues"`
	Projects map[string]int64 `json:"projects"`
}

// RankState keeps the last decision even when the daemon can no longer use it.
type RankState struct {
	Decision *RankDecision `json:"decision"`
	Unread   *RankUnread   `json:"unread"`
}

// RankUnread says why the line has no current decision and when that wait began.
type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

// HiddenRankTTL limits how long a decision can stand if the daemon cannot see all its inputs.
const HiddenRankTTL = 60 * time.Second

// The reasons the daemon itself gives a line for a fresh read being due (RankUnread.Reason,
// LineFacts.RankReason). A refusal of Dispatch's carries words of its own.
const (
	// RankReasonBoot is the unread state the boot writes: the decision read before it is due a
	// fresh read, and orders the line and starts the issues it ranks until then.
	RankReasonBoot = "The daemon started and has read no decision since."
	// RankReasonExpired is a decision with hidden inputs at or past its deadline (RankDecision.Expired).
	RankReasonExpired = "The delivery rank decision expired because it depends on hidden inputs."
	// RankReasonLineChanged is a stored decision that does not rank every entry of the line it is
	// applied to (RankLine).
	RankReasonLineChanged = "The line changed since Dispatch read its delivery rank decision."
	// RankReasonNoDecision is a line judged with neither a decision nor an unread state stored.
	RankReasonNoDecision = "No delivery rank decision has been read since the daemon started."
	// RankReasonNoRoute is the unread state of a read Dispatch answered with no delivery-rank route
	// (dispatch.ErrNoDeliveryRankRoute): it runs a release before the reader release. It is the one
	// unread state whose line still moves, in the order before that release (LineBeforeRank,
	// blockers.JudgeLine).
	RankReasonNoRoute = "Dispatch has no delivery-rank route: it runs a release before the reader release"
)

// RankState reads the last decision and unread state. An absent row has neither.
func (s *Postgres) RankState(ctx context.Context, tx pgx.Tx, project string) (RankState, error) {
	var state RankState
	err := tx.QueryRow(ctx, `select decision, unread from admission_rank where project = $1`, project).
		Scan(&state.Decision, &state.Unread)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RankState{}, fmt.Errorf("read the admission rank of %s: %w", project, err)
	}
	return state, nil
}

// PutRankState replaces the rank state of project in the caller's transaction.
func (s *Postgres) PutRankState(ctx context.Context, tx pgx.Tx, project string, state RankState) error {
	tag, err := tx.Exec(ctx, `insert into admission_rank (project, decision, unread) values ($1, $2, $3)
		on conflict (project) do update set decision = excluded.decision, unread = excluded.unread, updated_at = now()`,
		project, state.Decision, state.Unread)
	if err != nil {
		return fmt.Errorf("write the admission rank of %s: %w", project, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// AdmissionRank reports the stored decision and, where a fresh read is due, why: the decision still
// orders the line and starts the issues it ranks until then (LineFacts.RankRanked).
type AdmissionRank struct {
	Setting RankSetting `json:"setting,omitempty"`
	Order   []string    `json:"order"`
	ReadAt  *time.Time  `json:"readAt"`
	Unread  *RankUnread `json:"unread"`
}

// MarshalJSON keeps the order an array and a zero read time null, even for a zero value.
func (r AdmissionRank) MarshalJSON() ([]byte, error) {
	type wire AdmissionRank
	if r.Order == nil {
		r.Order = []string{}
	}
	if r.ReadAt != nil && r.ReadAt.IsZero() {
		r.ReadAt = nil
	}
	return json.Marshal(wire(r))
}

// RankLine orders line by decision: each entry the decision ranks, in the part it ranks it in,
// comes first, in the decision's order, and the rest follow, unranked, in line's own order. ranked
// is how many come first. A key the decision ranks that line no longer holds, one admission
// started or one that left the line, is passed over, which leaves the order of those that remain
// as Dispatch gave it. Returned entries keep line's own order within each band; starting entries
// take Dispatch's. ok is false for a line that holds a key twice, or a decision that can order no
// line: one of no setting the daemon knows, with bands out of order or repeated, or naming a key
// twice. It leaves line unchanged.
func RankLine(line []LineEntry, decision RankDecision) (ordered []LineEntry, ranked int, ok bool) {
	labels := [...]string{P0.String(), P1.String(), P2.String(), P3.String(), BandNone}
	switch decision.Setting {
	case PriorityFirst:
	case BoardRankAlone:
		// Dispatch emits only nonempty bands, so an empty line needs no band.
		if len(decision.Bands) > 1 || len(decision.Bands) == 1 && decision.Bands[0].Band != BandAll {
			return nil, 0, false
		}
	default:
		return nil, 0, false
	}
	at := make(map[string]int, len(line))
	for i, entry := range line {
		if _, twice := at[entry.Issue.Key]; twice {
			return nil, 0, false
		}
		at[entry.Issue.Key] = i
	}
	// band is the decision's band of each entry it ranks, -1 for one it does not, and starting
	// holds each band's starting entries in the decision's order.
	band := make([]int, len(line))
	for i := range band {
		band[i] = -1
	}
	starting := make([][]int, len(decision.Bands))
	priorities := make([]Priority, len(decision.Bands))
	named := make(map[string]struct{}, len(line))
	nextLabel := 0
	for b, rankBand := range decision.Bands {
		if decision.Setting == PriorityFirst {
			for nextLabel < len(labels) && labels[nextLabel] != rankBand.Band {
				nextLabel++
			}
			if nextLabel == len(labels) {
				return nil, 0, false
			}
			if rankBand.Band != BandNone {
				priorities[b] = P0 + Priority(nextLabel)
			}
			nextLabel++
		}
		for _, part := range [...]struct {
			keys []string
			part LinePart
		}{{rankBand.Returned, PartReturned}, {rankBand.Starting, PartStarting}} {
			for _, key := range part.keys {
				if _, twice := named[key]; twice {
					return nil, 0, false
				}
				named[key] = struct{}{}
				if i, held := at[key]; held && line[i].Part == part.part {
					band[i] = b
					if part.part == PartStarting {
						starting[b] = append(starting[b], i)
					}
				}
			}
		}
	}
	ordered = make([]LineEntry, 0, len(line))
	for b, rankBand := range decision.Bands {
		place := 0
		for i, entry := range line {
			if band[i] == b && entry.Part == PartReturned {
				place++
				entry.Band, entry.Priority, entry.PartPlace = rankBand.Band, priorities[b], place
				ordered = append(ordered, entry)
			}
		}
		for place, i := range starting[b] {
			entry := line[i]
			entry.Band, entry.Priority, entry.PartPlace = rankBand.Band, priorities[b], place+1
			ordered = append(ordered, entry)
		}
	}
	ranked = len(ordered)
	for i, entry := range line {
		if band[i] < 0 {
			ordered = append(ordered, entry)
		}
	}
	return ordered, ranked, true
}
