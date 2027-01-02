package main

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	moverToken  = "the token of the mover"
	waitsAtMost = "ENVOY_TEST_ROLE_MOVE_WAITS_AT_MOST"
)

type moveStack struct {
	*testing.T
	log, native     *testnats.Server
	onLog, onNative *nats.Conn
	files           moveRig
	program         string
	env             []string
}

func stackConfig(server, more string) string {
	type subjects struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny,omitempty"`
	}
	user := func(name string, grant natsgrant.Permissions) string {
		text, _ := jsonv2.Marshal(map[string]any{"user": name, "password": moverToken, "permissions": map[string]subjects{
			"publish": {append(slices.Clone(grant.Publish), "unanswered"), grant.PublishDeny}, "subscribe": {grant.Subscribe, grant.SubscribeDeny},
		}})
		return string(text)
	}
	return fmt.Sprintf(`server_name: %s
jetstream {}
%s
authorization { users: [ { user: admin, password: admin }, %s ] }
accounts { SYS { users: [ %s ] } }
system_account: SYS
no_auth_user: admin
`, server, more, user(natscred.RoleMoveUser, natsgrant.RoleMove()), user(natscred.RoleMoveCensusUser, natsgrant.RoleMoveCensus()))
}

func startMoveStack(t *testing.T, sets int, longest time.Duration) *moveStack {
	t.Helper()
	s := &moveStack{T: t, files: moveRig{t: t, files: t.TempDir()}, program: cmdtest.Build(t, name, "testhooks")}
	s.env = []string{
		"NATS_SERVICE_TOKEN_FILE=" + s.files.file("token", moverToken), "ENVOY_MESSAGE_ID_KEY_FILE=" + s.files.file("key", strings.Repeat("ab", 32)),
		"ENVOY_DISPATCH_IDENTITY=none", waitsAtMost + "=" + longest.String(),
	}
	s.log, s.onLog = s.serves("log-1", "NATS_URLS", "NATS_SERVER_ADDRESSES")
	s.native, s.onNative = s.log, s.onLog
	if sets == 2 {
		s.native, s.onNative = s.serves("native-1", "NATIVE_NATS_URLS", "NATIVE_NATS_SERVER_ADDRESSES")
	} else {
		s.env = append(s.env, "NATIVE_NATS_SERVER_ADDRESSES=none")
	}
	configs := rolestoretest.Configs()
	for _, bucket := range []string{bus.RoleClaimBucket, bus.KnownSessionBucket} {
		configs["KV_"+bucket] = nats.StreamConfig{Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, AllowDirect: true}
	}
	for name, config := range configs {
		server, conn := s.log, s.onLog
		if set, err := topology.ServersOf(name); err == nil && set == topology.NativeServers {
			server, conn = s.native, s.onNative
		}
		rolestoretest.Make(t, &testnats.Cluster{Servers: []*testnats.Server{server}}, conn, config)
	}
	rolestoretest.Private(t, s.onLog)
	rolestoretest.Serve(t, s.onLog, roles.Group{Side: roles.GroupListener, Roles: []string{}}, roles.Group{Side: roles.GroupListener})
	listener, err := nats.Connect(s.log.URL(), nats.Name("envoy-listener one role-rules=2 role-keys=yes"))
	require.NoError(t, err)
	t.Cleanup(listener.Close)
	return s
}

func (s *moveStack) serves(name, urls, addresses string) (*testnats.Server, *nats.Conn) {
	s.Helper()
	server, url := testnats.StartConfig(s.T, stackConfig(name, ""), []string{"-js"}, true)
	s.env = append(s.env, urls+"="+url, addresses+"="+name+"="+s.repairedBuild(name))
	return server, testnats.Connect(s.T, url)
}

