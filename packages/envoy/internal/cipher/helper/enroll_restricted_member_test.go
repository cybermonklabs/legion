//go:build linux

package helper

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARestrictedMembersEnrollmentIsAskedOnce(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollRestricted = true
	srv, sess := enrollRefusedOnce(t, f, "", "", "RESTRICTED_MEMBER_ENROLLS_NOTHING")
	st := sess.snapshot()
	if signed := srv.notEnrolled(st); signed.Code != CodeNotEnrolled || !strings.Contains(signed.Error, "refuses to enroll this session") ||
		!strings.Contains(signed.Error, "RESTRICTED_MEMBER_ENROLLS_NOTHING") {
		t.Fatalf("sign of the refused session: %+v; want NOT_ENROLLED naming the refusal", signed)
	}

	replied := make(chan Response, 1)
	go func() { replied <- srv.registerReply(sess, time.Hour) }()
	reg := testwait.Receive(t, "the answer to a register given an hour's wait, which only the refusal can end", replied)
	if !reg.OK || reg.State != "refused" || !strings.Contains(reg.Error, "RESTRICTED_MEMBER_ENROLLS_NOTHING") {
		t.Fatalf("register --wait of the refused session: %+v; want state refused naming RESTRICTED_MEMBER_ENROLLS_NOTHING", reg)
	}

	if !srv.Broker.drop(srv.Broker.cred.Load(), dropRefused, "code", "LAUNCHER_INVALID") {
		t.Fatal("drop the helper's launcher credential")
	}
	if reg := srv.registerReply(sess, 0); !reg.OK || reg.State != "refused" || reg.Code == CodeNoCredential ||
		!strings.Contains(reg.Error, "RESTRICTED_MEMBER_ENROLLS_NOTHING") {
		t.Fatalf("register of the refused session with no launcher credential held: %+v; want state refused naming RESTRICTED_MEMBER_ENROLLS_NOTHING", reg)
	}
	if signed := srv.notEnrolled(sess.snapshot()); signed.Code != CodeNotEnrolled || !strings.Contains(signed.Error, "RESTRICTED_MEMBER_ENROLLS_NOTHING") {
		t.Fatalf("sign of the refused session with no launcher credential held: %+v; want NOT_ENROLLED naming the refusal", signed)
	}
}

// The broker refuses a session's name (400 SESSION_INVALID) again on every ask until the session
// takes another name, so the helper asks once, as for a restricted member, and the refusal it
// keeps says what to do instead, in the words agent-secrets register prints: the command that
// starts the session again under another name.
func TestASessionNameTheBrokerRefusesIsAskedOnce(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollBadName = true
	srv, sess := enrollRefusedOnce(t, f, "ada.devbox", "", "SESSION_INVALID")
	const printed = "start the session again under a session id the broker's rule takes: agent-secrets register --session-id <name> --exec -- <agent>"
	if !strings.HasSuffix(sess.snapshot().LastError, "; "+printed) {
		t.Fatalf("the refused session's last error is %q; want it to end: %s", sess.snapshot().LastError, printed)
	}
	reg := srv.registerReply(sess, time.Hour)
	if !reg.OK || reg.State != "refused" || !strings.Contains(reg.Error, "SESSION_INVALID") || !strings.Contains(reg.Error, printed) {
		t.Fatalf("register --wait of the refused session: %+v; want state refused naming SESSION_INVALID and what to do", reg)
	}
	if signed := srv.notEnrolled(sess.snapshot()); signed.Code != CodeNotEnrolled || !strings.Contains(signed.Error, "refuses to enroll this session") ||
		!strings.Contains(signed.Error, printed) {
		t.Fatalf("sign of the refused session: %+v; want NOT_ENROLLED naming the refusal and what to do", signed)
	}
}

