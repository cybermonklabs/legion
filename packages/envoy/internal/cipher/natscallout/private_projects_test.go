//go:build unix

package natscallout

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// privateProjectsAccount is the account of the bucket's reader's fixture entry.
const privateProjectsAccount = "system:serviceaccount:example-ns:example-private-projects"

// bucketRow is one kind of BROKER_NATS_SERVICES entry as the bucket's inventory reads it: a fixture
// entry of the kind, whose account the row's connection presents, the inbox prefix the kind's
// client sets ("" for nats.go's own), and the entries of the kind's grant that may name a subject
// of the bucket envoy_private_projects (bucketSubjects), each phase's for the operator, with why
// they may. A kind whose grant must name none has neither.
type bucketRow struct {
	entry, inbox string
	reaches      []string
	why          string
}

// stateReads are the entries of natsgrant.JSRead and natsgrant.Measure that read every stream's
// info and its consumers' names, list and infos, the bucket's stream among them.
var stateReads = []string{"$JS.API.STREAM.INFO.*", "$JS.API.CONSUMER.NAMES.*", "$JS.API.CONSUMER.LIST.*", "$JS.API.CONSUMER.INFO.*.*"}

// bucketInventory is every kind of BROKER_NATS_SERVICES entry, the bucket's inventory: its walk
// holds each kind's grant to its row, and TestTheBucketIsGrantedToTheOperatorsInfrastructureAlone
// connects each row's entry to a hub that holds the bucket.
//
// Dispatch, a listener and the webhook listener name the bucket by the auth service's answers
// (natsgrant.DispatchAnswer, ListenerAnswer and WebhookListenerAnswer): Dispatch makes the bucket
// and writes each private project's key, and the listeners read and watch it, so their rows list
// the entries of those answers that name the bucket and say why. Their connections through the
// hub are natsgrant's connection-reach live test's, which opens the bucket by those answers. The
// measurement job's, the JetStream reader's and the operator's answers deny every JetStream call on
// the bucket's stream (natsgrant.MeasureAnswer, JSReadAnswer, OperatorAnswer), which their allow
// entries below would otherwise reach. The edge listener's entry gets no grant: the auth service
// refuses its connection (scopeGrant).
var bucketInventory = map[config.NATSServiceKind]bucketRow{
	config.NATSPrivateProjects: {
		entry: "private-projects/-/*=" + privateProjectsAccount, inbox: natsgrant.PrivateProjectsInbox,
		reaches: natsgrant.KVRead(privatebucket.Bucket),
		why:     "its grant is the bucket's read (natsgrant.PrivateProjects), which the deployment gives the operators' infrastructure alone",
	},
	config.NATSDispatch: {
		entry:   "dispatch/example-dispatch/*=system:serviceaccount:example-ns:example-dispatch",
		reaches: natsgrant.KVWrite(privatebucket.Bucket),
		why:     "its answer (natsgrant.DispatchAnswer) makes the bucket and writes each private project's key, which Dispatch alone writes",
	},
	config.NATSListener: {
		entry:   "listener/example-hub/*=" + listenerAccount,
		reaches: natsgrant.KVRead(privatebucket.Bucket),
		why:     "its answer (natsgrant.ListenerAnswer) reads and watches the bucket, where each private project's key names who sees it, and writes no key",
	},
	config.NATSWebhookListener: {
		entry:   "webhook-listener/example-webhook/*=" + webhookListenerAccount,
		reaches: natsgrant.KVRead(privatebucket.Bucket),
		why:     "its answer (natsgrant.WebhookListenerAnswer) reads and watches the bucket as a listener's does, and writes no key",
	},
	config.NATSDaemon: {entry: "daemon/-/*=" + daemonAccount},
	config.NATSMeasure: {
		entry: "measure/-/*=system:serviceaccount:example-ns:example-measure", inbox: natsgrant.MeasureInbox,
		reaches: stateReads,
		why:     "it reads every stream's info and its consumers' names, list and infos, which its answer's deny refuses on the bucket's stream (natsgrant.MeasureAnswer), and no message of the bucket: its watch and its gets are refused",
	},
	config.NATSJSRead: {
		entry: "jsread/-/*=" + jsreadAccount, inbox: natsgrant.JSReadInbox,
		reaches: stateReads,
		why:     "it reads every stream's info and its consumers' names, list and infos, which its answer's deny refuses on the bucket's stream (natsgrant.JSReadAnswer), and no message of any stream: its watch and its gets are refused",
	},
	config.NATSStepDown: {entry: "stepdown/-/*=" + stepdownAccount, inbox: natsgrant.StepDownInbox},
	config.NATSOperator: {
		entry: "operator/-/*=system:serviceaccount:envoy-operator:envoy-operator", inbox: natsgrant.OperatorInbox,
		reaches: []string{"$JS.API.CONSUMER.LIST.*", "$JS.API.STREAM.DELETE.*", "$JS.API.CONSUMER.DELETE.*.*"},
		why:     "under a held hold its census lists every stream's consumers and removes every undeclared stream and consumer, which its answer's deny refuses on the bucket's stream in every phase (natsgrant.OperatorAnswer), and it reads no key of the bucket in any phase",
	},
	config.NATSProbe:        {entry: "probe/-/*=system:serviceaccount:envoy-operator:envoy-hold-probe"},
	config.NATSEdgeListener: {entry: "edge-listener/edge-a/PRIV=" + edgeAccount, inbox: natsgrant.EdgeInboxPrefix("edge-a")},
}

