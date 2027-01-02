package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/live/livetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/sessionmovetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	earlierMove  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	onlyOldPath  = "notifications.github.example.app.ci.>"
	refusedHere  = "notifications.example.a..b"
	noticeLane   = contracts.LegionNoticeTopicPrefix + "example" + contracts.ControllerNoticeSuffix
	legacyStays  = "refused: legacy serves ses_moved. Nothing was written.\n"
	unreadStays  = "refused: the sign-in service says legacy, the record of ses_moved cannot be read. Nothing was written.\n"
	handedOver   = "handed over: native serves ses_moved after 2, change 1\n"
	readsRecords = "$JS.API.STREAM.MSG.GET.KV_" + native.TransfersBucket
	neverMoved   = "ses_moved has never moved. End each run for it, "
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type moveStand struct {
	*livetest.Hub
	signIn  *sessionmovetest.SignIn
	servers string
	address string
	token   string
	log     string
}

func newMoveStand(t *testing.T, without string, also ...string) *moveStand {
	t.Helper()
	hub := livetest.Start(t, without, also...)
	s := &moveStand{Hub: hub, servers: hub.URL, log: "log-one", token: filepath.Join(t.TempDir(), "token"), signIn: sessionmovetest.NewSignIn(time.Now, 0)}
	s.signIn.Session, s.signIn.Token, s.signIn.Words = livetest.Session, livetest.Token, livetest.Words
	server := httptest.NewServer(s.signIn)
	t.Cleanup(server.Close)
	s.address = server.URL
	if err := os.WriteFile(s.token, []byte(livetest.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Mail(t, livetest.Topic, livetest.Topic)
	s.follows(t, livetest.Topic, refusedHere)
	s.Note(t, bus.SessionResumeRecord{Floor: 2, StreamID: s.log})
	return s
}

func (s *moveStand) follows(t *testing.T, topics ...string) {
	t.Helper()
	s.Put(t, bus.InterestBucket, store.Interest{SessionID: livetest.Session, MachineID: "machine", UpdatedAt: 1, Topics: topics})
}

func (s *moveStand) record(t *testing.T, record native.Transfer) {
	t.Helper()
	raw, err := native.EncodeTransfer(record)
	if err != nil {
		t.Fatal(err)
	}
	s.Put(t, native.TransfersBucket, raw)
}

func (s *moveStand) closed(t *testing.T, side native.Side, known bool) {
	t.Helper()
	s.signIn.Move(earlierMove, side)
	change := s.signIn.Changes[0]
	record := native.Transfer{
		State: native.TransferClosed, SessionID: livetest.Session, TransferID: earlierMove, To: native.SideNative, OpenedAt: change.At, Run: earlierMove, Log: s.log,
		Change: &native.TransferChange{TransferID: earlierMove, Place: 1, Link: change.Link, At: change.At, Side: side}, Kept: side == native.SideLegacy,
	}
	if side == native.SideNative {
		record.Change.Start = &native.TransferStart{Seq: 7, Source: native.StartSourceServer, Log: s.log}
	}
	s.record(t, record)
	if !known {
		s.signIn.Changes, s.signIn.Path = nil, "legacy"
	}
}

func (s *moveStand) open(t *testing.T) {
	t.Helper()
	at := time.Now()
	s.record(t, native.Transfer{
		State: native.TransferOpen, SessionID: livetest.Session, TransferID: earlierMove, To: native.SideNative, OpenedAt: at, Run: earlierMove, Log: s.log,
		Step: native.TransferStepAsk, StepSince: at, PathLink: s.signIn.Link, Request: &native.TransferRequest{To: native.SideNative, After: s.signIn.Link},
	})
}

type moveRun struct {
	command     *exec.Cmd
	out, errout bytes.Buffer
}

func (s *moveStand) start(t *testing.T, args ...string) *moveRun {
	t.Helper()
	m := &moveRun{command: exec.CommandContext(testwait.Context(t), cmdtest.Build(t, "envoy-admin"), append([]string{
		"session", "move", livetest.Session, "--to", "native", "--servers", s.servers, "--sign-in-url", s.address, "--token-file", s.token,
	}, args...)...)}
	m.command.Stdout, m.command.Stderr = &m.out, &m.errout
	m.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := m.command.Start(); err != nil {
		t.Fatal(err)
	}
	return m
}

func signals(t *testing.T, m *moveRun, signal syscall.Signal) {
	t.Helper()
	if err := m.command.Process.Signal(signal); err != nil {
		t.Fatal(err)
	}
}

var (
	anID   = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	aTime  = regexp.MustCompile(`\b(\d{4}-\d\d-\d\dT)?\d\d:\d\d:\d\dZ`)
	noText = regexp.MustCompile(livetest.Words)
)

func (m *moveRun) end(t *testing.T) (result, progress string, code int) {
	t.Helper()
	if err := m.command.Wait(); err != nil {
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			t.Fatal(err)
		}
	}
	if both := m.out.String() + m.errout.String(); noText.MatchString(both) {
		t.Errorf("the output holds the text of a message:\n%s", both)
	}
	plain := func(text string) string { return aTime.ReplaceAllString(anID.ReplaceAllString(text, "ID"), "TIME") }
	return plain(m.out.String()), plain(m.errout.String()), m.command.ProcessState.ExitCode()
}

func (s *moveStand) ends(t *testing.T, what string, want string, code int, args ...string) (progress string) {
	t.Helper()
	result, progress, exit := s.start(t, args...).end(t)
	if result != want || exit != code {
		t.Errorf("%s ended with %d and\n%swant %d and\n%s\nstderr:\n%s", what, exit, result, code, want, progress)
	}
	if nobody := strings.Contains(result, "Nobody serves"); nobody && code != sessionmove.ExitOpen && !strings.HasPrefix(want, "open: ") {
		t.Errorf("%s says that nobody serves, and no move is open:\n%s", what, result)
	}
	return progress
}

func (s *moveStand) numbers(t *testing.T) (numbers [2]uint64) {
	t.Helper()
	for i, stream := range []string{bus.Stream, "KV_" + native.TransfersBucket} {
		info, err := s.JS.StreamInfo(stream)
		if err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatal(err)
		}
		if err == nil {
			numbers[i] = info.State.LastSeq
		}
	}
	return numbers
}