func (s *moveStack) repairedBuild(server string) (address string) {
	s.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(s, err)
	s.Cleanup(func() { _ = listener.Close() })
	build := natsversion.CurrentHubRule().Patched[0]
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = fmt.Fprintf(conn, `INFO {"server_id":"%s","server_name":"%[1]s","version":"%s","git_commit":"%s","headers":true,"max_payload":1048576}`+"\r\n", server, build.Version, build.GitCommit)
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

func (s *moveStack) start(args ...string) *cmdtest.Process {
	s.Helper()
	command := exec.Command(s.program, append([]string{moveGroup}, args...)...)
	command.Env = s.env
	return cmdtest.Start(s.T, name, command)
}

func (s *moveStack) ends(process *cmdtest.Process) ended {
	s.Helper()
	process.WaitExit(s.T, "its last line")
	said := slices.DeleteFunc(strings.SplitAfter(process.Output.String(), "\n"), func(line string) bool { return strings.HasPrefix(line, `{"time":`) })
	return read(s.T, process.Cmd.ProcessState.ExitCode(), strings.Join(said, ""), process.Output.String())
}

func (s *moveStack) shows(want standing) {
	s.Helper()
	status := s.ends(s.start(showRest...))
	require.Equal(s, "status", status.word, status.out)
	require.Zero(s, status.code, status.out)
	require.Equal(s, want, status.standing, status.out)
}

func (s *moveStack) moves(want standing, args ...string) {
	s.Helper()
	end := s.ends(s.start(args...))
	require.Equal(s, "moved", end.word, end.out)
	require.Equal(s, want, end.standing, end.out)
	again := s.ends(s.start(args...))
	require.Equal(s, "already", again.word, again.out)
	require.Equal(s, want, again.standing, again.out)
}

func (s *moveStack) stream(conn *nats.Conn) nats.JetStreamContext {
	s.Helper()
	js, err := conn.JetStream(testnats.MaxWait(s.T))
	require.NoError(s, err)
	return js
}

func (s *moveStack) keeps(ids ...string) {
	s.Helper()
	for _, id := range ids {
		body, err := json.Marshal(contracts.Envelope{
			EventID: id + "-event", Source: "agent", SourceSession: "ses_sender", Topic: contracts.RoleTopicPrefix + reviewer.Key(), DedupeKey: id,
			IssuedAt: time.Now().UnixMilli(), PayloadSummary: "a summary", Payload: "a text", TraceID: id,
		})
		require.NoError(s, err)
		_, err = s.stream(s.onLog).PublishMsg(&nats.Msg{
			Subject: bus.KeptRoleSubject(reviewer.Key()), Data: body, Header: nats.Header{nats.MsgIdHdr: {bus.KeptMsgID(id, reviewer.Key())}},
		})
		require.NoError(s, err)
	}
}

func (s *moveStack) holds(session string) {
	s.Helper()
	body, err := json.Marshal(store.RoleClaim{HolderSessionID: session, BoundEpoch: 3, ClaimedAt: time.Now().UnixMilli(), ClientInstanceID: "p"})
	require.NoError(s, err)
	rolestoretest.Put(s.T, s.onLog, bus.RoleClaimBucket, reviewer.Key(), body)
}

func (s *moveStack) record(conn *nats.Conn, bucket, key string) []byte {
	s.Helper()
	stored, err := s.stream(conn).GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	require.NoError(s, err)
	return stored.Data
}

func (s *moveStack) atTheListeners() (holder string, unread []string) {
	s.Helper()
	group, err := roles.DecodeGroup(bus.RoleGroupRest, s.record(s.onLog, bus.RoleGroupsBucket, bus.RoleGroupRest))
	require.NoError(s, err)
	js := s.stream(s.onLog)
	log, err := js.StreamInfo(bus.Stream)
	require.NoError(s, err)
	for seq := log.State.FirstSeq; seq <= log.State.LastSeq; seq++ {
		stored, err := js.GetMsg(bus.Stream, seq)
		require.NoError(s, err)
		if stored.Subject == bus.KeptRoleSubject(reviewer.Key()) && !group.Place.Done(seq, stored.Time, "") {
			unread = append(unread, s.idOf(stored))
		}
	}
	if claim, err := store.DecodeRoleClaim(s.record(s.onLog, bus.RoleClaimBucket, reviewer.Key())); err == nil {
		holder = claim.HolderSessionID
	}
	return holder, unread
}

func (s *moveStack) atTheService() (holder string, unread []string) {
	s.Helper()
	js, mail := s.stream(s.onNative), topology.RoleMailStreamOf(reviewer.Project, reviewer.Name)
	stored, err := js.StreamInfo(mail.Name(), &nats.StreamInfoRequest{SubjectsFilter: mail.Prefix() + reviewer.Key() + ".*"})
	require.NoError(s, err)
	for subject := range stored.State.Subjects {
		message, err := js.GetLastMsg(mail.Name(), subject)
		require.NoError(s, err)
		unread = append(unread, s.idOf(message))
	}
	slices.Sort(unread)
	if record := s.record(s.onNative, bus.RoleLeasesBucket, reviewer.Key()); record != nil {
		lease, err := rolelease.DecodeLease(reviewer, record)
		require.NoError(s, err)
		if lease.Holder != nil {
			holder = lease.Holder.Session
		}
	}
	return holder, unread
}

func (s *moveStack) idOf(stored *nats.RawStreamMsg) string {
	s.Helper()
	var item contracts.Envelope
	require.NoError(s, json.Unmarshal(stored.Data, &item))
	return item.DedupeKey
}

func TestTheBuiltCommandMovesAGroupThereAndBack(t *testing.T) {
	t.Parallel()
	for sets, name := range map[int]string{1: "on one set of servers", 2: "on two sets of servers"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startMoveStack(t, sets, 8*time.Second)
			s.keeps("m1", "m2")
			s.holds("ses_holder")
			s.shows(standing{"listener", "no"})

			there := s.start(toService...)
			there.WaitForOutput(t, "The group is open")
			s.shows(standing{"service", "yes"})
			end := s.ends(there)
			require.Equal(t, "moved", end.word, end.out)
			require.Equal(t, standing{"service", "no"}, end.standing, end.out)
			s.shows(standing{"service", "no"})
			holder, unread := s.atTheService()
			require.Equal(t, "ses_holder", holder)
			require.Equal(t, []string{"m1", "m2"}, unread)
			holder, unread = s.atTheListeners()
			require.Empty(t, holder)
			require.Empty(t, unread)
			again := s.ends(s.start(toService...))
			require.Equal(t, "already", again.word, again.out)

			s.moves(standing{"listener", "no"}, toListener...)
			holder, unread = s.atTheListeners()
			require.Equal(t, "ses_holder", holder)
			require.Equal(t, []string{"m1", "m2"}, unread)
			holder, unread = s.atTheService()
			require.Empty(t, holder)
			require.Empty(t, unread)
		})
	}
}