// bucketSubjects are the subjects of the bucket envoy_private_projects: its keys, and every call of
// JetStream's API, acknowledgement, flow-control reply and snapshot subject that names its stream,
// KV_envoy_private_projects, at the token where that call names a stream (nats-server's
// jetstream_api.go), so a grant of another stream's consumer named like the stream names none.
func bucketSubjects() []string {
	stream := "KV_" + privatebucket.Bucket
	return []string{
		"$KV." + privatebucket.Bucket + ".>",
		"$JS.API.STREAM.*." + stream,
		"$JS.API.STREAM.MSG.*." + stream,
		"$JS.API.STREAM.LEADER.STEPDOWN." + stream,
		"$JS.API.STREAM.PEER.REMOVE." + stream,
		"$JS.API.DIRECT.GET." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.CONSUMER.*." + stream,
		"$JS.API.CONSUMER.*." + stream + ".>",
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.MSG.NEXT." + stream + ".>",
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + stream + ".>",
		"$JS.ACK." + stream + ".>",
		"$JS.FC." + stream + ".>",
		"$JS.SNAPSHOT.ACK." + stream + ".>",
		"$JS.SNAPSHOT.RESTORE." + stream + ".>",
	}
}

// bucketReaches is each allow entry of grant, publish then subscribe, that can match a subject of
// the bucket (bucketSubjects), by nats-server's own rule for two subjects one literal subject could
// both match (SubjectsCollide). A subscribe entry's queue group is not part of its subject.
func bucketReaches(grant natsgrant.Permissions) []string {
	var reaches []string
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			continue
		}
		if slices.ContainsFunc(bucketSubjects(), func(subject string) bool { return natsserver.SubjectsCollide(fields[0], subject) }) {
			reaches = append(reaches, entry)
		}
	}
	return reaches
}

// declaredKinds is every NATSServiceKind constant the non-test files of internal/cipher/config
// declare, read from the source by go/ast, so a kind added there is walked by the inventory or
// fails it.
func declaredKinds(t *testing.T) []config.NATSServiceKind {
	t.Helper()
	dir := filepath.Join("..", "config")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	files := token.NewFileSet()
	var kinds []config.NATSServiceKind
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(dir, name), nil, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if kind, ok := value.Type.(*ast.Ident); !ok || kind.Name != "NATSServiceKind" {
					continue
				}
				for _, expr := range value.Values {
					literal, ok := expr.(*ast.BasicLit)
					require.True(t, ok, "%s declares a NATSServiceKind that is no literal", name)
					text, err := strconv.Unquote(literal.Value)
					require.NoError(t, err)
					kinds = append(kinds, config.NATSServiceKind(text))
				}
			}
		}
	}
	require.NotEmpty(t, kinds, "no NATSServiceKind constant read from %s", dir)
	return kinds
}

// parsedEntry is text, one BROKER_NATS_SERVICES entry, as the setting's own parse reads it.
func parsedEntry(t *testing.T, text string) config.NATSService {
	t.Helper()
	services, err := config.ParseNATSServices(text)
	require.NoError(t, err)
	require.Len(t, services, 1)
	return services[0]
}

