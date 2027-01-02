package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	toService  = []string{"--group=rest", "--to=service", "--confirm-login-level-4", "--confirm-refuse-by-holder", "--confirm-tokens-540-seconds"}
	toListener = []string{"--group=rest", "--to=listener"}
	showRest   = []string{"--group=rest", "--status"}
	reviewer   = rolelease.Role{Project: "ACME", Name: "reviewer"}
)

type moveRig struct {
	t        *testing.T
	world    *rolemovetest.World
	listener rolemove.Side
	notes    rolemove.Notes
	found    movecheck.Found
	meets    func(start int, lost func(error)) error
	reading  func(n int)
	writes   atomic.Int64
	files    string
	env      []string
}

func onStack(t *testing.T, test func(t *testing.T, r *moveRig)) {
	t.Helper()
	files := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)))
		build := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
		r := &moveRig{t: t, world: rolemovetest.New(time.Now), files: files, found: movecheck.Found{
			Rule:        natsversion.HubRule{Patched: []natsversion.HubBuild{build}},
			Builds:      []movecheck.Build{{Server: movecheck.Server{Name: "log-1"}, Said: "log-1", Build: build}},
			Connections: []natscensus.Connection{{Server: "log-1", ClientName: "envoy-listener one role-rules=2 role-keys=yes"}},
			Sessions:    movecheck.Store{Name: movecheck.SessionStore, State: movecheck.StoreReady},
			Private:     movecheck.Store{Name: movecheck.PrivateStore, State: movecheck.StoreReady},
		}}
		r.world.Fate = func(rolemove.Action) rolemovetest.Fate { r.writes.Add(1); return rolemovetest.Arrives }
		r.reading, r.listener, r.notes = func(int) {}, r.world.Listener, r.world.Notes
		r.env = []string{
			"NATS_URLS=nats://127.0.0.1:4222", "NATS_SERVICE_TOKEN_FILE=" + r.file("token", "a token"),
			"NATS_SERVER_ADDRESSES=log-1=127.0.0.1:4222,log-2=127.0.0.2:4222", "NATIVE_NATS_SERVER_ADDRESSES=none",
			"ENVOY_MESSAGE_ID_KEY_FILE=" + r.file("key", strings.Repeat("ab", 32)), "ENVOY_DISPATCH_IDENTITY=none",
		}
		test(t, r)
	})
}

func (r *moveRig) file(name, text string) string {
	r.t.Helper()
	path := filepath.Join(r.files, name)
	require.NoError(r.t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

type ended struct {
	code     int
	starts   int
	asked    moveCall
	builds   []string
	out, err string
	word     string
	standing
}

var lastLine = regexp.MustCompile(`(?:^|\n)result=(\w+) group=(\w+) side=(\w+) unfinished=(\w+) exit=(\d)\n$`)

func (r *moveRig) call(args ...string) ended {
	r.t.Helper()
	return r.callFor(r.t.Context(), args...)
}

type heardNotes struct {
	rolemove.Notes
	before func()
}

func (n heardNotes) Read(ctx context.Context) rolemove.NotesRead {
	n.before()
	if err := ctx.Err(); err != nil {
		silent := rolemove.NoteRead{State: rolemove.ReadUnknown, Answer: roles.GroupAnswer{Said: roles.GroupUnread}, Cause: err.Error()}
		return rolemove.NotesRead{Small: [2]rolemove.NoteRead{silent, silent}, Rest: [2]rolemove.NoteRead{silent, silent}}
	}
	return n.Notes.Read(ctx)
}

func (r *moveRig) callFor(ctx context.Context, args ...string) ended {
	r.t.Helper()
	starts, connected, readings := 0, 0, 0
	var asked moveCall
	var builds []string
	reach := moveReach{
		builds: func(_ context.Context, sets ...[]movecheck.Server) []movecheck.Build {
			builds = nil
			for _, server := range slices.Concat(sets...) {
				builds = append(builds, server.Name)
			}
			return r.found.Builds
		},
		open: func(_ context.Context, call moveCall, lost func(error)) (moveStores, error) {
			require.Zero(r.t, connected, "the start before has left its connections open")
			starts++
			asked = call
			if r.meets != nil {
				if err := r.meets(starts, lost); err != nil {
					return moveStores{}, err
				}
			}
			connected++
			return moveStores{
				notes:    heardNotes{r.notes, func() { readings++; r.reading(readings) }},
				listener: r.listener, service: r.world.Service, close: func() { connected-- },
				ask: func(context.Context) movecheck.Found { return r.found },
			}, nil
		},
	}
	var out, errs bytes.Buffer
	code := runMove(ctx, args, r.env, &out, &errs, reach)
	require.Zero(r.t, connected, "the call has left its connections open")
	end := read(r.t, code, out.String(), errs.String())
	end.starts, end.asked, end.builds = starts, asked, builds
	return end
}

func read(t *testing.T, code int, out, errs string) ended {
	t.Helper()
	line := lastLine.FindStringSubmatch(out)
	require.NotNil(t, line, out+errs)
	require.Equal(t, line[5], string(rune('0'+code)), out)
	return ended{code: code, out: out, err: errs, word: line[1], standing: standing{line[3], line[4]}}
}

func (r *moveRig) send(side *rolemovetest.Side, ids ...string) {
	r.t.Helper()
	for _, id := range ids {
		time.Sleep(time.Millisecond)
		sent := side.Send(rolemovetest.NewMessage(reviewer, "ses-sender", id, time.Now()), side.Cutoff(side.MailStore(reviewer)).Revision)
		require.Equal(r.t, rolemove.WriteDone, sent.State, sent.Cause)
	}
}

func (r *moveRig) claim(side *rolemovetest.Side, epoch uint64) {
	r.t.Helper()
	_, revision := side.Holder(reviewer)
	require.True(r.t, side.SetHolder(rolemove.Holder{RenewedAt: time.Now(), Lease: rolelease.Lease{
		Role: reviewer, Epoch: epoch, Holder: &rolelease.Holder{Session: "ses-holder", Process: "p", ClaimedAt: time.Now().UTC().Truncate(time.Millisecond)},
	}}, revision))
}

func (r *moveRig) untilTheServiceIsOpen() ended {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	defer cancel()
	r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
		if a.Kind == rolemove.ActionNote && a.Note.Store == 1 && a.Note.Record.Side == roles.GroupService {
			cancel()
		}
		return rolemovetest.Arrives
	}
	return r.callFor(ctx, toService...)
}

func (r *moveRig) waiting(side *rolemovetest.Side) []string {
	place := r.world.Notes.Group(r.world.Group).Place
	ids := []string{}
	for _, m := range side.Mail() {
		if side != r.world.Listener || !place.Done(m.Sequence, m.At, m.StoredID) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

func TestAGroupMovesToTheRoleServiceAndBack(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.claim(r.world.Listener, 1)
		r.send(r.world.Listener, "m1", "m2")

		there := r.call(toService...)
		require.Equal(t, "moved", there.word, there.out)
		require.Zero(t, there.code)
		require.Equal(t, standing{"service", "no"}, there.standing)
		require.Equal(t, []string{"m1", "m2"}, r.waiting(r.world.Service))
		moved, _ := r.world.Service.Holder(reviewer)
		require.NotNil(t, moved.Lease.Holder)
		require.Equal(t, "ses-holder", moved.Lease.Holder.Session)

		wrote := r.writes.Load()
		again := r.call(toService...)
		require.Equal(t, "already", again.word, again.out)
		require.Zero(t, again.code)
		require.Equal(t, wrote, r.writes.Load(), "a second start writes nothing")

		r.send(r.world.Service, "m3")
		back := r.call(toListener...)
		require.Equal(t, "moved", back.word, back.out)
		require.Equal(t, standing{"listener", "no"}, back.standing)
		require.Equal(t, []string{"m1", "m2", "m3"}, r.waiting(r.world.Listener))
	})
}

func TestEachConfirmationThatIsMissingKeepsAMoveFromStarting(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		for _, flag := range toService[2:] {
			rest := slices.DeleteFunc(slices.Clone(toService), func(arg string) bool { return arg == flag })
			end := r.call(rest...)
			require.Equal(t, 3, end.code, end.out)
			require.Equal(t, "not_confirmed", end.word)
			for _, other := range toService[2:] {
				require.Equal(t, other == flag, strings.Contains(end.out, other), end.out)
			}
			require.Equal(t, 3, r.call(append(rest, flag+"=false")...).code)
		}
		started := time.Now().UTC().Truncate(time.Millisecond)
		for _, record := range []roles.Group{
			{Side: roles.GroupListener, Number: 2},
			{Side: roles.GroupListener, Number: 3, StartedAt: started, Goal: roles.GroupService},
			{Side: roles.GroupMoving, From: roles.GroupListener, Number: 4, StartedAt: started, Goal: roles.GroupService},
		} {
			for store := range 2 {
				r.world.Notes.Put(store, bus.RoleGroupRest, record)
			}
			bare := r.call(toService[:2]...)
			require.Equal(t, 3, bare.code, bare.out)
			require.Equal(t, string(record.Side), bare.side)
			require.Equal(t, 1, bare.starts)
		}
		require.Zero(t, r.writes.Load())
	})
}

