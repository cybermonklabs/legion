package blockers

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// MergedWhileStood says whether read shows the blocker's work merged at a moment of cut's window,
// by the rule that ends a wait (workMerged): every planned merge the read knows of the blocker
// (record.BlockerWindowRead.Planned) on the default branch at that moment, or, where it knows no
// plan, one merge from any branch in any repository.
func MergedWhileStood(read record.BlockerWindowRead, cut record.BlockerCut) (merged, decided bool) {
	if !read.Complete {
		return false, false
	}
	log, whole, readable := windowLog(read.Events, read.CurrentSeq)
	if !readable {
		return false, true
	}
	upTo := read.Events[:len(log)]
	reopened, found, err := intake.BlockerLeftDoneAfter(upTo, cut.Seq)
	if err != nil {
		return false, true
	}
	if !found {
		return false, false
	}
	if !whole || !read.CurrentKnown {
		return false, true
	}
	lastReopen, err := intake.BlockerReopenedAt(upTo, cut.Seq, doneStatus)
	if err != nil {
		return false, true
	}
	at := slices.IndexFunc(log, func(event intake.EventLogEntry) bool { return event.Seq == cut.Seq })
	if at < 0 || log[at].CreatedAt.IsZero() {
		return false, true
	}
	stood := log[at].CreatedAt
	attributed, consistent := attributedFrom(read, log, cut.Seq)
	if !consistent {
		return false, true
	}
	histories := make(map[string]record.BlockerPRHistory, len(read.Pulls))
	for _, pull := range read.Pulls {
		if _, held := histories[pullKey(pull.Repo, pull.Number)]; !held {
			histories[pullKey(pull.Repo, pull.Number)] = pull
		}
	}
	type moment struct {
		at         time.Time
		candidates []record.BlockerPRHistory
		known      bool
	}
	var moments []moment
	// The log's links are decoded once; each moment reads them at its own sequence.
	linkHistory := intake.NewPullRequestLinkHistory(upTo)
	for _, m := range windowMoments(log[at:], read.Pulls, stood, reopened) {
		seq := cut.Seq
		for _, event := range log[at:] {
			if !event.CreatedAt.After(m) {
				seq = event.Seq
			}
		}
		links, linksKnown := linkHistory.At(seq)
		named := make(map[string]record.BlockerPullRequest)
		maps.Copy(named, attributed[seq])
		for _, link := range links {
			named[pullKey(link.Repo, link.Number)] = record.BlockerPullRequest{Repo: link.Repo, Number: link.Number}
		}
		for _, pull := range read.Recorded {
			history, held := histories[pullKey(pull.Repo, pull.Number)]
			if !held {
				return false, false
			}
			if !history.CreatedAt.After(m) {
				named[pullKey(pull.Repo, pull.Number)] = pull
			}
		}
		current := moment{at: m, known: linksKnown}
		for id := range named {
			history, held := histories[id]
			if !held {
				return false, false
			}
			current.candidates = append(current.candidates, history)
		}
		moments = append(moments, current)
	}
	for _, m := range moments {
		if m.known && mergedAtMoment(m.candidates, read.Planned, m.at, lastReopen, reopened) {
			return true, true
		}
	}
	return false, true
}

// windowLog decodes events through upTo; whole says it runs from 1 with no gap to upTo at least.
func windowLog(events []json.RawMessage, upTo int64) (log []intake.EventLogEntry, whole, readable bool) {
	whole = true
	var previous int64
	for _, raw := range events {
		var event intake.EventLogEntry
		if json.Unmarshal(raw, &event) != nil {
			return nil, false, false
		}
		if event.Seq > upTo {
			break
		}
		if event.Seq != previous+1 {
			whole = false
		}
		previous = event.Seq
		log = append(log, event)
	}
	return log, whole && previous >= upTo, true
}

// attributedFrom rewinds the current attribution to each sequence of log from from; false where it cannot.
func attributedFrom(read record.BlockerWindowRead, log []intake.EventLogEntry, from int64) (map[int64]map[string]record.BlockerPullRequest, bool) {
	current := make(map[string]record.BlockerPullRequest, len(read.CurrentPulls))
	for _, pull := range read.CurrentPulls {
		if pull.Repo == "" || pull.Number <= 0 {
			return nil, false
		}
		current[pullKey(pull.Repo, pull.Number)] = record.BlockerPullRequest{Repo: pull.Repo, Number: pull.Number}
	}
	attributed := make(map[int64]map[string]record.BlockerPullRequest)
	for i := len(log) - 1; i >= 0 && log[i].Seq >= from; i-- {
		attributed[log[i].Seq] = maps.Clone(current)
		if log[i].Type != intake.AttributionChangedType {
			continue
		}
		move, named := intake.DecodeAttributionMove(log[i].Payload)
		if !named {
			return nil, false
		}
		id := pullKey(move.Repo, move.Number)
		_, held := current[id]
		reached := move.To != nil && *move.To == read.Blocker
		left := move.From != nil && *move.From == read.Blocker
		switch {
		case reached && !left && held:
			delete(current, id)
		case left && !reached && !held:
			current[id] = record.BlockerPullRequest{Repo: move.Repo, Number: move.Number}
		default:
			return nil, false
		}
	}
	return attributed, true
}

