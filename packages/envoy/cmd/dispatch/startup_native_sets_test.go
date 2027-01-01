package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	firstSetSession  = "6aa5f170-2fe7-4444-a65a-01da43530be1"
	secondSetSession = "d903e748-7771-45f7-a83f-ed0246c7832a"
)

func apiStartup(t *testing.T, seed, first string, native ...string) *startupState {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: apiRole}, env: envGetter(nil), met: metrics.New(),
		boot:        bootConfig{Roles: apiRole, NATSCredential: natscred.EnvironmentCredential(testnats.SeedOnly(seed)), NativeNATSURLs: native},
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{first}}}}
}

func openLiveView(t *testing.T, state *startupState) agentstream.Source {
	t.Helper()
	publisher, err := state.connectNATS("dispatch", state.natsTries.First())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	source, closeConnection, err := state.openAgentStream(publisher)
	if err != nil {
		t.Fatalf("open the live view: %v", err)
	}
	t.Cleanup(closeConnection)
	return source
}

func awaitAgent(t *testing.T, source agentstream.Source, sessionID string) {
	t.Helper()
	testwait.Eventually(t, "the agent of "+sessionID+" to answer a replay", func() bool {
		_, err := source.Replay(testwait.Context(t), sessionID)
		return err == nil
	})
}

// refusedLogins waits until the set has refused Dispatch's login more often than nats.go bears by default.
func refusedLogins(t *testing.T, set *agentstreamtest.Set) {
	t.Helper()
	before := failedLogins(t, set)
	testwait.Until(t, "the set to refuse four more logins", func() (int, bool) {
		refused := failedLogins(t, set) - before
		return refused, refused >= 4
	})
}

func failedLogins(t *testing.T, set *agentstreamtest.Set) int {
	t.Helper()
	failed := 0
	for _, connection := range set.Connections(t) {
		if connection.Reason == "Authentication Failure" {
			failed++
		}
	}
	return failed
}

//nolint:paralleltest // It calls logtest.SetDefault.
func TestTheLiveViewReachesAgentsOfTheSecondSetOnceItTakesDispatchsLogin(t *testing.T) {
	for _, row := range []struct {
		name        string
		stoodBefore bool
	}{
		{"the login refused from the start", false},
		{"the login refused once the connection has stood", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			sets := agentstreamtest.StartSets(t, firstSetSession, secondSetSession)
			sets[0].StandIn(t, firstSetSession, "turn")
			sets[1].StandIn(t, secondSetSession, "turn")
			if !row.stoodBefore {
				sets[1].RefuseDispatchsLogin(t)
			}
			source := openLiveView(t, apiStartup(t, sets[0].DispatchSeed, sets[0].URL(), sets[1].URL()))

			frames := make(chan agentstream.Frame, 64)
			stop, err := source.Subscribe(firstSetSession, func(frame agentstream.Frame) { frames <- frame })
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			awaitAgent(t, source, firstSetSession)
			lost := source.Disconnected(firstSetSession)
			if row.stoodBefore {
				awaitAgent(t, source, secondSetSession)
				sets[1].RefuseDispatchsLogin(t)
			}
			refusedLogins(t, sets[1])
			if _, err := source.Replay(testwait.Context(t), secondSetSession); err == nil || errors.Is(err, agentstream.ErrNoResponder) {
				t.Errorf("replay while the second set refuses the login = %v, want that it is not known whether anybody serves the session", err)
			}
			if err := source.Watch(firstSetSession); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "a frame of the agent on the first set", frames)
			select {
			case <-lost:
				t.Error("the view of the agent on the first set ended while the second set refused the login")
			default:
			}

			sets[1].TakeDispatchsLogin(t)
			awaitAgent(t, source, secondSetSession)
			for _, line := range []string{"envoy nats authorization refused", "envoy nats reconnect attempt failed"} {
				if got := strings.Count(logs.Lines(line), "\n"); got > 1 {
					t.Errorf("%d lines %q for one outage within a minute, want at most 1:\n%s", got, line, logs.Lines(line))
				}
			}
		})
	}
}

func provisionedSets(t *testing.T) [2]*agentstreamtest.Set {
	t.Helper()
	sets := agentstreamtest.StartSets(t)
	envoybustest.ProvisionStream(t, []string{sets[0].AdminURL}, testnatsstream.Settings{})
	return sets
}

func startAPI(t *testing.T, state *startupState) (exit func()) {
	t.Helper()
	closeStream, closeNATS := state.connectMessageBus()
	exit = sync.OnceFunc(func() {
		state.cancel()
		closeStream()
		closeNATS()
	})
	t.Cleanup(exit)
	return exit
}

