//go:build unix

package accesslist

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestAChangeGetsANumberAndStandsOutside(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	server := r.newServer(t, nil)
	require.NoError(t, server.pass(t.Context()))
	r.requireStands(t)
	first := r.newest(t)

	require.NoError(t, server.pass(t.Context()))
	require.Equal(t, first, r.newest(t), "nobody has written")

	r.write(t, list("KITE", ana))
	require.NoError(t, server.pass(t.Context()))
	r.requireStands(t)
	second := r.newest(t)
	require.Greater(t, second.number, first.number)
	require.NotEqual(t, first.hash, second.hash)

	r.write(t, list("KITE", ana))
	require.NoError(t, server.pass(t.Context()))
	r.requireStands(t)
	again := r.newest(t)
	require.Greater(t, again.number, second.number, "a write that found nothing to change counts")
	require.Equal(t, second.hash, again.hash)
	server.requireNoAlert(t)
}

func TestWhatStandsBesideTheListNamesTheEarlierOnes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	server := r.newServer(t, nil)
	var numbers []known
	for i := range 4 {
		if i > 0 {
			r.write(t, list("KITE", ana))
		}
		require.NoError(t, server.pass(t.Context()))
		newest := r.newest(t)
		numbers = append(numbers, known{newest.number, newest.hash})
	}
	r.exec(t, `update access_lists set made_at = made_at - interval '31 days' where number = $1`, numbers[0].Number)
	r.exec(t, `update access_lists set confirmed = true where number = $1`, numbers[1].Number)
	r.exec(t, `update projects set visibility = 'private' where key = 'WREN'`)
	require.NoError(t, server.pass(t.Context()))
	newest := r.newest(t)
	require.Equal(t, beside{Number: newest.number, Hash: newest.hash, Confirmed: numbers[1].Number, Known: numbers[1:]}, r.beside(t))

	var last int64
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), `select max(number) from access_lists where holds_change`).Scan(&last))
	require.Equal(t, numbers[3].Number, last, "a switch to private is no change of an owner, an access list or a group")
}

func (r *rig) beside(t *testing.T) beside {
	t.Helper()
	parts := strings.Split(r.outside(t).Beside, ".")
	require.Len(t, parts, 3)
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var stands beside
	require.NoError(t, json.Unmarshal(payload, &stands))
	return stands
}

type stopper struct {
	mu   sync.Mutex
	left int
	stop context.CancelFunc
	at   string
}

func (s *stopper) arm(place int, stop context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left, s.stop, s.at = place, stop, ""
}

func (s *stopper) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.left--; s.left == 0 && s.stop != nil {
		s.stop()
		s.at = strings.Join(strings.Fields(data.SQL), " ")
	}
	return ctx
}

func (*stopper) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAServerThatIsKilledBeforeAnyStatementOfItsPassLosesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stops := &stopper{}
	killed, next := r.newServer(t, stops), r.newServer(t, nil)
	require.NoError(t, killed.pass(t.Context()))
	follower := r.follower(t)
	stop := next.run(t)
	follower.ask(t, next)
	stop()

	reached := []string{}
	for place := 1; ; place++ {
		r.write(t, list("KITE", ana))
		if place%2 == 0 {
			r.write(t, unlist("KITE", ana))
		}
		ctx, kill := context.WithCancel(t.Context())
		stops.arm(place, kill)
		err := killed.pass(ctx)
		kill()
		if stops.at == "" {
			require.NoError(t, err)
			break
		}
		require.ErrorIs(t, err, context.Canceled, stops.at)
		reached = append(reached, stops.at)

		require.NoError(t, next.pass(t.Context()), "after a kill before %s", stops.at)
		r.requireStands(t)
		r.requireSeesAsDispatch(t, readOutsideList(t, r.outside(t)), "a kill before "+stops.at)
		next.requireNoAlert(t)
	}
	for _, statement := range []string{"insert into access_lists", "delete from access_list_changes", "commit", "update access_lists set stored_at"} {
		require.True(t, slices.ContainsFunc(reached, func(at string) bool { return strings.HasPrefix(at, statement) }), "no kill before %q in %q", statement, reached)
	}
}