func (s *moveStand) sent() int {
	s.signIn.Lock()
	defer s.signIn.Unlock()
	return s.signIn.Requests
}

func (s *moveStand) changesNothing(t *testing.T, what, want string, code int, args ...string) {
	t.Helper()
	before, sent := s.numbers(t), s.sent()
	if progress := s.ends(t, what, want, code, args...); progress != "" {
		t.Errorf("%s printed progress:\n%s", what, progress)
	}
	if after := s.numbers(t); after != before || s.sent() != sent {
		t.Errorf("%s changed the last numbers from %v to %v, and sent %d requests", what, before, after, s.sent()-sent)
	}
}

func (s *moveStand) refuses(code string) {
	s.signIn.Answers = func(*sessionmove.Request) error { return &sessionmove.Refused{Code: code} }
}

func (s *moveStand) atTheRequest(do func()) {
	s.signIn.Answers = func(request *sessionmove.Request) error {
		if request != nil && do != nil {
			do()
			do = nil
		}
		return nil
	}
}

func TestAMoveSaysWhoServes(t *testing.T) {
	t.Parallel()
	roleA, roleB := "notifications.role.a", "notifications.role.b"
	unknown := native.Transfer{State: native.TransferUnknown, SessionID: livetest.Session}
	unknownText := "refused: the sign-in service says legacy, the record of ses_moved does not say who serves it. Nothing was written.\n  unknown_record: a recovery wrote that nobody can tell the side. The record waits for the command after a restore\n"
	notReturned := unreadStays + "  record_not_returned: the store lists the record and does not return it. That is damage in the store: recover the store first\n"
	namesChange := unreadStays + "  damaged_record: the record names a change that the sign-in service does not know. The record waits for the command after a restore\n"
	rewrite := []string{"--rewrite-record"}

	for _, tc := range []struct {
		name    string
		set     func(t *testing.T, s *moveStand)
		args    []string
		want    string
		without string
	}{
		{name: "not offered", set: func(_ *testing.T, s *moveStand) { s.signIn.Offered = false }, want: legacyStays + "  not_offered: the stack does not offer native to it\n"},
		{name: "a program that is too old", set: func(_ *testing.T, s *moveStand) { s.signIn.Programs = nil }, want: legacyStays + "  program_too_old: its program has not said that it can run native. Start or update the program\n"},
		{name: "no path", set: func(_ *testing.T, s *moveStand) { s.signIn.Path, s.signIn.Link = sessionmove.PathNone, "" }, want: "refused: the sign-in service stores no path for ses_moved. Nothing was written.\n  no_path: the sign-in service stores no path for it\n"},
		{name: "a sign-in that names no link", set: func(_ *testing.T, s *moveStand) { s.signIn.Link = "" }, want: legacyStays + "  sign_in_too_old: the sign-in service does not name the link of its path. Update the service first\n"},
		{name: "a sign-in that names the link of the change alone", set: func(t *testing.T, s *moveStand) { s.closed(t, native.SideLegacy, true); s.signIn.Link = "" }, want: legacyStays + "  sign_in_too_old: the sign-in service does not name the link of its path. Update the service first\n"},
		{name: "a login without the right at the sign-in", set: func(_ *testing.T, s *moveStand) { s.refuses("not_operator") }, want: "refused: the sign-in service has not named a side of ses_moved. Nothing was written.\n  not_operator: the login of this command may not move a session. Give it the right\n"},
		{name: "a pod that has been ended", set: func(_ *testing.T, s *moveStand) { s.refuses("service_ended") }, want: "refused: the sign-in service has not named a side of ses_moved. Nothing was written.\n  service_ended: an operator has ended this pod, or the tokens of its account up to this one. Start the same command in another pod, or with a token made since\n"},
		{name: "a word from later", set: func(_ *testing.T, s *moveStand) { s.refuses("after_lunch") }, want: "refused: the sign-in service has not named a side of ses_moved. Nothing was written.\n  after_lunch: the sign-in service refused the request with a word that this command does not know\n"},
		{name: "a login without the right to the records", without: readsRecords, set: func(*testing.T, *moveStand) {}, want: unreadStays + "  no_right: bus: read stream KV_envoy_transfers's last message on $KV.envoy_transfers.ses_moved: the hub refused the call: " + readsRecords + "\n"},
		{name: "a login without the right to write the records", without: "$KV." + native.TransfersBucket + ".>", set: func(*testing.T, *moveStand) {}, want: legacyStays + "  no_right: write the record: the hub refused the call: $KV.envoy_transfers.ses_moved\n"},
		{name: "no bucket", set: func(t *testing.T, s *moveStand) {
			if err := s.JS.DeleteKeyValue(native.TransfersBucket); err != nil {
				t.Fatal(err)
			}
		}, want: unreadStays + "  no_records: the hub has no bucket envoy_transfers\n"},
		{name: "a record that is not returned", set: func(t *testing.T, s *moveStand) { s.damage(t); s.unreadable(t) }, want: notReturned},
		{name: "a record that is not returned, to be written anew", set: func(t *testing.T, s *moveStand) { s.damage(t); s.unreadable(t); s.signIn.Offered = false }, args: rewrite, want: notReturned},
		{name: "native without a recorded move", set: func(_ *testing.T, s *moveStand) { s.signIn.Path = "native" }, want: "refused: native serves ses_moved. Nothing was written.\n  no_recorded_move: it is on native, and no recorded move brought it there\n"},
		{name: "native by a new first path, after a move there and back", set: func(t *testing.T, s *moveStand) {
			s.closed(t, native.SideLegacy, true)
			s.signIn.Path, s.signIn.Link = "native", s.signIn.NewLink()
		}, want: "refused: the sign-in service says native, the record of ses_moved says legacy. Nothing was written.\n  no_recorded_move: it is on native, and no recorded move brought it there\n"},
		{name: "a record that disagrees", set: func(t *testing.T, s *moveStand) {
			s.closed(t, native.SideNative, true)
			s.signIn.Move("dddddddddddddddddddddddddddddddd", native.SideLegacy)
		}, want: "refused: the sign-in service says legacy, the record of ses_moved says native. Nothing was written.\n  record_disagrees: the sign-in service names change 2 to legacy, and the record change 1 to native\n"},
		{name: "a consumer that is being changed", set: func(t *testing.T, s *moveStand) {
			s.Put(t, consumernames.SessionBucket, consumernames.Record{Key: livetest.Session, Current: "old", Op: &consumernames.Op{Kind: consumernames.OpDelete, Old: "old", ReservedAt: time.Now()}})
		}, want: legacyStays + "  consumer_changes: the listener is changing its consumer at this moment. Run the command again\n"},
		{name: "a topic that only the old path serves", set: func(t *testing.T, s *moveStand) { s.follows(t, livetest.Topic, onlyOldPath) }, want: legacyStays + "  only_old_path: the new path does not bring " + onlyOldPath + " yet\n"},
		{name: "topics that are too large", set: func(t *testing.T, s *moveStand) {
			topics := make([]string, 161)
			for i := range topics {
				topics[i] = fmt.Sprintf("notifications.example.%03d.%s", i, strings.Repeat("x", 371))
			}
			s.follows(t, topics...)
		}, want: legacyStays + "  list_too_large: its topics take 64401 bytes, the limit is 64000\n"},
		{name: "a notice lane that holds mail", set: func(t *testing.T, s *moveStand) {
			s.Mail(t, noticeLane, noticeLane)
			s.follows(t, noticeLane)
		}, want: legacyStays + "  controller_lane: the log holds 2 messages on " + noticeLane + ". Upgrade the daemon that writes them, and wait until they have expired\n"},
		{name: "a role that nobody named", set: func(t *testing.T, s *moveStand) { s.follows(t, roleA) }, want: legacyStays + "  holds_role: a. If the role service serves it, name it with --served-roles a\n"},
		{name: "a role beside the named one", set: func(t *testing.T, s *moveStand) { s.follows(t, roleA) }, args: []string{"--served-roles", "b"}, want: legacyStays + "  holds_role: a. If the role service serves it, name it with --served-roles b,a\n"},

		{name: "a damaged record", set: func(t *testing.T, s *moveStand) { s.damage(t); s.signIn.Offered = false }, want: unreadStays + "  damaged_record: " + neverMoved + "then use --rewrite-record\n"},
		{name: "a damaged record of an offered session", set: func(t *testing.T, s *moveStand) { s.damage(t) }, want: unreadStays + "  damaged_record: " + neverMoved + "take it out of the offer, wait until no sign-in pod has the old offer, then use --rewrite-record\n"},
		{name: "a damaged record of an offered session, to be written anew", set: func(t *testing.T, s *moveStand) { s.damage(t) }, args: rewrite, want: unreadStays + "  damaged_record: " + neverMoved + "take it out of the offer, wait until no sign-in pod has the old offer, then use --rewrite-record\n"},
		{name: "a damaged record after a change", set: damagedAfterAChange, want: unreadStays + "  damaged_record: ses_moved has moved: the sign-in service names change 1 to legacy. The record waits for the command after a restore\n"},
		{name: "a damaged record after a change, to be written anew", set: damagedAfterAChange, args: rewrite, want: unreadStays + "  damaged_record: ses_moved has moved: the sign-in service names change 1 to legacy. The record waits for the command after a restore\n"},
		{name: "a damaged record of a session that began on native", set: damagedOnNative, want: "refused: the sign-in service says native, the record of ses_moved cannot be read. Nothing was written.\n  damaged_record: ses_moved began on native. The record waits for the command after a restore\n"},
		{name: "a damaged record of a session that began on native, to be written anew", set: damagedOnNative, args: rewrite, want: "refused: the sign-in service says native, the record of ses_moved cannot be read. Nothing was written.\n  damaged_record: ses_moved began on native. The record waits for the command after a restore\n"},
		{name: "a damaged record that names a change", set: damagedWithAChange, want: namesChange},
		{name: "a damaged record that names a change, to be written anew", set: damagedWithAChange, args: rewrite, want: namesChange},
		{name: "a record that says unknown", set: func(t *testing.T, s *moveStand) { s.record(t, unknown); s.signIn.Offered = false }, want: unknownText},
		{name: "a record that says unknown, to be written anew", set: func(t *testing.T, s *moveStand) { s.record(t, unknown); s.signIn.Offered = false }, args: rewrite, want: unknownText},
		{name: "a record of a later version", set: ofALaterVersion, want: unreadStays + "  later_version: a later version of this command wrote the record. Use that version\n"},
		{name: "a record of a later version, to be written anew", set: ofALaterVersion, args: rewrite, want: unreadStays + "  later_version: a later version of this command wrote the record. Use that version\n"},
		{name: "a record of a change that the sign-in does not know", set: ofAnUnknownChange, want: "refused: the sign-in service says legacy, the record of ses_moved says native. Nothing was written.\n  record_disagrees: the sign-in service names no change, and the record change 1 to native\n"},
		{name: "a record of a change that the sign-in does not know, to be written anew", set: ofAnUnknownChange, args: rewrite, want: "refused: the sign-in service says legacy, the record of ses_moved says native. Nothing was written.\n  record_readable: the record is not damaged\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newMoveStand(t, tc.without)
			tc.set(t, s)
			s.changesNothing(t, "the command", tc.want, sessionmove.ExitRefused, tc.args...)
			s.changesNothing(t, "the dry run", tc.want, sessionmove.ExitRefused, append([]string{"--check"}, tc.args...)...)
		})
	}

	t.Run("handed over, and the same again", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		s.changesNothing(t, "the dry run", "could start: legacy serves ses_moved. Nothing was written.\n  topics: 1 taken along, 1 refused: "+refusedHere+"\n", sessionmove.ExitDone, "--check")
		progress := s.ends(t, "the move", handedOver, sessionmove.ExitDone)
		if want := "TIME opened   move ID. Nobody serves ses_moved now. Its mail is kept.\n" +
			"TIME path     native, change 1. Up to 12 minutes until the old logins end.\n" +
			"TIME place    2, from the listener's note\n" +
			"TIME topics   1 taken along, 1 refused: " + refusedHere + "\n" +
			"TIME          From here the move goes only forward.\n" +
			"TIME consumer deleted\n"; progress != want {
			t.Errorf("the progress was\n%swant\n%s", progress, want)
		}
		s.changesNothing(t, "the repeat", handedOver, sessionmove.ExitDone)
		s.changesNothing(t, "the dry run of the repeat", handedOver, sessionmove.ExitDone, "--check")
	})
	t.Run("given up", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		s.atTheRequest(func() { s.signIn.Offered = false })
		s.ends(t, "the move", "given up: legacy serves ses_moved. The record of move ID is closed.\n  not_offered: the stack does not offer native to it\n", sessionmove.ExitRefused)
	})
	t.Run("went back", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		s.Consumer(t, livetest.FixedName(t), 0, 0)
		s.atTheRequest(func() {
			if _, err := s.JS.UpdateStream(s.LogConfig("log-two")); err != nil {
				t.Error(err)
			}
		})
		s.ends(t, "the move", "went back: legacy serves ses_moved, change 2\n  reason: log_replaced: the log is another one than when the move was opened\n", sessionmove.ExitRefused)
	})
	for _, code := range []string{"not_operator", "service_ended", "after_lunch"} {
		t.Run("still open after "+code, func(t *testing.T) {
			t.Parallel()
			s := newMoveStand(t, "")
			s.signIn.Answers = func(request *sessionmove.Request) error {
				if request == nil {
					return nil
				}
				return &sessionmove.Refused{Code: code}
			}
			result, _, exit := s.start(t).end(t)
			if start, end := "still open: move ID waits for a person, since TIME.\n  "+code+": ", "\n  The sign-in service says legacy. Nobody serves ses_moved now. Run the same command again.\n"; !strings.HasPrefix(result, start) || !strings.HasSuffix(result, end) || exit != sessionmove.ExitOpen {
				t.Errorf("the move ended with %d and\n%s", exit, result)
			}
			s.changesNothing(t, "the dry run", "open: move ID waits for the sign-in service, since TIME. Nothing was written.\n  The sign-in service says legacy. Nobody serves ses_moved now. The same command without --check goes on with it.\n", sessionmove.ExitDone, "--check")
			s.signIn.Answers = nil
			s.ends(t, "the next run", handedOver, sessionmove.ExitDone)
		})
	}
	for _, tc := range []struct {
		waitsFor string
		says     []string
		holds    func(s *moveStand, t *testing.T) (held <-chan struct{}, release func())
	}{
		{"the sign-in service", []string{"has not named a side"}, (*moveStand).holds},
		{"the old logins to end", []string{"says native", "has not named a side"}, (*moveStand).holdsTheOldLogins},
	} {
		for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run("stopped by "+signal.String()+" while it waits for "+tc.waitsFor, func(t *testing.T) {
				t.Parallel()
				s := newMoveStand(t, "")
				held, release := tc.holds(s, t)
				m := s.start(t)
				testwait.Receive(t, "the run to wait for "+tc.waitsFor, held)
				signals(t, m, signal)
				result, _, exit := m.end(t)
				isWanted := func(says string) bool {
					return result == "still open: stopped while move ID waited for "+tc.waitsFor+", since TIME.\n  The sign-in service "+says+". Nobody serves ses_moved now. Run the same command again.\n"
				}
				if !slices.ContainsFunc(tc.says, isWanted) || exit != sessionmove.ExitOpen {
					t.Errorf("the stopped run ended with %d and\n%s", exit, result)
				}
				release()
				s.ends(t, "the next run", handedOver, sessionmove.ExitDone)
			})
		}
	}
	t.Run("taken over", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		asked, release := s.holds(t)
		first := s.start(t)
		testwait.Receive(t, "the first run's request", asked)
		signals(t, first, syscall.SIGSTOP)
		release()
		s.ends(t, "the second run", handedOver, sessionmove.ExitDone)
		signals(t, first, syscall.SIGCONT)
		result, _, exit := first.end(t)
		if want := "taken over: run ID has ended move ID. The record says that native serves ses_moved.\n"; result != want || exit != sessionmove.ExitOpen {
			t.Errorf("the first run ended with %d and\n%s", exit, result)
		}
	})
	t.Run("a path that the sign-in cannot say for a while", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		s.signIn.Path = sessionmove.PathUnknown
		reads := 0
		s.signIn.Answers = func(request *sessionmove.Request) error {
			if reads++; reads == 2 {
				s.signIn.Path = "legacy"
			}
			if request != nil && reads == 3 {
				return &sessionmove.Unanswered{Closed: true}
			}
			return nil
		}
		s.ends(t, "the move", handedOver, sessionmove.ExitDone)
	})
	t.Run("a record that appears before the first write and is not returned", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "", damagedCreate)
		s.unreadableFromTheLook(t)
		s.ends(t, "the move", notReturned, sessionmove.ExitRefused)
		if entry, err := s.Bucket(t, native.TransfersBucket).Get(livetest.Session); err != nil || string(entry.Value()) != livetest.Words || s.sent() != 0 {
			t.Errorf("the record is %v, %v, after %d requests", entry, err, s.sent())
		}
	})
	t.Run("a damaged record is written anew", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		s.damage(t)
		s.signIn.Offered = false
		s.changesNothing(t, "the dry run", "could write the record of ses_moved anew: legacy serves it. Nothing was written.\n", sessionmove.ExitDone, "--rewrite-record", "--check")
		s.ends(t, "the rewrite", "written anew: legacy serves ses_moved, and its record says so and names no change.\n", sessionmove.ExitDone, rewrite...)
		entry, err := s.Bucket(t, native.TransfersBucket).Get(livetest.Session)
		if err != nil {
			t.Fatal(err)
		}
		if record, err := native.DecodeTransfer(entry.Value()); err != nil || record.State != native.TransferClosed || record.To != native.SideLegacy || record.Change != nil || s.sent() != 0 {
			t.Errorf("the record is %+v, %v, after %d requests", record, err, s.sent())
		}
	})
	t.Run("an open record is not written anew, and goes on", func(t *testing.T) {
		t.Parallel()
		s := newMoveStand(t, "")
		s.open(t)
		s.changesNothing(t, "the rewrite", "still open: move ID waits for a person, since TIME.\n  record_readable: the record is not damaged. The same command without --rewrite-record goes on with the move\n  The sign-in service says legacy. Nobody serves ses_moved now. Run the same command again.\n", sessionmove.ExitOpen, rewrite...)
		s.ends(t, "the move", handedOver, sessionmove.ExitDone)
	})
	for _, tc := range []struct{ served, comes, want string }{
		{"b,a", "", handedOver},
		{"all", "", handedOver},
		{"all", roleB, handedOver},
		{"a", roleB, "went back: legacy serves ses_moved, change 2\n  reason: holds_role: b. If the role service serves it, name it with --served-roles a,b\n"},
	} {
		t.Run("with --served-roles "+tc.served+" and then "+tc.comes, func(t *testing.T) {
			t.Parallel()
			s := newMoveStand(t, "")
			s.follows(t, roleA, livetest.Topic)
			if tc.comes != "" {
				s.atTheRequest(func() { s.follows(t, roleA, livetest.Topic, tc.comes) })
			}
			code := sessionmove.ExitDone
			if tc.want != handedOver {
				code = sessionmove.ExitRefused
			}
			s.ends(t, "the move", tc.want, code, "--served-roles", tc.served)
		})
	}
}

