package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/rolelease"
)

var errLost = errors.New("nats: connection closed")

func TestALostConnectionStartsTheMoveAnew(t *testing.T) {
	t.Parallel()
	for name, isLost := range map[string]func(roles.Group) bool{
		"while the group is stopped": func(g roles.Group) bool { return g.Side == roles.GroupMoving },
		"before the last look":       func(g roles.Group) bool { return g.Side == roles.GroupService && !g.StartedAt.IsZero() },
		"at the last write":          func(g roles.Group) bool { return g.Side == roles.GroupService && g.StartedAt.IsZero() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				r.send(r.world.Listener, "m1")
				var lose func(error)
				r.meets = func(start int, lost func(error)) error {
					if start == 1 {
						lose = lost
					}
					return nil
				}
				r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
					if lose != nil && a.Kind == rolemove.ActionNote && a.Note.Store == 1 && isLost(a.Note.Record) {
						lose(errLost)
						lose = nil
						return rolemovetest.Unanswered
					}
					return rolemovetest.Arrives
				}
				end := r.call(toService...)
				require.Equal(t, "moved", end.word, end.out)
				require.Equal(t, standing{"service", "no"}, end.standing)
				require.Equal(t, 2, end.starts, end.out)
				require.Contains(t, end.out, errLost.Error())
				require.Equal(t, []string{"m1"}, r.waiting(r.world.Service))
			})
		})
	}
}

// lostInRead is a side whose connection is lost while it is read, once the groups' records have answered.
type lostInRead struct {
	rolemove.Side
	reads *int
	lost  func(error)
}

func (s lostInRead) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	*s.reads++
	if *s.reads < 2 {
		return s.Side.Read(ctx, request)
	}
	time.Sleep(time.Millisecond)
	s.lost(errLost)
	return rolemove.SideRead{Cause: errLost.Error()}
}

func TestALossThatLeavesASideWithoutAnAnswerStartsTheMoveAnew(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.meets = func(start int, lost func(error)) error {
			r.listener = r.world.Listener
			if start == 1 {
				r.listener = lostInRead{r.world.Listener, new(int), lost}
			}
			return nil
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, 2, end.starts, end.out)
		require.Contains(t, end.out, errLost.Error())
	})
}

func TestAHolderThatIsWrittenWithoutAnAnswerStartsTheMoveAnew(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.claim(r.world.Listener, 1)
		isLost := false
		r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionHolder && a.Side == rolelease.SideListener && !isLost {
				isLost = true
				return rolemovetest.Unanswered
			}
			return rolemovetest.Arrives
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, 2, end.starts, end.out)
		require.Equal(t, standing{"service", "no"}, end.standing)
	})
}

func TestAConnectionThatCannotBeMadeIsTriedAgain(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.meets = func(start int, lost func(error)) error {
			if start < 4 {
				return errLost
			}
			if start == 4 {
				time.AfterFunc(time.Minute, func() { lost(errLost) })
			}
			return nil
		}
		end := r.call(toService...)
		require.Equal(t, "moved", end.word, end.out)
		require.Equal(t, 5, end.starts)
		require.Equal(t, 1, strings.Count(end.out, "Whoever starts the move answers for them"), "the first start that gets that far names them: %s", end.out)
	})
}

func TestACallThatCannotConnectEndsByItself(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.meets = func(int, func(error)) error { return errLost }
		began := time.Now()
		over := r.call(toService...)
		require.Equal(t, 1, over.code, over.out)
		require.Equal(t, "unfinished", over.word)
		require.Equal(t, unknownStanding, over.standing)
		require.Contains(t, over.out, errLost.Error())
		require.Greater(t, time.Since(began), 20*time.Minute)
		require.Less(t, time.Since(began), 30*time.Minute, "its Job would end it before the last line")

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		began = time.Now()
		ended := r.callFor(ctx, toService...)
		require.Equal(t, "unfinished", ended.word, ended.out)
		require.Equal(t, 1, ended.starts)
		require.Equal(t, 3*time.Second, time.Since(began))

		status := r.call(showRest...)
		require.Equal(t, 1, status.code, status.out)
		require.Equal(t, 1, status.starts)
		require.Contains(t, status.err, errLost.Error())
		require.NotContains(t, status.out, "it goes on", "a look at the group is no move")
	})
}