// A name that opens pod/ is the broker's name for a person's pod, which it refuses for an
// enrolment (400 SESSION_RESERVED) on every ask, as final as a name it refuses by its rule: the
// helper asks once, and the refusal it keeps says what to do instead.
func TestAReservedSessionNameIsAskedOnce(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollReservedName = true
	srv, sess := enrollRefusedOnce(t, f, "pod/ada", "", "SESSION_RESERVED")
	reg := srv.registerReply(sess, time.Hour)
	if !reg.OK || reg.State != "refused" || !strings.Contains(reg.Error, "SESSION_RESERVED") || !strings.Contains(reg.Error, sessionNameRemedy) {
		t.Fatalf("register --wait of the refused session: %+v; want state refused naming SESSION_RESERVED and what to do", reg)
	}
}

// A session that came back holding the enrollment its record kept, which the broker no longer
// honours, enrolls afresh. Where the broker refuses that enrollment for good, the session keeps no
// enrollment id: it signs nothing under the old one, so register's "no secrets access" is true.
// Its saved record holds none either, so a helper started again does not give the old one back
// to it (Recover).
func TestARefusedSessionThatCameBackKeepsNoEnrollment(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollRestricted = true
	f.refuseRenewNext = 1
	srv, sess := enrollRefusedOnce(t, f, testSessionID, "enr-kept", "RESTRICTED_MEMBER_ENROLLS_NOTHING")
	if id := sess.identity().EnrollmentID; id != "" {
		t.Fatalf("the refused session signs under the enrollment %q; want none", id)
	}
	if signed := srv.notEnrolled(sess.snapshot()); signed.Code != CodeNotEnrolled || !strings.Contains(signed.Error, "RESTRICTED_MEMBER_ENROLLS_NOTHING") {
		t.Fatalf("sign of the refused session: %+v; want NOT_ENROLLED naming the refusal", signed)
	}
	recs, err := LoadRecords(srv.Registry.path)
	if err != nil {
		t.Fatalf("read the saved records: %v", err)
	}
	if len(recs) != 1 || recs[0].RuntimeID != sess.RuntimeID() || recs[0].EnrollmentID != "" {
		held := make([]string, len(recs))
		for i, rec := range recs {
			held[i] = rec.RuntimeID + " enrollment " + strconv.Quote(rec.EnrollmentID)
		}
		t.Fatalf("the saved records read %v; want the refused session's alone, holding no enrollment for a restarted helper to give back", held)
	}
}

// A refusal for good answers the identity the session asked under. A session that takes its name
// while the refused call runs (Session.rename), and comes back with the enrollment that its new
// key already holds, keeps that enrollment and goes on under its new name: the refusal neither
// clears that enrollment nor ends its enrolling, as an enrollment that arrives for the old name
// is not kept either (setEnrolledAt).
func TestARefusalOfTheNameASessionHadLeavesTheEnrollmentItsNewNameHolds(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollRestricted = true
	gate, release := testGate(t)
	f.enrollGate = gate
	srv := refusingServer(t, f)
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(os.Getpid(), 1, "testhost:1:1", "", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)
	renamed, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	seedEnrollment(f, "enr-of-the-new-name", thumbprintOf(t, renamed), SessionRuntimeID(testSessionID))

	startEnrollLoop(t, srv, sess)
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.enrollArrivals >= 1
	})
	if !sess.rename(testSessionID, SessionRuntimeID(testSessionID), renamed, "enr-of-the-new-name", "named while enrolling") {
		t.Fatal("rename")
	}
	release()

	testwait.Until(t, "the renamed session to confirm the enrollment its new key holds", func() (string, bool) {
		st := sess.snapshot()
		return fmt.Sprintf("the session reads %+v", st), st.State == "enrolled" || st.State == "refused"
	})
	if st := sess.snapshot(); st.State != "enrolled" || st.EnrollmentID != "enr-of-the-new-name" {
		t.Fatalf("the session named while the broker refused its old identity reads %+v; want it enrolled under enr-of-the-new-name, which its new key holds", st)
	}
	if got := sess.RuntimeID(); got != SessionRuntimeID(testSessionID) {
		t.Fatalf("the session runs as %q, want its new name's runtime id %q", got, SessionRuntimeID(testSessionID))
	}
}