var secondLook = regexp.MustCompile(`It waits until (\S+), to look once more`)

func TestTheBuiltCommandGoesOnAfterEachLostConnection(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]func(s *moveStack) *testnats.Server{
		"envoy-role-move":        func(s *moveStack) *testnats.Server { return s.log },
		"envoy-role-move-census": func(s *moveStack) *testnats.Server { return s.log },
		"envoy-role-move-native": func(s *moveStack) *testnats.Server { return s.native },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startMoveStack(t, 2, 25*time.Second)
			s.keeps("m1")
			move := s.start(toService...)
			move.WaitForOutput(t, "to look once more")
			require.Equal(t, 1, server(s).DisconnectClient(t, name))
			end := s.ends(move)
			require.Equal(t, "moved", end.word, end.out)
			require.Equal(t, standing{"service", "no"}, end.standing)
			require.Equal(t, 1, strings.Count(end.out, "This start ends: a connection was lost: "+name+": "), end.out)
			waits := secondLook.FindAllStringSubmatch(end.out, -1)
			require.Len(t, waits, 2, end.out)
			require.Equal(t, waits[0][1], waits[1][1], "both starts wait for the same second look: %s", end.out)
			_, unread := s.atTheService()
			require.Equal(t, []string{"m1"}, unread)
		})
	}
}

// TestALostConnectionDoesNotBeginTheWaitForTheSecondLookAgain has a login that ends before the ten minutes do.
func TestALostConnectionDoesNotBeginTheWaitForTheSecondLookAgain(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		var opened time.Time
		r.meets = func(start int, lost func(error)) error {
			if start < 4 {
				r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
					if opened.IsZero() && a.Kind == rolemove.ActionNote && a.Note.Store == 1 && a.Note.Record.Side == roles.GroupService {
						opened = time.Now()
					}
					return rolemovetest.Arrives
				}
				time.AfterFunc(3*time.Minute, func() { lost(errLost) })
			}
			return nil
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, 4, end.starts, end.out)
		require.InDelta(t, 10*time.Minute, time.Since(opened), float64(5*time.Second), end.out)
	})
}