func silentBuild(r *moveRig, isSilent bool) {
	if r.found.Builds[0].Err = nil; isSilent {
		r.found.Builds[0].Err = errors.New("connection refused")
	}
}

// A server that starts anew leaves each of these without an answer for a moment.
func TestAMissingAnswerEndsOnlyTheFirstStart(t *testing.T) {
	t.Parallel()
	for name, silence := range map[string]func(r *moveRig, isSilent bool){
		"a side": func(r *moveRig, isSilent bool) { r.world.Service.Silence(isSilent) },
		"the second store of the records": func(r *moveRig, isSilent bool) {
			state := rolemove.ReadFound
			if isSilent {
				state = rolemove.ReadUnknown
			}
			r.world.Notes.Answer(1, state)
		},
		"a server that says no build": silentBuild,
		"the list of connections": func(r *moveRig, isSilent bool) {
			if r.found.ConnectionsErr = nil; isSilent {
				r.found.ConnectionsErr = natscensus.ErrServerSilent
			}
		},
		"the store of the sessions": func(r *moveRig, isSilent bool) {
			if r.found.Sessions.State = movecheck.StoreReady; isSilent {
				r.found.Sessions.State = movecheck.StoreUnknown
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				silence(r, true)
				first := r.call(toService...)
				require.Equal(t, "blocked", first.word, first.out)
				require.Equal(t, 1, first.starts)

				r.meets = func(start int, _ func(error)) error {
					if start == 1 {
						return errLost
					}
					silence(r, start == 2)
					require.Zero(t, r.writes.Load(), "a start that hears no answer writes nothing")
					return nil
				}
				later := r.call(toService...)
				require.Equal(t, "moved", later.word, later.out)
				require.Equal(t, 3, later.starts)
			})
		})
	}
}

func TestAnAnswerThatIsMissingRightBeforeTheStopEndsOnlyTheFirstStart(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		isSilent, stops := true, 0
		r.world.Fate = func(a rolemove.Action) rolemovetest.Fate {
			if a.Kind == rolemove.ActionCutoff && isSilent {
				silentBuild(r, true)
			}
			if a.Kind == rolemove.ActionNote && a.Note.Store == 0 && a.Note.Record.Side == roles.GroupMoving {
				stops++
			}
			return rolemovetest.Arrives
		}
		first := r.call(toService...)
		require.Equal(t, "blocked", first.word, first.out)
		require.Equal(t, 1, first.starts)
		require.Equal(t, standing{"listener", "no"}, first.standing)
		require.Zero(t, stops)

		r.meets = func(start int, _ func(error)) error {
			silentBuild(r, false)
			if isSilent = start < 3; start == 1 {
				return errLost
			}
			return nil
		}
		later := r.call(toService...)
		require.Equal(t, "moved", later.word, later.out)
		require.Equal(t, 3, later.starts)
		require.Equal(t, 1, stops)
	})
}

func TestWhatIsNoSilenceEndsALaterStartToo(t *testing.T) {
	t.Parallel()
	onStack(t, func(t *testing.T, r *moveRig) {
		r.meets = func(start int, _ func(error)) error {
			if start == 1 {
				return errLost
			}
			return nil
		}
		silentBuild(r, true)
		r.found.Sessions.State = movecheck.StoreAbsent
		end := r.call(toService...)
		require.Equal(t, "blocked", end.word, end.out)
		require.Equal(t, 2, end.starts)

		r.found.Sessions.State = movecheck.StoreReady
		r.world.Group = bus.RoleGroupSmall
		for store := range 2 {
			r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 7, Roles: []string{legionRole}})
		}
		ofLegion := r.call(append([]string{"--group=small"}, toService[1:]...)...)
		require.Equal(t, "blocked", ofLegion.word, ofLegion.out)
		require.Equal(t, 2, ofLegion.starts)
		require.Zero(t, r.writes.Load())
	})
}
