package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALiveRepositoryFilterExpansionRecoversReadPastEventsExactlyOnce(t *testing.T) {
	t.Parallel()
	heardReplay(t, false)
}

func TestARestartedRepositoryFilterExpansionRecoversReadPastEventsExactlyOnce(t *testing.T) {
	t.Parallel()
	heardReplay(t, true)
}

type heardRefusedUpdate struct {
	repo     ghrepo.Repository
	calls    atomic.Int64
	refused  chan struct{}
	retrying chan struct{}
	release  chan struct{}
	once     sync.Once
	updated  atomic.Int64
}

func (h *heardRefusedUpdate) before(ctx context.Context, repos []ghrepo.Repository) error {
	if !heardNames(&repos, h.repo) {
		return nil
	}
	call := h.calls.Add(1)
	if call == 1 {
		close(h.refused)
		return errors.New("JetStream refused the GitHub consumer's filter update")
	}
	if call == 2 {
		close(h.retrying)
	}
	select {
	case <-h.release:
		h.updated.Store(time.Now().UnixNano())
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *heardRefusedUpdate) letGo() { h.once.Do(func() { close(h.release) }) }

type heardPush struct {
	id       string
	after    string
	subject  string
	envelope map[string]any
	sequence uint64
}

func heardPublishPush(r *busRig, repo ghrepo.Repository, key, name string) heardPush {
	r.t.Helper()
	raw, err := os.ReadFile("../intake/testdata/github/push.json")
	if err != nil {
		r.t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		r.t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope["payload"].(string)), &payload); err != nil {
		r.t.Fatal(err)
	}
	delivery := r.cfg.Project + "-heard-" + name
	payload["repo"], payload["ref"], payload["after"] = repo.String(), "refs/heads/legion/"+key, delivery
	encoded, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	subject := intake.GitHubRepositoryPrefix(repo) + ".push.branch.legion/" + key
	envelope["event_id"], envelope["source_event_id"], envelope["trace_id"] = delivery, delivery, delivery
	envelope["dedupe_key"], envelope["topic"], envelope["payload"] = "github."+delivery, subject, string(encoded)
	return heardPush{id: "github." + delivery, after: delivery, subject: subject, envelope: envelope,
		sequence: r.publishEnvelope(subject, envelope)}
}

func heardConsumer(r *busRig) *jetstream.ConsumerInfo {
	r.t.Helper()
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	consumer, err := stream.Consumer(r.t.Context(), "legion-go-"+r.cfg.Project+"-github")
	if err != nil {
		r.t.Fatal(err)
	}
	return consumer.CachedInfo()
}

func heardAcknowledged(r *busRig, sequence uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the GitHub durable to acknowledge through stream sequence %d", sequence), func() bool {
		info := heardConsumer(r)
		return info.Delivered.Stream >= sequence && info.AckFloor.Stream >= sequence && info.NumAckPending == 0
	})
}

