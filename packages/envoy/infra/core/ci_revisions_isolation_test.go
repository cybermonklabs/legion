package core_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const ciRevisionsReaderInbox = natsgrant.ReplyRoot + "._test_ci_revisions"

// isolationGrants lists every exported grant function, including each operator phase. The parser
// below holds this list to the package's declarations, not a second list of expected functions.
// Evidence-state isolation can use the same rendered users and refusal helpers once its grants exist.
func isolationGrants(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	session, err := natsgrant.Session("isolation-session")
	require.NoError(t, err)
	edge, err := natsgrant.Edge("isolation", []string{"PRIV"})
	require.NoError(t, err)
	proofFrontier, err := natsgrant.ProofFrontier([]string{"PRIV"})
	require.NoError(t, err)
	grants := map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("isolation"),
		"ListenerHost":        natsgrant.ListenerHost("isolation"),
		"WebhookListener":     natsgrant.WebhookListener("isolation"),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("isolation"),
		"Dispatch":            natsgrant.Dispatch("isolation"),
		"Host":                natsgrant.Host("isolation"),
		"Edge":                edge,
		"Session":             session,
		"SessionPattern":      natsgrant.SessionPattern(),
		"Daemon":              natsgrant.Daemon(),
		"Measure":             natsgrant.Measure(),
		"JSRead":              natsgrant.JSRead(),
		"StepDown":            natsgrant.StepDown(),
		"OSSVFind":            natsgrant.OSSVFind(),
		"OSSVFindConsumers":   natsgrant.OSSVFindConsumers(),
		"HoldProbe":           natsgrant.HoldProbe(),
		"Operator/released":   natsgrant.Operator(natsgrant.OperatorPhaseReleased),
		"Operator/prepare":    natsgrant.Operator(natsgrant.OperatorPhasePrepare),
		"Operator/held":       natsgrant.Operator(natsgrant.OperatorPhaseHeld),
		"Topology":            natsgrant.Topology(),
		"ProofFrontier":       proofFrontier,
	}
	dir := filepath.Join("..", "..", "natsgrant")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	declared, listed := map[string]bool{}, map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, entry.Name()), nil, 0)
		require.NoError(t, err)
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			for _, field := range fn.Type.Results.List {
				if result, ok := field.Type.(*ast.Ident); ok && result.Name == "Permissions" {
					declared[fn.Name.Name] = true
				}
			}
		}
	}
	require.NotEmpty(t, declared, "the parser found no grant function")
	for call := range grants {
		name, _, _ := strings.Cut(call, "/")
		require.True(t, declared[name], "isolationGrants lists undeclared grant %s", call)
		listed[name] = true
	}
	for name := range declared {
		require.True(t, listed[name], "unlisted grant function %s: add its effective user to isolationGrants", name)
	}
	return grants
}

// isolationServer uses the production authorization renderer, including its account/import layout
// ($G, no imports today), not privateRender or a hypothetical multi-account fixture. It preserves
// both allow and deny rules. Each grant gets its own real user and connection.
func isolationServer(t *testing.T, grants map[string]natsgrant.Permissions) (string, map[string]string, *natsgo.Conn) {
	t.Helper()
	seeds := map[string]string{}
	var users []core.User
	for _, call := range sortedGrantNames(grants) {
		seed, key := testnats.User(t)
		seeds[call] = seed
		grant := grants[call]
		publish := core.Rules{Allow: grant.Publish, Deny: grant.PublishDeny}
		subscribe := core.Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny}
		users = append(users, core.User{Name: fmt.Sprintf("isolation-%d", len(users)), NKey: key,
			Publish: &publish, Subscribe: &subscribe, HasSeed: true})
	}
	adminSeed, key := testnats.User(t)
	all := core.Rules{Allow: []string{">"}}
	users = append(users, core.User{Name: "isolation-admin", NKey: key, Publish: &all, Subscribe: &all, HasSeed: true})
	config, err := (core.Authorization{Users: users}).Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return uri, seeds, isolationConnect(t, uri, adminSeed, natsgrant.ReplyRoot+"._test_admin")
}

func sortedGrantNames(grants map[string]natsgrant.Permissions) []string {
	names := make([]string, 0, len(grants))
	for name := range grants {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func isolationConnect(t *testing.T, uri, seed, prefix string) *natsgo.Conn {
	t.Helper()
	var options []natsgo.Option
	if prefix != "" {
		options = append(options, natsgo.CustomInboxPrefix(prefix))
	}
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append(options,
		natsgo.Name(t.Name()), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, _ error) {}))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

// A refusal must be the server's permission violation naming this exact operation and subject,
// never a timeout, a nonexistent resource, or an earlier probe's error.
func isolationRefused(t *testing.T, conn *natsgo.Conn, subscribe bool, subject string) {
	t.Helper()
	operation := "Publish"
	if subscribe {
		operation = "Subscription"
		_, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
	} else {
		require.NoError(t, conn.Publish(subject, nil))
	}
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	err := conn.LastError()
	if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), fmt.Sprintf("%s to %q", operation, subject)) {
		t.Errorf("the server did not refuse %s to %q; last error: %v", operation, subject, err)
	}
}