// kindGrants is each grant the auth service answers entry's token with: the grant Decide answers,
// and, for the operator, natsgrant.OperatorAnswer of the hold row's two other phases too, which
// decideOperator answers while the row holds them (TestTheOperatorsGrantIsTheHoldsPhase). An edge
// listener's entry has none: Decide refuses its connection (scopeGrant).
func kindGrants(t *testing.T, entry config.NATSService) []natsgrant.Permissions {
	t.Helper()
	req := serviceRequest(unsignedServiceToken(entry.Account.Address, time.Hour))
	req.User = entry.User()
	decision, err := Decide(t.Context(), Deps{ServiceToken: readUnsignedToken}, []config.NATSService{entry}, req)
	if entry.Kind == config.NATSEdgeListener {
		require.Error(t, err, "the edge listener's entry %q was admitted: %+v", entry.Text, decision)
		return nil
	}
	require.NoError(t, err, "the entry %q", entry.Text)
	grants := []natsgrant.Permissions{decision.Grant}
	if entry.Kind == config.NATSOperator {
		grants = append(grants, natsgrant.OperatorAnswer(natsgrant.OperatorPhasePrepare), natsgrant.OperatorAnswer(natsgrant.OperatorPhaseHeld))
	}
	return grants
}

// refusedPublish publishes subject as conn and waits for the server's refusal of it, by name.
func refusedPublish(t *testing.T, conn *operatorConn, subject string) {
	t.Helper()
	require.NoError(t, conn.Publish(subject, []byte("{}")))
	require.NoError(t, conn.Flush())
	want := `Permissions Violation for Publish to "` + subject + `"`
	testwait.Eventually(t, want, func() bool { return conn.errs.seen(want) })
}

// refusedSubscribe subscribes subject as conn and waits for the server's refusal of it, by name.
func refusedSubscribe(t *testing.T, conn *operatorConn, subject string) {
	t.Helper()
	_, err := conn.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	want := `Permissions Violation for Subscription to "` + subject + `"`
	testwait.Eventually(t, want, func() bool { return conn.errs.seen(want) })
}

// sessionCredential is s's credential as a session presents it at each CONNECT: its token, and its
// proof over the nonce the server sends.
func sessionCredential(s *session) nats.Option {
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
		return []byte(proof), err
	}
	return func(o *nats.Options) error {
		for _, option := range []nats.Option{nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(s.token)} {
			if err := option(o); err != nil {
				return err
			}
		}
		return nil
	}
}

// The bucket's key the tests write and watch, and the bucket beside it whose read the reader is
// refused.
const (
	bucketKey   = "PRIV"
	otherBucket = "example_other"
	otherKey    = "k"
)

