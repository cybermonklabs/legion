//go:build linux

package helper

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARepeatedSessionHeldWithNothingChangedAsksAgainAnHourLater(t *testing.T) {
	t.Parallel()
	const heldName = "99999999-8888-4777-8666-555555555556"
	f := newFakeBroker(t)
	f.heldSessions = map[string]bool{heldName: true}
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	fake := clocktest.New(time.Now())
	srv := &Server{
		Registry: NewRegistry(filepath.Join(t.TempDir(), "sessions.json")),
		Broker: &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"),
			MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Log: log, SignIns: &holderSignIns{}, Clock: clocktest.New(time.Now())},
		Hostname: "testhost", PeerOf: PeerOf, Log: log, MinRenew: time.Second, Clock: fake,
	}
	t.Cleanup(srv.Broker.Close)
	if _, err := srv.Broker.Login(context.Background(), "testhost"); err != nil {
		t.Fatalf("login: %v", err)
	}
	fireFirstPoll(t, srv.Broker)
	waitFor(t, func() bool { return srv.Broker.LoginStatus().State == "issued" })
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(os.Getpid(), 1, SessionRuntimeID(heldName), heldName, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.enrollLoop(ctx, sess)
	}()
	t.Cleanup(func() {
		srv.Registry.Close()
		cancel()
		testwait.Receive(t, "the enroll loop to return once the row cancelled it", done)
	})
	posts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.posts)
	}

	first := fake.Now().Add(time.Second)
	fake.AwaitArmedAt(t, "the enroll retry's first wait, a second from now", first)
	fake.Set(first)
	hour := first.Add(time.Hour - 2*time.Second)
	fake.AwaitArmedWhere(t, "the second refusal's wait for a change, an hour at most", func(armed []time.Time) bool {
		return posts() == 2 && slices.ContainsFunc(armed, hour.Equal)
	})
	fake.Set(hour.Add(-time.Second))
	fake.AwaitArmedWhere(t, "the change poll just before the hour", func(armed []time.Time) bool {
		return len(armed) == 2 && slices.ContainsFunc(armed, hour.Equal)
	})
	if n := posts(); n != 2 {
		t.Fatalf("%d enroll POSTs a second before the hour, with nothing changed, want two: a refusal nothing can change is not asked again sooner", n)
	}
	fake.Set(hour)
	retry := hour.Add(2 * time.Second)
	fake.AwaitArmedAt(t, "the retry's own wait at the hour", retry)
	fake.Set(retry)
	testwait.Until(t, "the third enroll, an hour after the second", func() (bool, bool) {
		third := posts() == 3
		return third, third
	})
}
