package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheIntakeEndsWhenAnotherMemberOfServesGroupEnds(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	var listener net.Listener
	r.boot(func(o *overrides) {
		o.listen = func(network, address string) (net.Listener, error) {
			var err error
			listener, err = heldListen(network, address)
			return listener, err
		}
	})
	consumers := []string{"dispatch", "github", "wake"}
	r.consumersPulling("every intake consumer pulling before the API fails", consumers, true)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	err := testwait.Receive(t, "the daemon to stop once its API's server fails", r.d.done)
	r.d.stopped.Store(true)
	if err == nil || !strings.Contains(err.Error(), "serve the API") {
		t.Fatalf("run = %v, want the API server's failure", err)
	}
	neededNoBudget(t, r.logs.String())
	r.consumersPulling("no intake consumer pulling once run returned", consumers, false)
	if lastBootStopped(t, r.cfg) == nil {
		t.Fatal("the stop after the API's failure left its boot unstamped")
	}
}

func (r *bootIntakeRig) consumersPulling(what string, kinds []string, pulling bool) {
	r.t.Helper()
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, what, func() bool {
		for _, kind := range kinds {
			consumer, err := stream.Consumer(r.t.Context(), "legion-go-"+r.cfg.Project+"-"+kind)
			if err != nil || (consumer.CachedInfo().NumWaiting > 0) != pulling {
				return false
			}
		}
		return true
	})
}

// Refusing the first addition must leave the committed record intact. Holding its retry then
// proves that unrelated intake does not wait for subscription repair.
type refusedRepositoryUpdate struct {
	test     context.Context
	repo     ghrepo.Repository
	calls    atomic.Int64
	refused  chan struct{}
	retrying chan struct{}
	release  chan struct{}
	let      sync.Once
}

func newRefusedRepositoryUpdate(t *testing.T, repo string) *refusedRepositoryUpdate {
	t.Helper()
	h := &refusedRepositoryUpdate{test: t.Context(), repo: ghrepo.MustParse(repo), refused: make(chan struct{}),
		retrying: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(h.letGo)
	return h
}

func (h *refusedRepositoryUpdate) tune(o *overrides) { o.beforeSubscriptionUpdate = h.before }

func (h *refusedRepositoryUpdate) before(ctx context.Context, repos []ghrepo.Repository) error {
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
	case <-ctx.Done():
		return ctx.Err()
	case <-h.test.Done():
		return h.test.Err()
	}
	return nil
}

func (h *refusedRepositoryUpdate) letGo() { h.let.Do(func() { close(h.release) }) }

func (r *bootIntakeRig) moveOntoRefusedRepository(key string, h *refusedRepositoryUpdate) {
	r.t.Helper()
	moved := r.issueUpdated(key, "in_progress", 2).with(map[string]any{"resolved_repo": h.repo.String(), "changed": []string{"resolved_repo"}})
	r.store(moved)
	seq := r.publish(moved)
	testwait.Receive(r.t, "the GitHub filter update of "+h.repo.String()+" refused while the settle is held", h.refused)
	r.acknowledgedDuringSettle("dispatch", seq, "the move of "+key+" onto "+h.repo.String()+" acknowledged")
	if got := r.recorded(key); !strings.EqualFold(got.Repo, h.repo.String()) {
		r.t.Fatalf("%s is recorded on %s, want %s: the move applies whatever JetStream answers its filter update", key, got.Repo, h.repo)
	}
}

type pausedRepositoryPush struct {
	r      *bootIntakeRig
	h      *refusedRepositoryUpdate
	id     string
	seq    uint64
	resume func() error
}