func TestAGroupThatIsAtTheRoleServiceNeedsNoConfirmation(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		require.Equal(t, standing{"service", "yes"}, r.untilTheServiceIsOpen().standing)
		r.meets = func(start int, lost func(error)) error {
			r.reading = func(n int) {
				if n == 1 {
					lost(errLost)
				}
			}
			state := rolemove.ReadFound
			if start == 2 {
				state = rolemove.ReadUnknown
			}
			r.world.Notes.Answer(0, state)
			return nil
		}
		end := r.call(toService[:2]...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, 3, end.starts, "without an answer nobody knows whether the group needs one: %s", end.out)
		require.Equal(t, standing{"service", "no"}, end.standing)
		require.Equal(t, []string{"m1"}, r.waiting(r.world.Service))
		r.meets = nil
		require.Equal(t, "already", r.call(toService[:2]...).word)
	})
}

// Another run can take the group back between the first reading of a call and the steps.
func TestAGroupThatGoesBackMeanwhileDoesNotMoveWithoutTheConfirmations(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		stands := func(side roles.GroupSide, number uint64) {
			for store := range 2 {
				r.world.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: side, Number: number})
			}
		}
		stands(roles.GroupService, 9)
		r.reading = func(n int) {
			if n == 2 {
				stands(roles.GroupListener, 11)
			}
		}
		end := r.call(toService[:2]...)
		require.Equal(t, "blocked", end.word, end.out)
		for _, flag := range toService[2:] {
			require.Contains(t, end.out, flag)
		}
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.Zero(t, r.writes.Load())
	})
}

var byTheSecondStore = []string{"--group=rest", "--to=service", "--first-store-gone"}

func TestWithoutTheFirstStoreAMoveThatHasStoppedNothingIsGivenUp(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.Equal(t, "unfinished", r.callFor(ctx, toService...).word)
		answers := r.call(byTheSecondStore...)
		require.Equal(t, "blocked", answers.word, answers.out)
		require.Equal(t, "yes", r.call(showRest...).unfinished)

		for _, silence := range []rolemove.ReadState{rolemove.ReadMissing, rolemove.ReadUnknown} {
			r.world.Notes.Answer(0, silence)
			wrote := r.writes.Load()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			alone := r.callFor(ctx, toService...)
			cancel()
			require.NotZero(t, alone.code, "nobody said that the first store is gone: %s", alone.out)
			require.Equal(t, wrote, r.writes.Load())
		}

		r.found.Sessions.State = movecheck.StoreAbsent
		end := r.call(byTheSecondStore...)
		require.Equal(t, "blocked", end.word, end.out)
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.Equal(t, []string{"m1"}, r.waiting(r.world.Listener))

		wrote := r.writes.Load()
		again := r.call(byTheSecondStore...)
		require.Equal(t, "blocked", again.word)
		require.Equal(t, wrote, r.writes.Load())
		steps := map[string]string{}
		for name, out := range map[string]string{"the first store answers": answers.out, "it is gone": end.out, "it is still gone": again.out} {
			lines := strings.Split(strings.TrimSpace(out), "\n")
			_, steps[name], _ = strings.Cut(lines[len(lines)-2], " ")
			require.Contains(t, steps[name], "--first-store-gone", "%s: %s", name, out)
			require.NotContains(t, out, nextStep[resultBlocked], "%s: the same call would end here again", name)
		}
		require.Equal(t, steps["it is gone"], steps["it is still gone"])
		require.NotEqual(t, steps["it is gone"], steps["the first store answers"], "nobody has to make a store that is there")
	})
}

func TestWithoutTheFirstStoreAMoveThatHasOpenedTheNewSideEnds(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		require.Equal(t, standing{"service", "yes"}, r.untilTheServiceIsOpen().standing)
		r.world.Notes.Answer(0, rolemove.ReadUnknown)
		end := r.call(byTheSecondStore...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, standing{"service", "no"}, end.standing)
		require.Equal(t, []string{"m1"}, r.waiting(r.world.Service))
		require.Equal(t, "already", r.call(byTheSecondStore...).word)
	})
}