func TestAServerThatIsKilledAroundItsWriteToNATSLosesNothing(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name     string
		withhold func(r *rig, s *server) *testnats.Withheld
		given    bool
		stands   bool
	}{
		{"before it reads the list outside", func(_ *rig, s *server) *testnats.Withheld { return s.nats.Withhold(leaderRead, "") }, false, false},
		{"before it writes the list outside", func(_ *rig, s *server) *testnats.Withheld { return s.nats.Withhold(listSubject, "") }, true, false},
		{"before it hears that the list stands outside", func(r *rig, s *server) *testnats.Withheld {
			info, err := r.admin.StreamInfo(listStream)
			require.NoError(t, err)
			return s.nats.WithholdPublishAck(listStream, info.State.LastSeq+1)
		}, true, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			killed, next := r.newServer(t, nil), r.newServer(t, nil)
			require.NoError(t, killed.pass(t.Context()))
			before := r.newest(t)
			r.write(t, list("KITE", ana))
			withheld := step.withhold(r, killed)
			ctx, kill := context.WithCancel(t.Context())
			ended := make(chan error, 1)
			go func() { ended <- killed.pass(ctx) }()
			testwait.Receive(t, "the pass to reach the step", withheld.Held())
			kill()
			require.Error(t, testwait.Receive(t, "the killed pass to end", ended))
			withheld.Drop()

			require.Equal(t, step.given, r.newest(t).number > before.number, "the number is given out")
			require.Equal(t, step.stands, r.outside(t).Record.Number() > before.number, "the new list stands outside")
			require.NoError(t, next.pass(t.Context()))
			r.requireStands(t)
			next.requireNoAlert(t)
		})
	}
}

type listener struct {
	mu    sync.Mutex
	heard []string
}

func (l *listener) listen(t *testing.T, url, seed string, grant natsgrant.Permissions) {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, url, seed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.NotEmpty(t, grant.Subscribe)
	for _, entry := range grant.Subscribe {
		subject, queue, _ := strings.Cut(entry, " ")
		_, err := conn.QueueSubscribe(subject, queue, func(message *nats.Msg) {
			data := string(message.Data)
			for _, form := range []string{`{"form":1,"record":`, base64.StdEncoding.EncodeToString([]byte(`{"form":1,"record":`))[:20]} {
				if strings.Contains(data, form) {
					l.mu.Lock()
					l.heard = append(l.heard, message.Subject)
					l.mu.Unlock()
				}
			}
		})
		require.NoError(t, err, entry)
	}
	require.NoError(t, conn.Flush())
	require.NoError(t, conn.LastError())
	t.Cleanup(func() {
		require.NoError(t, conn.Flush())
		l.mu.Lock()
		defer l.mu.Unlock()
		require.Empty(t, l.heard, "another login heard the list")
	})
}

func TestTheListIsAnsweredWithoutNATSAndStandsOutsideOnceItIsBack(t *testing.T) {
	t.Parallel()
	hostSeed, host := testnats.User(t)
	listenerSeed, listening := testnats.User(t)
	r := newRig(t, testnats.GrantedUser{Public: host, Grant: serverGrant(natsgrant.Host(machine))},
		testnats.GrantedUser{Public: listening, Grant: serverGrant(natsgrant.Listener(machine, natslayout.StoreAccountWords()))})
	(&listener{}).listen(t, r.server.URL(), hostSeed, natsgrant.Host(machine))
	(&listener{}).listen(t, r.server.URL(), listenerSeed, natsgrant.Listener(machine, natslayout.StoreAccountWords()))

	server, follower := r.newServer(t, nil), r.follower(t)
	server.run(t)
	require.Equal(t, accesswire.NewList, follower.ask(t, server))
	testwait.Eventually(t, "the first list outside", func() bool { return r.outside(t).Record.Number() == follower.record.Number() })

	server.nats.Cut()
	testwait.Eventually(t, "the server to lose NATS", func() bool { return !server.config.Outside.Connected() })
	for _, write := range []func(context.Context, pgx.Tx, *events.Broker) error{list("KITE", ana), list("KITE", quinn), unlist("KITE", ana)} {
		began := time.Now()
		r.write(t, write)
		require.Less(t, time.Since(began), time.Second)
		require.Equal(t, accesswire.NewList, follower.ask(t, server))
		r.requireSeesAsDispatch(t, follower.list, "without NATS")
	}
	require.Less(t, r.outside(t).Record.Number(), follower.record.Number())

	server.nats.Restore()
	restored := time.Now()
	testwait.Eventually(t, "the newest list outside", func() bool { return r.newest(t).stored })
	require.Less(t, time.Since(restored), 10*time.Second)
	r.requireStands(t)
	require.Equal(t, accesswire.Current, follower.ask(t, server))
	server.requireNoAlert(t)
}