func (s *moveStand) damage(t *testing.T) {
	t.Helper()
	s.Put(t, native.TransfersBucket, []byte(livetest.Words))
}

func damagedAfterAChange(t *testing.T, s *moveStand) {
	s.closed(t, native.SideLegacy, true)
	s.damage(t)
	s.signIn.Offered = false
}

func damagedOnNative(t *testing.T, s *moveStand) {
	s.damage(t)
	s.signIn.Offered, s.signIn.Path = false, "native"
}

func damagedWithAChange(t *testing.T, s *moveStand) {
	s.Put(t, native.TransfersBucket, []byte(`{"v": 1, "change": {"place": 4}, "note": "`+livetest.Words+`"}`))
	s.signIn.Offered = false
}

func ofALaterVersion(t *testing.T, s *moveStand) {
	s.Put(t, native.TransfersBucket, []byte(`{"v": 99, "note": "`+livetest.Words+`"}`))
	s.signIn.Offered = false
}

func ofAnUnknownChange(t *testing.T, s *moveStand) {
	s.closed(t, native.SideNative, false)
	s.signIn.Offered = false
}

func (s *moveStand) unreadable(t *testing.T) {
	t.Helper()
	unread := bustest.StartUnreadableKeys(t, s.servers, native.TransfersBucket)
	unread.Fail(bustest.LastRead, testnats.KVSubject(native.TransfersBucket, livetest.Session), -1)
	s.servers = unread.URL()
}

