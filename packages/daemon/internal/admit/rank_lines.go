package admit

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// RankTakenLine is the line written where applyRankRead stores the delivery rank decision Dispatch
// answered as the project's current decision: the ask it answered, the moment the daemon took it,
// the decision as stored, which keeps the waiting and returned issues of the ask, and its deadline
// (rankTakenAttrs). With RankUnreadLine and RankStartLine it names each change of the rank state
// the daemon holds, so a replay of a recorded window can follow that state.
const RankTakenLine = "admission: a delivery rank decision was taken"

// RankUnreadLine is the line written at each write of the project's rank state unread
// (putRankUnread), and for each answer applyRankRead sets aside where the reason it gives already
// stands, so nothing is written, since every answer set aside has a line: the ask the line
// concerns, the moment of the write, the unread state as the record holds it, whether an answer
// was set aside and whether the state was written (rankUnreadAttrs).
const RankUnreadLine = "admission: the delivery rank is unread"

// RankStartLine is the line written once at the daemon's start, before its boot writes the rank
// unread (observeRank): the rank state the record held then, as an earlier daemon left it
// (rankStartAttrs).
const RankStartLine = "admission: the delivery rank state at the daemon's start"

// The states RankStartLine names: a stored decision and no unread state, an unread state stored
// (with or without the decision it keeps), and neither.
const (
	rankStartDecision = "decision"
	rankStartUnread   = "unread"
	rankStartNone     = "none"
)

// Every value below is written by the rule the note in workflow/decision_lines.go states for
// workflow's decision lines, which holds for a map as for a list: one that is present is never nil
// (orEmptyMap), so an empty map is {}.

// rankDecisionView is a stored decision (record.RankDecision) under the keys the record stores it
// by. Each list is written [] where the decision holds none, each band's lists among them, and each
// map of its read set {}; first is left out where no issue of the line waits for a slot alone, and
// a time where it is zero.
type rankDecisionView struct {
	Project      string              `json:"project"`
	Setting      record.RankSetting  `json:"rank_order"`
	Bands        []record.RankBand   `json:"bands"`
	First        string              `json:"first,omitempty"`
	Holders      []record.RankHolder `json:"holders"`
	ReadSet      record.RankReadSet  `json:"read_set"`
	HiddenInputs bool                `json:"hidden_inputs"`
	ReadAt       time.Time           `json:"read_at,omitzero"`
	RequestedAt  time.Time           `json:"requested_at,omitzero"`
	Waiting      []string            `json:"waiting"`
	Returned     []string            `json:"returned"`
}

// rankDecisionViewOf is d as rankDecisionView writes it. It copies the band list alone, to give
// each band its lists; every other list and map it shares with d, which no caller modifies.
func rankDecisionViewOf(d record.RankDecision) rankDecisionView {
	bands := make([]record.RankBand, len(d.Bands))
	for i, band := range d.Bands {
		bands[i] = record.RankBand{Band: band.Band, Returned: orEmpty(band.Returned), Starting: orEmpty(band.Starting)}
	}
	return rankDecisionView{Project: d.Project, Setting: d.Setting, Bands: bands, First: d.First, Holders: orEmpty(d.Holders),
		ReadSet:      record.RankReadSet{Issues: orEmptyMap(d.ReadSet.Issues), Projects: orEmptyMap(d.ReadSet.Projects)},
		HiddenInputs: d.HiddenInputs, ReadAt: d.ReadAt, RequestedAt: d.RequestedAt, Waiting: orEmpty(d.Waiting), Returned: orEmpty(d.Returned)}
}

// rankTakenAttrs is the attributes of RankTakenLine, in the line's order, for decision as stored,
// taken at takenAt for the ask askID: its deadline only where it has hidden inputs.
func rankTakenAttrs(project string, askID uint64, takenAt time.Time, decision record.RankDecision) []any {
	attrs := make([]any, 0, 5)
	attrs = append(attrs, slog.String("project", project), slog.Uint64("askId", askID), slog.Time("takenAt", takenAt),
		slog.Any("decision", rankDecisionViewOf(decision)))
	return deadlineAttrs(attrs, decision)
}

// rankUnreadAttrs is the attributes of RankUnreadLine, in the line's order, for unread, the state
// the write at at wrote, or the one that stood where it wrote nothing: askID, the ask the line
// concerns, only where one does (an ID is never 0, rankReads.serial), and the reason and the
// moment the wait began word for word as the record holds them.
func rankUnreadAttrs(project string, askID uint64, at time.Time, unread record.RankUnread, setAside, written bool) []any {
	attrs := make([]any, 0, 7)
	attrs = append(attrs, slog.String("project", project))
	if askID != 0 {
		attrs = append(attrs, slog.Uint64("askId", askID))
	}
	return append(attrs, slog.Time("at", at), slog.String("reason", unread.Reason), slog.Time("since", unread.Since),
		slog.Bool("setAside", setAside), slog.Bool("written", written))
}

// rankStartAttrs is the attributes of RankStartLine, in the line's order, for state, the rank
// state the record holds at the daemon's start, read at at: its decision and that decision's
// deadline only where it keeps one (the deadline only where it has hidden inputs), and its unread
// state, under the keys the record stores it by, only where one stands. The unread state's reason
// is free text that can hold a URL, and the production handler's options (redact.HandlerOptions)
// redact only a top-level string, so the line writes a copy of the state with each URL's
// credentials redacted in the reason (redact.URLCredentials).
func rankStartAttrs(project string, at time.Time, state record.RankState) []any {
	attrs := make([]any, 0, 6)
	attrs = append(attrs, slog.String("project", project), slog.Time("at", at), slog.String("state", rankStartStateOf(state)))
	if d := state.Decision; d != nil {
		attrs = append(attrs, slog.Any("decision", rankDecisionViewOf(*d)))
		attrs = deadlineAttrs(attrs, *d)
	}
	if u := state.Unread; u != nil {
		attrs = append(attrs, slog.Any("unread", record.RankUnread{Reason: redact.URLCredentials(u.Reason), Since: u.Since}))
	}
	return attrs
}

// rankStartStateOf is the state RankStartLine names for state.
func rankStartStateOf(state record.RankState) string {
	switch {
	case state.Unread != nil:
		return rankStartUnread
	case state.Decision != nil:
		return rankStartDecision
	default:
		return rankStartNone
	}
}

// deadlineAttrs appends decision's deadline, left out where it has none: a decision with no hidden
// inputs (record.RankDecision.Deadline).
func deadlineAttrs(attrs []any, decision record.RankDecision) []any {
	if deadline := decision.Deadline(); !deadline.IsZero() {
		attrs = append(attrs, slog.Time("deadline", deadline))
	}
	return attrs
}

// logRankOnCommit writes msg with attrs once ctx's transaction commits (afterCommit), so a rolled
// back transaction writes none of the rank's lines. attrs are taken before the call, so a write
// the transaction makes after it changes nothing the line names.
func (a *Admission) logRankOnCommit(ctx context.Context, msg string, attrs []any) {
	afterCommit(ctx, func() { a.log.Info(msg, attrs...) })
}

// orEmpty is s, or an empty list where s is nil, so a list a line names is written [] and never
// null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// orEmptyMap is m, or an empty map where m is nil, so a map a line names is written {} and never
// null.
func orEmptyMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return m
}