func TestTheListThatGetsANumberIsReadUnderTheLock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gate := storetest.NewStatementGate()
	server := r.newServer(t, gate)
	require.NoError(t, server.pass(t.Context()))
	r.write(t, list("KITE", ana))
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, `hashtext('dispatch-access-lists')`)
	},
		func(ctx context.Context, _ *pgx.Conn) { r.write(t, unlist("KITE", ana)) })
	require.NoError(t, server.pass(t.Context()))
	r.requireStands(t)
	require.False(t, readOutsideList(t, r.outside(t)).Sees(ana, "KITE"), "the list names somebody who was taken off before it got its number")
	require.Equal(t, 2, r.count(t, `select count(*) from access_lists`))
}

type afterTheFirstReading struct {
	once sync.Once
	do   func()
}

func (a *afterTheFirstReading) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, a, data.SQL)
}

func (a *afterTheFirstReading) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(a) == databaseSQL && a.do != nil {
		a.once.Do(a.do)
	}
}

func TestAPassKnowsTheListThatAnotherServerStoredAfterItsFirstReading(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	reading := &afterTheFirstReading{}
	server, other := r.newServer(t, reading), r.newServer(t, nil)
	require.NoError(t, server.pass(t.Context()))
	overtaken := false
	reading.do = func() {
		r.write(t, list("KITE", ana))
		require.NoError(t, other.pass(t.Context()))
		overtaken = true
	}
	require.NoError(t, server.pass(t.Context()))
	require.True(t, overtaken)
	r.requireStands(t)
	require.True(t, readOutsideList(t, r.outside(t)).Sees(ana, "KITE"))
	require.Equal(t, 2, r.count(t, `select count(*) from access_lists`))
	server.requireNoAlert(t)
}

func readOutsideList(t *testing.T, stands document) accesswire.List {
	t.Helper()
	list, err := accesswire.Open(stands.Record, gunzip(t, stands.List))
	require.NoError(t, err)
	return list
}

func TestAListOutsideThatTheDatabaseDoesNotKnowStaysThere(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		signed bool
	}{{"signed by Dispatch", true}, {"signed by nobody here", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			server := r.newServer(t, nil)
			require.NoError(t, server.pass(t.Context()))
			signer := r.key
			if !row.signed {
				signer = newKey(t)
			}
			foreign, err := newSignature(signer, nil)
			require.NoError(t, err)
			body, err := accesswire.Encode(accesswire.List{Limited: []string{ana}})
			require.NoError(t, err)
			above := time.Now().Add(time.Hour).UnixMicro()
			value, err := foreign.write(numbered{number: above, hash: accesswire.Hash(body), body: body}, beside{Number: above, Hash: accesswire.Hash(body)})
			require.NoError(t, err)
			_, err = r.admin.Publish(listSubject, value)
			require.NoError(t, err)

			r.write(t, list("KITE", ana))
			server.run(t)
			follower := r.follower(t)
			require.Equal(t, accesswire.NewList, follower.ask(t, server))
			require.True(t, follower.list.Sees(ana, "KITE"))
			require.Equal(t, row.signed, follower.record.Number() > above, "a number above the one outside")
			require.Equal(t, above, r.outside(t).Record.Number(), "Dispatch wrote over a list that its database does not know")
			line := testwait.Until(t, "the alert's line", func() (map[string]any, bool) {
				return server.line("the database does not know the access list that stands outside it")
			})
			require.Equal(t, "ERROR", line["level"])
			require.InDelta(t, above, line["number"], 0)
			require.Equal(t, accesswire.Hash(body), line["hash"])
			require.Equal(t, row.signed, line["signed"])
			require.NotContains(t, server.logs.String(), "example.test", "a line names a person")
		})
	}
}

func TestAListOutsideInAnUnknownFormStaysThere(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	server := r.newServer(t, nil)
	require.NoError(t, server.pass(t.Context()))
	_, err := r.admin.Publish(listSubject, []byte(`{"form":2,"record":"x"}`))
	require.NoError(t, err)
	r.write(t, list("KITE", ana))
	require.ErrorIs(t, server.pass(t.Context()), errUnreadable)
	message, err := r.admin.GetLastMsg(listStream, listSubject)
	require.NoError(t, err)
	require.Equal(t, `{"form":2,"record":"x"}`, string(message.Data))
	require.Contains(t, server.logs.String(), "the access list outside the database cannot be read")
	require.False(t, r.newest(t).stored)

	r.exec(t, `update access_lists set made_at = made_at - interval '9 minutes' where stored_at is null`)
	require.ErrorIs(t, server.pass(t.Context()), errUnreadable)
	server.requireNoAlert(t)
	r.exec(t, `update access_lists set made_at = made_at - interval '2 minutes' where stored_at is null`)
	require.ErrorIs(t, server.pass(t.Context()), errUnreadable)
	line, ok := server.line("the access list outside the database has been behind for more than 10 minutes")
	require.True(t, ok, server.logs.String())
	require.Equal(t, "ERROR", line["level"])
	require.InDelta(t, 11, line["minutes"], 0)
}

func TestAListThatWasLostOutsideIsStoredAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	server := r.newServer(t, nil)
	require.NoError(t, server.pass(t.Context()))
	newest := r.newest(t)
	require.NoError(t, r.admin.DeleteStream(listStream))
	require.True(t, bus.BucketMissing(server.pass(t.Context())))
	require.Contains(t, server.logs.String(), "the access list's bucket waits for topology provisioning")
	r.provision(t)
	require.NoError(t, server.pass(t.Context()))
	r.requireStands(t)
	require.Equal(t, newest, r.newest(t))

	kv, err := r.admin.KeyValue(bus.AccessListBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete(bus.AccessListKey))
	require.NoError(t, server.pass(t.Context()))
	r.requireStands(t)
}

func TestADispatchWithoutASettingKeepsNoList(t *testing.T) {
	t.Parallel()
	reason := errors.New("ENVOY_MACHINE_ID is not set")
	keeper := Without(reason)
	require.ErrorIs(t, keeper.Kept(), ErrNotKept)
	require.ErrorIs(t, keeper.Kept(), reason)
	_, err := keeper.Answer(t.Context(), accesswire.NewQuestion(accesswire.Record{}))
	require.ErrorIs(t, err, ErrNotKept)
}

func TestTheListSeesWhatDispatchsRuleSees(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.exec(t, `insert into people (email, member_kind) values ($1, 'restricted')`, nora)
	r.exec(t, `insert into access_groups (name, owner) values ('crew', $1)`, pavel)
	r.exec(t, `insert into access_group_members (group_name, person) select 'crew', unnest($1::text[])`, []string{kim, quinn})
	r.exec(t, `delete from projects`)
	for key, project := range map[string]struct{ visibility, switched string }{
		"OPEN": {"public", ""}, "CLOSED": {"private", ""}, "CLOSING": {"public", "preparing"}, "KEPT": {"public", "cancelled"}, "SHUT": {"private", "committed"},
	} {
		r.exec(t, `insert into projects (key, name, default_assignee, owner, visibility) values ($1, $1, $2, $3, $4)`, key, nora, olga, project.visibility)
		r.exec(t, `insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, '{}'), ($1, 'group', 'crew', '{}')`, key, ana)
		if project.switched != "" {
			r.exec(t, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, 1, $2, $3, now())`, key, project.switched, olga)
		}
	}
	server, follower := r.newServer(t, nil), r.follower(t)
	server.run(t)
	follower.ask(t, server)
	r.requireSeesAsDispatch(t, follower.list, "the numbered list")
	for person, seen := range map[string][]string{
		olga: {"CLOSED", "CLOSING", "KEPT", "OPEN", "SHUT"}, ana: {"CLOSED", "CLOSING", "KEPT", "OPEN", "SHUT"},
		kim: {"CLOSED", "CLOSING", "KEPT", "OPEN", "SHUT"}, quinn: {"CLOSED", "CLOSING", "KEPT", "OPEN", "SHUT"},
		pavel: {"KEPT", "OPEN"}, nora: nil,
	} {
		var sees []string
		for _, project := range follower.list.Projects {
			if follower.list.Sees(person, project.Key) {
				sees = append(sees, project.Key)
			}
		}
		require.Equal(t, seen, sees, person)
	}
}

func (r *rig) requireSeesAsDispatch(t *testing.T, list accesswire.List, after string) {
	t.Helper()
	require.Len(t, list.Projects, r.count(t, `select count(*) from projects`))
	for _, project := range list.Projects {
		for _, person := range everybody {
			answer, err := access.Answer(t.Context(), r.database.Pool, project.Key, person)
			require.NoError(t, err)
			require.Equal(t, answer.Visible && (project.State != accesswire.Preparing || names(list, project, person)), list.Sees(person, project.Key),
				"%s: %s and %s", after, person, project.Key)
		}
	}
}

func names(list accesswire.List, project accesswire.Project, person string) bool {
	return project.Owner == person || slices.Contains(project.People, person) || slices.ContainsFunc(list.Groups, func(group accesswire.Group) bool {
		return slices.Contains(project.Groups, group.Name) && slices.Contains(group.Members, person)
	})
}
