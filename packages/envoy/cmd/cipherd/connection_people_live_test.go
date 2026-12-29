//go:build unix

package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	lossSession  = "ses_that_loses_p"
	fullToken    = "asks-for-p-and-q-and-has-both"
	renewedToken = "asks-for-p-and-q-and-has-q"
	cutPassword  = "the-closer"
)

type holdFunc func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error)

// lossStand is three real servers with an auth service and a closer of this process over one login
// database. Its tokens are values: what a renewed token leaves out is given where the list is stored.
type lossStand struct {
	*cutStand
	looks    *cutLooks
	registry *metrics.Registry
	source   dispatchSource
	signIn   func(url, token string) (*nats.Conn, error)

	mu   sync.Mutex
	hold holdFunc
	cuts []closer.Cut
}

func lossSubject(project string) string { return "test.native." + lossSession + "." + project }

func grantOf(projects []string) natsgrant.Permissions {
	subjects := []string{"_INBOX.>"}
	for _, project := range projects {
		subjects = append(subjects, lossSubject(project)+".>")
	}
	return natsgrant.Permissions{Publish: subjects, Subscribe: subjects}
}

func newLossStand(t *testing.T) *lossStand {
	t.Helper()
	st := storetest.Open(t)
	schema, err := migratedSchema(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	keys, seeds := testnats.NewCalloutKeys(t), t.TempDir()
	if err := keys.WriteSeeds(seeds); err != nil {
		t.Fatal(err)
	}
	mailSeed, mailKey := testnats.User(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(_, address string) string { return address },
		testnats.StaticUser{NKey: mailKey, Publish: []string{">"}, Subscribe: []string{">"}})
	label, err := natscallout.NewLabel(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := &lossStand{
		cutStand: &cutStand{hubs: hubs, door: startHubDoor(t, hubs), mailSeed: mailSeed, db: st.Pool},
		registry: metrics.New(), source: newDispatchSource(t, st.Pool, schema),
	}
	lists := sessionlist.Store{Pool: st.Pool, Schema: schema, Looks: true}
	s.hold = lists.Hold
	s.looks = &cutLooks{ends: ends.Store{Pool: st.Pool, Schema: schema}, lists: lists, servers: []string{"n1", "n2", "n3"},
		label: label, clock: clock.Real(), metrics: newCutMetrics(s.registry)}
	s.looks.resolveBy(s.source.losses())
	s.source.apply(t, 10, accesswire.Public)
	if _, err := st.Pool.Exec(t.Context(), `update nats_cuts set finished_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}

	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	s.signIn = func(url, token string) (*nats.Conn, error) {
		sign := func(nonce []byte) ([]byte, error) {
			signed, err := cipherclient.ConnectionProof(key, token, string(nonce))
			return []byte(signed), err
		}
		return nats.Connect(url, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
			nats.Timeout(10*time.Second), nats.NoReconnect())
	}
	s.startAuthService(t, seeds, label, thumbprint, sessionpath.Store{Pool: st.Pool, Schema: schema})
	s.startCloser(t)
	return s
}

func (s *lossStand) startAuthService(t *testing.T, seeds string, label func(kind, id string) string, thumbprint string, paths sessionpath.Store) {
	t.Helper()
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"example-hub"})
	if err != nil {
		t.Fatal(err)
	}
	granted := map[string][]string{fullToken: {"P", "Q"}, renewedToken: {"Q"}}
	omitted := map[string][]string{renewedToken: {"P"}}
	decide := func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
		if req.Password == cutPassword {
			return natscallout.Decision{Name: "connection-cut/example", Account: "$SYS", Grant: natsgrant.ConnectionCut(),
				Expires: time.Now().Add(time.Hour), Labels: []string{label("service", "the-closer")}}, nil
		}
		deps.Lists = func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
			list.Omitted, list.Member = omitted[req.Token], rights.MemberFull
			s.mu.Lock()
			hold := s.hold
			s.mu.Unlock()
			return hold(ctx, session, list, lasts)
		}
		deps.NativeGrant = func(string) (natsgrant.Permissions, error) { return grantOf(granted[req.Token]), nil }
		decision, err := natscallout.Decide(ctx, deps, services, req)
		if err == nil {
			decision.Labels = append(decision.Labels, label("member", string(rights.MemberFull)))
		}
		return decision, err
	}
	service, err := natscallout.StartDeciding(t.Context(), natscallout.Settings{
		URLs: []string{s.door.url}, SeedFile: filepath.Join(seeds, "service.seed"), IssuerSeedFile: filepath.Join(seeds, "issuer.seed"),
		XKeySeedFile: filepath.Join(seeds, "xkey.seed"), Protected: protected,
	}, natscallout.Deps{
		Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
			return oauthwire.Introspection{Active: true, Session: lossSession, Person: losesP, ClientID: oauthwire.ExchangeClientID,
				ProjectScope: rights.ScopePerson, Projects: granted[token], Thumbprint: thumbprint,
				ExpiresAt: time.Now().Add(5 * time.Minute).Unix(), ValidFor: new(int64(10)),
				Path: oauthwire.SessionPath{Path: "native", Programs: []string{"legacy", "native"}}}, nil
		},
		Paths: func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return paths.Admit(ctx, sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, login)
		},
		Label: func() (func(kind, id string) string, natscallout.ReadResult) { return label, natscallout.ReadOK },
	}, decide)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (s *lossStand) startCloser(t *testing.T) {
	t.Helper()
	signedIn := map[string]bool{}
	hub, err := closer.New(closer.Options{
		URL: s.door.url, Login: []nats.Option{nats.UserInfo("connection-cut", cutPassword), nats.CustomInboxPrefix(natsgrant.ConnectionCutInbox)},
		Servers: s.looks.servers, Clock: clock.Real(),
		SignedIn: func(server string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			signedIn[server] = true
		},
		Cut: func(cut closer.Cut) {
			s.looks.tell(cut)
			s.mu.Lock()
			defer s.mu.Unlock()
			s.cuts = append(s.cuts, cut)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.looks.ask = hub.Look
	whileTheTestRuns(t, "the closer to stop", hub.Run)
	testwait.WithinPolling(t, time.Minute, 20*time.Millisecond, "the closer to sign in at each server", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(signedIn) == len(s.hubs)
	})
}

func whileTheTestRuns(t *testing.T, what string, run func(context.Context)) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, what, ended)
	})
}

func (s *lossStand) look(t *testing.T) {
	t.Helper()
	if err := s.looks.look(testwait.Context(t)); err != nil {
		t.Fatalf("look: %v", err)
	}
}

func (s *lossStand) keepLooking(ctx context.Context) {
	for {
		looking, cancel := context.WithTimeout(ctx, lookLate)
		_ = s.looks.look(looking)
		cancel()
		if s.looks.clock.Sleep(ctx, lookEvery) != nil {
			return
		}
	}
}

func (s *lossStand) wasCut(server string, connection uint64, row int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.cuts, func(cut closer.Cut) bool {
		return cut.Server == server && cut.Connection == connection && cut.Err == nil &&
			slices.ContainsFunc(cut.Rows, func(of closer.Row) bool { return of.Number == row })
	})
}

func (s *lossStand) lose(t *testing.T) int64 {
	t.Helper()
	rows := s.source.apply(t, 11, accesswire.Private)
	if len(rows) != 1 {
		t.Fatalf("the loss of P wrote the rows %v, want one", rows)
	}
	return rows[0]
}

func clientID(t *testing.T, conn *nats.Conn) uint64 {
	t.Helper()
	id, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAPreApplyAnswerIsCutAcrossTheFirstLook(t *testing.T) {
	t.Parallel()
	const pause = 1500 * time.Millisecond
	for name, uncommitted := range map[string]bool{"its list is stored": false, "its first list is not committed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newLossStand(t)
			commit := func() error { return nil }
			if uncommitted {
				tx, err := s.db.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				commit = func() error { return tx.Commit(context.Background()) }
				s.mu.Lock()
				s.hold = func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
					const id = "the-uncommitted-list"
					_, err := tx.Exec(ctx, `insert into session_lists (session, id, access, projects, identity, ends_at) values ($1, $2, $3, $4, $5, clock_timestamp() + $6::interval)`,
						session, id, list.Access, list.Projects, list.Identity, lasts)
					return id, nil, err
				}
				s.mu.Unlock()
			}
			type signedIn struct {
				conn *nats.Conn
				err  error
			}
			held, answers := s.door.holdNextAnswer(), make(chan signedIn, 1)
			go func() {
				conn, err := s.signIn(s.hubs[2].URL(), fullToken)
				answers <- signedIn{conn, err}
			}()
			testwait.Receive(t, "the sign-in to be judged", held.judged)
			judged, wentOn := time.Now(), make(chan error, 1)
			time.AfterFunc(pause, func() {
				wentOn <- commit()
				close(held.goOn)
			})
			row := s.lose(t)
			s.look(t)
			if took := time.Since(judged); took >= pause {
				t.Fatalf("UNKNOWN: the first look ended %s after the sign-in was judged, when its answer had gone on", took)
			}
			if open := s.openOf(t, []int64{row}); open != 1 {
				t.Fatal("the first look finished the loss before the hub had the answer of a sign-in from before it")
			}
			if err := testwait.Receive(t, "the answer to go on", wentOn); err != nil {
				t.Fatal(err)
			}
			in := testwait.Receive(t, "the sign-in to end", answers)
			if in.err != nil {
				t.Fatalf("UNKNOWN: the sign-in whose answer waited %s ended with %v", pause, in.err)
			}
			t.Cleanup(in.conn.Close)
			id := clientID(t, in.conn)
			testwait.WithinPolling(t, cutBound, 200*time.Millisecond, "the connection from before the loss to be cut", func() bool {
				s.look(t)
				return in.conn.IsClosed()
			})
			testwait.WithinPolling(t, soon, 10*time.Millisecond, "the record of that cut", func() bool { return s.wasCut("n3", id, row) })
		})
	}
}

// frozenLoss is who admits and who cuts in requireFrozenLossAdmitsTheSameRequest. A sign-in asks for P
// and Q; renewed is whether its token has lost P and says so. WasCut answers for one connection of a
// server whether it was ended for the row.
type frozenLoss struct {
	session string
	subject func(project string) string
	signIn  func(url string, renewed bool) (*nats.Conn, error)
	lose    func() int64
	overdue func() bool
	wasCut  func(server string, connection uint64, row int64) bool
}

func requireFrozenLossAdmitsTheSameRequest(t *testing.T, s *cutStand, loss frozenLoss) {
	t.Helper()
	stoppedHub, besideHub := s.serverWithoutSignIns(t)
	s.sendFrom(t, besideHub)
	mailOf := func(what, subject string, conn *nats.Conn) nativeMail {
		return nativeMail{
			to:   startMail(t, "the first mail to "+what, subject+".to", s.outsider, conn),
			from: startMail(t, "the first mail from "+what, subject+".from", conn, s.outsider),
		}
	}
	old, err := loss.signIn(stoppedHub.URL(), false)
	if err != nil {
		t.Fatalf("the first sign-in was refused: %v", err)
	}
	t.Cleanup(old.Close)
	oldID := clientID(t, old)
	for _, project := range []string{"P", "Q"} {
		mailOf("the first connection in "+project, loss.subject(project)+".first", old)
	}

	goOn := stoppedHub.Freeze(t)
	stopped := time.Now()
	row := loss.lose()
	testwait.WithinPolling(t, soon, 50*time.Millisecond, "the loss to be overdue for a silent server", loss.overdue)
	signedInAgain := time.Now()
	again, err := loss.signIn(besideHub.URL(), true)
	if err != nil {
		t.Fatalf("the first try of the same request without P, %s after the server stood still, ended with %v, want it let in", signedInAgain.Sub(stopped), err)
	}
	t.Cleanup(again.Close)
	againID := clientID(t, again)
	if open := s.openOf(t, []int64{row}); open != 1 {
		t.Error("the loss is finished while a server stands still")
	}
	if old.IsClosed() {
		t.Fatalf("UNKNOWN: the first connection ended %s after its server stood still (%v)", time.Since(stopped), old.LastError())
	}
	kept := mailOf("the new connection in Q", loss.subject("Q")+".again", again)
	var ofLost atomic.Int64
	for subject, to := range map[string]*nats.Conn{loss.subject("P") + ".again.to": again, loss.subject("P") + ".again.from": s.outsider} {
		if _, err := to.Subscribe(subject, func(*nats.Msg) { ofLost.Add(1) }); err != nil {
			t.Fatal(err)
		}
	}
	requireQAlone := func(when string) {
		t.Helper()
		for subject, from := range map[string]*nats.Conn{loss.subject("P") + ".again.to": s.outsider, loss.subject("P") + ".again.from": again} {
			if err := from.Publish(subject, []byte("of P")); err != nil {
				t.Fatal(err)
			}
		}
		kept.requireFlows(t, "the new connection "+when)
		if heard := ofLost.Load(); heard != 0 {
			t.Errorf("%d messages of P passed the new connection %s, want none", heard, when)
		}
	}
	requireQAlone("while the server stands still")

	wentOn := time.Now()
	goOn()
	testwait.WithinPolling(t, time.Until(wentOn.Add(cutBound)), 5*time.Millisecond, "the first connection to end once its server goes on", old.IsClosed)
	t.Logf("the first connection ended %s after its server went on, and %s after the loss", time.Since(wentOn).Round(time.Millisecond), time.Since(stopped).Round(time.Millisecond))
	testwait.WithinPolling(t, soon, 10*time.Millisecond, "the record that the first connection was cut for the loss", func() bool { return loss.wasCut(stoppedHub.Name(), oldID, row) })
	testwait.Pause(time.Second)
	s.requireStays(t, again, signedInAgain, loss.session)
	requireQAlone("after the server went on")
	if loss.wasCut(besideHub.Name(), againID, row) {
		t.Error("the new connection was cut for the loss that it was renewed for")
	}
	s.awaitCutOf(t, row)
}

func TestFrozenLossAdmitsTheSameRequestedList(t *testing.T) {
	t.Parallel()
	s := newLossStand(t)
	whileTheTestRuns(t, "the looks to stop", s.keepLooking)
	requireFrozenLossAdmitsTheSameRequest(t, s.cutStand, frozenLoss{
		session: lossSession, subject: lossSubject,
		signIn: func(url string, renewed bool) (*nats.Conn, error) {
			if renewed {
				return s.signIn(url, renewedToken)
			}
			return s.signIn(url, fullToken)
		},
		lose: func() int64 { return s.lose(t) },
		overdue: func() bool {
			return strings.Contains(string(s.registry.Text("broker_nats_cut_overdue_total")), `broker_nats_cut_overdue_total{reason="server_silent"} 1`)
		},
		wasCut: s.wasCut,
	})
}
