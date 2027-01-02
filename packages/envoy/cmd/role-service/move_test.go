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

// moveRig is a stack in memory, with what its servers show. It counts the writes of each mover. Meets is what a start of a call
// meets as it connects, and reading hears of each reading of the groups' records in a call.
type moveRig struct {
	t       *testing.T
	world   *rolemovetest.World
	found   movecheck.Found
	meets   func(start int, lost func(error)) error
	reading func(n int)
	writes  atomic.Int64
	files   string
	env     []string
}

// onStack runs a test at a time that a group's record can hold. Waits end at once there.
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
		}}
		r.world.Fate = func(rolemove.Action) rolemovetest.Fate { r.writes.Add(1); return rolemovetest.Arrives }
		r.reading = func(int) {}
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

// ended is what a person and a program see of one call. Starts is how often it connected to the stores, or tried to, asked is
// what it took from its arguments and settings, and builds are the servers that it asked for their build.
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

// heardNotes tells of each reading of the groups' records before it.
type heardNotes struct {
	rolemove.Notes
	before func()
}

func (n heardNotes) Read(ctx context.Context) rolemove.NotesRead {
	n.before()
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
				notes:    heardNotes{r.world.Notes, func() { readings++; r.reading(readings) }},
				listener: r.world.Listener, service: r.world.Service, close: func() { connected-- },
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

// untilTheServiceIsOpen ends a move to the role service as soon as both records name that.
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

// waiting are the messages that the side still has to give out.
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
		bare := r.call("--group=rest", "--to=service")
		require.Equal(t, 3, bare.code)
		require.Zero(t, bare.starts, "no server was asked")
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
		require.Equal(t, "blocked", r.call(byTheSecondStore...).word, "the first store answers")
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

		end := r.call(byTheSecondStore...)
		require.Equal(t, "blocked", end.word, end.out)
		require.Equal(t, standing{"listener", "no"}, end.standing)
		require.Equal(t, []string{"m1"}, r.waiting(r.world.Listener))

		wrote := r.writes.Load()
		require.Equal(t, "blocked", r.call(byTheSecondStore...).word)
		require.Equal(t, wrote, r.writes.Load())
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

func TestWhatStandsInTheWayIsNamedAtOnceAndNothingIsWritten(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.claim(r.world.Listener, 0)
		r.found.Connections = append(r.found.Connections, natscensus.Connection{Server: "log-2", ClientName: "envoy-listener old"})
		r.found.Sessions.State = movecheck.StoreAbsent
		end := r.call(toService...)
		require.Equal(t, 4, end.code, end.out)
		require.Equal(t, "blocked", end.word)
		require.Equal(t, 1, end.starts)
		require.Equal(t, standing{"listener", "no"}, end.standing)
		for _, named := range []string{"old", "log-2", movecheck.SessionStore, reviewer.Key()} {
			require.Contains(t, end.out, named)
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

func TestOnTheWayBackTheServersOnlyWarn(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		require.Equal(t, "moved", r.call(toService...).word)
		r.found.Connections = []natscensus.Connection{{Server: "log-2", ClientName: "envoy-listener old"}}
		r.found.Builds[0].Err = errors.New("connection refused")
		r.found.Sessions.State = movecheck.StoreAbsent
		end := r.call(toListener...)
		require.Equal(t, "moved", end.word, end.out)
		for _, named := range []string{"old", "log-2", "connection refused"} {
			require.Contains(t, end.out, named)
		}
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
		end := r.call(toListener...)
		require.Equal(t, "blocked", end.word, end.out)
		require.Equal(t, standing{"service", "no"}, end.standing)
		require.Contains(t, end.out, reviewer.Key())
		require.Equal(t, wrote, r.writes.Load())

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
				for store, role := range []string{"ACME.first", "ACME.second"} {
					r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 7, Roles: []string{role}})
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

// twoLists puts two records of the small group under one number: that of a move into the store, and one with another list, as
// change-group writes it, into the other store.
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

var copiesLine = regexp.MustCompile(`(?m)^(\S+Z) It copies since (\S+Z), and (\d+) messages are left now\.(.*)$`)

func TestAMoveThatOnlyCopiesShowsIt(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		at := func(text string) time.Time {
			parsed, err := time.Parse("15:04:05Z", text)
			require.NoError(t, err)
			return parsed
		}
		began, sent := time.Now(), 0
		r.reading = func(int) {
			if time.Since(began) > 14*time.Minute {
				return
			}
			time.Sleep(20 * time.Second)
			for range 25 {
				sent++
				r.send(r.world.Listener, fmt.Sprintf("m%d", sent))
			}
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		lines := copiesLine.FindAllStringSubmatch(end.out, -1)
		require.GreaterOrEqual(t, len(lines), 9, end.out)
		before := at(lines[0][2])
		for _, line := range lines {
			now := at(line[1])
			require.GreaterOrEqual(t, now.Sub(before), time.Minute-time.Second, "the times are whole seconds")
			require.NotEqual(t, "0", line[3])
			require.Equal(t, now.Sub(at(line[2])) >= 10*time.Minute, line[4] != "", line[0])
			before = now
		}
		require.NotEmpty(t, lines[len(lines)-1][4], "the copying has lasted more than ten minutes: %s", end.out)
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

func TestWithoutAWayToTheStoresNothingMoves(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		var out, errs bytes.Buffer
		code := run(t.Context(), append([]string{moveGroup}, toService...), r.env, &out, &errs)
		require.Equal(t, 8, code, out.String()+errs.String())
		require.Equal(t, "later_release", read(t, code, out.String(), errs.String()).word)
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
