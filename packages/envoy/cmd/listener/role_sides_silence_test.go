package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
)

const silenceLook = 2 * time.Second

func storesSay(first, second error) keyAnswer {
	read := nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread)
	read.Stores[0].Why, read.Stores[1].Why = first, second
	return keyAnswer{read: read, err: fmt.Errorf("read a group: %w", errors.Join(first, second))}
}

func noSuchStore() keyAnswer {
	answer := storesSay(natsgo.ErrStreamNotFound, natsgo.ErrStreamNotFound)
	answer.err = fmt.Errorf("%w: %w", rolestore.ErrNoRoleService, answer.err)
	return answer
}

func (r *routerRig) bothHear(answer keyAnswer) {
	for _, key := range roleKeys {
		r.answers[key] = answer
	}
}

func (r *routerRig) goesOn(t *testing.T, lasts time.Duration, each func(since time.Duration)) {
	t.Helper()
	for since := silenceLook; since <= lasts && !t.Failed(); since += silenceLook {
		r.clock.Advance(silenceLook)
		r.lookAll(t)
		each(since)
	}
}

func (r *routerRig) servesEveryRole(t *testing.T, when string, served *metrics.Registry) {
	t.Helper()
	for _, role := range []string{sidesRole, sidesSmall} {
		r.require(t, when, role, roles.GroupListener, "")
		if err := r.serves(role); err != nil {
			t.Errorf("%s the guard of role %s says: %v", when, role, err)
		}
	}
	if !r.listenerServesAll() {
		t.Errorf("%s the lists ask the role service, on a hub that has none", when)
	}
	r.stopped(t, when, served, 0)
}

func (r *routerRig) stopped(t *testing.T, when string, served *metrics.Registry, want int) {
	t.Helper()
	text := string(served.Text("envoy_listener_role_group_stopped"))
	for _, group := range roleKeys {
		if line := fmt.Sprintf("envoy_listener_role_group_stopped{group=%q} %d\n", group, want); !strings.Contains(text, line) {
			t.Errorf("%s the metrics say %q, want %q", when, text, line)
		}
	}
	if numbers := string(served.Text("envoy_listener_role_group_number")); strings.Contains(numbers, "envoy_listener_role_group_number{") {
		t.Errorf("%s the metrics name the number of a record that nobody has read:\n%s", when, numbers)
	}
}

func TestAMinuteOfSilenceStopsNoRoleOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	timeout := fmt.Errorf("open a bucket: %w", context.DeadlineExceeded)
	for _, row := range []struct {
		name   string
		answer keyAnswer
	}{
		{"neither store answers in time", storesSay(timeout, timeout)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, served := newRouterRig(t, noSuchStore(), noSuchStore()), metrics.New()
			rig.registerSeries(served)
			rig.lookAll(t)
			rig.servesEveryRole(t, "once the hub has said that it has no role service", served)
			rig.bothHear(row.answer)
			rig.goesOn(t, time.Minute, func(since time.Duration) {
				rig.servesEveryRole(t, fmt.Sprintf("after %s of silence", since), served)
			})
		})
	}
}
