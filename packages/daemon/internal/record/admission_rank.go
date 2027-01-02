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

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

type RankSetting string

const (
	PriorityFirst  RankSetting = "priority_first"
	BoardRankAlone RankSetting = "board_rank_alone"
)

// KeyOrder is the issues of a project in the order in which they start, at a revision of Dispatch's committed order.
type KeyOrder struct {
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys"`
}

// RankDecision is the order in which the issues of a project start. Committed is the order that Dispatch committed. Ranks is
// the one that the ranks of the issues give, and NoOrder says why Dispatch could read no committed order beside them.
// NoNewer says why the daemon has read nothing newer, and since when: the order counts all the same.
type RankDecision struct {
	Project   string       `json:"project"`
	Setting   RankSetting  `json:"rank_order"`
	Committed *KeyOrder    `json:"committed,omitempty"`
	Ranks     *KeyOrder    `json:"ranks,omitempty"`
	NoOrder   string       `json:"no_order,omitempty"`
	NoNewer   *RankUnread  `json:"no_newer,omitempty"`
	Bands     []RankBand   `json:"bands,omitempty"`
	First     string       `json:"first"`
	Holders   []RankHolder `json:"holders"`
	ReadAt    time.Time    `json:"read_at"`
}

// RankBand is a part of the order that a daemon stored before it read the project's own order.
type RankBand struct {
	Returned []string `json:"returned"`
	Starting []string `json:"starting"`
}

// Keys lists the issues in the order that d gives them, nil where it gives none.
func (d *RankDecision) Keys() []string {
	switch {
	case d == nil:
		return nil
	case d.Committed != nil:
		return d.Committed.Keys
	case d.Ranks != nil:
		return d.Ranks.Keys
	}
	var keys []string
	for _, band := range d.Bands {
		keys = append(append(keys, band.Returned...), band.Starting...)
	}
	return keys
}

// Revision is the revision of Dispatch's committed order at which d was read, 0 where it names none.
func (d *RankDecision) Revision() int64 {
	switch {
	case d == nil:
		return 0
	case d.Committed != nil:
		return d.Committed.Revision
	case d.Ranks != nil:
		return d.Ranks.Revision
	}
	return 0
}

// StartOrder is the order that an answer of Dispatch gives the issues of a project, nil where the answer gives none: the
// committed order, or else the order of their ranks. An issue whose rank Dispatch did not read stands behind the nearest
// issue before it in the order in force that the new one has too, and first where there is none. Without a place in the
// order in force it has none in the new one.
func StartOrder(work issues.ProjectWork, inForce []string) []string {
	switch {
	case work.Unread == nil:
		return work.Keys
	case work.Ranks == nil:
		return nil
	}
	const unread, placed = 1, 2
	rank := make(map[string]int, len(work.Ranks.Order)+len(work.Ranks.Unread))
	for _, issue := range work.Ranks.Unread {
		rank[issue.Issue] = unread
	}
	for _, issue := range work.Ranks.Order {
		rank[issue.Issue] = placed
	}
	behind := make(map[string][]string)
	before := ""
	for _, key := range inForce {
		switch rank[key] {
		case unread:
			behind[before] = append(behind[before], key)
		case placed:
			before = key
		}
	}
	keys := append(make([]string, 0, len(rank)), behind[""]...)
	for _, issue := range work.Ranks.Order {
		keys = append(append(keys, issue.Issue), behind[issue.Issue]...)
	}
	return keys
}

type RankHolder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

// RankState is what the daemon knows of the order of its project. Unread says why Decision orders no line, and since when.
type RankState struct {
	Decision *RankDecision `json:"decision"`
	Unread   *RankUnread   `json:"unread"`
}

type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

const (
	RankReasonBoot       = "The daemon started and has read no order of its project since."
	RankReasonNoDecision = "The daemon has read no order of its project since it started."
	RankReasonNoRoute    = "Dispatch has no route for the order that the daemon reads: it runs an older release."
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
	NoOrder  string      `json:"noOrder,omitempty"`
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

func (d *RankDecision) OrderLine(line []LineEntry, waiting []string, slots []Slot) []LineEntry {
	keys := d.Keys()
	places := make(map[string]int, len(keys))
	for i, key := range keys {
		places[key] = i + 1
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
		case left && right:
			return 0
		case left:
			return -1
		case right:
			return 1
		default:
			return compare(a.Issue.Key, b.Issue.Key)
		}
	})
	counts := map[LinePart]int{}
	d.First = ""
	for i := range ordered {
		entry := &ordered[i]
		counts[entry.Part]++
		entry.PartPlace = counts[entry.Part]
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
