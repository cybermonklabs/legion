package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func holdPrivateListRead(t *testing.T, rig *privateRig) (*testnats.Withheld, <-chan struct{}) {
	t.Helper()
	proxy := testnats.StartProxy(t, rig.url)
	conn := testnats.Connect(t, proxy.URL())
	t.Cleanup(conn.Close)
	rig.private.conn = func() *natsgo.Conn { return conn }
	held := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket, "")
	t.Cleanup(held.Release)
	done := make(chan struct{})
	go func() {
		rig.private.refresh(t.Context())
		close(done)
	}()
	testwait.Receive(t, "the private-list read to reach the stream-info request", held.Held())
	return held, done
}

func TestAPrivateListReadTakingTwentyFiveSecondsLeavesFiveSecondsOfFreshness(t *testing.T) {
	t.Parallel()
	for _, noBucket := range []bool{false, true} {
		name := "synced list"
		if noBucket {
			name = "absent bucket"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			rig := newPrivateRigWith(t, privateRigOptions{now: fake.Now, unread: true, noBucket: noBucket})
			want := []string{"PRIV"}
			var absent int64
			if noBucket {
				want, absent = nil, 1
			} else if _, err := rig.bucket.Put("PRIV", []byte("private")); err != nil {
				t.Fatal(err)
			}
			held, done := holdPrivateListRead(t, rig)
			fake.Advance(25 * time.Second)
			held.Release()
			testwait.Receive(t, "the delayed private-list read to finish", done)
			if got, known := rig.private.current(); !known || !slices.Equal(got, want) {
				t.Fatalf("after the 25-second read: list = %v, known %t; want %v, known", got, known, want)
			}
			if got := rig.private.absent(); got != absent {
				t.Errorf("after the read: absent = %d, want %d", got, absent)
			}
			fake.Advance(5*time.Second - time.Nanosecond)
			if _, known := rig.private.current(); !known {
				t.Fatal("the list became unknown before thirty seconds from read start")
			}
			fake.Advance(time.Nanosecond)
			if got, known := rig.private.current(); known {
				t.Errorf("at thirty seconds from read start the listener still acts on %v; want the read's five seconds of remaining freshness to have ended", got)
			}
			if unknown, absent := rig.private.unknown(), rig.private.absent(); unknown != 1 || absent != 0 {
				t.Errorf("at thirty seconds from read start: unknown = %d, absent = %d; want 1, 0", unknown, absent)
			}
		})
	}
}

func TestAPrivateListExpiresWhenEitherClockReachesThirtySeconds(t *testing.T) {
	t.Parallel()
	base := time.Now()
	fake := clocktest.New(base)
	rig := newPrivateRigWith(t, privateRigOptions{now: fake.Now})
	rig.makePrivate(t, "PRIV")
	token := rig.namedToken(privIntruder, "INFRA")
	for _, row := range []struct {
		name  string
		now   time.Time
		known bool
	}{
		{"both clocks just before thirty seconds", base.Add(30*time.Second - time.Nanosecond), true},
		{"wall just before thirty seconds with monotonic fixed", clocktest.AfterSleep(t, base, 30*time.Second-time.Nanosecond), true},
		{"both clocks at thirty seconds", base.Add(30 * time.Second), false},
		{"wall at thirty seconds with monotonic fixed", clocktest.AfterSleep(t, base, 30*time.Second), false},
		{"wall jumps thirty-one seconds with monotonic fixed", clocktest.AfterSleep(t, base, 31*time.Second), false},
		{"wall moves backward with thirty seconds of monotonic age", clocktest.AfterSleep(t, base.Add(30*time.Second), -time.Hour), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake.Set(row.now)
			if got, known := rig.private.current(); known != row.known || (known && !slices.Equal(got, []string{"PRIV"})) {
				t.Errorf("list = %v, known %t; want [PRIV] known %t", got, known, row.known)
			}
			answer := rig.call(t, http.MethodGet, token, "/v1/roles/"+privRole, "")
			if row.known {
				requireStatus(t, answer, http.StatusForbidden, "the read of PRIV's role while the list is fresh")
			} else {
				requirePrivateListOutage(t, answer, "the read of PRIV's role after either clock reaches the freshness limit")
			}
		})
	}
}