func TestWhoGaveUpTheFirstStoreHearsTheStepOfTheEnd(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		arrange func(r *moveRig)
		ends    moveResult
	}{
		"the first store is silent, and something else stands in the way": {func(r *moveRig) { r.listener = refusesHolders{r.world.Listener} }, resultBlocked},
		"the first store comes back with the record of another mover": {func(r *moveRig) {
			r.reading = func(n int) {
				if n == 3 {
					for store := range 2 {
						r.world.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 99})
					}
				}
			}
		}, resultSuperseded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				r.claim(r.world.Listener, 1)
				require.Equal(t, standing{"service", "yes"}, r.untilTheServiceIsOpen().standing)
				r.world.Notes.Answer(0, rolemove.ReadUnknown)
				row.arrange(r)
				end := r.call(byTheSecondStore...)
				require.Equal(t, row.ends, moveResult{end.word, end.code}, end.out)
				lines := strings.Split(strings.TrimSpace(end.out), "\n")
				require.Contains(t, lines[len(lines)-2], nextStep[row.ends], end.out)
			})
		})
	}
}

func TestACallThatIsWrongAsksNoServer(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		good := slices.Clone(r.env)
		with := func(name, value string) []string {
			env := slices.DeleteFunc(slices.Clone(good), func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
			if value != "" {
				env = append(env, name+"="+value)
			}
			return env
		}
		for _, row := range []struct {
			name string
			args []string
			env  []string
			says string
		}{
			{"no group", []string{"--to=service"}, good, "--group"},
			{"both groups", []string{"--group=both", "--to=listener"}, good, "both"},
			{"no side", []string{"--group=rest"}, good, "--to"},
			{"a stop as the side", []string{"--group=rest", "--to=moving"}, good, "moving"},
			{"a word too many", []string{"--group=rest", "--to=listener", "now"}, good, "now"},
			{"an argument that is none", []string{"--group=rest", "--to=listener", "--force"}, good, "force"},
			{"a status with a side", []string{"--group=rest", "--status", "--to=listener"}, good, "--status"},
			{"copies to leave behind on the way there", append(slices.Clone(toService), "--leave="+r.file("unread", "{}")), good, "--to=listener"},
			{"a file to leave behind that is not there", append(slices.Clone(toListener), "--leave="+filepath.Join(r.files, "gone")), good, "gone"},
			{"no servers", toListener, with("NATS_URLS", ""), "NATS_URLS"},
			{"no names of the servers", toListener, with("NATS_SERVER_ADDRESSES", ""), "NATS_SERVER_ADDRESSES"},
			{"a server without an address", toListener, with("NATS_SERVER_ADDRESSES", "log-1"), "entry 1"},
			{"a server without a port", toListener, with("NATS_SERVER_ADDRESSES", "log-1=127.0.0.1:4222,log-2=127.0.0.2"), "entry 2"},
			{"two servers of one address", toListener, with("NATS_SERVER_ADDRESSES", "log-1=127.0.0.1:4222,log-2=127.0.0.1:4222"), "entry 2"},
			{"nobody says whether there is a second set", toListener, with("NATIVE_NATS_SERVER_ADDRESSES", ""), "NATIVE_NATS_SERVER_ADDRESSES"},
			{"a second set that is said to be none", toListener, with("NATIVE_NATS_URLS", "nats://127.0.0.3:4222"), "NATIVE_NATS_URLS"},
			{"names of a second set that is none", toListener, with("NATIVE_NATS_SERVER_ADDRESSES", "own-1=127.0.0.3:4222"), "NATIVE_NATS_URLS"},
			{"one server in both sets", toListener, append(with("NATIVE_NATS_SERVER_ADDRESSES", "own-1=127.0.0.2:4222"), "NATIVE_NATS_URLS=nats://127.0.0.3:4222"), "127.0.0.2"},
			{"no key on the way there", toService, with("ENVOY_MESSAGE_ID_KEY_FILE", ""), "ENVOY_MESSAGE_ID_KEY_FILE"},
			{"no key on the way back", toListener, with("ENVOY_MESSAGE_ID_KEY_FILE", ""), "ENVOY_MESSAGE_ID_KEY_FILE"},
			{"an empty key", toListener, with("ENVOY_MESSAGE_ID_KEY_FILE", r.file("empty", "")), "ENVOY_MESSAGE_ID_KEY_FILE"},
			{"a key of blanks", toListener, with("ENVOY_MESSAGE_ID_KEY_FILE", r.file("blank", strings.Repeat(" ", 64))), "ENVOY_MESSAGE_ID_KEY_FILE"},
			{"nobody says whether there is a Dispatch", showRest, with("ENVOY_DISPATCH_IDENTITY", ""), "ENVOY_DISPATCH_IDENTITY"},
			{"a Dispatch with a slash", toListener, with("ENVOY_DISPATCH_IDENTITY", "dispatch/example"), "dispatch/example"},
			{"two of them", toListener, with("ENVOY_DISPATCH_IDENTITY", "one,two"), "one,two"},
			{"a Dispatch with a blank", toListener, with("ENVOY_DISPATCH_IDENTITY", "one two"), "one two"},
		} {
			r.env = row.env
			end := r.call(row.args...)
			require.Equal(t, 2, end.code, row.name)
			require.Equal(t, "bad_call", end.word, row.name)
			require.Contains(t, end.err, row.says, row.name)
			require.Equal(t, unknownStanding, end.standing, row.name)
			require.Zero(t, end.starts, "no server was asked")
		}
	})
}

type slowToRead struct{ rolemove.Side }

func (s slowToRead) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	time.Sleep(30 * time.Second)
	return s.Side.Read(ctx, request)
}

func TestWhatStandsInTheWayIsNamedAtOnceAndNothingIsWritten(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.claim(r.world.Listener, 0)
		r.found.Connections = append(r.found.Connections, natscensus.Connection{Server: "log-2", ClientName: "envoy-listener old"})
		r.found.Sessions.State = movecheck.StoreAbsent
		for _, listener := range []rolemove.Side{r.world.Listener, slowToRead{r.world.Listener}} {
			r.listener = listener
			end := r.call(toService...)
			require.Equal(t, 4, end.code, end.out)
			require.Equal(t, "blocked", end.word)
			require.Equal(t, 1, end.starts)
			require.Equal(t, standing{"listener", "no"}, end.standing)
			for _, named := range []string{"old", "log-2", movecheck.SessionStore, reviewer.Key()} {
				require.Contains(t, end.out, named)
			}
			require.Equal(t, len(unseenConditions)+3, strings.Count(end.out, "\n  - "), "the listener, the store and the holder, and nothing else: %s", end.out)
		}
		require.Zero(t, r.writes.Load())
		require.Equal(t, uint64(1), r.world.Notes.Group(bus.RoleGroupRest).Number)
	})
}