// windowMoments is stood and each event or pull request time strictly between stood and reopened.
func windowMoments(log []intake.EventLogEntry, pulls []record.BlockerPRHistory, stood, reopened time.Time) []time.Time {
	moments := []time.Time{stood}
	add := func(at time.Time) {
		if at.After(stood) && at.Before(reopened) {
			moments = append(moments, at)
		}
	}
	for _, event := range log {
		add(event.CreatedAt)
	}
	for _, pull := range pulls {
		add(pull.CreatedAt)
		add(pull.MergedAt)
		for _, event := range pull.Events {
			if event.Type == "closed" || event.Type == "reopened" {
				add(event.At)
			}
		}
	}
	slices.SortFunc(moments, func(a, b time.Time) int { return a.Compare(b) })
	return slices.CompactFunc(moments, func(a, b time.Time) bool { return a.Equal(b) })
}

// mergedAtMoment says whether candidates show each of planned merged at m (plannedAtMoment), or,
// where planned is nil, a plan not known, the one merge of any branch in any repository.
func mergedAtMoment(candidates []record.BlockerPRHistory, planned []record.PlannedMerge, m, lastReopen, reopened time.Time) bool {
	if planned == nil {
		return plannedAtMoment(candidates, nil, m, lastReopen, reopened)
	}
	for i := range planned {
		if planned[i].Branch == "" || !plannedAtMoment(candidates, &planned[i], m, lastReopen, reopened) {
			return false
		}
	}
	return true
}

// plannedAtMoment says whether candidates show none that is or may be of planned (ofPlanned) open
// at m, and one of it merged into its default branch in the window. An unreadable candidate holds
// the moment, whatever it is of.
func plannedAtMoment(candidates []record.BlockerPRHistory, planned *record.PlannedMerge, m, lastReopen, reopened time.Time) bool {
	merged := false
	for _, pull := range candidates {
		if pull.Unreadable {
			return false
		}
		of, may := ofPlanned(planned, pull.Repo, pull.HeadRepo, pull.Branch)
		if pull.MergedAt.IsZero() || pull.MergedAt.After(m) {
			if may && !pull.CreatedAt.After(m) && lifecycleAt(pull, m) != "closed" {
				return false
			}
			continue
		}
		if !of {
			continue
		}
		if pull.Base == "" || pull.DefaultBranch == "" {
			return false
		}
		if !pull.MergedAt.Before(lastReopen) && pull.MergedAt.Before(reopened) && pull.Base == pull.DefaultBranch {
			merged = true
		}
	}
	return merged
}

// lifecycleAt is pull's last closed or reopened event at or before m, "" for none.
func lifecycleAt(pull record.BlockerPRHistory, m time.Time) string {
	last := ""
	for _, event := range pull.Events {
		if (event.Type == "closed" || event.Type == "reopened") && !event.At.After(m) {
			last = event.Type
		}
	}
	return last
}

// WindowCandidates is each pull request whose history a window read from from needs (MergedWhileStood).
func WindowCandidates(events []json.RawMessage, current, recorded []record.BlockerPullRequest, from int64) []record.BlockerPullRequest {
	var candidates []record.BlockerPullRequest
	seen := make(map[string]bool)
	add := func(repo string, number int) {
		if repo == "" || number <= 0 || seen[pullKey(repo, number)] {
			return
		}
		seen[pullKey(repo, number)] = true
		candidates = append(candidates, record.BlockerPullRequest{Repo: repo, Number: number})
	}
	for _, pull := range slices.Concat(current, recorded) {
		add(pull.Repo, pull.Number)
	}
	links, _ := intake.HistoricalPullRequestLinks(events, from)
	for i, raw := range events {
		var event intake.EventLogEntry
		if json.Unmarshal(raw, &event) != nil || event.Seq <= from {
			continue
		}
		if event.Type == intake.AttributionChangedType {
			if move, named := intake.DecodeAttributionMove(event.Payload); named {
				add(move.Repo, move.Number)
			}
		}
		own, _ := intake.HistoricalPullRequestLinks(events[i:i+1], event.Seq)
		links = append(links, own...)
	}
	for _, link := range links {
		add(link.Repo, link.Number)
	}
	return candidates
}

func pullKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), number)
}