func heardReplay(t *testing.T, restart bool) {
	t.Helper()
	r := newBusRig(t)
	moving, unrelated := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(moving, phase.Merging))
	if version := r.js.Conn().ConnectedServerVersion(); version != "2.15.3" {
		t.Fatalf("JetStream server = %s, want the deployed 2.15.3", version)
	}
	r.seedRoot(r.rootAt(unrelated, phase.Merging))
	a, b := ghrepo.MustParse(liveRepo), ghrepo.MustParse("orbit/gadgets")
	h := &heardRefusedUpdate{repo: b, refused: make(chan struct{}), retrying: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(h.letGo)
	var mu sync.Mutex
	applications := map[string]int{}
	observe := func(o *overrides) {
		o.dropConsumedEvent = func(fact intake.Fact) bool {
			if push, ok := fact.(intake.Push); ok {
				mu.Lock()
				applications[push.After]++
				mu.Unlock()
			}
			return false
		}
	}
	r.boot(observe, func(o *overrides) { o.beforeSubscriptionUpdate = h.before })
	filters := heardConsumer(r).Config.FilterSubjects
	if !slices.Contains(filters, intake.GitHubRepositoryPrefix(a)+".>") || slices.Contains(filters, intake.GitHubRepositoryPrefix(b)+".>") {
		t.Fatalf("initial GitHub filters = %v, want A heard and B unheard", filters)
	}
	t.Logf("JetStream server %s; initial GitHub filters %v", r.js.Conn().ConnectedServerVersion(), filters)
	moved := r.issueUpdated(moving, "in_progress", 2).with(map[string]any{"resolved_repo": b.String(), "changed": []string{"resolved_repo"}})
	r.store(moved)
	moveSequence := r.publish(moved)
	testwait.Receive(t, "the addition of repository B refused", h.refused)
	r.handled(moveSequence)
	if issue := r.recorded(moving); !strings.EqualFold(issue.GitHubRepo, b.String()) {
		t.Fatalf("the committed repository = %s, want %s despite the refused filter update", issue.GitHubRepo, b)
	}
	testwait.Receive(t, "the pending filter update held on its retry", h.retrying)
	e1 := heardPublishPush(r, b, moving, "E1")
	a1 := heardPublishPush(r, a, unrelated, "A1")
	a2 := heardPublishPush(r, a, unrelated, "A2")
	r.waitProcessedAs("github", a1.id)
	r.waitProcessedAs("github", a2.id)
	heardAcknowledged(r, a2.sequence)
	before := heardConsumer(r)
	if r.processedAs("github", e1.id) {
		t.Fatalf("E1 applied before B joined the filter: E1=%d, delivered=%d, ack floor=%d", e1.sequence, before.Delivered.Stream, before.AckFloor.Stream)
	}
	t.Logf("B recorded; E1 sequence=%d has no mark; A1=%d and A2=%d applied; GitHub delivered=%d ack floor=%d", e1.sequence, a1.sequence, a2.sequence, before.Delivered.Stream, before.AckFloor.Stream)
	var ready atomic.Int64
	if restart {
		r.restart(nil, observe, func(o *overrides) {
			o.beforeServingLatched = func(context.Context) { ready.Store(time.Now().UnixNano()) }
		})
	} else {
		h.letGo()
	}
	testwait.Eventually(t, "B in the GitHub durable's filter", func() bool {
		return slices.Contains(heardConsumer(r).Config.FilterSubjects, intake.GitHubRepositoryPrefix(b)+".>")
	})
	start := time.Unix(0, h.updated.Load())
	if restart {
		start = time.Unix(0, ready.Load())
	}
	e2 := heardPublishPush(r, b, moving, "E2")
	r.waitProcessedAs("github", e2.id)
	heardAcknowledged(r, e2.sequence)
	left := max(0, time.Minute-time.Since(start))
	if !testwait.Holds(left, testwait.Poll, func() bool { return r.processedAs("github", e1.id) }) {
		info := heardConsumer(r)
		t.Fatalf("E1 has no processed mark at the 60s bound: E1=%d E2=%d marked=%t; GitHub delivered=%d ack floor=%d filters=%v", e1.sequence, e2.sequence, r.processedAs("github", e2.id), info.Delivered.Stream, info.AckFloor.Stream, info.Config.FilterSubjects)
	}
	t.Logf("E1 recovered within %s of the filter update or Ready", time.Since(start).Round(time.Millisecond))
	for _, event := range []heardPush{e1, e2, a1, a2} {
		heardAcknowledged(r, r.publishEnvelope(event.subject, event.envelope))
		var marks int
		if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from processed_events where source = 'github' and event_id = $1", event.id).Scan(&marks); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		applied := applications[event.after]
		mu.Unlock()
		if marks != 1 || applied != 1 {
			t.Fatalf("%s: processed marks=%d handler applications=%d, want exactly one of each", event.id, marks, applied)
		}
		t.Logf("%s: processed marks=%d handler applications=%d after duplicate delivery", event.id, marks, applied)
	}
}