func TestTheLiveViewAloneConnectsToTheSecondSet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		native        bool
		first, second []string
	}{
		{"with the setting", true, []string{"dispatch", "dispatch-agent-stream"}, []string{"dispatch-agent-stream-native"}},
		{"without the setting", false, []string{"dispatch", "dispatch-agent-stream"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sets := provisionedSets(t)
			var native []string
			if row.native {
				native = []string{sets[1].URL()}
			}
			state := apiStartup(t, sets[0].DispatchSeed, sets[0].URL(), native...)
			exit := startAPI(t, state)
			if _, one := state.agentStream.(*agentstream.NATS); one == row.native {
				t.Errorf("the live view reads %T", state.agentStream)
			}
			for i, want := range [][]string{row.first, row.second} {
				if got := slices.Sorted(maps.Keys(openAt(t, sets[i].Server))); !slices.Equal(got, want) {
					t.Errorf("set %d holds the connections %v, want %v", i+1, got, want)
				}
			}
			exit()
			for i := range sets {
				testwait.Until(t, "the exit to close each connection", func() (map[string]bool, bool) {
					open := openAt(t, sets[i].Server)
					return open, len(open) == 0
				})
			}
		})
	}
}

//nolint:paralleltest // It calls logtest.SetDefault.
func TestTheExitClosesTheLiveViewsConnectionToASetThatNeverConnected(t *testing.T) {
	for down, name := range []string{"dispatch-agent-stream", "dispatch-agent-stream-native"} {
		t.Run(name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			sets := provisionedSets(t)
			sets[down].Stop(t)
			state := apiStartup(t, sets[0].DispatchSeed, sets[0].URL(), sets[1].URL())
			startAPI(t, state)()
			for _, closed := range []string{"dispatch-agent-stream", "dispatch-agent-stream-native"} {
				logtest.AwaitLogged(t, &logs, "the close of "+closed, `msg="envoy nats connection closed" name=`+closed+"\n")
			}
		})
	}
}

func TestTheSecondSetOfServersIsCheckedAtTheStart(t *testing.T) {
	t.Parallel()
	const setting = "DISPATCH_NATIVE_NATS_URLS"
	for _, row := range []struct{ name, value, refusal string }{
		{"set but empty", "", "entry 1 of 1 is empty"},
		{"an empty entry", "nats://one:4222, ", "entry 2 of 2 is empty"},
		{"no URL", "nats://one:4222,nats://two:port", "2 of 2"},
		{"two transports", "nats://one:4222,ws://two:80", "2 of 2"},
		{"a split password", "nats://user:secret,word@one:4222", "2 of 2"},
	} {
		_, err := resolveBootConfig(bootEnvironment(map[string]string{setting: row.value}))
		if err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("%s: err = %v, want a refusal that names %s and says %q", row.name, err, setting, row.refusal)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "word@") {
			t.Errorf("%s: the refusal shows the value: %v", row.name, err)
		}
	}
	boot, err := resolveBootConfig(bootEnvironment(map[string]string{setting: "nats://one:4222, nats://two:4222"}))
	if want := []string{"nats://one:4222", "nats://two:4222"}; err != nil || !slices.Equal(boot.NativeNATSURLs, want) {
		t.Errorf("a list of two = %v, %v, want %v", boot.NativeNATSURLs, err, want)
	}
	if boot, err := resolveBootConfig(bootEnvironment(nil)); err != nil || boot.NativeNATSURLs != nil {
		t.Errorf("unset = %v, %v, want no list", boot.NativeNATSURLs, err)
	}
}

func TestTheSecondSetOnAnotherMachineNeedsTheSettingThatAllowsIt(t *testing.T) {
	t.Parallel()
	sets := agentstreamtest.StartSets(t)
	state := apiStartup(t, sets[0].DispatchSeed, sets[0].URL(), "nats://nats.example:4222")
	publisher, err := state.connectNATS("dispatch", state.natsTries.First())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	if _, closeConnection, err := state.openAgentStream(publisher); !errors.Is(err, natsurl.ErrRemoteNATS) {
		if err == nil {
			closeConnection()
		}
		t.Errorf("open the live view = %v, want %v", err, natsurl.ErrRemoteNATS)
	}
	testwait.Until(t, "the refused start to leave no connection of the live view open", func() (map[string]bool, bool) {
		open := openAt(t, sets[0].Server)
		return open, !open["dispatch-agent-stream"]
	})
}