// What one reading of the servers shows can have changed by the time that the group would be stopped.
func TestWhatComesIntoTheWayBeforeTheStopEndsTheMoveWithoutOne(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		isOld, stopped := false, false
		r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionCutoff && !isOld {
				isOld = true
				r.found.Connections = append(r.found.Connections, natscensus.Connection{Server: "log-2", ClientName: "envoy-listener old"})
			}
			stopped = stopped || a.Kind == rolemove.ActionNote && a.Note.Record.Side == roles.GroupMoving
			return rolemovetest.Arrives
		}
		end := r.call(toService...)
		require.True(t, isOld)
		require.Equal(t, "blocked", end.word, end.out)
		require.Contains(t, end.out, "old")
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.False(t, stopped)
	})
}

type refusesHolders struct{ rolemove.Side }

func (refusesHolders) WriteHolder(context.Context, rolemove.HolderWrite) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Cause: "no right to write"}
}

type secondStore struct {
	rolemove.Notes
	says rolemove.NoteRead
}

func (s secondStore) Read(ctx context.Context) rolemove.NotesRead {
	read := s.Notes.Read(ctx)
	read.Small[1], read.Rest[1] = s.says, s.says
	return read
}

func TestACallThatCannotGoOnSaysWhereTheGroupIs(t *testing.T) {
	t.Parallel()
	stop := func(r *moveRig, stores ...int) {
		for _, store := range stores {
			r.world.Notes.Put(store, bus.RoleGroupRest, roles.Group{
				Side: roles.GroupMoving, From: roles.GroupListener, Number: 9, Goal: roles.GroupService, StartedAt: time.Now().UTC().Truncate(time.Millisecond),
			})
		}
	}
	rows := []struct {
		name    string
		arrange func(r *moveRig)
		args    []string
		word    string
		now     standing
		says    string
		isHalf  bool
	}{
		{"at its old side", func(r *moveRig) { r.found.Sessions.State = movecheck.StoreAbsent }, toService, "blocked", standing{"listener", "no"}, "by the listeners", false},
		{"at its new side", func(r *moveRig) {
			r.claim(r.world.Listener, 1)
			r.listener = refusesHolders{r.world.Listener}
		}, toService, "blocked", standing{"service", "yes"}, "by the role service", false},
		{"stopped", func(r *moveRig) { stop(r, 0, 1) }, byTheSecondStore, "blocked", standing{"moving", "yes"}, "is stopped", false},
		{"stopped, with the second store silent", func(r *moveRig) {
			stop(r, 0)
			r.world.Notes.Answer(1, rolemove.ReadUnknown)
		}, toService, "blocked", unknownStanding, "is stopped", true},
		{"after three stops", func(r *moveRig) {
			r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
				if a.Kind == rolemove.ActionCutoff && a.Side == rolelease.SideListener {
					return rolemovetest.Lost
				}
				return rolemovetest.Arrives
			}
		}, toService, "three_stops", standing{"listener", "no"}, "by the listeners", false},
		{"where nobody can say", func(r *moveRig) {
			for store, role := range []string{"ACME.first", "ACME.second"} {
				r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 7, Roles: []string{role}})
			}
		}, append([]string{"--group=small"}, toService[1:]...), "blocked", unknownStanding, "Nobody can say", false},
		{"stopped, and the second store fails after it has answered", func(r *moveRig) {
			stop(r, 0, 1)
			r.notes = secondStore{r.world.Notes, rolemove.NoteRead{State: rolemove.ReadFound, Answer: roles.GroupAnswer{Said: roles.GroupUnread}}}
		}, toService, "blocked", unknownStanding, "is stopped", true},
		{"stopped, and there is no second store", func(r *moveRig) {
			stop(r, 0, 1)
			r.notes = secondStore{r.world.Notes, rolemove.NoteRead{State: rolemove.ReadMissing}}
		}, toService, "blocked", unknownStanding, "is stopped", true},
		{"at its old side again, without the first store", func(r *moveRig) {
			stop(r, 0, 1)
			r.world.Notes.Answer(0, rolemove.ReadUnknown)
		}, byTheSecondStore, "blocked", standing{"listener", "no"}, "by the listeners", false},
		{"at its new side, without a confirmation and with the second store silent", func(r *moveRig) {
			r.world.Notes.Put(0, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 9})
			r.world.Notes.Answer(1, rolemove.ReadUnknown)
		}, toService[:2], "not_confirmed", unknownStanding, "by the role service", true},
		{"stopped, without a confirmation", func(r *moveRig) { stop(r, 0, 1) }, toService[:2], "not_confirmed", standing{"moving", "yes"}, "is stopped", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				row.arrange(r)
				end := r.call(row.args...)
				require.Equal(t, row.word, end.word, end.out)
				require.Equal(t, 1, end.starts, end.out)
				if row.word == "not_confirmed" {
					for _, flag := range toService[2:] {
						require.Contains(t, end.out, flag)
					}
				}
				require.Equal(t, row.now, end.standing, end.out)
				lines := strings.Split(strings.TrimSpace(end.out), "\n")
				where := lines[len(lines)-3]
				for _, other := range rows {
					require.Equal(t, other.says == row.says, strings.Contains(where, other.says), end.out)
				}
				require.Equal(t, row.now == standing{"service", "yes"}, strings.Contains(where, "not finished"), end.out)
				require.Equal(t, row.says == "is stopped", strings.Contains(where, "store "+bus.RoleGroupsBucket+" "), "the store that a replica needs to end the stop: %s", end.out)
				require.Equal(t, row.isHalf, strings.Contains(where, "store "+bus.RoleGroupsCopyBucket+" "), "the silent store: %s", end.out)
				const given = "--first-store-gone"
				require.Equal(t, slices.Contains(row.args, given), strings.Contains(lines[len(lines)-2], given), "only who gave it can leave it out: %s", end.out)
			})
		})
	}
}

func TestOnTheWayBackTheServersOnlyWarn(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		require.Equal(t, "moved", r.call(toService...).word)
		r.found.Connections = []natscensus.Connection{{Server: "log-2", ClientName: "envoy-listener old"}}
		r.found.Builds[0].Err = errors.New("connection refused")
		r.found.Sessions.State, r.found.Private.State = movecheck.StoreAbsent, movecheck.StoreAbsent
		end := r.call(toListener...)
		require.Equal(t, "moved", end.word, end.out)
		for _, named := range []string{"old", "log-2", "connection refused", movecheck.PrivateStore} {
			require.Contains(t, end.out, named)
		}
	})
}

