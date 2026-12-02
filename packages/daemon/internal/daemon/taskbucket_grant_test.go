package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Drive the bucket's calls on two connections both admitted by the real auth service, and
// read the results as the hub's admin, who can distinguish a purge from a mere delete.
func TestTheTaskBucketCallsRunUnderTheAuthServicesDaemonGrant(t *testing.T) {
	t.Parallel()
	hub, admin, _ := tokenHub(t, readServiceToken)
	cfg := daemonGrantConfig(hub.URL())
	token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
	credential, err := natsauth.DaemonCredential("", tokenFile(t, token), cfg.NatsURLs, "", lookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	nc, err := chooseNATSConnection(credential, "")
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := testwait.Context(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("task bucket call: %v\nserver:\n%s", err, hub.ServerLog())
		}
	}
	connect := func() *nats.Conn {
		t.Helper()
		c, err := dialNATS(cfg, nc, log)
		check(err)
		t.Cleanup(c.Close)
		cid, err := c.GetClientID()
		check(err)
		if listed := hubConnections(t, hub, fmt.Sprintf("auth=true&cid=%d", cid)); len(listed) != 1 || listed[0].AuthorizedUser != tokenUser {
			t.Fatalf("connection was admitted as %+v, want %s", listed, tokenUser)
		}
		return c
	}
	one, two := connect(), connect()
	adminJS, err := jetstream.New(admin)
	check(err)
	const project = "example"
	const key = claim.Token("legion-example-infra-1-implementer")
	first, err := openTaskBucket(ctx, one, project, nc, log)
	check(err)
	stream, err := adminJS.Stream(ctx, legiontasks.Stream)
	check(err)
	epoch, revision, err := first.Write(ctx, key, 7)
	check(err)
	want := supervise.TaskValue{Number: 7, Epoch: epoch, Revision: revision}
	read := func(b *taskBucket) {
		t.Helper()
		got, found, err := b.Read(ctx, key)
		check(err)
		if !found || got != want {
			t.Fatalf("read %+v (found %t), want %+v", got, found, want)
		}
	}
	read(first) // DIRECT.GET while the bucket's direct reads are enabled.

	// Reopen with direct gets disabled to drive the stored-message API on the second
	// authenticated connection. Then exercise the compatibility update that nats.go can
	// send on a lost create race. Current servers add metadata that makes nats.go skip its
	// automatic update, so issue that call explicitly on the second daemon's client.
	legacy := stream.CachedInfo().Config
	legacy.AllowDirect = false
	_, err = adminJS.UpdateStream(ctx, legacy)
	check(err)
	second, err := openTaskBucket(ctx, two, project, nc, log)
	check(err)
	read(second) // STREAM.MSG.GET because this bucket handle has direct reads disabled.
	_, err = second.js.UpdateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket: legiontasks.Bucket, History: 1, Storage: jetstream.FileStorage, Replicas: legacy.Replicas,
	})
	check(err)
	info, err := stream.Info(ctx)
	check(err)
	if !info.Config.AllowDirect {
		t.Fatal("the second daemon did not update the stream's direct-read setting")
	}
	check(first.Delete(ctx, key))
	info, err = stream.Info(ctx, jetstream.WithSubjectFilter(keySubject(key)))
	check(err)
	if info.State.Subjects[keySubject(key)] != 1 {
		t.Fatal("the key did not have a delete marker before the purge")
	}

	// JetStream asks an ordered watch for flow-control replies as it replays a burst larger
	// than its window. Observe a reply on its wire subject, then see the whole replay and
	// the purge finish. The watch's stop must remove the consumer, too.
	kv, err := adminJS.KeyValue(ctx, legiontasks.Bucket)
	check(err)
	burst := append([]byte(`{"task":1}`), bytes.Repeat([]byte(" "), 64<<10)...)
	for i := range 40 {
		_, err = kv.Put(ctx, fmt.Sprintf("legion-elsewhere-infra-%d-implementer", i), burst)
		check(err)
	}
	fc, err := admin.SubscribeSync("$JS.FC." + legiontasks.Stream + ".>")
	check(err)
	defer fc.Unsubscribe()
	check(admin.Flush())
	watching, stop := context.WithCancel(ctx)
	defer stop()
	sup := newSupervisor(watching, nil, project, t.TempDir(), log)
	watched := make(chan error, 1)
	go func() {
		replayed, err := first.watchOnce(watching, sup, supervise.TaskValueBoot, bucketCheck, time.Nanosecond)
		if !replayed {
			err = fmt.Errorf("task bucket watch did not replay: %w", err)
		}
		watched <- err
	}()
	if _, err := fc.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("no flow-control reply: %v\n%s", err, hub.ServerLog())
	}
	testwait.Eventually(t, "the watch to purge the old marker", func() bool {
		info, err := stream.Info(ctx, jetstream.WithSubjectFilter(keySubject(key)))
		check(err)
		return info.State.Subjects[keySubject(key)] == 0 && info.State.Consumers == 1
	})
	stop()
	if err := testwait.Receive(t, "the bucket watch to stop", watched); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopping the watch: %v", err)
	}
	testwait.Eventually(t, "the watch's consumer to be deleted", func() bool {
		info, err := stream.Info(ctx)
		check(err)
		return info.State.Consumers == 0
	})
	if refusals := tokenPermissionRefusals(logs, hub); refusals != "" {
		t.Fatalf("the hub refused a bucket call:\n%s", refusals)
	}
	requirePresentedTheFilesToken(t, hub.Tokens(), token)
}