// A session the broker refused for good under the identity it had, and named after the refusal
// (Registry.ClaimName), enrolls under its new name: the refusal answered its old identity, so it
// neither keeps the session refused nor ends its enrolling (awaitRename), and the session goes
// on to confirm the enrollment its new key holds.
func TestASessionNamedAfterTheBrokerRefusedItsOldIdentityEnrollsUnderItsNewName(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollRestricted = true
	srv, sess := enrollRefusedOnce(t, f, "", "", "RESTRICTED_MEMBER_ENROLLS_NOTHING")
	renamed, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	seedEnrollment(f, "enr-of-the-new-name", thumbprintOf(t, renamed), SessionRuntimeID(testSessionID))

	got := srv.Registry.ClaimName(sess, testSessionID, func(Record, bool) reclaimed {
		return reclaimed{RuntimeID: SessionRuntimeID(testSessionID), Key: renamed, EnrollmentID: "enr-of-the-new-name"}
	})
	if !got.Named {
		t.Fatalf("ClaimName of the refused session: %+v; want it named", got)
	}
	select {
	case <-sess.refusedCh():
		t.Fatalf("the session named after the broker refused its old identity still holds a closed refused channel (it reads %+v); want a new one, as the refusal answered its old identity", sess.snapshot())
	default:
	}
	testwait.Until(t, "the session named after its refusal to confirm the enrollment its new key holds", func() (string, bool) {
		st := sess.snapshot()
		return fmt.Sprintf("the session reads %+v", st), st.State == "enrolled"
	})
	if st := sess.snapshot(); st.EnrollmentID != "enr-of-the-new-name" {
		t.Fatalf("the session named after its refusal reads %+v; want it enrolled under enr-of-the-new-name, which its new key holds", st)
	}
}

// A session named while its enroll call runs (Session.rename), and retired (Registry.Retire)
// before the broker answers, makes no other enroll call: the session is gone, so no enrollment is
// for it.
func TestASessionRetiredWhileItsEnrollCallRunsAsksNoMore(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollRestricted = true
	gate, release := testGate(t)
	f.enrollGate = gate
	srv := refusingServer(t, f)
	sess, err := newSession(os.Getpid(), 1, "testhost:1:1", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)

	_, done := startEnrollLoop(t, srv, sess)
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.enrollArrivals >= 1
	})
	if !sess.rename(testSessionID, SessionRuntimeID(testSessionID), nil, "", "named while enrolling") {
		t.Fatal("rename")
	}
	if !srv.Registry.Remove(sess) {
		t.Fatal("retire the session")
	}
	release()

	testwait.Receive(t, "the enroll loop of the retired session to return", done)
	f.mu.Lock()
	n := f.enrollArrivals
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("the broker received %d enroll calls; want only the one made before the session was named and retired", n)
	}
}

// An enrollment that must be revoked before the session enrolls (takeLapsed, blocking), which
// lands while an enroll call runs, as one Registry.ClaimName installs just after the rename it
// makes, is revoked before the next enroll call: that call would hit the live enrollment again.
func TestABlockerThatLandsWhileAnEnrollCallRunsIsRevokedBeforeTheNextCall(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	seedEnrollment(f, "enr-blocking", "tp-blocking", SessionRuntimeID(testSessionID))
	gate, release := testGate(t)
	f.enrollGate = gate
	srv := refusingServer(t, f)
	sess, err := newSession(os.Getpid(), 1, SessionRuntimeID(testSessionID), testSessionID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)

	startEnrollLoop(t, srv, sess)
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.enrollArrivals >= 1
	})
	takeLapsed(sess, []string{"enr-blocking"}, true)
	release()
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.conflicts >= 1
	})
	sess.wakeEnroll()

	conflicts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.conflicts
	}
	testwait.Until(t, "the session to enroll, or an enroll call to hit the live blocker again", func() (string, bool) {
		st := sess.snapshot()
		return fmt.Sprintf("the session reads %+v after %d conflicts", st, conflicts()), st.State == "enrolled" || conflicts() >= 2
	})
	if n := conflicts(); n != 1 {
		t.Fatalf("the enroll calls hit the live blocker %d times; want only the call made before it landed, the loop revoking it before the next", n)
	}
	if _, deletes, _ := f.snapshot(); !slices.Contains(deletes, "enr-blocking") {
		t.Fatalf("the blocker was never revoked (revokes %v)", deletes)
	}
}

