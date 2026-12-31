package daemon

import (
	"cmp"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// readersOf lists the durable readers of the notification stream by name, without the short-lived probes.
func readersOf(t *testing.T, r *busRig) map[string]*jetstream.ConsumerInfo {
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*jetstream.ConsumerInfo{}
	listed := stream.ListConsumers(ctx)
	for info := range listed.Info() {
		if !strings.Contains(info.Name, "-probe") {
			out[info.Name] = info
		}
	}
	if err := listed.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func filtersOf(info *jetstream.ConsumerInfo) string {
	if len(info.Config.FilterSubjects) > 0 {
		return "several: " + strings.Join(info.Config.FilterSubjects, " ")
	}
	return info.Config.FilterSubject
}

func TestT8526TheFirstStartOnTheNarrowEntry(t *testing.T) {
	t.Parallel()
	scope := cmp.Or(os.Getenv("T8526_SCOPE"), "-")
	for _, row := range []string{"no reader is there", "an earlier daemon's readers are there"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			cfg := workflowConfig(t, "")
			hub := testnatscallout.Start(t, "daemon/-/"+scope+"="+tokenAccount, readServiceToken, testnatscallout.DaemonProjects(tokenAccount, cfg.Project))
			r := newScopedBusRigOn(t, cfg, hub)
			project := r.cfg.Project
			own := "legion-go-" + project + "-"
			server, github := own+"dispatch-server", own+"github"
			for issue := 1; issue <= 4; issue++ {
				showGatedRoot(r, issue)
			}
			rows, err := natsgrant.DaemonConsumers(project)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{}
			for _, reader := range rows {
				if reader.Intake && reader.Name != github {
					want[reader.Name] = reader.Filter
				}
			}
			intakeReaders := len(want)
			stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
			if err != nil {
				t.Fatal(err)
			}
			before := map[string]*jetstream.ConsumerInfo{}
			var waiting uint64
			if row != "no reader is there" {
				issues := "notifications.dispatch.issue.>"
				ofProject := func(key string) []string {
					return []string{issues, "notifications.dispatch.project." + key + ".project.updated", "notifications.dispatch.project." + key + ".project.access_changed"}
				}
				for _, config := range []jetstream.ConsumerConfig{
					{Durable: own + "dispatch", FilterSubjects: ofProject(project)},
					{Durable: own + "wake", FilterSubject: "notifications.legion.wake"},
					{Durable: own + "kept", FilterSubject: "notifications.envoy.kept.daemon." + project + ".>"},
					{Durable: github, FilterSubject: "notifications.github.*.*"},
					{Durable: server, FilterSubject: "notifications.dispatch.server.started"},
					{Durable: "legion-go-PEER-dispatch", FilterSubjects: ofProject("PEER")},
					{Durable: "legion-go-PEER-dispatch-server", FilterSubject: "notifications.dispatch.server.started"},
					{Durable: "legion-go-PEER-github", FilterSubject: "notifications.github.*.*"},
				} {
					config.AckPolicy, config.AckWait, config.DeliverPolicy = jetstream.AckExplicitPolicy, 30*time.Second, jetstream.DeliverNewPolicy
					if _, err := stream.CreateConsumer(ctx, config); err != nil {
						t.Fatalf("create the earlier daemon's %s: %v", config.Durable, err)
					}
				}
				taken := r.publish(r.storeNext(r.key(1), func(seq int64) busEvent { return r.issueUpdated(r.key(1), "in_progress", seq) }))
				earlier, err := stream.Consumer(ctx, own+"dispatch")
				if err != nil {
					t.Fatal(err)
				}
				message, err := earlier.Next(jetstream.FetchMaxWait(20 * time.Second))
				if err != nil {
					t.Fatal(err)
				}
				if at, err := message.Metadata(); err != nil || at.Sequence.Stream != taken {
					t.Fatalf("the earlier daemon took stream message %+v, %v; want %d", at, err, taken)
				}
				if err := message.DoubleAck(ctx); err != nil {
					t.Fatal(err)
				}
				r.board.show(r.key(2), "backlog")
				waiting = r.publish(r.storeNext(r.key(2), func(seq int64) busEvent { return r.issueUpdated(r.key(2), "backlog", seq) }))
				r.publishEnvelope("notifications.dispatch.server.started", map[string]any{})
				r.publishEnvelope("notifications.github.acme.app", map[string]any{})
				before = readersOf(t, r)
				for _, name := range []string{github, "legion-go-PEER-dispatch", "legion-go-PEER-dispatch-server", "legion-go-PEER-github"} {
					want[name] = filtersOf(before[name])
				}
				for _, name := range slices.Sorted(maps.Keys(before)) {
					t.Logf("T8526|NARROW|%s|before|%s|%s|acked %d|waiting %d", row, name, filtersOf(before[name]), before[name].AckFloor.Stream, before[name].NumPending)
				}
			}

			check := func(when string) {
				t.Helper()
				got := readersOf(t, r)
				for name, info := range got {
					t.Logf("T8526|NARROW|%s|%s|%s|%s|open pulls %d|acked %d|waiting %d|unacknowledged %d|again %d", row, when, name, filtersOf(info), info.NumWaiting,
						info.AckFloor.Stream, info.NumPending, info.NumAckPending, info.NumRedelivered)
					if filter, ok := want[name]; !ok {
						t.Errorf("%s: the reader %s is there, want it gone or never made", when, name)
					} else if filtersOf(info) != filter {
						t.Errorf("%s: %s reads %s, want %s", when, name, filtersOf(info), filter)
					}
					if info.NumRedelivered != 0 {
						t.Errorf("%s: %s got %d messages again, want none", when, name, info.NumRedelivered)
					}
					if old := before[name]; old != nil && !old.Created.Equal(info.Created) {
						t.Errorf("%s: %s was made again at %s, want the one of %s", when, name, info.Created, old.Created)
					}
					if old := before[name]; old != nil && !strings.HasPrefix(name, own) && (old.NumPending > info.NumPending || old.AckFloor != info.AckFloor) || name == github && old != nil && info.Delivered.Consumer != 0 {
						t.Errorf("%s: %s was read or moved: %+v, before %+v", when, name, info, old)
					}
				}
				for name := range want {
					if got[name] == nil {
						t.Errorf("%s: the reader %s is not there", when, name)
					}
				}
				if waiting != 0 && got[own+"dispatch"] != nil && got[own+"dispatch"].AckFloor.Stream < waiting {
					t.Errorf("%s: the event that waited for the first start is not acknowledged: %+v", when, got[own+"dispatch"].AckFloor)
				}
				refused := slices.Concat(linesNaming(r.logs.String(), "NATS refused the daemon a permission"), linesNaming(hub.ServerLog(), "Violation"))
				if len(refused) != 0 {
					t.Errorf("%s: the hub refused the daemon:\n%s", when, strings.Join(refused, "\n"))
				}
			}

			started := time.Now()
			r.boot()
			t.Logf("T8526|NARROW|%s|the start took %s", row, time.Since(started).Round(time.Millisecond))
			if waiting != 0 {
				r.handled(waiting)
			}
			requireScopedIntake(r, hub, 3)
			check("after the first start")
			deleted, failed := linesNaming(r.logs.String(), "earlier release's durable consumer is deleted"), linesNaming(r.logs.String(), "earlier release's durable consumer", "WARN")
			for _, line := range slices.Concat(deleted, failed) {
				t.Logf("T8526|NARROW|%s|log|%s", row, line)
			}
			if len(failed) != 0 {
				t.Errorf("the start could not delete an earlier reader: %s", failed)
			}
			if wanted := len(before) != 0; wanted != (len(deleted) == 1 && strings.Contains(deleted[0], server)) || len(deleted) > 1 {
				t.Errorf("the start says that it deleted %q, want %s alone where it was there (%t)", deleted, server, wanted)
			}
			if _, err := stream.Consumer(ctx, server); !errors.Is(err, jetstream.ErrConsumerNotFound) {
				t.Errorf("%s after the start: %v, want it gone", server, err)
			}
			if stopped := r.recorded(r.key(2)); (waiting != 0) != (stopped.StoppedBy == r.key(2)) {
				t.Errorf("the root whose park waited for the first start is %+v", stopped)
			}
			start := linesNaming(r.logs.String(), "legion daemon connects to NATS")
			if len(start) != 1 || !strings.Contains(start[0], `"scopedIntake":true`) || !strings.Contains(start[0], `"seed":"service-token"`) {
				t.Errorf("the start line is %q, want the scoped intake with the service token", start)
			}

			r.restart(nil)
			requireScopedIntake(r, hub, 4)
			check("after a second start")
			if intakeReaders != 9 {
				t.Errorf("a daemon has %d readers of its own, want 9: read the grant's rows again", intakeReaders)
			}
		})
	}
}