// TestTheBucketIsGrantedToTheOperatorsInfrastructureAlone checks every configured kind against
// bucketInventory, including the operator's three phases and a session's grant.
//
// The real callout/NATS path must admit the dedicated reader's open, initial watch values, later
// updates and key get. It must refuse its default inbox, writes, unrelated bucket reads, project
// messages and broad subscriptions. Dispatch and the listeners reach the bucket by their answers,
// as their rows say. Every other kind and a session must be refused key reads and watch creation,
// and the edge listener its connection. JSRead and Measure retain their baseline metadata-only
// permissions, which their answers deny on the bucket's stream; their KeyValue handle lookup is
// not a message read. An unlisted reader must be refused at authentication.
func TestTheBucketIsGrantedToTheOperatorsInfrastructureAlone(t *testing.T) {
	t.Parallel()

	t.Run("the inventory walks every kind", func(t *testing.T) {
		kinds := declaredKinds(t)
		require.ElementsMatch(t, kinds, slices.Collect(maps.Keys(bucketInventory)), "the kinds internal/cipher/config declares and the inventory's rows")
		for _, kind := range kinds {
			t.Run(string(kind), func(t *testing.T) {
				row := bucketInventory[kind]
				entry := parsedEntry(t, row.entry)
				require.Equal(t, kind, entry.Kind, "the row's entry %q", row.entry)
				require.Equal(t, len(row.reaches) > 0, row.why != "", "the row of %s lists entries that name the bucket without saying why, or says why and lists none", kind)
				var named []string
				for _, grant := range kindGrants(t, entry) {
					for _, reach := range bucketReaches(grant) {
						if !slices.Contains(named, reach) {
							named = append(named, reach)
						}
					}
				}
				require.ElementsMatch(t, row.reaches, named, "the entries of %s's grant that name a subject of the bucket %s, against its row", kind, privatebucket.Bucket)
			})
		}
		t.Run("a session's grant", func(t *testing.T) {
			session, err := natsgrant.Session("ses_a")
			require.NoError(t, err)
			require.Empty(t, bucketReaches(session))
			require.Empty(t, bucketReaches(natsgrant.SessionPattern()))
		})
		t.Run("control: grants that name the bucket, and grants of another stream", func(t *testing.T) {
			for _, grant := range []natsgrant.Permissions{
				{Publish: []string{">"}},
				{Publish: []string{"$JS.API.>"}},
				{Subscribe: []string{"$KV.>"}},
				{Publish: natsgrant.KVWrite(privatebucket.Bucket)},
			} {
				require.NotEmpty(t, bucketReaches(grant), "%v", grant)
			}
			for _, grant := range []natsgrant.Permissions{
				{Publish: natsgrant.KVWrite(bus.InterestBucket)},
				{Publish: []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".>", "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".>"}},
			} {
				require.Empty(t, bucketReaches(grant), "%v", grant)
			}
		})
	})

	t.Run("through the hub", func(t *testing.T) {
		texts := make([]string, 0, len(bucketInventory))
		for _, kind := range slices.Sorted(maps.Keys(bucketInventory)) {
			texts = append(texts, bucketInventory[kind].entry)
		}
		services, err := config.ParseNATSServices(strings.Join(texts, " "))
		require.NoError(t, err)
		session := newSession(t, "ses_a", 15*time.Minute)
		hub := startJSReadHubWith(t, services, Deps{ServiceToken: readUnsignedToken, Introspect: introspector(session)})
		admin, err := hub.admin.JetStream()
		require.NoError(t, err)
		bucket, err := admin.CreateKeyValue(&nats.KeyValueConfig{Bucket: privatebucket.Bucket, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		_, err = bucket.Put(bucketKey, []byte("first"))
		require.NoError(t, err)
		other, err := admin.CreateKeyValue(&nats.KeyValueConfig{Bucket: otherBucket, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		_, err = other.Put(otherKey, []byte("other"))
		require.NoError(t, err)

		stream, keySubject := "KV_"+privatebucket.Bucket, "$KV."+privatebucket.Bucket+"."+bucketKey
		// The calls of the bucket's read: the open's lookup, the watch's consumer create, and a
		// direct and a stream message get of the key.
		lookup := "$JS.API.STREAM.INFO." + stream
		watch := "$JS.API.CONSUMER.CREATE." + stream + ".example-watch." + keySubject
		gets := []string{"$JS.API.DIRECT.GET." + stream + "." + keySubject, "$JS.API.STREAM.MSG.GET." + stream}

		reader := connectService(t, hub.url, hourLong(privateProjectsAccount), natsgrant.PrivateProjectsInbox)
		cid, err := reader.GetClientID()
		require.NoError(t, err)
		require.Equal(t, "private-projects/"+privateProjectsAccount, authorizedUser(t, hub.server, cid))

		t.Run("opens the bucket and watches a key written there", func(t *testing.T) {
			js, err := jetstream.New(reader.Conn)
			require.NoError(t, err)
			ctx := testwait.Context(t)
			kv, err := js.KeyValue(ctx, privatebucket.Bucket)
			require.NoError(t, err, "the reader's open of the bucket")
			watcher, err := kv.Watch(ctx, bucketKey)
			require.NoError(t, err, "the reader's watch of %s", bucketKey)
			defer func() { require.NoError(t, watcher.Stop()) }()
			first := testwait.Receive(t, "the watch's first entry", watcher.Updates())
			require.NotNil(t, first, "the watch gave no value of %s before its initial values ended", bucketKey)
			require.Equal(t, bucketKey, first.Key())
			require.Equal(t, "first", string(first.Value()))
			require.Nil(t, testwait.Receive(t, "the end of the watch's initial values", watcher.Updates()))
			_, err = bucket.Put(bucketKey, []byte("second"))
			require.NoError(t, err)
			next := testwait.Receive(t, "the watch's entry of the value written after it began", watcher.Updates())
			require.NotNil(t, next)
			require.Equal(t, "second", string(next.Value()))
			got, err := kv.Get(ctx, bucketKey)
			require.NoError(t, err, "the reader's get of %s", bucketKey)
			require.Equal(t, "second", string(got.Value()))
		})

		t.Run("with nats.go's own inbox, the open gets no answer", func(t *testing.T) {
			plain := connectService(t, hub.url, hourLong(privateProjectsAccount), "")
			plainJS, err := jetstream.New(plain.Conn)
			require.NoError(t, err)
			// The event is the server's refusal of the request mux's subscribe to its reply
			// subject, not a message: no answer comes, so the open ends only when the test cancels
			// it. The connection is fresh, so a violation naming nats.go's inbox can only be that
			// refusal.
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			opened := make(chan error, 1)
			go func() {
				_, err := plainJS.KeyValue(ctx, privatebucket.Bucket)
				opened <- err
			}()
			want := `Permissions Violation for Subscription to "` + nats.InboxPrefix
			testwait.Until(t, want, func() (string, bool) {
				select {
				case err := <-opened:
					t.Fatalf("the open of the bucket on nats.go's own inbox returned %v before the server refused that inbox", err)
				default:
				}
				return plain.errs.String(), plain.errs.seen(want)
			})
			cancel()
			require.ErrorIs(t, testwait.Receive(t, "the open to end once its context is cancelled", opened), context.Canceled)
		})

		t.Run("refused: a write of the bucket", func(t *testing.T) {
			before, err := bucket.Get(bucketKey)
			require.NoError(t, err)
			for _, subject := range []string{
				keySubject,
				"$JS.API.STREAM.CREATE." + stream,
				"$JS.API.STREAM.UPDATE." + stream,
				"$JS.API.STREAM.DELETE." + stream,
				"$JS.API.STREAM.PURGE." + stream,
				"$JS.API.STREAM.MSG.DELETE." + stream,
			} {
				refusedPublish(t, reader, subject)
			}
			entry, err := bucket.Get(bucketKey)
			require.NoError(t, err)
			require.Equal(t, before.Value(), entry.Value(), "the key after the reader's refused write")
		})

		t.Run("refused: another bucket's read", func(t *testing.T) {
			otherStream, otherSubject := "KV_"+otherBucket, "$KV."+otherBucket+"."+otherKey
			for _, subject := range []string{
				"$JS.API.STREAM.INFO." + otherStream,
				"$JS.API.CONSUMER.CREATE." + otherStream + ".example-watch." + otherSubject,
				"$JS.API.DIRECT.GET." + otherStream + "." + otherSubject,
				"$JS.API.STREAM.MSG.GET." + otherStream,
			} {
				refusedPublish(t, reader, subject)
			}
		})

		t.Run("refused: a project's message and every broader subscribe", func(t *testing.T) {
			refusedPublish(t, reader, "notifications.example.message")
			for _, subject := range []string{"_INBOX.>", natsgrant.ReplyRoot + ".>", "$KV." + privatebucket.Bucket + ".>", "notifications.>", ">"} {
				refusedSubscribe(t, reader, subject)
			}
		})

		t.Run("every other kind is refused the bucket's read", func(t *testing.T) {
			for _, kind := range slices.Sorted(maps.Keys(bucketInventory)) {
				// The reader's reads are the subtests above; Dispatch's and the listeners' answers
				// read the bucket, as their rows say (natsgrant's connection-reach live test opens
				// it by them); and the edge listener's connection is refused
				// (TestEveryEdgeListenerEntryIsRefused).
				switch kind {
				case config.NATSPrivateProjects, config.NATSDispatch, config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener:
					continue
				}
				t.Run(string(kind), func(t *testing.T) {
					row := bucketInventory[kind]
					entry := parsedEntry(t, row.entry)
					option, _ := natscred.Service(hourLong(entry.Account.Address))
					if entry.User() == natscred.StepDownUser {
						option, _ = natscred.StepDown(hourLong(entry.Account.Address))
					}
					conn := connectWith(t, hub.url, option, row.inbox)
					admits := func(subject string) bool {
						return slices.ContainsFunc(row.reaches, func(reach string) bool { return natsserver.SubjectMatchesFilter(subject, reach) })
					}
					for _, subject := range append([]string{watch}, gets...) {
						require.False(t, admits(subject), "the row of %s admits %s, a read of the bucket's messages", kind, subject)
						refusedPublish(t, conn, subject)
					}
					if !admits(lookup) {
						refusedPublish(t, conn, lookup)
					}
				})
			}
		})

		t.Run("a session's token is refused the bucket's read", func(t *testing.T) {
			conn := connectWith(t, hub.url, sessionCredential(session), "")
			for _, subject := range append([]string{lookup, watch}, gets...) {
				refusedPublish(t, conn, subject)
			}
		})
	})

	t.Run("control: the private-projects entry left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		hub := startJSReadHub(t, nil)
		option, _ := natscred.Service(hourLong(privateProjectsAccount))
		nc, err := nats.Connect(hub.url, option, nats.CustomInboxPrefix(natsgrant.PrivateProjectsInbox), nats.NoReconnect(), nats.Timeout(5*time.Second))
		if err == nil {
			nc.Close()
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted the reader with no private-projects entry listed")
		testwait.Eventually(t, "the reader's refusal counted "+labelServiceNotListed, func() bool {
			return refusedFor(t, hub.registry, labelServiceNotListed) == 1
		})
	})
}