// Only GitHub is paused: its pulls must not scan past the unheard event while the real filter
// update is held. Dispatch and wake consumers remain live throughout the fixture.
func (r *bootIntakeRig) pauseAndPublishRepositoryPush(key string, h *refusedRepositoryUpdate) *pausedRepositoryPush {
	r.t.Helper()
	name := "legion-go-" + r.cfg.Project + "-github"
	paused, err := r.js.PauseConsumer(r.t.Context(), "ENVOY_NOTIFICATIONS", name, time.Now().Add(hangGuardAckWait(r.t)))
	if err != nil {
		r.t.Fatal(err)
	}
	p := &pausedRepositoryPush{r: r, h: h}
	p.resume = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := r.js.ResumeConsumer(ctx, "ENVOY_NOTIFICATIONS", name)
		return err
	}
	r.t.Cleanup(func() {
		if err := p.resume(); err != nil {
			r.t.Errorf("resume the GitHub consumer during cleanup: %v", err)
		}
	})
	if !paused.Paused {
		r.t.Fatal("JetStream did not pause the GitHub consumer before the unheard repository's event")
	}
	p.id, p.seq = r.publishPushOn(h.repo, key)
	r.held.requireHeld(r.t, "the unheard repository's push published")
	return p
}

func (p *pausedRepositoryPush) recoverDuringSettle() {
	r, h := p.r, p.h
	r.t.Helper()
	h.letGo()
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	filter := intake.GitHubRepositoryPrefix(h.repo) + ".>"
	testwait.Eventually(r.t, h.repo.String()+" heard again while the settle is held", func() bool {
		consumer, err := stream.Consumer(r.t.Context(), "legion-go-"+r.cfg.Project+"-github")
		return err == nil && slices.Contains(consumer.CachedInfo().Config.FilterSubjects, filter)
	})
	r.held.requireHeld(r.t, h.repo.String()+" heard again")
	if err := p.resume(); err != nil {
		r.t.Fatalf("resume the GitHub consumer after its filter recovered: %v", err)
	}
	testwait.Eventually(r.t, "the original push on "+h.repo.String()+" applied while the settle is held", func() bool {
		return r.processedAs("github", p.id)
	})
	r.acknowledgedDuringSettle("github", p.seq, "the original push on "+h.repo.String()+" acknowledged")
}

func (r *bootIntakeRig) publishPushOn(repo ghrepo.Repository, key string) (string, uint64) {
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
	payload["repo"], payload["ref"] = repo.String(), "refs/heads/legion/"+key
	encoded, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	delivery := r.cfg.Project + "-push-" + strings.ReplaceAll(repo.String(), "/", "-")
	subject := intake.GitHubRepositoryPrefix(repo) + ".push.branch.legion/" + key
	envelope["event_id"], envelope["source_event_id"], envelope["trace_id"] = delivery, delivery, delivery
	envelope["dedupe_key"], envelope["topic"], envelope["payload"] = "github."+delivery, subject, string(encoded)
	return "github." + delivery, r.publishEnvelope(subject, envelope)
}

func (r *bootIntakeRig) listenerReadyDuringSettle() {
	r.t.Helper()
	const subject = "notifications.legion.wake"
	id := r.cfg.Project + "-listener-ready-during-republish"
	payload, err := json.Marshal(map[string]any{"kind": intake.ListenerWakeReady, "at": time.Now().UnixMilli()})
	if err != nil {
		r.t.Fatal(err)
	}
	seq := r.publishEnvelope(subject, map[string]any{
		"event_id": id, "source": "envoy", "source_event_id": id, "topic": subject, "dedupe_key": id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "listener ready", "payload": string(payload), "trace_id": id,
	})
	r.waitProcessedAs("envoy", id)
	r.acknowledgedDuringSettle("wake", seq, "a listener wake acknowledged while the heard set's publication is held")
}

func TestARepositorySubscriptionRefusedDuringTheSettleRecoversBeforeItEnds(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	moving, unrelated := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(moving, phase.Implementing))
	r.seedRoot(r.rootAt(unrelated, phase.Implementing))
	h := newRefusedRepositoryUpdate(t, "orbit/gadgets")
	r.bootHeld(h.tune)
	r.moveOntoRefusedRepository(moving, h)
	testwait.Receive(t, "the heard set published again while the settle is held", h.retrying)
	push := r.pauseAndPublishRepositoryPush(moving, h)
	other := r.issueUpdated(unrelated, "in_progress", 2).with(map[string]any{"title": "a title a person changed", "changed": []string{"title"}})
	r.store(other)
	r.acknowledgedDuringSettle("dispatch", r.publish(other), "an unrelated event acknowledged while the heard set's publication is held")
	r.listenerReadyDuringSettle()
	push.recoverDuringSettle()
	r.d.stop()
}
