package catchup

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	waitForget           = 72 * time.Hour
	waitRecent           = 15 * time.Minute
	VisibilityWaitSeries = "envoy_catchup_visibility_wait_seconds"
)

type waitKey struct {
	sid, cid string
	copyKey
}

type visibilityWait struct {
	start, latest time.Duration
	cause         waitCause
	read          string
	needs         []string
	authority     string
	version       uint64
	key           waitKey
}

type visibilityWaits struct {
	mu      sync.Mutex
	clock   interface{ Now() time.Duration }
	waits   map[waitKey]visibilityWait
	version uint64
}

func (w *visibilityWaits) record(sid, cid, read string, key copyKey, err *copyWaitError) {
	if w.clock == nil || key.seq == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.clock.Now()
	for key, value := range w.waits {
		if now-value.start >= waitForget {
			delete(w.waits, key)
		}
	}
	if w.waits == nil {
		w.waits = make(map[waitKey]visibilityWait)
	}
	k := waitKey{sid: sid, cid: cid, copyKey: key}
	value, ok := w.waits[k]
	value.key = k
	if !ok || now-value.start >= waitForget {
		value.start = now
	}
	w.version++
	value.latest, value.cause, value.read, value.version = now, err.cause, read, w.version
	value.needs = slices.Clone(err.needs)
	value.authority = err.authority
	w.waits[k] = value
}

func (w *visibilityWaits) samples() []metrics.GaugeSample {
	if w.clock == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.clock.Now()
	type labels struct {
		read  string
		cause waitCause
	}
	longest := map[labels]int64{}
	for key, value := range w.waits {
		if now-value.start >= waitForget {
			delete(w.waits, key)
			continue
		}
		if now-value.latest >= waitRecent {
			continue
		}
		pair := labels{value.read, value.cause}
		longest[pair] = max(longest[pair], int64((value.latest-value.start)/time.Second))
	}
	out := make([]metrics.GaugeSample, 0, len(longest))
	for pair, value := range longest {
		out = append(out, metrics.GaugeSample{Labels: [][2]string{{"read", pair.read}, {"cause", string(pair.cause)}}, Value: value})
	}
	return out
}

func (w *visibilityWaits) forgetThrough(sid, cid, identity, mailbox string, start, through uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for key := range w.waits {
		if key.sid == sid && key.cid == cid && key.identity == identity && (mailbox == "" || key.mailbox == mailbox) && (key.seq <= start || key.seq <= through) {
			delete(w.waits, key)
		}
	}
}

func (w *visibilityWaits) forgetInherited(sid, cid, identity, pred string, through uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for key := range w.waits {
		if key.sid == sid && key.cid == cid && key.identity == identity && strings.HasPrefix(key.mailbox, native.SessionMailboxPrefix+pred+".") && key.seq <= through {
			delete(w.waits, key)
		}
	}
}

func (w *visibilityWaits) forgetHeld(held func(visibilityWait) bool) {
	w.mu.Lock()
	pending := make(map[waitKey]visibilityWait, len(w.waits))
	for key, value := range w.waits {
		pending[key] = value
	}
	w.mu.Unlock()
	for key, value := range pending {
		if held(value) {
			w.mu.Lock()
			if current, ok := w.waits[key]; ok && current.version == value.version {
				delete(w.waits, key)
			}
			w.mu.Unlock()
		}
	}
}

func (s *Service) forgetHeldWaits(ctx context.Context, conn *bus.Client, view passView) {
	s.visibilityWaits.mu.Lock()
	held := len(s.visibilityWaits.waits) > 0
	s.visibilityWaits.mu.Unlock()
	if !held {
		return
	}
	notifications, err := s.newestStored(ctx, conn, &visibilities{})
	if err != nil {
		return
	}
	if decides, _ := view.decides(notifications.stream.identity, notifications.newest, visibilityFreshness); !decides {
		return
	}
	s.visibilityWaits.forgetHeld(func(wait visibilityWait) bool {
		if wait.authority == "" {
			for _, project := range wait.needs {
				if _, verdict, _ := view.visibility(project); verdict != passDecided {
					return false
				}
			}
		}
		if wait.authority != "" {
			set, restored, err := s.authoritySet(ctx, conn, view, notifications, wait.authority)
			if err != nil || restored {
				return false
			}
			msg, err := conn.MessageAt(ctx, native.MailboxStream, wait.key.seq)
			if err != nil {
				return false
			}
			subject := headerValue(msg.Header, native.HeaderOriginSubject)
			owner, repo, named, err := githubevent.Repository(subject, msg.Data)
			if err != nil || !named {
				return true
			}
			_, scope, err := s.scopeOf(ctx, wait.key.sid, wait.key.cid)
			if err != nil {
				return false
			}
			for _, repository := range set.Repositories {
				if !githubevent.Named([]string{repository.Owner + "/" + repository.Repo}, owner, repo) {
					continue
				}
				verdict, _ := listedVerdict(repository.Projects, func(project string) (bool, error) {
					return copyProjectPermitted(view, notifications, scope, project, subject)
				})
				return verdict != copyWait
			}
		}
		return true
	})
}