func TestMessagesThatCameLateAreNoTrouble(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		isLate := false
		r.reading = func(int) {
			if !isLate && r.world.Notes.Group(bus.RoleGroupRest).Side == roles.GroupService {
				isLate = true
				r.send(r.world.Listener, "late")
			}
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, []string{"late"}, r.waiting(r.world.Service))
		require.Contains(t, end.out, "It goes on, but look at this: messages still came to the side that the group has left")
		require.NotContains(t, end.out, "cannot go on")
	})
}

func TestAnEndFromOutsideIsNoTroubleOfAStore(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.reading = func(n int) {
			if n == 3 {
				cancel()
			}
		}
		end := r.callFor(ctx, toService...)
		require.Equal(t, "unfinished", end.word, end.out)
		require.Contains(t, end.out, errStopped.Error())
		require.NotContains(t, end.out, "cannot go on")
	})
}

const legionRole = "legion-acme-12-architect"

func TestARoleOfLegionKeepsTheSmallGroupFromTheRoleService(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.world.Group = bus.RoleGroupSmall
		small := func(side roles.GroupSide, started time.Time, number uint64) {
			for store := range 2 {
				record := roles.Group{Side: side, Number: number, StartedAt: started, Roles: []string{"ACME.reviewer", legionRole}}
				if !started.IsZero() {
					record.Goal = roles.GroupService
				}
				r.world.Notes.Put(store, bus.RoleGroupSmall, record)
			}
		}
		there := append([]string{"--group=small"}, toService[1:]...)
		small(roles.GroupListener, time.Time{}, 7)
		end := r.call(there...)
		require.Equal(t, "blocked", end.word, end.out)
		require.Contains(t, end.out, legionRole)
		require.NotContains(t, end.out, "ACME.reviewer")
		require.Zero(t, r.writes.Load())

		small(roles.GroupListener, time.Now().UTC().Truncate(time.Millisecond), 8)
		require.Equal(t, "moved", r.call(there...).word, "a move that is under way ends all the same")
		require.Equal(t, "moved", r.call("--group=small", "--to=listener").word)
	})
}

func TestARoleOfLegionIsSeenThoughTheFirstReadingHadNoAnswer(t *testing.T) {
	t.Parallel()
	for _, silent := range [][]int{{0}, {1}, {0, 1}} {
		t.Run(fmt.Sprintf("stores %v", silent), func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				r.world.Group = bus.RoleGroupSmall
				for store := range 2 {
					r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 7, Roles: []string{legionRole}})
				}
				r.reading = func(n int) {
					state := rolemove.ReadFound
					if n == 1 {
						state = rolemove.ReadUnknown
					}
					for _, store := range silent {
						r.world.Notes.Answer(store, state)
					}
				}
				end := r.call(append([]string{"--group=small"}, toService[1:]...)...)
				require.Equal(t, "blocked", end.word, end.out)
				require.Contains(t, end.out, legionRole)
				require.Contains(t, end.out, unseenConditions[0])
				require.Equal(t, standing{"listener", "no"}, end.standing)
				require.Zero(t, r.writes.Load())
			})
		})
	}
}

func TestTheSameCallFinishesAMoveThatWasEnded(t *testing.T) {
	t.Parallel()
	for _, after := range []time.Duration{5 * time.Second, time.Minute} {
		t.Run(after.String(), func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				r.send(r.world.Listener, "m1")
				ctx, cancel := context.WithTimeout(t.Context(), after)
				defer cancel()
				cut := r.callFor(ctx, toService...)
				require.Equal(t, 1, cut.code, cut.out)
				require.Equal(t, "unfinished", cut.word)
				require.Equal(t, "yes", cut.unfinished)
				end := r.call(toService...)
				require.Equal(t, "moved", end.word, end.out)
				require.Equal(t, []string{"m1"}, r.waiting(r.world.Service))
			})
		})
	}
}

func TestAMoveEndsThoughAnOldListenerCameAfterTheNewSideWasOpen(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		require.Equal(t, standing{"service", "yes"}, r.untilTheServiceIsOpen().standing)

		r.found.Connections = append(r.found.Connections, natscensus.Connection{Server: "log-2", ClientName: "envoy-listener old"})
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, standing{"service", "no"}, end.standing)
	})
}

func TestANativeHolderKeepsTheGroupAtTheRoleService(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		require.Equal(t, "moved", r.call(toService...).word)
		r.claim(r.world.Service, 1)
		holder, revision := r.world.Service.Holder(reviewer)
		holder.Lease.Holder.Context = "ctx-native"
		require.True(t, r.world.Service.SetHolder(holder, revision))
		wrote := r.writes.Load()
		r.meets = func(start int, _ func(error)) error {
			if start == 1 {
				return errLost
			}
			return nil
		}
		end := r.call(toListener...)
		require.Equal(t, "blocked", end.word, end.out)
		require.Equal(t, 2, end.starts)
		require.Equal(t, standing{"service", "no"}, end.standing)
		require.Contains(t, end.out, reviewer.Key())
		require.Equal(t, wrote, r.writes.Load())
		r.meets = nil

		r.world.Service.Silence(true)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		silent := r.callFor(ctx, toListener...)
		require.NotZero(t, silent.code, silent.out)
		require.Equal(t, standing{"service", "no"}, silent.standing)
		require.Equal(t, wrote, r.writes.Load())
	})
}

func TestTwoAtOnceDoNotBothMove(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		first := make(chan ended, 1)
		go func() { first <- r.call(toService...) }()
		time.Sleep(5 * time.Second)
		second := r.call(toService...)
		require.Equal(t, "moved", second.word, second.out)
		lost := <-first
		require.Equal(t, 5, lost.code, lost.out)
		require.Equal(t, "superseded", lost.word)
		require.Equal(t, 1, lost.starts)
		require.Equal(t, []string{"m1"}, r.waiting(r.world.Service))
	})
}

func TestThreeStopsThatAreGivenUpEndTheRun(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		stops := 0
		r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionNote && a.Note.Store == 0 && a.Note.Record.Side == roles.GroupMoving {
				stops++
			}
			if a.Kind == rolemove.ActionCutoff && a.Side == rolelease.SideListener {
				return rolemovetest.Lost
			}
			return rolemovetest.Arrives
		}
		end := r.call(toService...)
		require.Equal(t, 6, end.code, end.out)
		require.Equal(t, "three_stops", end.word)
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.Equal(t, 3, stops)
		require.Equal(t, 1, end.starts)
		require.Equal(t, 3, strings.Count(end.out, "The stop is given up: the group is served by the listeners again"), end.out)
	})
}