// enrollRefusedOnce runs the enroll loop of a session named sessionID ("" for none), holding the
// enrollment inherited as one its record kept ("" for none), with its record saved, against f,
// which refuses each enrollment with code, and fails t unless the loop asks the broker once and
// then waits for the session to be named (awaitRename), leaving the session refused, with no
// enrollment and the refusal as its last error.
func enrollRefusedOnce(t *testing.T, f *fakeBroker, sessionID, inherited, code string) (*Server, *Session) {
	t.Helper()
	srv := refusingServer(t, f)

	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(os.Getpid(), 1, "testhost:1:1", sessionID, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	if inherited != "" {
		sess.inherit(inherited)
	}
	srv.Registry.Add(sess)
	srv.save()
	sess.wakeEnroll()

	loop, done := startEnrollLoop(t, srv, sess)
	arrivals := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.enrollArrivals
	}
	returned := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	waiting := func() bool {
		trace, live := goroutinetest.Trace(loop)
		return live && strings.Contains(trace, ".awaitRename(")
	}
	testwait.Until(t, "the enroll loop to wait for a new name, to return, or to make a second enroll call", func() (string, bool) {
		ended, parked, n := returned(), waiting(), arrivals()
		return fmt.Sprintf("%d enroll calls; the loop returned: %t; it waits for a new name: %t", n, ended, parked), ended || parked || n >= 2
	})
	if returned() {
		t.Fatalf("the enroll loop of a session the broker refused %s returned; want it to wait for the session to be named, since the refusal answers only the identity it asked under", code)
	}
	if !waiting() {
		t.Fatalf("the enroll loop is still retrying a session the broker refused %s: the broker received %d enroll calls, want one and the loop waiting for a new name", code, arrivals())
	}
	if n := arrivals(); n != 1 {
		t.Fatalf("the broker received %d enroll calls for the refused session; want exactly one", n)
	}
	if st := sess.snapshot(); st.State != "refused" || st.EnrollmentID != "" || !strings.Contains(st.LastError, code) {
		t.Fatalf("the refused session reads %+v; want state refused, no enrollment, and the broker's refusal %s as its last error", st, code)
	}
	return srv, sess
}

// refusingServer is a helper server with its records under t's temporary directory, logged in to
// f with an issued launcher credential.
func refusingServer(t *testing.T, f *fakeBroker) *Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	srv := &Server{
		Registry: NewRegistry(filepath.Join(t.TempDir(), "sessions.json")),
		Broker: &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"),
			MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Log: log, Clock: clocktest.New(time.Now())},
		Hostname: "testhost", PeerOf: PeerOf, Log: log, MinRenew: time.Second, Clock: clocktest.New(time.Now()),
	}
	t.Cleanup(srv.Broker.Close)
	if _, err := srv.Broker.Login(context.Background(), "testhost"); err != nil {
		t.Fatalf("login: %v", err)
	}
	fireFirstPoll(t, srv.Broker)
	waitFor(t, func() bool { return srv.Broker.LoginStatus().State == "issued" })
	return srv
}

// startEnrollLoop runs srv's enroll loop for sess on a goroutine of its own, and returns that
// goroutine's id and a channel closed once the loop returns. When t ends, and before its
// temporary directory is removed, the records stop being written (Registry.Close) and the loop is
// cancelled and waited for: a loop still running then (one that saves the records just after the
// session reads enrolled) can write the records file into the directory while it is removed.
func startEnrollLoop(t *testing.T, srv *Server, sess *Session) (uint64, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	started := make(chan uint64, 1)
	go func() {
		defer close(done)
		started <- goroutinetest.ID()
		srv.enrollLoop(ctx, sess)
	}()
	t.Cleanup(func() {
		srv.Registry.Close()
		cancel()
		testwait.ReceiveInCleanup(t, "the enroll loop to return once the test cancelled it", done)
	})
	return testwait.Receive(t, "the enroll loop's goroutine to start", started), done
}
