package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testnatsinprocess"
	"golang.org/x/tools/go/packages"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestScopedReadFindsFirstStoredMessageAfterBoundary(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const logical = "legion-go-ACME-wake-project"
	const filter = "private.ACME.notifications.legion.acme.wake"
	const foreign = "private.PEER.notifications.legion.peer.wake"
	const probe = "ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project-probe"
	probeSeed, probeKey := testnkeys.User(t)
	adminSeed, adminKey := testnkeys.User(t)
	_, url := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: probeKey, Permissions: `{publish: {allow: [
			"$JS.API.CONSUMER.CREATE.` + probe + `.` + filter + `",
			"$JS.API.CONSUMER.MSG.NEXT.` + probe + `"
		]}, subscribe: {allow: ["_INBOX.>"]}}`},
		testnats.NkeyUser{Public: adminKey})
	admin := jetStreamAs(t, url, adminSeed, "store fixture")
	scoped := jetStreamAs(t, url, probeSeed, "scoped probe")
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"private.*.notifications.legion.*.wake"},
	})
	consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: consumernames.FreshName(logical), FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the real durable: %v", err)
	}
	info := consumer.CachedInfo()
	for i, subject := range []string{filter, foreign, filter, filter, foreign} {
		msg := &nats.Msg{Subject: subject, Data: []byte("only the store keeps this payload")}
		if i == 2 {
			msg.Header = nats.Header{"Status": {"503"}}
		}
		if _, err := admin.PublishMsg(ctx, msg); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}

	var reads scopedReads
	for _, tc := range []struct {
		name        string
		after, want uint64
	}{
		{name: "first-not-latest", after: 1, want: 3},
		{name: "same-boundary-again", after: 1, want: 3},
		{name: "strictly-after-new-boundary", after: 3, want: 4},
		{name: "only-foreign-message-after-boundary", after: 4},
		{name: "boundary-beyond-end", after: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := reads.firstStoredAfter(ctx, scoped, info, tc.after)
			if err != nil {
				t.Fatalf("read after %d: %v", tc.after, err)
			}
			if tc.want == 0 && got != nil {
				t.Fatalf("read after %d: got %+v, want no message", tc.after, got)
			}
			if tc.want != 0 && (got == nil || got.Sequence != tc.want || len(got.Data) != 0) {
				t.Fatalf("read after %d: got %+v, want sequence %d and no payload", tc.after, got, tc.want)
			}
		})
	}
	testwait.Until(t, "the last ephemeral read probe to expire", func() (error, bool) {
		_, err := stream.Consumer(ctx, logical+"-probe")
		return err, errors.Is(err, jetstream.ErrConsumerNotFound)
	})
}

func TestScopedReadConfirmsAbsenceAtTheStreamLeader(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnatsinprocess.StartCluster(t, 3)
	conn, err := nats.Connect(cluster.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const subject = "notifications.github.acme.widget.pr.42"
	testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.github.>"}, Replicas: 3,
	})
	ack := publish(t, js, subject, []byte("retained GitHub fact"))
	info := &jetstream.ConsumerInfo{
		Stream: notificationStream,
		Config: jetstream.ConsumerConfig{FilterSubject: "notifications.github.>"},
	}
	if err := confirmScopedEmpty(ctx, js, info, "legion-go-ACME-github-probe-leader", ack.Sequence-1); err == nil ||
		!strings.Contains(err.Error(), "the stream leader did not confirm") {
		t.Fatalf("the leader reported an empty read before the stored message: %v", err)
	}
	if err := confirmScopedEmpty(ctx, js, info, "legion-go-ACME-github-probe-leader", ack.Sequence); err != nil {
		t.Fatalf("the leader did not confirm an empty read after the only message: %v", err)
	}
}