const damagedCreate = "example.damaged.create"

func (s *moveStand) unreadableFromTheLook(t *testing.T) {
	t.Helper()
	subject := testnats.KVSubject(native.TransfersBucket, livetest.Session)
	if _, err := s.Admin.Subscribe(damagedCreate, func(create *nats.Msg) {
		stored, err := s.JS.Publish(subject, create.Data)
		answer, encoded := json.Marshal(stored)
		if err := errors.Join(err, encoded, create.Respond(answer)); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Admin.Flush(); err != nil {
		t.Fatal(err)
	}
	creates := testnats.StartUnansweredRelayOn(t, s.servers, subject)
	creates.Misdirect(0, 1<<30, damagedCreate)
	var once sync.Once
	looks := testnats.StartPublishRewriteRelayOn(t, creates.URL(), "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket, func(data []byte) (_ []byte, err error) {
		once.Do(func() { _, err = s.JS.Publish(subject, []byte(livetest.Words)) })
		return data, err
	})
	s.servers = looks.URL()
	s.unreadable(t)
}

func (s *moveStand) holds(*testing.T) (asked <-chan struct{}, release func()) {
	first := make(chan struct{}, 1)
	s.signIn.Answers = func(request *sessionmove.Request) error {
		if request == nil {
			return nil
		}
		select {
		case first <- struct{}{}:
		default:
		}
		return &sessionmove.Unanswered{}
	}
	return first, func() {
		s.signIn.Lock()
		defer s.signIn.Unlock()
		s.signIn.Answers = nil
	}
}

func (s *moveStand) holdsTheOldLogins(t *testing.T) (written <-chan struct{}, release func()) {
	t.Helper()
	s.signIn.OldLogins = 12 * time.Minute
	stored := make(chan struct{}, 1)
	watch, err := s.JS.Subscribe("$KV."+native.TransfersBucket+"."+livetest.Session, func(m *nats.Msg) {
		if record, err := native.DecodeTransfer(m.Data); err == nil && record.Step == native.TransferStepLogins {
			stored <- struct{}{}
		}
	}, nats.OrderedConsumer())
	if err != nil {
		t.Fatal(err)
	}
	return stored, func() {
		_ = watch.Unsubscribe()
		s.signIn.Lock()
		defer s.signIn.Unlock()
		s.signIn.OldLogins = 0
	}
}

func TestASessionGoesBackWithoutTheNativePathsServers(t *testing.T) {
	t.Parallel()
	s := newMoveStand(t, "")
	s.closed(t, native.SideNative, true)
	down := []string{"--to", "legacy", "--check", "--native-servers", "nats://127.0.0.1:1"}
	const unread = "  stores_unread: the stores of the native side cannot be read: connect to the native path's servers: nats: no servers available for connection"
	s.changesNothing(t, "a check while the native path's servers are down",
		"refused: native serves ses_moved. Nothing was written.\n"+unread+". To go back all the same, use --without-stores\n", sessionmove.ExitRefused, down...)
	s.changesNothing(t, "a check without them",
		"could go back: native serves ses_moved. Nothing was written.\n  stays behind: nobody could count it, so unread mail of sessions that it replaced can be there\n"+unread+"\n",
		sessionmove.ExitDone, append(down, "--without-stores")...)
}

func TestAWrongCallOfAMoveReachesNobody(t *testing.T) {
	t.Parallel()
	token := operatorToken(t)
	good := map[string]string{"--to": "native", "--servers": "nats://127.0.0.1:1", "--sign-in-url": "http://127.0.0.1:1", "--token-file": token}
	call := func(session string, changed ...string) (stdout, stderr string, code int) {
		args := []string{"session", "move", session}
		for flag, value := range good {
			if len(changed) > 0 && changed[0] == flag {
				if len(changed) == 1 {
					continue
				}
				value = changed[1]
			}
			args = append(args, flag, value)
		}
		if len(changed) > 0 && good[changed[0]] == "" {
			args = append(args, changed...)
		}
		var out, errout bytes.Buffer
		code = run(t.Context(), args, nil, &out, &errout)
		return out.String(), errout.String(), code
	}
	for _, tc := range []struct {
		session string
		changed []string
		why     string
	}{
		{"ses_moved", []string{"--to"}, "--to native or --to legacy is required"},
		{"ses_moved", []string{"--native-servers", "nats://127.0.0.1:1"}, "--native-servers and --without-stores are for --to legacy alone"},
		{"ses_moved", []string{"--without-stores"}, "--native-servers and --without-stores are for --to legacy alone"},
		{"ses_moved", []string{"--served-roles", "a", "--to", "legacy"}, "--served-roles is for --to native alone"},
		{"ses_moved", []string{"--native-servers", "127.0.0.1?a", "--to", "legacy"}, "--native-servers must hold no credential and no query; --token-file names the token"},
		{"ses_moved", []string{"--servers"}, "--servers, --sign-in-url and --token-file are required"},
		{"ses_moved", []string{"--sign-in-url"}, "--servers, --sign-in-url and --token-file are required"},
		{"ses_moved", []string{"--token-file"}, "--servers, --sign-in-url and --token-file are required"},
		{"ses_moved", []string{"--servers", "nats://name:word@127.0.0.1:1"}, "--servers must hold no credential and no query; --token-file names the token"},
		{"ses_moved", []string{"--sign-in-url", "http://sign-in.example.test"}, "--sign-in-url: the sign-in service's URL must be https, or http on a loopback host, with no credential and no query"},
		{"ses_moved", []string{"--served-roles", "a,all"}, "--served-roles: role names stand with commas between them, or the word all stands alone"},
		{"ses_moved", []string{"--since", "now"}, "a flag or its value cannot be read"},
		{"ses moved", nil, "name one valid session id"},
	} {
		stdout, stderr, code := call(tc.session, tc.changed...)
		if code != sessionmove.ExitUsage || stdout != "" || !strings.HasPrefix(stderr, "envoy-admin: "+tc.why+"\nusage: envoy-admin session move ") {
			t.Errorf("%s %v ended with %d and\n%s%s", tc.session, tc.changed, code, stdout, stderr)
		}
	}
	stdout, stderr, code := call("ses_moved")
	if want := "refused: the hub was not reached, so the record of ses_moved was not read, and a move can be open. Nothing was written.\n  no_hub: connect to the hub: "; code != sessionmove.ExitRefused || !strings.HasPrefix(stdout, want) || stderr != "" {
		t.Errorf("without a hub the command ended with %d and\n%s%s", code, stdout, stderr)
	}
	var out, errout bytes.Buffer
	if code := run(t.Context(), []string{"session", "move", "--help"}, nil, &out, &errout); code != 0 || out.String() != moveUsage || errout.Len() != 0 {
		t.Errorf("--help ended with %d and\n%s%s", code, out.String(), errout.String())
	}
}