func TestRecordsThatNobodyCanGoByEndTheRun(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.world.Notes.Put(1, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 1})
		end := r.call(toService...)
		require.Equal(t, 7, end.code, end.out)
		require.Equal(t, "operator", end.word)
		require.Equal(t, unknownStanding, end.standing)
		require.Contains(t, end.out, "side listener, number 1")
		require.Contains(t, end.out, "side service, number 1")

		r.world.Notes.PutText(1, bus.RoleGroupRest, []byte(`{"v":99}`))
		end = r.call(toService...)
		require.Equal(t, 8, end.code, end.out)
		require.Equal(t, "later_release", end.word)
		require.Equal(t, 1, end.starts)
		require.Zero(t, r.writes.Load())
	})
}

// Two lists of the small group under one number leave open which group serves a role, so neither group moves. What the servers
// show beside that does not hide it.
func TestTwoListsUnderOneNumberKeepEachGroupWhereItIs(t *testing.T) {
	t.Parallel()
	for group, now := range map[string]standing{"small": unknownStanding, "rest": {"listener", "no"}} {
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				for _, lists := range [][2][]string{{{"ACME.first"}, {"ACME.second"}}, {{"ACME.first", "ACME.second"}, {"ACME.second", "ACME.first"}}} {
					for store, list := range lists {
						r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 7, Roles: list})
					}
					for _, state := range []movecheck.StoreState{movecheck.StoreReady, movecheck.StoreAbsent} {
						r.found.Sessions.State = state
						end := r.call(append([]string{"--group=" + group}, toService[1:]...)...)
						require.Equal(t, "blocked", end.word, end.out)
						require.Equal(t, now, end.standing)
						for _, named := range []string{"ACME.first", "ACME.second", changeGroup + " --group small"} {
							require.Contains(t, end.out, named)
						}
					}
				}
				require.Equal(t, now, r.call("--group="+group, "--status").standing)
				require.Zero(t, r.writes.Load())
			})
		})
	}
}

func TestTwoDifferentRecordsOfEitherGroupAreMended(t *testing.T) {
	t.Parallel()
	for group, list := range map[string][]string{bus.RoleGroupSmall: {"ACME.reviewer"}, bus.RoleGroupRest: nil} {
		for _, goal := range []rolelease.Side{rolelease.SideService, rolelease.SideListener} {
			t.Run(groupWord(group)+" to "+string(goal), func(t *testing.T) {
				t.Parallel()
				onStack(t, func(t *testing.T, r *moveRig) {
					r.world.Group = group
					started := time.Now().UTC().Truncate(time.Millisecond)
					r.world.Notes.Put(0, group, roles.Group{Side: roles.GroupListener, Number: 9, Roles: list})
					r.world.Notes.Put(1, group, roles.Group{Side: roles.GroupService, Number: 9, StartedAt: started, Goal: roles.GroupService, Roles: list, Read: []uint64{1}})
					r.send(r.world.Listener, "m1")
					r.send(r.world.Service, "m2")
					end := r.call(append([]string{"--group=" + groupWord(group), "--to=" + string(goal)}, toService[2:]...)...)
					require.Equal(t, "moved", end.word, end.out)
					side := r.world.Listener
					if goal == rolelease.SideService {
						side = r.world.Service
					}
					require.ElementsMatch(t, []string{"m1", "m2"}, r.waiting(side), end.out)
				})
			})
		}
	}
}

func TestEachRoleThatTwoRecordsLeaveInDisputeIsNamedAtOnceAndAtTheEnd(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		now := time.Now().UTC().Truncate(time.Millisecond)
		r.world.Notes.Put(0, bus.RoleGroupRest, roles.Group{Side: roles.GroupListener, Number: 9})
		r.world.Notes.Put(1, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 9, StartedAt: now, Goal: roles.GroupService, Read: []uint64{1}})
		var disputed []string
		for _, role := range []rolelease.Role{reviewer, {Project: "ACME", Name: "tester"}} {
			held := rolelease.Lease{Role: role, Epoch: 2, Holder: &rolelease.Holder{Session: "ses-" + role.Name, Process: "p", ClaimedAt: now}}
			require.True(t, r.world.Service.SetHolder(rolemove.Holder{RenewedAt: now, Lease: held}, 0))
			require.True(t, r.world.Listener.SetHolder(rolemove.Holder{Lease: rolelease.Lease{Role: role, Epoch: 1, ReleasedAt: now}}, 0))
			disputed = append(disputed, rolemove.Disputed{Role: role, Session: held.Holder.Session, HeldAt: rolelease.SideService, ReleasedAt: now}.String())
		}
		var loses func(error)
		r.meets = func(start int, lost func(error)) error {
			loses = func(error) {}
			if start == 1 {
				loses = lost
			}
			return nil
		}
		r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionNote {
				loses(errLost)
			}
			return rolemovetest.Arrives
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, 2, end.starts, "the second start finds both sides equal: %s", end.out)
		lines := strings.Split(strings.TrimSpace(end.out), "\n")
		for _, role := range disputed {
			require.Equal(t, 2, strings.Count(end.out, role), end.out)
			require.Less(t, strings.Index(end.out, role), strings.Index(end.out, errLost.Error()), end.out)
			require.Contains(t, strings.Join(lines[len(lines)-3:len(lines)-1], "\n"), role, end.out)
		}
	})
}

func (r *moveRig) twoLists(store int) {
	r.t.Helper()
	r.world.Group = bus.RoleGroupSmall
	started := time.Now().UTC().Truncate(time.Millisecond)
	r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{
		Side: roles.GroupService, Number: 9, StartedAt: started, Goal: roles.GroupService, Roles: []string{"ACME.reviewer"}, Read: []uint64{1},
	})
	r.world.Notes.Put(1-store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 9, Roles: []string{"ACME.reviewer", "ACME.tester"}})
}

func TestOfTwoListsTheOneOfAMoveIsKept(t *testing.T) {
	t.Parallel()
	for store := range 2 {
		for _, goal := range []rolelease.Side{rolelease.SideService, rolelease.SideListener} {
			t.Run(fmt.Sprintf("that of store %d to %s", store+1, goal), func(t *testing.T) {
				t.Parallel()
				onStack(t, func(t *testing.T, r *moveRig) {
					r.twoLists(store)
					r.send(r.world.Listener, "m1")
					r.send(r.world.Service, "m2")
					end := r.call(append([]string{"--group=small", "--to=" + string(goal)}, toService[2:]...)...)
					require.Equal(t, "moved", end.word, end.out)
					require.Equal(t, standing{string(goal), "no"}, end.standing)
					for _, stored := range r.world.Notes.Read(t.Context()).Small {
						require.Equal(t, []string{"ACME.reviewer"}, stored.Answer.Group.Roles)
					}
					side := r.world.Listener
					if goal == rolelease.SideService {
						side = r.world.Service
					}
					require.ElementsMatch(t, []string{"m1", "m2"}, r.waiting(side), end.out)
				})
			})
		}
	}
}