func TestScopedReadFindsTheLastMessageOnItsFilterAtTheStreamLeader(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnatsinprocess.StartCluster(t, 3)
	conn, err := nats.Connect(cluster.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}, Replicas: 3,
	})
	info := &jetstream.ConsumerInfo{
		Name: "legion-go-ACME-dispatch", Stream: notificationStream,
		Config: jetstream.ConsumerConfig{FilterSubject: "notifications.dispatch.issue.>"},
	}
	var reads scopedReads
	if last, err := reads.lastStored(ctx, js, info); err != nil || last != 0 {
		t.Fatalf("the last message of a filter with none stored = %d, %v; want none", last, err)
	}
	publish(t, js, "notifications.dispatch.issue.ACME-1.issue.updated", []byte("the project's own issue"))
	last := publish(t, js, "notifications.dispatch.issue.PEER-2.issue.updated", []byte("another project's public issue"))
	publish(t, js, "private.PEER.notifications.dispatch.issue.PEER-3.issue.updated", []byte("another project's private issue"))
	publish(t, js, "notifications.github.acme.widget.pr.42", []byte("another family's message"))
	if got, err := reads.lastStored(ctx, js, info); err != nil || got != last.Sequence {
		t.Fatalf("the filter's last message = %d, %v; want %d: the later messages are on other filters", got, err, last.Sequence)
	}
}

func TestGitHubCutoffProbeReadsAcrossContainmentAccounts(t *testing.T) {
	t.Parallel()
	legacy := natsgrant.Daemon()
	scoped, err := natsgrant.WithinProjects(legacy, []string{"CAPTURE"}, daemonGrantAccount)
	if err != nil {
		t.Fatal(err)
	}
	permissions := func(grant natsgrant.Permissions) []byte {
		t.Helper()
		type permission struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny,omitempty"`
		}
		var data bytes.Buffer
		encoder := json.NewEncoder(&data)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(map[string]permission{
			"publish":   {Allow: grant.Publish, Deny: grant.PublishDeny},
			"subscribe": {Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}); err != nil {
			t.Fatal(err)
		}
		return bytes.TrimSpace(data.Bytes())
	}
	dir := t.TempDir()
	config := fmt.Sprintf(`
	listen: "127.0.0.1:-1"
	jetstream: {store_dir: %q}
	accounts {
	  JETSTREAM {
	    jetstream: enabled
	    users: [{user: fixture_store, password: fixture}]
	    exports: [
	      {accounts: [CLIENTS], service: "$JS.API.INFO"}
	      {accounts: [CLIENTS], service: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"}
	      {accounts: [CLIENTS], service: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*", response_type: stream}
	      {accounts: [CLIENTS], stream: "_INBOX.notifications.>"}
	    ]
	  }
	  CLIENTS {
	    users: [
	      {user: fixture_legacy, password: fixture, permissions: %s}
	      {user: fixture_scoped, password: fixture, permissions: %s}
	    ]
	    imports: [
	      {service: {account: JETSTREAM, subject: "$JS.API.INFO"}}
	      {service: {account: JETSTREAM, subject: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"}}
	      {service: {account: JETSTREAM, subject: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*"}}
	      {stream: {account: JETSTREAM, subject: "_INBOX.notifications.>"}}
	    ]
	  }
	}`, dir, permissions(legacy), permissions(scoped))
	path := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := natsserver.ProcessConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broker, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go broker.Start()
	t.Cleanup(broker.Shutdown)
	if !broker.ReadyForConnections(10 * time.Second) {
		t.Fatal("the split-account broker did not start")
	}
	connect := func(user, prefix string) jetstream.JetStream {
		t.Helper()
		conn, err := nats.Connect(broker.ClientURL(), nats.UserInfo(user, "fixture"), nats.CustomInboxPrefix(prefix))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		return js
	}
	const github = "notifications.github.acme.widgets.pr.86"
	const other = "notifications.dispatch.issue.OTHER-1.issue.updated"
	admin := connect("fixture_store", "_INBOX")
	testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	after := publish(t, admin, github, nil)
	due := publish(t, admin, github, nil)
	cut := publish(t, admin, other, nil)
	later := publish(t, admin, github, nil)
	if !(after.Sequence < due.Sequence && due.Sequence < cut.Sequence && cut.Sequence < later.Sequence) {
		t.Fatal("the fixture did not place matching events on both sides of the cutoff")
	}
	for _, tc := range []struct {
		mode   string
		user   string
		inbox  string
		config jetstream.ConsumerConfig
	}{
		{"without scoped intake", "fixture_legacy", "_INBOX", jetstream.ConsumerConfig{
			Name: "legion-go-OTHER-github", FilterSubjects: []string{"notifications.github.acme.>", "notifications.github.peer.>"},
		}},
		{"with scoped intake", "fixture_scoped", natsgrant.InboxPrefix(daemonGrantAccount), jetstream.ConsumerConfig{
			Name: "legion-go-CAPTURE-github", FilterSubject: "notifications.github.>",
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
			defer cancel()
			info := &jetstream.ConsumerInfo{Stream: notificationStream, Name: tc.config.Name, Config: tc.config}
			var reads scopedReads
			got, err := reads.lastStoredThrough(ctx, connect(tc.user, tc.inbox), info, after.Sequence, cut.Sequence)
			if err != nil || got != due.Sequence {
				t.Fatalf("cutoff proof across accounts = %d, %v, want sequence %d before the cut", got, err, due.Sequence)
			}
		})
	}
}