func TestAPrivateListRelistsWhenEitherClockReachesItsLimit(t *testing.T) {
	t.Parallel()
	for _, wallOnly := range []bool{false, true} {
		name := "monotonic age despite a backward wall jump"
		if wallOnly {
			name = "wall age with monotonic fixed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := time.Now()
			fake := clocktest.New(base)
			rig := newPrivateRigWith(t, privateRigOptions{now: fake.Now})
			rig.makePrivate(t, "OLD")
			kv := rig.private.kv
			stream, err := kv.Streams().Stream(t.Context(), "KV_"+bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatal(err)
			}
			rig.private.kv = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), unchangedPrivateListStreams{
				JetStream: kv.Streams(), info: stream.CachedInfo(),
			})
			if _, err := rig.bucket.Put("LOST", []byte("private")); err != nil {
				t.Fatal(err)
			}
			for _, age := range []time.Duration{bus.PrivateProjectsListedFor - time.Nanosecond, bus.PrivateProjectsListedFor} {
				now := clocktest.AfterSleep(t, base.Add(age), -time.Hour)
				if wallOnly {
					now = clocktest.AfterSleep(t, base, age)
				}
				fake.Set(now)
				rig.read(t)
				want := []string{"OLD"}
				if age == bus.PrivateProjectsListedFor {
					want = []string{"LOST", "OLD"}
				}
				if got, known := rig.private.current(); !known || !slices.Equal(got, want) {
					t.Errorf("at %s: list = %v, known %t; want %v, known", age, got, known, want)
				}
			}
		})
	}
}

func TestAPrivateListRelistWindowStartsBeforeTheRead(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newPrivateRigWith(t, privateRigOptions{now: fake.Now, unread: true})
	if _, err := rig.bucket.Put("OLD", []byte("private")); err != nil {
		t.Fatal(err)
	}
	held, done := holdPrivateListRead(t, rig)
	fake.Advance(bus.PrivateProjectsListedFor - time.Second)
	held.Release()
	testwait.Receive(t, "the delayed private-list read to finish", done)
	if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"OLD"}) {
		t.Fatalf("after the delayed read: list = %v, known %t; want [OLD], known", got, known)
	}
	kv := rig.private.kv
	stream, err := kv.Streams().Stream(t.Context(), "KV_"+bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	rig.private.kv = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), unchangedPrivateListStreams{
		JetStream: kv.Streams(), info: stream.CachedInfo(),
	})
	if _, err := rig.bucket.Put("LOST", []byte("private")); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Second - time.Nanosecond)
	rig.read(t)
	if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"OLD"}) {
		t.Fatalf("just before the limit from read start: list = %v, known %t; want [OLD], known", got, known)
	}
	fake.Advance(time.Nanosecond)
	rig.read(t)
	if got, known := rig.private.current(); !known || !slices.Equal(got, []string{"LOST", "OLD"}) {
		t.Errorf("at the limit from read start: list = %v, known %t; want [LOST OLD], known", got, known)
	}
}

func TestAPrivateListWithoutReadTimesIsUnknown(t *testing.T) {
	t.Parallel()
	for _, now := range []time.Time{{}, time.Now()} {
		private := newPrivateProjects(nil, nil)
		private.now = func() time.Time { return now }
		private.view.Store(&privateProjectsView{known: true, absent: true})
		if got, known := private.current(); known {
			t.Errorf("with no read timestamps and now %v: list = %v, known; want unknown", now, got)
		}
		if unknown, absent := private.unknown(), private.absent(); unknown != 1 || absent != 0 {
			t.Errorf("with no read timestamps and now %v: unknown = %d, absent = %d; want 1, 0", now, unknown, absent)
		}
	}
}
