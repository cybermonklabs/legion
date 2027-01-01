package main

import (
	"strings"
	"testing"
)

// Key-value, shaped like the pinned kvwatch watcher (kvwatch/kvwatch.go:108, :284 and
// kvwatch/options.go:24): New makes the watcher with keys: jetstream.AllKeys and applies each
// option it is given (option(w)); WithKeys returns an option that sets w.keys. Only the CI
// stores pass WithKeys (cistore/read_watch.go:255, verify_watch.go:202); the role, interest and
// session watchers pass none. So the CI keys read.*.*.*.* and verify.*.*.*.* are not on the
// interests, known_sessions, roles and sessions watches at kvwatch.go:284: the option's write
// counts only for the watcher it is applied to.
func TestNATSFaultKeyValueOptionWriteOnlyWhereApplied(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

type option func(*watcher)

type watcher struct {
	kv   jetstream.KeyValue
	keys string
}

func withKeys(keys string) option {
	return func(w *watcher) { w.keys = keys }
}

func newWatcher(kv jetstream.KeyValue, options ...option) *watcher {
	w := &watcher{kv: kv, keys: ">"}
	for _, apply := range options {
		apply(w)
	}
	return w
}

func (w *watcher) watch(ctx context.Context) error {
	_, err := w.kv.Watch(ctx, w.keys)
	return err
}

func CI(ctx context.Context, js jetstream.JetStream) error {
	kv, err := js.KeyValue(ctx, "fixture_ci")
	if err != nil {
		return err
	}
	return newWatcher(kv, withKeys("read.>")).watch(ctx)
}

func Roles(ctx context.Context, js jetstream.JetStream) error {
	kv, err := js.KeyValue(ctx, "fixture_roles")
	if err != nil {
		return err
	}
	return newWatcher(kv).watch(ctx)
}
`)
	vias := natsResourceVias(t, w.nats(), "w.kv.Watch(ctx, w.keys)")
	for _, v := range vias {
		t.Logf("via %s %q open=%q", v.Store, v.Name, v.Open)
		if v.Store == "fixture_roles" && strings.HasPrefix(v.Name, "read.") {
			t.Errorf("the role watch has the key %s, which only the CI watcher's option sets: %+v", v.Name, v)
		}
	}
}
