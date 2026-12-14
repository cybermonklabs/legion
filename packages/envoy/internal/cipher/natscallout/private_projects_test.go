//go:build unix

package natscallout

import (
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
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/privatebucket"
)

// Metadata wildcards can name the bucket even when a deny removes that access, so the inventory
// records both lists and the live checks exercise their combined effect.
type bucketRow struct {
	entry, inbox    string
	reaches, denies []string
	read            bool
	why             string
}

// stateReads are the entries of natsgrant.JSRead and natsgrant.Measure that read every stream's
// info and its consumers' names, list and infos, the bucket's stream among them.
var stateReads = []string{"$JS.API.STREAM.INFO.*", "$JS.API.CONSUMER.NAMES.*", "$JS.API.CONSUMER.LIST.*", "$JS.API.CONSUMER.INFO.*.*"}

var privateProjectsBucketReads = []string{
	"$JS.API.STREAM.INFO.KV_envoy_private_projects",
	"$JS.API.DIRECT.GET.KV_envoy_private_projects.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
	"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
	"$JS.FC.KV_envoy_private_projects.>",
}

var privateProjectsBucketWrites = []string{
	"$JS.API.STREAM.INFO.KV_envoy_private_projects",
	"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
	"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
	"$JS.API.DIRECT.GET.KV_envoy_private_projects.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
	"$KV.envoy_private_projects.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
	"$JS.FC.KV_envoy_private_projects.>",
}

var bucketInventory = map[config.NATSServiceKind]bucketRow{
	config.NATSDispatch: {
		entry:   "dispatch/example-dispatch/*=system:serviceaccount:example-ns:example-dispatch",
		reaches: privateProjectsBucketWrites, read: true,
		why: "Dispatch publishes the project's privacy state and must create, read, watch, write and delete its records",
	},
	config.NATSListener: {
		entry:   "listener/example-hub/*=" + listenerAccount,
		reaches: privateProjectsBucketReads, read: true,
		why: "the listener needs the project's privacy state to route messages but must not change that state",
	},
	config.NATSWebhookListener: {
		entry:   "webhook-listener/example-webhook/*=" + webhookListenerAccount,
		reaches: privateProjectsBucketReads, read: true,
		why: "the webhook listener needs the project's privacy state to route events but must not change that state",
	},
	config.NATSDaemon: {
		entry: "daemon/-/*=" + daemonAccount, inbox: natsgrant.InboxPrefix(daemonAccount),
	},
	config.NATSMeasure: {
		entry: "measure/-/*=system:serviceaccount:example-ns:example-measure", inbox: natsgrant.MeasureInbox,
		reaches: stateReads, denies: privateProjectsStreamDenies,
		why: "its metadata wildcards stay available for other streams, but the private-projects stream must be denied",
	},
	config.NATSJSRead: {
		entry: "jsread/-/*=" + jsreadAccount, inbox: natsgrant.JSReadInbox,
		reaches: stateReads, denies: privateProjectsStreamDenies,
		why: "its metadata wildcards stay available for other streams, but the private-projects stream must be denied",
	},
	config.NATSProofFrontier: {
		entry: "proof-frontier/-/PRIV=" + proofFrontierAccount, inbox: natsgrant.ProofFrontierInbox,
	},
	config.NATSStepDown: {entry: "stepdown/-/*=" + stepdownAccount, inbox: natsgrant.StepDownInbox},
	config.NATSOSSVFind: {
		entry: "ossv-find/-/*=system:serviceaccount:ossv-find:ossv-find-builder", inbox: natsgrant.OSSVFindInbox,
	},
	config.NATSOSSVFindConsumers: {
		entry: "ossv-find-consumers/-/*=system:serviceaccount:ossv-find:ossv-find-consumers", inbox: natsgrant.OSSVFindConsumersInbox,
	},
	config.NATSTopology: {
		entry: "topology/-/*=system:serviceaccount:envoy:topology", inbox: natsgrant.TopologyInbox,
	},
	config.NATSOperator: {
		entry: "operator/-/*=system:serviceaccount:envoy-operator:envoy-operator", inbox: natsgrant.OperatorInbox,
		reaches: []string{"$JS.API.CONSUMER.LIST.*", "$JS.API.STREAM.DELETE.*", "$JS.API.CONSUMER.DELETE.*.*"},
		denies:  privateProjectsStreamDenies,
		why:     "its administration wildcards stay available for other streams, but the private-projects stream must be denied in every phase",
	},
	config.NATSProbe:        {entry: "probe/-/*=system:serviceaccount:envoy-operator:envoy-hold-probe"},
	config.NATSEdgeListener: {entry: "edge-listener/edge-a/PRIV=" + edgeAccount, inbox: natsgrant.EdgeInboxPrefix("edge-a")},
}

