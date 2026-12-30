//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sharedStopKey marks the one request whose calls sharedStopBucket counts.
type sharedStopKey struct{}

// sharedStopBucket wraps the session bucket under the listener's session registry. While armed for
// a key, it calls land just before each leader read and each delete of that key that the marked
// request makes, with the call's kind ("read" or "delete") and its place among the calls of that
// kind, counted from 1.
type sharedStopBucket struct {
	natsgo.KeyValue
	inner bus.KeyValue
	mu    sync.Mutex
	key   string
	calls map[string]int
	land  func(call string, nth int)
}

func (b *sharedStopBucket) wrap(kv bus.KeyValue) bus.KeyValue {
	b.KeyValue, b.inner = kv.Legacy(), kv
	return bus.NewKeyValue(b, watchHandleFor(b, kv.WatchHandle()), kv.Streams())
}

func (b *sharedStopBucket) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &sharedStopBucketJS{KeyValue: inner, b: b}
}

func (b *sharedStopBucket) arm(key string, land func(call string, nth int)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.key, b.calls, b.land = key, map[string]int{}, land
}

func (b *sharedStopBucket) disarm() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.key, b.calls, b.land = "", nil, nil
	return calls
}

func (b *sharedStopBucket) before(ctx context.Context, key, call string) {
	b.mu.Lock()
	if b.land == nil || key != b.key || ctx.Value(sharedStopKey{}) == nil {
		b.mu.Unlock()
		return
	}
	b.calls[call]++
	land, nth := b.land, b.calls[call]
	b.mu.Unlock()
	land(call, nth)
}

func (b *sharedStopBucket) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	b.before(ctx, key, "read")
	return b.inner.NewestFromLeader(ctx, key)
}

type sharedStopBucketJS struct {
	jetstream.KeyValue
	b *sharedStopBucket
}

func (j *sharedStopBucketJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.b.before(ctx, key, "delete")
	return j.KeyValue.Delete(ctx, key, opts...)
}

// sharedStopEvent is what a row does just before the nth call of kind call ("read" or "delete") of
// the stop: writes a private or a public revision of the session, or loses the listener's
// private-project list.
type sharedStopEvent struct {
	call string
	nth  int
	does string
}

const (
	writesPrivate = "writes a private revision"
	writesPublic  = "writes a public revision"
	losesTheList  = "loses the private-project list"
)

