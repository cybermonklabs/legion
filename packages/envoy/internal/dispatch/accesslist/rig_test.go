//go:build unix

package accesslist

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

const (
	machine     = "example-dispatch"
	listStream  = "KV_envoy_access_list"
	listSubject = "$KV.envoy_access_list.list"
	leaderRead  = "$JS.API.STREAM.MSG.GET.KV_envoy_access_list"

	olga  = "olga@example.test"
	pavel = "pavel@example.test"
	ana   = "ana@example.test"
	kim   = "kim@example.test"
	quinn = "quinn@example.test"
	nora  = "nora@example.test"
)

var operator = model.Actor{Kind: "user", ID: olga}

type rig struct {
	database *store.Store
	server   *testnats.Granted
	admin    nats.JetStreamContext
	seed     string
	key      *ecdsa.PrivateKey
}

func newRig(t *testing.T, others ...testnats.GrantedUser) *rig {
	t.Helper()
	database := storetest.Open(t)
	r := &rig{database: database, key: newKey(t)}
	r.exec(t, `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, 'full'), ($4, 'restricted')`, olga, pavel, ana, kim)
	r.exec(t, `insert into projects (key, name, default_assignee, owner, visibility) values
		('KITE', 'Kite', $3, $1, 'private'), ('LARK', 'Lark', $3, $2, 'public'), ('WREN', 'Wren', $3, null, 'public')`, olga, pavel, nora)
	var public string
	r.seed, public = testnats.User(t)
	r.server = testnats.StartGranted(t, append(others, testnats.GrantedUser{Public: public, Grant: serverGrant(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()))})...)
	admin := testnats.Connect(t, r.server.AdminURL, nats.CustomInboxPrefix("_ADMIN"))
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	r.admin = js
	_, err = js.AddStream(&nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err, "the notification stream a bus client reads at connect")
	r.provision(t)
	return r
}

func (r *rig) provision(t *testing.T) {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() == listStream {
			config := row.Config()
			config.Replicas, config.Storage = 1, nats.MemoryStorage
			_, err := r.admin.AddStream(&config)
			require.NoError(t, err)
			return
		}
	}
	t.Fatalf("the topology table has no row %s", listStream)
}

func serverGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return key
}

func (r *rig) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	_, err := r.database.Pool.Exec(t.Context(), statement, args...)
	require.NoError(t, err, statement)
}

func (r *rig) write(t *testing.T, write func(context.Context, pgx.Tx, *events.Broker) error) {
	t.Helper()
	require.NoError(t, writeOn(t.Context(), r.database, write))
}

func writeOn(ctx context.Context, on *store.Store, write func(context.Context, pgx.Tx, *events.Broker) error) error {
	return pgx.BeginFunc(ctx, on.Pool, func(tx pgx.Tx) error { return write(ctx, tx, events.NewBroker()) })
}

func list(key, person string) func(context.Context, pgx.Tx, *events.Broker) error {
	return func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
		_, _, err := access.AddPrincipal(ctx, tx, broker, key, access.PrincipalPerson, person, operator)
		return err
	}
}

func unlist(key, person string) func(context.Context, pgx.Tx, *events.Broker) error {
	return func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
		_, _, err := access.RemovePrincipal(ctx, tx, broker, key, access.PrincipalPerson, person, operator)
		return err
	}
}

type server struct {
	*Keeper
	store *store.Store
	nats  *testnats.Proxy
	logs  *logtest.Buffer
}

func (r *rig) newServer(t *testing.T, tracer pgx.QueryTracer, configure ...func(*Config)) *server {
	t.Helper()
	s := &server{store: storetest.TracedStore(t, r.database, tracer), nats: testnats.StartProxy(t, r.server.URL()), logs: &logtest.Buffer{}}
	outside, err := envoybus.ConnectAccessList("dispatch", []string{s.nats.URL()}, func(string) (string, bool) { return "", false },
		natscred.Credential{Seed: r.seed, SeedVariable: natscred.NkeySeedEnvVar, SeedSet: true}, natsgrant.DispatchReplyPrefix(machine))
	require.NoError(t, err)
	t.Cleanup(outside.Close)
	testwait.Eventually(t, "the connection to the access list's bucket", outside.Connected)
	config := Config{DB: s.store.Pool, Outside: outside, Key: r.key, Logger: slog.New(slog.NewJSONHandler(s.logs, nil))}
	for _, change := range configure {
		change(&config)
	}
	s.Keeper, err = New(config)
	require.NoError(t, err)
	s.waits.gap = 0
	return s
}

func (s *server) run(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { s.Run(ctx, nil) })
	stop = func() {
		cancel()
		running.Wait()
	}
	t.Cleanup(stop)
	return stop
}

type follower struct {
	keys   accesswire.Keys
	record accesswire.Record
	list   accesswire.List
}

func (r *rig) follower(t *testing.T) *follower {
	t.Helper()
	keys, err := accesswire.NewKeys(&r.key.PublicKey)
	require.NoError(t, err)
	return &follower{keys: keys}
}

func (f *follower) ask(t *testing.T, s *server) accesswire.Outcome {
	t.Helper()
	question := accesswire.NewQuestion(f.record)
	answer, err := s.Answer(t.Context(), question)
	require.NoError(t, err)
	verdict, err := f.keys.Judge(question, answer, f.record)
	require.NoError(t, err)
	require.Contains(t, []accesswire.Outcome{accesswire.Current, accesswire.Renumbered, accesswire.NewList}, verdict.Outcome)
	require.Equal(t, accesswire.MaxWait, verdict.Wait)
	f.record = verdict.Record
	if verdict.Outcome == accesswire.NewList {
		f.list = verdict.List
	}
	return verdict.Outcome
}

func (r *rig) outside(t *testing.T) document {
	t.Helper()
	message, err := r.admin.GetLastMsg(listStream, listSubject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return document{}
	}
	require.NoError(t, err)
	var stands document
	require.NoError(t, json.Unmarshal(message.Data, &stands))
	return stands
}

type row struct {
	number int64
	hash   string
	stored bool
}

func (r *rig) newest(t *testing.T) row {
	t.Helper()
	var newest row
	require.NoError(t, r.database.Pool.QueryRow(t.Context(),
		`select number, hash, stored_at is not null from access_lists order by number desc limit 1`).Scan(&newest.number, &newest.hash, &newest.stored))
	return newest
}

func (r *rig) count(t *testing.T, query string) int {
	t.Helper()
	var count int
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), query).Scan(&count))
	return count
}

func (r *rig) requireStands(t *testing.T) {
	t.Helper()
	stands, newest := r.outside(t), r.newest(t)
	require.Equal(t, newest, row{stands.Record.Number(), stands.Record.Hash(), true})
	require.Zero(t, r.count(t, `select count(*) from access_list_changes`), "changes without a number")
}

func (s *server) requireNoAlert(t *testing.T) {
	t.Helper()
	for line := range strings.Lines(s.logs.String()) {
		require.NotContains(t, line, `"level":"ERROR"`)
	}
}

var everybody = []string{olga, pavel, ana, kim, quinn, nora}

func (s *server) line(message string) (map[string]any, bool) {
	var lines []map[string]any
	for text := range strings.Lines(s.logs.String()) {
		var line map[string]any
		if json.Unmarshal([]byte(text), &line) == nil {
			lines = append(lines, line)
		}
	}
	return logtest.LineWhere(lines, func(line map[string]any) bool { return strings.Contains(line["msg"].(string), message) })
}

func gunzip(t *testing.T, packed []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	require.NoError(t, err)
	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	return body
}