func TestCIRevisionsReaderIsolationIncludesAccountImports(t *testing.T) {
	t.Parallel()
	// listenerGrant's STREAM.CREATE and STREAM.UPDATE on ENVOY_NOTIFICATIONS stay open at this
	// head. They can source ENVOY_CI_REVISIONS or KV_envoy_ci_evidence into a stream a shared user
	// reads. Only the stream-grant cut before publishing starts closes that route; this test
	// does not claim it closed.
	t.Log("listenerGrant's STREAM.CREATE and STREAM.UPDATE on ENVOY_NOTIFICATIONS stay open at this head, can source ENVOY_CI_REVISIONS or KV_envoy_ci_evidence into a stream a shared user reads, and close only at the stream-grant cut before publishing starts; this test does not claim that route closed")
	grants := isolationGrants(t)
	const stream = cievidence.RevisionsStream
	for _, row := range []struct{ name, inbox string }{{"test-reader", ciRevisionsReaderInbox}, {"control-reader", "_INBOX"}} {
		grants[row.name] = natsgrant.Permissions{
			Publish:   []string{"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + row.name},
			Subscribe: []string{row.inbox + ".>"},
		}
	}
	uri, seeds, admin := isolationServer(t, grants)
	ctx := testnats.Context(t)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	revisions, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: stream,
		Subjects: []string{cievidence.RevisionsSubjects}, Retention: jetstream.InterestPolicy,
		Discard: jetstream.DiscardNew, Duplicates: 2 * time.Minute, MaxBytes: 1 << 20,
		AllowDirect: true, Storage: jetstream.FileStorage, Replicas: 1})
	require.NoError(t, err)
	for _, durable := range []string{"test-reader", "control-reader"} {
		_, err := revisions.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
	}
	head := cievidence.Head{Owner: "o", Repo: "r", SHA: "sha"}
	subject := cievidence.HeadSubject(head)
	text, err := cievidence.EncodeRevision(cievidence.Revision{Seq: 1, LowestSeq: 1,
		Record: cievidence.Record{Head: head, CheckRuns: []cievidence.CheckRun{}, Statuses: []cievidence.Status{}}})
	require.NoError(t, err)
	for _, name := range []string{"WebhookListener", "WebhookListenerHost"} {
		writer := isolationConnect(t, uri, seeds[name], "")
		publishing, err := jetstream.New(writer, testnats.RequestTimeout(t))
		require.NoError(t, err)
		_, err = publishing.Publish(ctx, subject, text, jetstream.WithExpectStream(stream))
		require.NoError(t, err, "%s publishes an acknowledged revision", name)
	}
	// Successful controls establish that stored-message and direct gets reach real payloads.
	stored, err := admin.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+stream, []byte(`{"seq":1}`))
	require.NoError(t, err)
	var response struct {
		Message struct {
			Data []byte `json:"data"`
		} `json:"message"`
	}
	require.NoError(t, json.Unmarshal(stored.Data, &response))
	require.Equal(t, text, response.Message.Data)
	direct, err := admin.RequestWithContext(ctx, "$JS.API.DIRECT.GET."+stream+"."+subject, nil)
	require.NoError(t, err)
	require.Equal(t, text, direct.Data)

	for _, name := range sortedGrantNames(grants) {
		if name == "test-reader" || name == "control-reader" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			prefix := map[string]string{"JSRead": natsgrant.JSReadInbox, "Measure": natsgrant.MeasureInbox,
				"Operator/held": natsgrant.OperatorInbox, "Operator/prepare": natsgrant.OperatorInbox,
				"Operator/released": natsgrant.OperatorInbox, "StepDown": natsgrant.StepDownInbox,
				"Topology": natsgrant.TopologyInbox, "ProofFrontier": natsgrant.ProofFrontierInbox}[name]
			conn := isolationConnect(t, uri, seeds[name], prefix)
			isolationRefused(t, conn, true, cievidence.RevisionsSubjects)
			isolationRefused(t, conn, true, subject)
			for _, api := range []string{
				"CONSUMER.CREATE." + stream, "CONSUMER.CREATE." + stream + ".probe",
				"CONSUMER.CREATE." + stream + ".probe." + subject, "CONSUMER.DURABLE.CREATE." + stream + ".probe",
				"CONSUMER.MSG.NEXT." + stream + ".test-reader", "STREAM.MSG.GET." + stream,
				"DIRECT.GET." + stream, "DIRECT.GET." + stream + "." + subject,
				"STREAM.SNAPSHOT." + stream, "STREAM.CREATE." + stream, "STREAM.UPDATE." + stream,
			} {
				// The provisioning Job's identity creates and updates the stream it declares, a
				// management operation of its own (natsgrant.Topology), and is refused every other
				// route here, a consumer create of any durable but Dispatch's among them.
				if name == "Topology" && (api == "STREAM.CREATE."+stream || api == "STREAM.UPDATE."+stream) {
					continue
				}
				isolationRefused(t, conn, false, "$JS.API."+api)
			}
			if name == "JSRead" || name == "Measure" {
				monitor, err := jetstream.New(conn, testnats.RequestTimeout(t))
				require.NoError(t, err)
				info, err := monitor.Stream(ctx, stream)
				require.NoError(t, err, "monitoring keeps stream info")
				require.Equal(t, []string{cievidence.RevisionsSubjects}, info.CachedInfo().Config.Subjects)
				consumer, err := monitor.Consumer(ctx, stream, "test-reader")
				require.NoError(t, err, "monitoring keeps consumer info")
				require.Equal(t, "test-reader", consumer.CachedInfo().Name)
			}
			if name == "Topology" {
				// It keeps its declared operations: the stream's info and the create and info of
				// Dispatch's durable, by its exact name.
				provisioning, err := jetstream.New(conn, testnats.RequestTimeout(t))
				require.NoError(t, err)
				declared, err := provisioning.Stream(ctx, stream)
				require.NoError(t, err, "the provisioning identity keeps the stream's info")
				durable, err := declared.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
					Durable: cievidence.DispatchDurable, AckPolicy: jetstream.AckExplicitPolicy})
				require.NoError(t, err, "the provisioning identity creates Dispatch's durable")
				require.Equal(t, cievidence.DispatchDurable, durable.CachedInfo().Name)
				_, err = declared.Consumer(ctx, cievidence.DispatchDurable)
				require.NoError(t, err, "the provisioning identity keeps the info of Dispatch's durable")
			}
		})
	}

	// Keep live subscriptions under each real shared user's grant while an authorized reader pulls.
	holders := map[string]*natsgo.Subscription{}
	connections := map[string]*natsgo.Conn{}
	for _, name := range []string{"Host", "Listener", "Daemon"} {
		conn := isolationConnect(t, uri, seeds[name], "")
		sub, err := conn.SubscribeSync("_INBOX.>")
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(ctx))
		require.NoError(t, conn.LastError(), "%s really holds _INBOX.>", name)
		holders[name], connections[name] = sub, conn
	}
	for _, row := range []struct {
		name, prefix string
		leaks        bool
	}{
		{"private reader", ciRevisionsReaderInbox, false}, {"control: default inbox", "_INBOX", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			reader := "test-reader"
			if row.leaks {
				reader = "control-reader"
			}
			conn := isolationConnect(t, uri, seeds[reader], row.prefix)
			msg, err := conn.RequestWithContext(ctx, "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+reader, []byte(`{"batch":1}`))
			require.NoError(t, err)
			require.Equal(t, text, msg.Data, "the reader pulled the webhook listener's revision")
			for name, sub := range holders {
				require.NoError(t, connections[name].FlushWithContext(ctx))
				pending, _, err := sub.Pending()
				require.NoError(t, err)
				if row.leaks {
					leaked, err := sub.NextMsgWithContext(ctx)
					require.NoError(t, err)
					require.Equal(t, text, leaked.Data, "%s receives the default-inbox control payload", name)
				} else {
					require.Zero(t, pending, "%s's _INBOX.> received a revision payload", name)
				}
			}
		})
	}
	// Held recovery keeps only its own operations: the consumer census and deletion of a consumer
	// and stream. No recovery identity at this head holds a revisions payload route.
	held := isolationConnect(t, uri, seeds["Operator/held"], natsgrant.OperatorInbox)
	recovery, err := jetstream.New(held, testnats.RequestTimeout(t))
	require.NoError(t, err)
	for _, api := range []string{"STREAM.NAMES", "STREAM.LIST", "CONSUMER.LIST." + stream} {
		reply, err := held.RequestWithContext(ctx, "$JS.API."+api, []byte(`{}`))
		require.NoError(t, err, "held recovery keeps %s", api)
		var response struct {
			Error *jetstream.APIError `json:"error"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &response))
		require.Nil(t, response.Error, "held recovery keeps %s: %s", api, reply.Data)
	}
	require.NoError(t, recovery.DeleteConsumer(ctx, stream, "control-reader"))
	require.NoError(t, recovery.DeleteStream(ctx, stream))
}