func TestTheIntakeReadsTheStreamOnlyThroughReadNotificationStream(t *testing.T) {
	t.Parallel()
	dir := testcheckout.Dir(t)
	sites := streamReadSites(t, dir, nil)
	if len(sites.inside) != 1 {
		t.Fatalf("UNKNOWN: the walk found %v in readNotificationStream, want its one stream read", sites.inside)
	}
	if len(sites.outside) != 0 {
		t.Fatalf("intake code reads stream info outside readNotificationStream: %v", sites.outside)
	}
	planted := filepath.Join(dir, "planted_stream_read.go")
	source := []byte(`package intake

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

func plantedStreamRead(ctx context.Context, js jetstream.JetStream) {
	if stream, err := js.Stream(ctx, notificationStream); err == nil {
		_, _ = stream.Info(ctx)
	}
}

var plantedStreamLiteral = func(ctx context.Context, js jetstream.JetStream) {
	_, _ = js.Stream(ctx, notificationStream)
}
`)
	got := streamReadSites(t, dir, map[string][]byte{planted: source}).outside
	want := []string{
		"planted_stream_read.go:10 (github.com/nats-io/nats.go/jetstream.StreamManager).Stream",
		"planted_stream_read.go:11 (github.com/nats-io/nats.go/jetstream.Stream).Info",
		"planted_stream_read.go:16 (github.com/nats-io/nats.go/jetstream.StreamManager).Stream",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the walk over planted stream reads found %v, want %v", got, want)
	}
}

type streamReads struct{ inside, outside []string }

func streamReadSites(t *testing.T, dir string, overlay map[string][]byte) streamReads {
	t.Helper()
	loaded, err := packages.Load(&packages.Config{
		Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps,
	}, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].TypesInfo == nil || packages.PrintErrors(loaded) != 0 {
		t.Fatalf("UNKNOWN: cannot load the intake package's types: %d packages", len(loaded))
	}
	pkg := loaded[0]
	var sites streamReads
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			inside := isFunc && fn.Recv == nil && fn.Name.Name == "readNotificationStream"
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				method, ok := pkg.TypesInfo.Uses[selector.Sel].(*types.Func)
				if !ok || !readsStreamInfo(method) {
					return true
				}
				at := pkg.Fset.Position(call.Pos())
				site := fmt.Sprintf("%s:%d %s", filepath.Base(at.Filename), at.Line, method.FullName())
				if inside {
					sites.inside = append(sites.inside, site)
				} else {
					sites.outside = append(sites.outside, site)
				}
				return true
			})
		}
	}
	return sites
}

func readsStreamInfo(method *types.Func) bool {
	if method.Pkg() == nil || !strings.HasPrefix(method.Pkg().Path(), "github.com/nats-io/nats.go") {
		return false
	}
	switch method.Name() {
	case "Stream", "StreamInfo", "StreamNameBySubject", "StreamNames", "Streams", "StreamsInfo", "ListStreams":
		return true
	case "Info":
		receiver := method.Type().(*types.Signature).Recv()
		if receiver == nil {
			return false
		}
		named, ok := types.Unalias(receiver.Type()).(*types.Named)
		return ok && named.Obj().Name() == "Stream"
	}
	return false
}