func TestTheBuiltCommandSignsInAgainAfterARefusedToken(t *testing.T) {
	t.Parallel()
	s := startMoveStack(t, 1, time.Second)
	s.files.file("token", "a token that no server knows")
	status := s.ends(s.start(showRest...))
	require.Equal(t, 1, status.code, status.out)
	require.Equal(t, "unfinished", status.word)
	require.Contains(t, status.out, "Authorization Violation")

	move := s.start(toService...)
	move.WaitForOutput(t, "This start ends: no connection to the stores: ", "Authorization Violation")
	s.files.file("token", moverToken)
	end := s.ends(move)
	require.Equal(t, "moved", end.word, end.out)
}

func TestNoConnectionOfAStartOutlivesIt(t *testing.T) {
	t.Parallel()
	s := startMoveStack(t, 2, time.Second)
	call, err := readMoveArguments(toService, nil)
	require.NoError(t, err)
	call, err = call.withSettings(s.env)
	require.NoError(t, err)
	ofTheMove := func(servers ...*testnats.Server) (names []string) {
		for _, server := range servers {
			for _, connection := range server.Connections(t) {
				if connection.Stop == nil && strings.HasPrefix(connection.Name, moveConnection) {
					names = append(names, connection.Name)
				}
			}
		}
		slices.Sort(names)
		return names
	}
	nothingStays := func(servers ...*testnats.Server) {
		t.Helper()
		testwait.Until(t, "the servers to have no connection of the move", func() ([]string, bool) {
			names := ofTheMove(servers...)
			return names, len(names) == 0
		})
	}
	open := openMove(slog.New(slog.DiscardHandler))
	stores, err := open(t.Context(), call, func(error) {})
	require.NoError(t, err)
	require.Equal(t, []string{"envoy-role-move", "envoy-role-move-census", "envoy-role-move-native"}, ofTheMove(s.log, s.native))
	stores.close()
	nothingStays(s.log, s.native)

	s.native.Stop(t)
	_, err = open(t.Context(), call, func(error) {})
	require.ErrorContains(t, err, "envoy-role-move-native: ")
	nothingStays(s.log)
}

// TestTheBuiltCommandNamesALeaderThatSaysNothing has a store whose leader gets each question about it and answers none.
func TestTheBuiltCommandNamesALeaderThatSaysNothing(t *testing.T) {
	t.Parallel()
	s := startMoveStack(t, 1, time.Second)
	stream := "KV_" + bus.RoleLeasesBucket
	_, err := s.onLog.Subscribe("unanswered", func(*nats.Msg) {})
	require.NoError(t, err)
	require.NoError(t, s.log.Reload(t, stackConfig("log-1", fmt.Sprintf(`mappings: { "$JS.API.STREAM.INFO.%s": "unanswered" }`, stream))))
	began := time.Now()
	status, move := s.start(showRest...), s.start(toService...)
	for _, want := range []struct {
		word string
		code int
		of   *cmdtest.Process
	}{{"status", 1, status}, {"blocked", 4, move}} {
		end := s.ends(want.of)
		require.Equal(t, want.word, end.word, end.out)
		require.Equal(t, want.code, end.code, end.out)
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.Contains(t, end.out, "ask the leader of "+stream)
		require.Less(t, time.Since(began), 40*time.Second, end.out)
	}
}

func TestOnlyTheProgramOfTheTestsShortensTheWaitsOfAMove(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		tags  []string
		knows bool
	}{{[]string{"testhooks"}, true}, {nil, false}} {
		program, err := os.ReadFile(cmdtest.Build(t, name, row.tags...))
		require.NoError(t, err)
		require.Equal(t, row.knows, strings.Contains(string(program), waitsAtMost), "the program built with the tags %v knows the setting", row.tags)
	}
}
