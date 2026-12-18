package cistore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
)

// Progress of a head (dispatch://INFRA-6565 R4, packages/contracts/README.md "CI check progress").
//
// A settlement waits until every check of a head has completed, so a check that failed beside one
// that never finishes is in no settlement, and the head's owner never hears of it. The record
// already holds that failure, so the summary loop also publishes the record's progress: the newest
// observation of each check run and commit status, on the pull request's checks-progress subject,
// each time those observations change (progressMark), whether or not the head can settle. It is
// no settlement and names no group: a consumer reads which check failed from each entry's failed,
// the listener's own rule (classify, statusFailed), and reads nothing of a check the progress
// leaves out. A repair - a re-run starting, a pass, a corrected status - changes the observations,
// so it is published too.
//
// A progress's identity includes source clocks and each status's durable accepted-observation
// order (progressMark), not the settlement snapshot (State.Hash). A status that fails, passes
// and fails within one source second must have three identities: intake takes an event id once.
// The mark is the event id and
// the publication's receipt both. Each publication is marked on the record (State.ProgressEmitted,
// markProgress) once it is published, by compare-and-swap, so a listener started after it
// publishes nothing again, and one started before the mark (or whose publication failed) publishes
// it again: the first pass of a loop looks at every cached record (attachSummary). Two replicas can
// both publish one progress; its event id is the record's head and mark, so a consumer takes it
// once. A progress whose payload is past progressBound is refused whole and logged, never cut into
// one that reads as the head's whole progress.

// progressKind is the payload kind of a progress, and progressVersion its version: a daemon that
// knows neither decodes no fact of it.
const (
	progressKind    = "checks_progress"
	progressVersion = 1
)

// Progress is the payload of a head's progress.
type Progress struct {
	Kind    string `json:"kind"`
	Version int    `json:"version"`
	Repo    string `json:"repo"`
	Number  string `json:"number"`
	SHA     string `json:"sha"`
	// Snapshot is the record's State.Hash, and ObservedAt its last event in Unix milliseconds.
	Snapshot   string           `json:"snapshot"`
	ObservedAt int64            `json:"observed_at"`
	CheckRuns  []ProgressRun    `json:"check_runs"`
	Statuses   []ProgressStatus `json:"statuses,omitempty"`
}