// The records name one list again once the move has begun, so a call that is ended after that has to have named the other one.
func TestTheListThatAMoveDoesNotKeepIsNamedAtOnceAndAtTheEnd(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.twoLists(1)
		end := r.call(append([]string{"--group=small"}, toService[1:]...)...)
		require.Equal(t, "moved", end.word, end.out)
		var named []string
		for line := range strings.Lines(end.out) {
			if strings.Contains(line, `["ACME.reviewer" "ACME.tester"]`) && strings.Contains(line, "change-group has to run again") {
				named = append(named, line[len("15:04:05Z "):])
			}
		}
		require.Len(t, named, 2, end.out)
		require.Regexp(t, "^It goes on, but look at this: ", named[0])
		require.Regexp(t, "^It ends here: ", named[1])
		require.Less(t, strings.Index(end.out, "It goes on, but"), strings.Index(end.out, "The group is stopped"), end.out)
	})
}

func TestAPersonIsAskedForAListOnlyWhereTheRecordsLeaveItOpen(t *testing.T) {
	t.Parallel()
	for name, arrange := range map[string]func(r *moveRig){
		"one record comes from a move": func(r *moveRig) { r.twoLists(1) },
		"one record is older": func(r *moveRig) {
			for store, role := range []string{"ACME.first", "ACME.second"} {
				r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: uint64(7 + store), Roles: []string{role}})
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				arrange(r)
				r.found.Sessions.State = movecheck.StoreAbsent
				end := r.call(append([]string{"--group=small"}, toService[1:]...)...)
				require.Equal(t, "blocked", end.word, end.out)
				require.NotContains(t, end.out, changeGroup+" --group small")
			})
		})
	}
}

func TestTheStatusWritesNothingAndHidesNothing(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Listener, "m1")
		settled := r.call(showRest...)
		require.Zero(t, settled.code, settled.out)
		require.Equal(t, standing{"listener", "no"}, settled.standing)

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		require.Equal(t, "unfinished", r.callFor(ctx, toService...).word)
		r.send(r.world.Listener, "m2", "m3")
		wrote := r.writes.Load()
		open := r.call(showRest...)
		require.Zero(t, open.code, open.out)
		require.Equal(t, standing{"listener", "yes"}, open.standing)
		require.Contains(t, open.out, "2027-01-02T12:00:0", "since when the move is open")
		require.Contains(t, open.out, "2 unread messages")

		r.world.Service.Silence(true)
		silent := r.call(showRest...)
		require.Equal(t, 1, silent.code, silent.out)
		require.Contains(t, silent.out, "service: no answer")
		require.NotContains(t, silent.out, "unread messages")

		r.world.Service.Silence(false)
		r.world.Notes.Answer(1, rolemove.ReadUnknown)
		half := r.call(showRest...)
		require.Equal(t, 1, half.code, half.out)
		require.Contains(t, half.out, bus.RoleGroupsCopyBucket+" gives no answer")
		require.Equal(t, unknownStanding, half.standing)
		require.Equal(t, wrote, r.writes.Load())

		r.world.Notes.Answer(1, rolemove.ReadMissing)
		gone := r.call(showRest...)
		require.Equal(t, 1, gone.code, gone.out)
		require.Contains(t, gone.out, "The store "+bus.RoleGroupsCopyBucket+" does not exist")
	})
}

func (r *moveRig) leaveLine(out string) string {
	r.t.Helper()
	lines := slices.DeleteFunc(strings.Split(out, "\n"), func(line string) bool { return !strings.HasPrefix(line, "{") })
	require.Len(r.t, lines, 1, out)
	return lines[0]
}

func TestAGroupGoesBackPastCopiesThatNobodyCanRead(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		is := func(id string) func(rolemove.Message) bool {
			return func(m rolemove.Message) bool { return m.ID == id }
		}
		require.Equal(t, "moved", r.call(toService...).word)
		r.send(r.world.Service, "m1", "m2", "m3", "m4", "m5")
		r.world.Service.Break(is("m2"), true)
		r.world.Service.Break(is("m4"), false)

		stopped := r.call(toListener...)
		require.Equal(t, 4, stopped.code, stopped.out)
		require.Equal(t, "service", stopped.side)
		first := r.leaveLine(stopped.out)
		require.Contains(t, first, `"message":"m2","sender":"ses-sender"`)
		require.Contains(t, first, `"sender":"sender unknown"`)
		require.Contains(t, first, fmt.Sprintf(`"role":%q`, reviewer.Key()))
		require.NotContains(t, first, "m1")

		for name, text := range map[string]string{
			"cut off":             first[:len(first)/2],
			"of no copy":          `{"role_move_leave":1,"group":"rest","servers":["log-1","log-2"],"copies":[]}`,
			"of the other group":  strings.Replace(first, `"group":"rest"`, `"group":"small"`, 1),
			"of another stack":    strings.Replace(first, "log-2", "log-3", 1),
			"of a later release":  strings.Replace(first, `"role_move_leave":1`, `"role_move_leave":2`, 1),
			"with something more": first + first,
			"with an unknown key": strings.Replace(first, `"group":"rest"`, `"group":"rest","more":1`, 1),
		} {
			wrong := r.call(append(slices.Clone(toListener), "--leave="+r.file("wrong", text))...)
			require.Equal(t, 2, wrong.code, name)
		}

		r.world.Service.Break(is("m5"), true)
		more := r.call(append(slices.Clone(toListener), "--leave="+r.file("first", first))...)
		require.Equal(t, 4, more.code, more.out)
		second := r.leaveLine(more.out)
		for _, id := range []string{"m2", "m5"} {
			require.Contains(t, second, `"`+id+`"`)
		}

		withAll := append(slices.Clone(toListener), "--leave="+r.file("second", second+"\n"))
		r.world.Listener.Silence(true)
		nothingNew := r.call(withAll...)
		require.Equal(t, "blocked", nothingNew.word, nothingNew.out)
		require.NotContains(t, nothingNew.out, `{"role_move_leave"`, "the person has this list already")
		r.world.Listener.Silence(false)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cut := r.callFor(ctx, withAll...)
		require.Equal(t, standing{"service", "yes"}, cut.standing, cut.out)
		require.Contains(t, r.call(showRest...).out, `"m2"`, "why the two sides are not equal")

		end := r.call(withAll...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.Equal(t, []string{"m1", "m3"}, r.waiting(r.world.Listener))
		require.Len(t, r.world.Listener.Told(), 2, "the two senders that somebody knows hear that their message ended")
	})
}

