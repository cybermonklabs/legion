//go:build catchupload

package loadrun

import (
	"bufio"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type Offer struct {
	Kind      string
	PerSecond float64
	Contexts  int
}

type Run struct {
	Name             string
	Replicas         int
	Offers           []Offer
	Rollout          bool
	RolloutSteps     int
	Producers        float64
	Duration, WarmUp time.Duration
}

type Counts struct {
	Offered         uint64            `json:"offered"`
	Admitted        uint64            `json:"admitted"`
	Tokens          uint64            `json:"tokens"`
	Refused         uint64            `json:"refused"`
	Unavailable     uint64            `json:"unavailable"`
	Reasons         map[string]uint64 `json:"reasons"`
	ServiceRefusals map[string]uint64 `json:"service_refusals"`
}

type Measure struct {
	Count              uint64            `json:"count"`
	Unavailable        uint64            `json:"unavailable"`
	UnavailableReasons map[string]uint64 `json:"unavailable_reasons"`
	P95Seconds         float64           `json:"p95_seconds"`
	P99Seconds         float64           `json:"p99_seconds"`
}

type Request struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`
	Context        string    `json:"context"`
	Second         int       `json:"second"`
	OfferedAt      time.Time `json:"offered_at"`
	SentAt         time.Time `json:"sent_at"`
	AnsweredAt     time.Time `json:"answered_at"`
	LatencySeconds float64   `json:"latency_seconds"`
	Outcome        string    `json:"outcome"`
	Refusal        string    `json:"refusal,omitempty"`
	RetryAfterMs   uint64    `json:"retry_after_ms,omitempty"`
	Error          string    `json:"error,omitempty"`
}

type ReplicaSample struct {
	Replica  int               `json:"replica"`
	At       time.Time         `json:"at"`
	Slots    int               `json:"slots"`
	Admitted map[string]uint64 `json:"admitted"`
	Refused  map[string]uint64 `json:"refused"`
	// FollowsRefused counts the followers page requests the replica refused, by reason.
	FollowsRefused map[string]uint64 `json:"follows_refused"`
	Unavailable    map[string]uint64 `json:"unavailable"`
}

type Edge struct {
	At           time.Time          `json:"at"`
	CPU          map[string]float64 `json:"process_cpu_seconds_total"`
	Leaders      map[string]string  `json:"leaders"`
	StorageBytes map[string]uint64  `json:"storage_bytes"`
	Replicas     []ReplicaSample    `json:"replicas"`
}

type Second struct {
	Index              int               `json:"second"`
	Kinds              map[string]Counts `json:"kinds"`
	Start, End         Edge
	ReplicaTokens      map[int]map[string]uint64 `json:"replica_tokens"`
	UnavailableReasons map[string]uint64         `json:"unavailable_reasons"`
	Latency            Measure                   `json:"latency"`
	Receipts           Measure                   `json:"receipts"`
}

type PagePass struct {
	Number int  `json:"number"`
	Short  bool `json:"short"`
}

type Page struct {
	Replica       int        `json:"replica"`
	Stream        string     `json:"stream"`
	Filter        string     `json:"filter"`
	StartSequence uint64     `json:"start_sequence"`
	At            time.Time  `json:"at"`
	Passes        []PagePass `json:"passes"`
}

type StreamCall struct {
	At            time.Time `json:"at"`
	Operation     string    `json:"operation"`
	Stream        string    `json:"stream"`
	Filter        string    `json:"filter,omitempty"`
	StartSequence uint64    `json:"start_sequence,omitempty"`
	LastBySubject string    `json:"last_by_subject,omitempty"`
	Reply         string    `json:"reply"`
	Listed        bool      `json:"listed"`
	ResponseAt    time.Time `json:"response_at"`
	Guard         int       `json:"guard,omitempty"`
}

const rolloutOverlapAttemptLimit = 24

type OverlapDeficit struct {
	At           time.Time
	Holders      int
	Slots        int
	MissingSlots int
}

type OverlapAttempt struct {
	Started, Ended time.Time
	Deficits       []OverlapDeficit
}

type Replacement struct {
	Old, Successor                             int
	Started, Ready, OldStopStarted, OldStopped time.Time
	OverlapStarted, OverlapEnded               time.Time
	OverlapAttemptLimit                        int
	OverlapAttempts                            []OverlapAttempt
}

type Guard struct {
	Replica int          `json:"replica"`
	Kind    string       `json:"kind"`
	Subject string       `json:"subject"`
	At      time.Time    `json:"at"`
	Calls   []StreamCall `json:"calls"`
}

type SlotChange struct {
	Replica int       `json:"replica"`
	At      time.Time `json:"at"`
	Held    int       `json:"held"`
	Order   uint64    `json:"order"`
}

// Recorder is how long the load program's own recording held up the replicas that it measures.
// LongestPendingRows is the most rows that stood in memory at once, waiting for the goroutine that
// writes them. It leaves out the rows that the goroutine had already taken, and the rows of the
// contexts still open when the measured window ended.
//
// LongestReplicaWaitSeconds is the longest time that one call of a replica spent in the recorder
// to report an admitted read, a page pass, a guarded write or a leader read during the measured
// window. It runs from the start of the call until the recorder is about to release its lock, so
// it includes the wait for that lock. Neither the load's own requests nor slot transitions are
// timed. Seconds ends with the last second in which a timed call began.
type Recorder struct {
	LongestPendingRows        int              `json:"longest_pending_rows"`
	LongestReplicaWaitSeconds float64          `json:"longest_replica_wait_seconds"`
	Seconds                   []RecorderSecond `json:"seconds"`
}

// RecorderSecond is the longest time that a replica's call spent in the recorder, of the calls
// that began in one second. A call that began before the measured window counts in its first
// second.
type RecorderSecond struct {
	Index                     int     `json:"second"`
	LongestReplicaWaitSeconds float64 `json:"longest_replica_wait_seconds"`
}

func (r *Recorder) observe(started, began, ended time.Time) {
	second := max(0, int(began.Sub(started)/time.Second))
	for len(r.Seconds) <= second {
		r.Seconds = append(r.Seconds, RecorderSecond{Index: len(r.Seconds)})
	}
	wait := ended.Sub(began).Seconds()
	r.Seconds[second].LongestReplicaWaitSeconds = max(r.Seconds[second].LongestReplicaWaitSeconds, wait)
	r.LongestReplicaWaitSeconds = max(r.LongestReplicaWaitSeconds, wait)
}

type Report struct {
	Parameters              Run               `json:"parameters"`
	SinglePageRead          bool              `json:"single_page_read"`
	Started                 time.Time         `json:"started"`
	MeasuredUntil           time.Time         `json:"measured_until"`
	RolloutCompletedAt      time.Time         `json:"rollout_completed_at,omitzero"`
	StoreRoomRequestedBytes uint64            `json:"store_room_requested_bytes"`
	StoreRoomBasis          string            `json:"store_room_basis"`
	Seconds                 []Second          `json:"seconds"`
	Requests                Rows[Request]     `json:"requests"`
	Pages                   Rows[Page]        `json:"pages"`
	ThirdPassPages          Rows[Page]        `json:"third_pass_pages"`
	StreamCalls             Rows[StreamCall]  `json:"stream_calls"`
	Guards                  Rows[Guard]       `json:"guards"`
	SlotChanges             []SlotChange      `json:"slot_changes"`
	Replacements            []Replacement     `json:"replacements"`
	Members                 any               `json:"members"`
	Latency                 Measure           `json:"latency"`
	Receipts                Measure           `json:"receipts"`
	Unavailable             map[string]uint64 `json:"unavailable"`
	SlotsHeldAtStart        bool              `json:"slots_held_at_start"`
	ProducerOffered         uint64            `json:"producer_offered"`
	ProducerStored          uint64            `json:"producer_stored"`
	ProducerErrors          []string          `json:"producer_errors,omitempty"`
	ProducerInput           string            `json:"producer_input,omitempty"`
	ProcessRuntime          ProcessRuntime    `json:"process_runtime,omitzero"`
	Recorder                Recorder          `json:"recorder,omitzero"`
	AnsweringStacks         AnsweringStacks   `json:"answering_stacks,omitzero"`
}

func artifactName(name string) string {
	return strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(name) + ".json"
}

func (l *Load) Artifact(dir string) error {
	if dir == "" {
		return fmt.Errorf("load artifact directory is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var stacksErr error
	if l.answering != nil {
		l.Report.AnsweringStacks, stacksErr = l.answering.saveTo(dir)
	}
	file, err := os.Create(filepath.Join(dir, artifactName(l.Report.Parameters.Name)))
	if err != nil {
		return err
	}
	artifact := bufio.NewWriterSize(file, 1<<20)
	writeErr := jsonv2.MarshalWrite(artifact, &l.Report, json.DefaultOptionsV1(), jsontext.WithIndent("  "))
	if writeErr == nil {
		writeErr = artifact.WriteByte('\n')
	}
	if writeErr == nil {
		writeErr = artifact.Flush()
	}
	return errors.Join(stacksErr, writeErr, file.Close())
}

func measure(latencies []float64, unavailable uint64, reasons map[string]uint64) Measure {
	m := Measure{Count: uint64(len(latencies)), Unavailable: unavailable, UnavailableReasons: reasons}
	slices.Sort(latencies)
	if len(latencies) > 0 {
		m.P95Seconds = latencies[int(math.Ceil(float64(len(latencies))*.95))-1]
		m.P99Seconds = latencies[int(math.Ceil(float64(len(latencies))*.99))-1]
	}
	return m
}

func (r *Report) CheckAccounting() error {
	seconds := int(r.measuredDuration() / time.Second)
	if len(r.Seconds) != seconds {
		return fmt.Errorf("artifact has %d seconds, want %d", len(r.Seconds), seconds)
	}
	if r.Parameters.Rollout && (r.MeasuredUntil.Before(r.Started.Add(r.Parameters.Duration)) || r.MeasuredUntil.Before(r.RolloutCompletedAt.Add(time.Second))) {
		return fmt.Errorf("rollout measurement ended before offered arrivals or a full second after the rollout completed")
	}
	for i, second := range r.Seconds {
		for _, offer := range r.Parameters.Offers {
			if _, ok := second.Kinds[offer.Kind]; !ok {
				return fmt.Errorf("second %d omits caller kind %s", i, offer.Kind)
			}
		}
		if second.Index != i {
			return fmt.Errorf("artifact second %d has index %d", i, second.Index)
		}
		for kind, count := range second.Kinds {
			if count.Offered != count.Admitted+count.Refused {
				return fmt.Errorf("second %d kind %s: offered %d != admitted %d + refused %d", i, kind, count.Offered, count.Admitted, count.Refused)
			}
		}
		if second.Latency.Count != second.Receipts.Count || second.Latency.Unavailable != second.Receipts.Unavailable {
			return fmt.Errorf("second %d has different p99 and receipt populations", i)
		}
	}
	var recorded, unavailable uint64
	var failed error
	for request, err := range r.Requests.All() {
		if err != nil {
			return err
		}
		recorded++
		if request.Error != "" && failed == nil {
			failed = fmt.Errorf("request %s failed: %s", request.ID, request.Error)
		}
		if request.Outcome == "unavailable" {
			unavailable++
		}
	}
	if r.Latency.Count != recorded || r.Receipts.Count != r.Latency.Count {
		return fmt.Errorf("artifact p99 population does not include every request")
	}
	if failed != nil {
		return failed
	}
	if r.Latency.Unavailable != unavailable || r.Receipts.Unavailable != unavailable {
		return fmt.Errorf("p99 or receipt population omits an unavailable answer")
	}
	if len(r.ProducerErrors) != 0 || r.ProducerStored != r.ProducerOffered {
		return fmt.Errorf("producers stored %d of %d: %v", r.ProducerStored, r.ProducerOffered, r.ProducerErrors)
	}
	return nil
}

func (r *Report) measuredDuration() time.Duration {
	if r.Parameters.Rollout {
		return r.MeasuredUntil.Sub(r.Started)
	}
	return r.Parameters.Duration
}

func orderedSlotChanges(changes []SlotChange) []SlotChange {
	changes = slices.Clone(changes)
	slices.SortFunc(changes, func(a, b SlotChange) int {
		if order := a.At.Compare(b.At); order != 0 {
			return order
		}
		if a.Replica != b.Replica {
			return a.Replica - b.Replica
		}
		if a.Order < b.Order {
			return -1
		}
		if a.Order > b.Order {
			return 1
		}
		return 0
	})
	return changes
}

func overlapDeficits(changes []SlotChange, replicas int, from, until time.Time) []OverlapDeficit {
	held := make(map[int]int)
	var deficits []OverlapDeficit
	check := func(at time.Time) {
		holders, slots := 0, 0
		for _, count := range held {
			if count > 0 {
				holders++
			}
			slots += count
		}
		if holders != replicas+1 || slots != 72 {
			deficits = append(deficits, OverlapDeficit{At: at, Holders: holders, Slots: slots, MissingSlots: max(0, 72-slots)})
		}
	}
	next := 0
	for next < len(changes) && !changes[next].At.After(from) {
		held[changes[next].Replica] = changes[next].Held
		next++
	}
	check(from)
	for _, change := range changes[next:] {
		if !change.At.Before(until) {
			break
		}
		held[change.Replica] = change.Held
		check(change.At)
	}
	return deficits
}

func (r *Replacement) recordOverlap(changes []SlotChange, replicas int, from, until time.Time) (bool, error) {
	if len(r.OverlapAttempts) >= rolloutOverlapAttemptLimit {
		return false, fmt.Errorf("rollout replica %d exhausted its %d overlap candidates", r.Old, rolloutOverlapAttemptLimit)
	}
	attempt := OverlapAttempt{Started: from, Ended: until, Deficits: overlapDeficits(orderedSlotChanges(changes), replicas, from, until)}
	r.OverlapAttempts = append(r.OverlapAttempts, attempt)
	if until.Sub(from) < time.Second {
		return false, fmt.Errorf("rollout replica %d overlap candidate lasted less than one second", r.Old)
	}
	if len(attempt.Deficits) == 0 {
		r.OverlapStarted, r.OverlapEnded = from, until
		return true, nil
	}
	if len(r.OverlapAttempts) == rolloutOverlapAttemptLimit {
		return false, fmt.Errorf("rollout replica %d exhausted its %d overlap candidates: %+v", r.Old, rolloutOverlapAttemptLimit, attempt.Deficits)
	}
	return false, nil
}

func (r *Report) CheckRollout() error {
	want := r.Parameters.RolloutSteps
	if want == 0 {
		want = r.Parameters.Replicas
	}
	if len(r.Replacements) != want {
		return fmt.Errorf("rollout replaced %d replicas, want %d", len(r.Replacements), want)
	}
	changes := orderedSlotChanges(r.SlotChanges)
	old := make(map[int]bool)
	for _, replacement := range r.Replacements {
		if old[replacement.Old] || replacement.Ready.Before(replacement.Started) || replacement.OldStopStarted.Before(replacement.Ready) || replacement.OldStopped.Before(replacement.OldStopStarted) {
			return fmt.Errorf("rollout stopped an old replica before its successor was ready or replaced one twice: %+v", replacement)
		}
		if replacement.OverlapStarted.Before(replacement.Ready) || replacement.OverlapEnded.Sub(replacement.OverlapStarted) < time.Second || replacement.OldStopStarted.Before(replacement.OverlapEnded) {
			return fmt.Errorf("rollout omitted a whole second with the ready successor before stopping its predecessor: %+v", replacement)
		}
		if !r.MeasuredUntil.IsZero() && replacement.OldStopped.After(r.MeasuredUntil) {
			return fmt.Errorf("rollout replacement falls outside the measured seconds: %+v", replacement)
		}
		if replacement.OverlapAttemptLimit != rolloutOverlapAttemptLimit || len(replacement.OverlapAttempts) == 0 || len(replacement.OverlapAttempts) > rolloutOverlapAttemptLimit {
			return fmt.Errorf("rollout replica %d has %d overlap candidates with limit %d, want 1 through %d", replacement.Old, len(replacement.OverlapAttempts), replacement.OverlapAttemptLimit, rolloutOverlapAttemptLimit)
		}
		previousEnd := replacement.Ready
		for index, attempt := range replacement.OverlapAttempts {
			if attempt.Started.Before(previousEnd) || attempt.Ended.Sub(attempt.Started) < time.Second {
				return fmt.Errorf("rollout replica %d has an invalid overlap candidate %d: %+v", replacement.Old, index+1, attempt)
			}
			if index == len(replacement.OverlapAttempts)-1 {
				deficits := overlapDeficits(changes, r.Parameters.Replicas, attempt.Started, attempt.Ended)
				if len(attempt.Deficits) != 0 || len(deficits) != 0 {
					return fmt.Errorf("rollout replica %d has no covered overlap after %d of %d candidates: recorded %+v, final %+v", replacement.Old, len(replacement.OverlapAttempts), rolloutOverlapAttemptLimit, attempt.Deficits, deficits)
				}
				if !attempt.Started.Equal(replacement.OverlapStarted) || !attempt.Ended.Equal(replacement.OverlapEnded) {
					return fmt.Errorf("rollout replica %d final overlap differs from its last candidate", replacement.Old)
				}
			} else if len(attempt.Deficits) == 0 {
				return fmt.Errorf("rollout replica %d rejected overlap candidate %d without deficient states", replacement.Old, index+1)
			}
			previousEnd = attempt.Ended
		}
		old[replacement.Old] = true
	}
	return nil
}

func (r *Report) CheckPages() error {
	recorded := false
	for page, err := range r.Pages.All() {
		if err != nil {
			return err
		}
		recorded = true
		want := 1
		if !r.SinglePageRead && page.Stream == "ENVOY_NOTIFICATIONS" {
			want = 2
		}
		if len(page.Passes) < want || len(page.Passes) > 3 {
			return fmt.Errorf("page %s/%s/%d has %v, want %d passes or a short-second third", page.Stream, page.Filter, page.StartSequence, page.Passes, want)
		}
		for i, pass := range page.Passes {
			if pass.Number != i+1 {
				return fmt.Errorf("page %s/%s/%d pass order is %v", page.Stream, page.Filter, page.StartSequence, page.Passes)
			}
		}
		if len(page.Passes) > want && (want != 2 || len(page.Passes) != 3 || !page.Passes[1].Short) {
			return fmt.Errorf("page %s/%s/%d has an extra pass without a short second: %v", page.Stream, page.Filter, page.StartSequence, page.Passes)
		}
	}
	if !recorded {
		return fmt.Errorf("no leader page passes were recorded")
	}
	return nil
}