// ProgressRun is the newest observation of one check run: its name, run id (left out where the
// record keeps none), GitHub's status and conclusion (left out until the run completes), GitHub's
// time of the observation, its link, and whether it failed by the listener's rule (classify).
type ProgressRun struct {
	Name       string `json:"name"`
	ID         uint64 `json:"id,omitempty"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
	URL        string `json:"url,omitempty"`
	Failed     bool   `json:"failed"`
}

// ProgressStatus is one commit status: its context, state, GitHub's created_at, and whether it
// failed (statusFailed).
type ProgressStatus struct {
	Context    string `json:"context"`
	State      string `json:"state"`
	CreatedAt  string `json:"created_at"`
	ObservedAt int64  `json:"observed_at,omitempty"`
	Failed     bool   `json:"failed"`
}

// renderProgress is the progress of s, its runs in name order and its statuses in context order.
func renderProgress(s State) Progress {
	progress := Progress{Kind: progressKind, Version: progressVersion, Repo: s.Owner + "/" + s.Repo, Number: s.Number, SHA: s.SHA,
		Snapshot: s.Hash(), ObservedAt: s.LastEventAt, CheckRuns: make([]ProgressRun, 0, len(s.Checks))}
	for key, check := range s.Checks {
		name := check.Name
		if name == "" {
			name = key
		}
		progress.CheckRuns = append(progress.CheckRuns, ProgressRun{Name: name, ID: uint64(check.CheckRunID), Status: check.Status,
			Conclusion: check.Conclusion, ObservedAt: check.ObservedAt, URL: check.URL, Failed: classify(check) == catFailed})
	}
	sort.Slice(progress.CheckRuns, func(i, j int) bool { return progress.CheckRuns[i].Name < progress.CheckRuns[j].Name })
	for _, context := range statusContexts(s.Statuses) {
		status := s.Statuses[context]
		progress.Statuses = append(progress.Statuses, ProgressStatus{Context: context, State: status.State, CreatedAt: status.CreatedAt,
			ObservedAt: status.ObservedAt, Failed: statusFailed(status.State)})
	}
	return progress
}

// progressMark fingerprints each run and status, with source clocks and the status's durable
// accepted order, in key/context order. Publication retries retain one identity; an accepted
// same-second status correction or recurrence gets another.
func progressMark(s State) [sha256.Size]byte {
	h := sha256.New()
	keys := make([]string, 0, len(s.Checks))
	for key := range s.Checks {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		check := s.Checks[key]
		h.Write([]byte("check\x00" + key + "\x00" + check.Name + "\x00" + strconv.FormatUint(uint64(check.CheckRunID), 10) + "\x00" +
			check.Status + "\x00" + check.Conclusion + "\x00" + check.ObservedAt + "\x00" + check.URL + "\x01"))
	}
	for _, context := range statusContexts(s.Statuses) {
		status := s.Statuses[context]
		h.Write([]byte("status\x00" + context + "\x00" + status.State + "\x00" + status.CreatedAt + "\x00" + strconv.FormatInt(status.ObservedAt, 10) + "\x01"))
	}
	var mark [sha256.Size]byte
	h.Sum(mark[:0])
	return mark
}

// progressMarkOf is progressMark of s, as hex.
func progressMarkOf(s State) string {
	mark := progressMark(s)
	return hex.EncodeToString(mark[:])
}

// progressEnvelope is the envelope of s's progress issued at issuedAt, and its payload's size.
func progressEnvelope(s State, issuedAt int64) (contracts.Envelope, int, error) {
	progress := renderProgress(s)
	payload, err := json.Marshal(progress)
	if err != nil {
		return contracts.Envelope{}, 0, err
	}
	failed := 0
	for _, run := range progress.CheckRuns {
		if run.Failed {
			failed++
		}
	}
	for _, status := range progress.Statuses {
		if status.Failed {
			failed++
		}
	}
	key := fmt.Sprintf("github.checks-progress.%s/%s.pr.%s.%s.%s", s.Owner, s.Repo, s.Number, s.SHA, progressMarkOf(s))
	return contracts.Envelope{
		EventID:       key,
		Source:        "github",
		SourceEventID: key,
		Topic:         contracts.GithubSubject(s.Owner, s.Repo, "pr."+s.Number+".checks-progress"),
		DedupeKey:     key,
		IssuedAt:      issuedAt,
		PayloadSummary: contracts.OneLineSummary(fmt.Sprintf("checks progress on %s/%s#%s @ %s: %d checks, %d statuses, %d failed",
			s.Owner, s.Repo, s.Number, sha7(s.SHA), len(progress.CheckRuns), len(progress.Statuses), failed)),
		Payload: string(payload),
		TraceID: id.New(),
	}, len(payload), nil
}

// reportProgress publishes the progress of the record cached under key where its mark is one it
// has not published (cachedRecord.progress, cachedRecord.progressMark), and marks it published. It
// reads the record whole at the row's revision; a read that finds the bucket has moved on publishes
// nothing, since the change that moved it names the key again. It answers whether the key must be
// looked at again by a later pass: a read or a publication that failed.
func (z *summarizer) reportProgress(pub Publisher, logger *logging.Logger, key string, now int64) (retry bool) {
	row, ok := z.store.cached(key)
	if !ok || !row.observed || row.progress == row.progressMarkHex() {
		return false
	}
	state, err := z.store.storedAt(key, row.Revision)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	head := []slog.Attr{slog.String("owner", row.Owner), slog.String("repo", row.Repo), slog.String("number", row.Number),
		slog.String("sha", row.SHA), slog.String("snapshot", row.Hash())}
	with := func(more ...slog.Attr) []slog.Attr { return append(slices.Clip(head), more...) }
	if err != nil {
		logger.Warn("checks progress not read; the next pass reads it again", with(slog.String("error", err.Error()))...)
		return true
	}
	env, size, err := progressEnvelope(state, now)
	if err != nil {
		logger.Error("checks progress not rendered", with(slog.String("error", err.Error()))...)
		return false
	}
	if size > z.store.progressBound {
		// Refused whole, never cut: a cut list would read as the head's whole progress. The next
		// change of the record is looked at again.
		logger.Error("checks progress refused: the payload is past its bound", with(slog.Int("bytes", size),
			slog.Int("bound", z.store.progressBound))...)
		return false
	}
	if err := pub.Publish(env); err != nil {
		logger.Warn("checks progress not published; the next pass publishes it again", with(slog.String("error", err.Error()))...)
		return true
	}
	logger.Info("checks progress published", head...)
	if err := z.store.markProgress(key, progressMarkOf(state)); err != nil {
		// The progress went out; a mark that did not land publishes it once more, which the
		// consumer takes once (its event id is the mark's).
		logger.Warn("checks progress not marked; a later pass may publish it again", with(slog.String("error", err.Error()))...)
	}
	return false
}

// markProgress records on key's record that the progress of mark is published, while the record's
// observations still have that mark: a record a newer observation moved keeps its newer progress
// unpublished.
func (s *Store) markProgress(key, mark string) error {
	_, _, err := s.casState(key, func(state *State) (bool, error) {
		if state.ProgressEmitted == mark || progressMarkOf(*state) != mark {
			return false, nil
		}
		state.ProgressEmitted = mark
		return true, nil
	})
	return err
}
