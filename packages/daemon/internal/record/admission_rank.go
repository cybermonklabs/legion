package record

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type RankSetting string

const (
	PriorityFirst  RankSetting = "priority_first"
	BoardRankAlone RankSetting = "board_rank_alone"
)

type CommittedOrder struct {
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys"`
}

type RankDecision struct {
	Project      string          `json:"project"`
	Setting      RankSetting     `json:"rank_order"`
	Committed    *CommittedOrder `json:"committed,omitempty"`
	Bands        []RankBand      `json:"bands"`
	First        string          `json:"first"`
	Holders      []RankHolder    `json:"holders"`
	ReadSet      RankReadSet     `json:"read_set"`
	Revisions    *RankReadSet    `json:"rank_revisions,omitempty"`
	HiddenInputs bool            `json:"hidden_inputs"`
	ReadAt       time.Time       `json:"read_at"`
	RequestedAt  time.Time       `json:"requested_at"`
	Waiting      []string        `json:"waiting"`
}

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

func (d RankDecision) CoversWaiting(waiting []string) bool {
	return slices.Equal(d.Waiting, waiting)
}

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

func (d RankDecision) Deadline() time.Time {
	if !d.HiddenInputs {
		return time.Time{}
	}
	return d.RequestedAt.Add(HiddenRankTTL)
}

func (d RankDecision) Expired(at time.Time) bool {
	return d.HiddenInputs && !at.Before(d.Deadline())
}

const (
	BandAll  = "all"
	BandNone = "none"
)

type RankBand struct {
	Band     string   `json:"band"`
	Returned []string `json:"returned"`
	Starting []string `json:"starting"`
}

type RankHolder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

type RankReadSet struct {
	Issues   map[string]int64 `json:"issues"`
	Projects map[string]int64 `json:"projects"`
}

type RankState struct {
	Decision *RankDecision `json:"decision"`
	Unread   *RankUnread   `json:"unread"`
}

type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

const HiddenRankTTL = 60 * time.Second

const (
	RankReasonBoot        = "The daemon started and has read no decision since."
	RankReasonExpired     = "The delivery rank decision expired because it depends on hidden inputs."
	RankReasonLineChanged = "The line changed since Dispatch read its delivery rank decision."
	RankReasonNoDecision  = "No delivery rank decision has been read since the daemon started."
	RankReasonNoRoute     = "Dispatch has no delivery-rank route: it runs a release before the reader release"
)

func (s *Postgres) RankState(ctx context.Context, tx pgx.Tx, project string) (RankState, error) {
	var state RankState
	err := tx.QueryRow(ctx, `select decision, unread from admission_rank where project = $1`, project).
		Scan(&state.Decision, &state.Unread)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RankState{}, fmt.Errorf("read the admission rank of %s: %w", project, err)
	}
	return state, nil
}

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

type AdmissionRank struct {
	Setting  RankSetting `json:"setting,omitempty"`
	Revision int64       `json:"revision,omitempty"`
	Order    []string    `json:"order"`
	ReadAt   *time.Time  `json:"readAt"`
	Unread   *RankUnread `json:"unread"`
}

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

// OrderLine puts returned work that has no ready task work first, then the rest of the line. Each part stands in the
// committed order. What the committed order does not place follows the placed entries of its part, in the line's own order.
func (d *RankDecision) OrderLine(line []LineEntry, waiting []string, slots []Slot) []LineEntry {
	places := make(map[string]int, len(d.Committed.Keys))
	for i, key := range d.Committed.Keys {
		places[key] = i + 1
	}
	place := func(key string) int {
		if at := places[key]; at != 0 {
			return at
		}
		return len(d.Committed.Keys) + 1
	}
	compare := func(a, b string) int {
		left, right := places[a], places[b]
		switch {
		case left == right:
			return cmp.Compare(a, b)
		case left == 0:
			return 1
		case right == 0:
			return -1
		default:
			return cmp.Compare(left, right)
		}
	}
	ordered := slices.Clone(line)
	slices.SortStableFunc(ordered, func(a, b LineEntry) int {
		left, right := a.Part == PartReturned && !a.ReadyTaskWork, b.Part == PartReturned && !b.ReadyTaskWork
		switch {
		case left && !right:
			return -1
		case right && !left:
			return 1
		default:
			return cmp.Compare(place(a.Issue.Key), place(b.Issue.Key))
		}
	})
	counts := map[LinePart]int{}
	d.First = ""
	for i := range ordered {
		entry := &ordered[i]
		counts[entry.Part]++
		entry.Band, entry.Priority, entry.PartPlace = BandAll, NoPriority, counts[entry.Part]
		if d.First == "" {
			if _, ok := slices.BinarySearch(waiting, entry.Issue.Key); ok {
				d.First = entry.Issue.Key
			}
		}
	}
	d.Holders = make([]RankHolder, len(slots))
	for i, slot := range slots {
		d.Holders[i] = RankHolder{Issue: slot.Issue, BelowFirst: d.First != "" && compare(d.First, slot.Issue) < 0}
	}
	return ordered
}

func RankLine(line []LineEntry, decision RankDecision) (ordered []LineEntry, ranked int, ok bool) {
	labels := [...]string{P0.String(), P1.String(), P2.String(), P3.String(), BandNone}
	switch decision.Setting {
	case PriorityFirst:
	case BoardRankAlone:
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
	band := make([]int, len(line))
	for i := range band {
		band[i] = -1
	}
	returned := make([][]int, len(decision.Bands))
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
					if part.part == PartReturned {
						returned[b] = append(returned[b], i)
					} else {
						starting[b] = append(starting[b], i)
					}
				}
			}
		}
	}
	ordered = make([]LineEntry, 0, len(line))
	for b, rankBand := range decision.Bands {
		for place, i := range returned[b] {
			entry := line[i]
			entry.Band, entry.Priority, entry.PartPlace = rankBand.Band, priorities[b], place+1
			ordered = append(ordered, entry)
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
