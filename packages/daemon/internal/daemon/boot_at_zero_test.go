package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootAtZeroUnderAUserWithNoBucketGrantStartsAndTouchesNoBucket(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Daemon()
	grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool {
		return subject == "$JS.API.INFO" || strings.Contains(subject, legiontasks.Bucket)
	})
	uri, seed, _, logs := taskBucketPermissionServer(t, grant)
	cfg := workflowConfig(t, uri)
	cfg.NatsDaemonNkeySeedFile = testnkeys.SeedFile(t, seed+"\n")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	opened := make(chan *supervisor, 1)
	o.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		opened <- sup
	}
	d := startDaemon(t, cfg, o)
	sup := testwait.Receive(t, "the daemon's supervision", opened)
	if sup.deps.TaskTakeContract != 0 || sup.deps.TaskValues != nil {
		t.Fatalf("production boot holds take contract %d and task values %T; want zero and no bucket", sup.deps.TaskTakeContract, sup.deps.TaskValues)
	}
	d.stop()
	if calls := linesNaming(logs.String(), legiontasks.Bucket); len(calls) != 0 {
		t.Fatalf("the boot at zero touched the task bucket:\n%s", strings.Join(calls, "\n"))
	}
}

// The same traced hub drives the refused take boot and the production boot without a bucket grant.
func taskBucketPermissionServer(t *testing.T, grant natsgrant.Permissions) (uri, daemonSeed, paneSeed string, logs *syncBuffer) {
	t.Helper()
	daemonSeed, daemonKey := testnkeys.User(t)
	paneSeed, paneKey := testnkeys.User(t)
	adminSeed, adminKey := testnkeys.User(t)
	logs = &syncBuffer{}
	s, err := server.NewServer(&server.Options{
		Host: testnats.LoopbackIP().String(), Port: -1, JetStream: true, StoreDir: t.TempDir(),
		Nkeys: []*server.NkeyUser{
			{Nkey: adminKey},
			{Nkey: daemonKey, Permissions: &server.Permissions{
				Publish: &server.SubjectPermission{Allow: grant.Publish}, Subscribe: &server.SubjectPermission{Allow: grant.Subscribe},
			}},
			{Nkey: paneKey, Permissions: &server.Permissions{
				Publish:   &server.SubjectPermission{Allow: []string{"$JS.API.INFO"}},
				Subscribe: &server.SubjectPermission{Allow: []string{nats.InboxPrefix + ">"}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.SetLoggerV2(bucketServerLog{logs}, true, true, false)
	s.Start()
	t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatalf("start the task-bucket permission server:\n%s", logs.String())
	}
	uri = s.ClientURL()
	admin, err := natsauth.Connect([]string{uri}, adminSeed, t.Name()+" admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	createDaemonNotificationStream(t, js)
	return uri, daemonSeed, paneSeed, logs
}

// Record server trace as well as violations so a call that succeeds cannot escape the zero-boot check.
type bucketServerLog struct{ *syncBuffer }

func (l bucketServerLog) record(format string, args ...any) {
	_, _ = fmt.Fprintf(l.syncBuffer, format+"\n", args...)
}
func (l bucketServerLog) Noticef(f string, a ...any) { l.record(f, a...) }
func (l bucketServerLog) Warnf(f string, a ...any)   { l.record(f, a...) }
func (l bucketServerLog) Fatalf(f string, a ...any)  { l.record(f, a...) }
func (l bucketServerLog) Errorf(f string, a ...any)  { l.record(f, a...) }
func (l bucketServerLog) Debugf(f string, a ...any)  { l.record(f, a...) }
func (l bucketServerLog) Tracef(f string, a ...any)  { l.record(f, a...) }