// TestACopyIsLeftBehindOnlyIfNoOtherServerCanHaveIt has a leader that is not the only server of its stream.
func TestACopyIsLeftBehindOnlyIfNoOtherServerCanHaveIt(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		require.Equal(t, "moved", r.call(toService...).word)
		r.send(r.world.Service, "m1", "m2")
		r.world.Service.Break(func(m rolemove.Message) bool { return m.ID == "m2" }, true)
		withWord := append(slices.Clone(toListener), "--leave="+r.file("leave", r.leaveLine(r.call(toListener...).out)))

		unread := r.world.Service.Mail()[1]
		require.Regexp(t, "^ENVOY_ROLE_MAILBOXES_[0-3]$", unread.Store.String())
		r.world.Service.LeaderAlone = []string{unread.StoredID}
		for name, args := range map[string][]string{"without the list": toListener, "with it": withWord} {
			end := r.call(args...)
			require.Equal(t, 4, end.code, "%s: %s", name, end.out)
			require.Equal(t, standing{"service", "no"}, end.standing, name)
			require.Contains(t, end.out, "nobody may leave them behind", name)
			require.Contains(t, end.out, unread.Store.String()+": the copy "+unread.StoredID+" for the role ", name)
			require.NotContains(t, end.out, `{"role_move_leave"`, name)
		}
		require.Empty(t, r.world.Listener.Told(), "no message has ended")

		r.world.Service.LeaderAlone = nil
		end := r.call(withWord...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, []string{"m1"}, r.waiting(r.world.Listener))
	})
}

var copiesLine = regexp.MustCompile(`(?m)^(\S+Z) It copies since (\S+Z), and (\d+) messages are left now\.(.*)$`)

func TestAMoveThatOnlyCopiesShowsIt(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		at := func(text string) time.Time {
			parsed, err := time.Parse("15:04:05Z", text)
			require.NoError(t, err)
			return parsed
		}
		until, sent, claims, hasFailed := time.Now().Add(14*time.Minute), 0, uint64(0), false
		r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionCutoff && a.Side == rolelease.SideListener && !hasFailed {
				hasFailed, until = true, time.Now().Add(time.Hour)
				return rolemovetest.Lost
			}
			return rolemovetest.Arrives
		}
		r.reading = func(int) {
			if time.Now().After(until) {
				return
			}
			time.Sleep(30 * time.Second)
			for range 25 {
				sent++
				r.send(r.world.Listener, fmt.Sprintf("m%d", sent))
			}
			claims++
			r.claim(r.world.Listener, claims)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
		defer cancel()
		end := r.callFor(ctx, toService...)
		lines := copiesLine.FindAllStringSubmatch(end.out, -1)
		require.GreaterOrEqual(t, len(lines), 9, end.out)
		var sinces []string
		var before time.Time
		isLong := false
		for _, line := range lines {
			if len(sinces) == 0 || sinces[len(sinces)-1] != line[2] {
				sinces, before = append(sinces, line[2]), at(line[2])
			}
			now := at(line[1])
			require.GreaterOrEqual(t, now.Sub(before), time.Minute-time.Second, "the times are whole seconds")
			require.Equal(t, "25", line[3], "the messages alone, without the holder beside them")
			require.Equal(t, now.Sub(at(line[2])) >= 10*time.Minute, line[4] != "", line[0])
			before, isLong = now, isLong || line[4] != ""
		}
		require.True(t, isLong, "the copying has lasted more than ten minutes: %s", end.out)
		require.Len(t, sinces, 2, "after a stop that was given up the copying begins anew: %s", end.out)
	})
}

func TestASecondCallSaysWhatWaitsOnTheOtherSide(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		for store := range 2 {
			r.world.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 9})
		}
		r.send(r.world.Listener, "m1")
		end := r.call(toService...)
		require.Equal(t, "already", end.word, end.out)
		require.Contains(t, end.out, "ends here: 1 messages wait unread on the side listener")
		require.Zero(t, r.writes.Load())
	})
}

func TestEachServerOfBothSetsIsAskedForItsBuild(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		const oneSet = "one set of servers"
		for _, args := range [][]string{showRest, toListener} {
			end := r.call(args...)
			require.Equal(t, []string{"log-1", "log-2"}, end.builds)
			require.Contains(t, end.out, oneSet)
		}
		r.env = append(r.env, "NATIVE_NATS_SERVER_ADDRESSES=own-1=127.0.0.3:4222", "NATIVE_NATS_URLS=nats://127.0.0.3:4222")
		for _, args := range [][]string{showRest, toListener} {
			end := r.call(args...)
			require.Equal(t, []string{"log-1", "log-2", "own-1"}, end.builds)
			require.NotContains(t, end.out, oneSet)
		}
	})
}

func TestTheNameOfDispatchIsPrintedAndHandedOn(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		require.Empty(t, r.call(showRest...).asked.dispatch, "the word for a stack without a Dispatch is no name")
		r.env = append(r.env, "ENVOY_DISPATCH_IDENTITY=dispatch-example")
		for _, args := range [][]string{showRest, toService} {
			end := r.call(args...)
			require.Contains(t, end.out, "dispatch-example")
			require.Equal(t, "dispatch-example", end.asked.dispatch)
		}
	})
}

func TestMessagesOnTheSideThatDoesNotServeAreShown(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.send(r.world.Service, "m1", "m2")
		status := r.call(showRest...)
		require.Zero(t, status.code, status.out)
		require.Contains(t, status.out, "2 messages")
		already := r.call(toListener...)
		require.Equal(t, "already", already.word, already.out)
		require.Contains(t, already.out, "2 messages")
		require.Equal(t, "moved", r.call(toService...).word)
		require.NotContains(t, r.call(showRest...).out, "2 messages")
		require.Equal(t, []string{"m1", "m2"}, r.waiting(r.world.Service))
	})
}

func TestTheHelpOfAMoveIsNoError(t *testing.T) {
	t.Parallel()
	var out, errs bytes.Buffer
	require.Zero(t, run(t.Context(), []string{moveGroup, "--help"}, nil, &out, &errs))
	require.Empty(t, errs.String())
	require.NotEmpty(t, out.String())
}