// TestASharedBearersStopDeletesOnlyARevisionItJudged: the shared bearer's stop of a public session
// judges each revision it reads at the stream's leader and deletes only a revision it judged
// visible, at that revision. Each row writes a revision, or drops the private-project list, just
// before one call of the stop: its read at the leader, the recheck of that read while the stop
// copies the session's scope (read 2), or its delete. A private revision stays, and the stop
// answers as it answers the stop of a session that is private already, which is also its answer
// for a session that never registered. A public revision is judged again and deleted at its own
// revision. A second public revision, written before the stop's second delete, ends the stop's one
// more try: the stop keeps the registration and answers that it changed. Without the
// private-project list, the stop cannot judge the revision it read and answers
// private_projects_unknown. With no event, the stop deletes the public session, so each form of the
// stop reaches its delete.
func TestASharedBearersStopDeletesOnlyARevisionItJudged(t *testing.T) {
	t.Parallel()
	const target, private, unknown = "ses_shared_stop_target", "ses_shared_stop_private", "ses_shared_stop_unknown"
	for _, form := range []struct {
		name    string
		path    func(string) string
		deleted string
	}{
		{"unconditional", func(id string) string { return "/v1/sessions/" + id }, ""},
		{"dated", cleanStopPath, `{"deleted":true}`},
	} {
		for _, row := range []struct {
			name   string
			events []sharedStopEvent
			want   string
		}{
			{"no event", nil, "deleted"},
			{"a private revision before the stop's read", []sharedStopEvent{{"read", 1, writesPrivate}}, "hidden"},
			{"a private revision before the stop's recheck", []sharedStopEvent{{"read", 2, writesPrivate}}, "hidden"},
			{"a private revision before the stop's delete", []sharedStopEvent{{"delete", 1, writesPrivate}}, "hidden"},
			{"a public revision before the stop's delete", []sharedStopEvent{{"delete", 1, writesPublic}}, "deleted"},
			{"a public revision before each of the stop's two deletes", []sharedStopEvent{{"delete", 1, writesPublic}, {"delete", 2, writesPublic}}, "kept"},
			{"the private-project list lost before the stop's read", []sharedStopEvent{{"read", 1, losesTheList}}, "unknown"},
		} {
			t.Run(form.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				bucket := &sharedStopBucket{}
				rig := newPrivateRigWith(t, privateRigOptions{sessions: []session.SessionRegistryOption{session.WithSessionBucketWrap(bucket.wrap)}})
				rig.makePrivate(t, "PRIV")
				requireStatus(t, rig.subscribe(t, rig.namedToken(private, "PRIV"), private), http.StatusOK, "register a private session")
				requireStatus(t, rig.subscribe(t, rig.namedToken(target, "PUB"), target), http.StatusOK, "register the public target")
				if entry, err := rig.deps.sessions.Get(target); err != nil || !slices.Equal(entry.Projects, []string{"PUB"}) {
					t.Fatalf("control: the listener's copy of the target names %v (%v), want [PUB]", entry.Projects, err)
				}
				stored := func(id string) (session.SessionEntry, bool) {
					t.Helper()
					entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), id)
					if err != nil {
						t.Fatalf("UNKNOWN: read %s at the stream's leader: %v", id, err)
					}
					return entry, found
				}

				hidden := rig.callShared(t, http.MethodDelete, form.path(private), "")
				never := rig.callShared(t, http.MethodDelete, form.path(unknown), "")
				if entry, found := stored(private); !found || !slices.Equal(entry.Projects, []string{"PRIV"}) {
					t.Fatalf("control: the stop of the private session left %v (found %t), want [PRIV]", entry.Projects, found)
				}
				if hidden.Code != http.StatusOK || hidden.Code != never.Code || hidden.Body.String() != never.Body.String() {
					t.Fatalf("control: the private session's stop answered %d %q and the unknown session's %d %q; want the same 200",
						hidden.Code, hidden.Body.String(), never.Code, never.Body.String())
				}

				raw, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				old, err := raw.Get(target)
				if err != nil {
					t.Fatal(err)
				}
				privateValue := strings.ReplaceAll(string(old.Value()), `"PUB"`, `"PRIV"`)
				if privateValue == string(old.Value()) {
					t.Fatalf("control: the target's registration names no PUB: %s", old.Value())
				}
				var landed []string
				var landErr error
				bucket.arm(target, func(call string, nth int) {
					for _, event := range row.events {
						if event.call != call || event.nth != nth {
							continue
						}
						var err error
						switch event.does {
						case writesPrivate:
							_, err = raw.Put(target, []byte(privateValue))
						case writesPublic:
							_, err = raw.Put(target, old.Value())
						case losesTheList:
							if err = rig.bucket.Delete(bus.PrivateProjectsSyncedKey); err == nil {
								rig.private.refresh(t.Context())
								if _, readable := rig.private.current(); readable {
									err = errors.New("the listener still holds a private-project list it may act on")
								}
							}
						}
						if err != nil {
							landErr = errors.Join(landErr, fmt.Errorf("%s before %s %d: %w", event.does, call, nth, err))
							continue
						}
						landed = append(landed, fmt.Sprintf("%s before %s %d", event.does, call, nth))
					}
				})
				request := httptest.NewRequest(http.MethodDelete, form.path(target), strings.NewReader(""))
				request.Host = "127.0.0.1:9020"
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer "+privShared)
				request = request.WithContext(context.WithValue(request.Context(), sharedStopKey{}, true))
				answer := httptest.NewRecorder()
				rig.shared.ServeHTTP(answer, request)
				calls := bucket.disarm()
				rig.deps.consumers.deletes.Wait()
				entry, found := stored(target)
				body := strings.TrimSpace(answer.Body.String())
				t.Logf("answer %d %q; calls %v; landed %q; leader holds %v (found %t)", answer.Code, body, calls, landed, entry.Projects, found)
				if landErr != nil || len(landed) != len(row.events) {
					t.Fatalf("control: of %d events, %q landed (calls %v): %v", len(row.events), landed, calls, landErr)
				}

				switch row.want {
				case "deleted":
					if answer.Code != http.StatusOK || body != form.deleted || found {
						t.Errorf("the stop answered %d %q and left %v (found %t); want 200 %q and nothing left",
							answer.Code, body, entry.Projects, found, form.deleted)
					}
				case "hidden":
					if !found || !slices.Equal(entry.Projects, []string{"PRIV"}) {
						t.Errorf("after %q the leader holds %v (found %t); want the private revision kept", landed, entry.Projects, found)
					}
					if answer.Code != hidden.Code || answer.Body.String() != hidden.Body.String() {
						t.Errorf("the stop answered %d %q; want the answer to the private session's stop, %d %q",
							answer.Code, answer.Body.String(), hidden.Code, hidden.Body.String())
					}
				case "kept":
					if !found || !slices.Equal(entry.Projects, []string{"PUB"}) {
						t.Errorf("the stop that lost two deletes left %v (found %t); want the public registration kept", entry.Projects, found)
					}
					switch {
					case form.deleted == "" && (answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" || !strings.Contains(body, "the registration changed under each delete")):
						t.Errorf("the unconditional stop that lost two deletes answered %d %q (Retry-After %q); want 503 naming the changed registration, Retry-After 1",
							answer.Code, body, answer.Header().Get("Retry-After"))
					case form.deleted != "" && (answer.Code != http.StatusOK || body != `{"deleted":false,"reason":"the registration changed while it was being removed"}`):
						t.Errorf("the dated stop that lost two deletes answered %d %q; want 200 and deleted false for the changed registration", answer.Code, body)
					}
				case "unknown":
					requirePrivateProjectsUnknown(t, answer, "the stop of a revision it cannot judge")
					if !found || !slices.Equal(entry.Projects, []string{"PUB"}) {
						t.Errorf("the stop that could not judge the revision it read left %v (found %t); want the public registration kept", entry.Projects, found)
					}
				}
			})
		}
	}
}