var privateProjectsStreamDenies = []string{
	"$JS.API.*.*.KV_envoy_private_projects",
	"$JS.API.*.*.KV_envoy_private_projects.>",
	"$JS.API.*.*.*.KV_envoy_private_projects",
	"$JS.API.*.*.*.KV_envoy_private_projects.>",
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
	services, err := config.ParseNATSServices(text, boot.Settings{})
	require.NoError(t, err)
	require.Len(t, services, 1)
	return services[0]
}

// Edge entries remain in the inventory because an accidental admission must fail the test.
func kindGrants(t *testing.T, entry config.NATSService) []natsgrant.Permissions {
	t.Helper()
	req := serviceRequest(unsignedServiceToken(entry.Account.Address, time.Hour))
	req.User = entry.User()
	decision, err := Decide(t.Context(), Deps{ServiceToken: readUnsignedToken}, []config.NATSService{entry}, req)
	if entry.Kind == config.NATSEdgeListener {
		requireRefused(t, err, labelEdgeListener, "edge listener refused: no grant serves an edge listener: service "+entry.Name())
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

const bucketKey = "PRIV"

func TestOnlyDispatchAndTheListenersCanUseThePrivateProjectsBucket(t *testing.T) {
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
					require.ElementsMatch(t, row.denies, bucketReaches(natsgrant.Permissions{Publish: grant.PublishDeny, Subscribe: grant.SubscribeDeny}), "the entries of %s's deny lists that name the bucket", kind)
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
		services, err := config.ParseNATSServices(strings.Join(texts, " "), boot.Settings{})
		require.NoError(t, err)
		session := newSession(t, "ses_a", 15*time.Minute)
		hub := startJSReadHubWith(t, services, Deps{ServiceToken: readUnsignedToken, Introspect: introspector(session)})
		admin, err := hub.admin.JetStream()
		require.NoError(t, err)
		bucket, err := admin.CreateKeyValue(&nats.KeyValueConfig{Bucket: privatebucket.Bucket, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		_, err = bucket.Put(bucketKey, []byte("first"))
		require.NoError(t, err)

		stream, keySubject := "KV_"+privatebucket.Bucket, "$KV."+privatebucket.Bucket+"."+bucketKey
		// The calls of the bucket's read: the open's lookup, the watch's consumer create, and a
		// direct and a stream message get of the key.
		lookup := "$JS.API.STREAM.INFO." + stream
		watch := "$JS.API.CONSUMER.CREATE." + stream + ".example-watch." + keySubject
		gets := []string{"$JS.API.DIRECT.GET." + stream + "." + keySubject, "$JS.API.STREAM.MSG.GET." + stream}

		t.Run("each kind has its required access or refusal", func(t *testing.T) {
			for _, kind := range slices.Sorted(maps.Keys(bucketInventory)) {
				t.Run(string(kind), func(t *testing.T) {
					row := bucketInventory[kind]
					entry := parsedEntry(t, row.entry)
					option, _ := natscred.Service(hourLong(entry.Account.Address))
					if entry.User() == natscred.StepDownUser {
						option, _ = natscred.StepDown(hourLong(entry.Account.Address))
					}
					if entry.Kind == config.NATSEdgeListener {
						conn, err := nats.Connect(hub.url, option, nats.NoReconnect(), nats.Timeout(5*time.Second))
						if err == nil {
							conn.Close()
						}
						require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted an edge listener")
						return
					}
					conn := connectWith(t, hub.url, option, row.inbox)
					grant := kindGrants(t, entry)[0]
					for _, subject := range append([]string{lookup, watch}, gets...) {
						require.Equal(t, row.read, publishes(grant, subject), "the row of %s disagrees with its effective grant for %s", kind, subject)
						if !row.read {
							refusedPublish(t, conn, subject)
						}
					}
					if row.read {
						js, err := conn.JetStream()
						require.NoError(t, err)
						reader, err := js.KeyValue(privatebucket.Bucket)
						require.NoError(t, err)
						record, err := reader.Get(bucketKey)
						require.NoError(t, err)
						require.Equal(t, []byte("first"), record.Value())
						watcher, err := reader.Watch(bucketKey)
						require.NoError(t, err)
						defer watcher.Stop()
						update := testwait.Receive(t, "the existing private-projects record", watcher.Updates())
						require.NotNil(t, update)
						require.Equal(t, []byte("first"), update.Value())
						if kind == config.NATSDispatch {
							_, err = reader.Put("DISPATCH", []byte("written"))
							require.NoError(t, err)
							require.NoError(t, reader.Delete("DISPATCH"))
						}
					}
					if kind != config.NATSDispatch {
						refusedPublish(t, conn, keySubject)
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
}
