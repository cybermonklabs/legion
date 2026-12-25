//go:build natslive

package main

import (
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestTheBuiltProgramUnderTheHoldReportsNotReadyAndWritesNothing(t *testing.T) {
	binary := cmdtest.Build(t, name+"-hub-rule", "hubruletest")
	for _, row := range []struct {
		name  string
		rule  natsversion.HubRule
		ready bool
	}{
		{"hold", natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}, Patched: []natsversion.HubBuild{{Version: "2.15.4", GitCommit: "abc1234"}}}, false},
		{"minimum", natsversion.HubRule{Minimum: "2.15.0"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := prepareHub(t, 1, fanouttest.Cluster(t, fanouttest.RigConfig{
				Durables: []string{scan.Durable(0)}, Partitions: 1, StoreRoom: fanouttest.ReplicaLossStoreRoom,
			}))
			proxy := testnats.StartProxy(t, h.URLs()[0], testnats.ProxyRecordSubjects())
			before := make(map[string]uint64)
			for _, stream := range []string{fanouttest.StateStream, fanouttest.LivenessStream, bus.Stream, native.MailboxStream} {
				status, err := h.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
				if err != nil {
					t.Fatal(err)
				}
				before[stream] = status.LastSequence
			}
			environ := h.environ("built-hub-"+row.name, proxy.URL())
			body, err := json.Marshal(row.rule)
			if err != nil {
				t.Fatal(err)
			}
			environ["ENVOY_TEST_HUB_RULE"] = string(body)
			p := startProgram(t, binary, environ)
			if row.ready {
				started := time.Now()
				got, running := p.waitHealth(t, "the minimum-passing real bus connection to serve", func(health listenerwire.Health) bool {
					return health.Status == listenerwire.HealthHealthy || strings.Contains(health.Error, natsversion.ErrHubUnread.Error()) || time.Since(started) >= 10*time.Second
				})
				if !running || got.Status != listenerwire.HealthHealthy {
					t.Fatalf("minimum row answered %+v (running=%t); want healthy\n%s", got, running, p.Output.String())
				}
				h.awaitActive(t, "built-hub-"+row.name)
				p.requireHealth(t, listenerwire.HealthHealthy, 200, 200)
			} else {
				started := time.Now()
				got, running := p.waitHealth(t, "the compiled pair hold to refuse the hub", func(health listenerwire.Health) bool {
					return strings.Contains(health.Error, natsversion.ErrHubNotFixed.Error()) || health.Status == listenerwire.HealthHealthy || time.Since(started) >= 10*time.Second
				})
				if !running || got.Status != listenerwire.HealthStarting || !strings.Contains(got.Error, natsversion.ErrHubNotFixed.Error()) {
					t.Fatalf("held program answered %+v (running=%t); want starting with ErrHubNotFixed\n%s", got, running, p.Output.String())
				}
				p.requireHealth(t, listenerwire.HealthStarting, 200, 503)
				testwait.Span(t, time.Second, "the held built program must write no owner or copy")
				for stream, previous := range before {
					status, err := h.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
					if err != nil || status.LastSequence != previous {
						t.Fatalf("held program changed %s from %d to %+v: %v", stream, previous, status, err)
					}
				}
			}
			p.signal(t, syscall.SIGTERM)
			if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
				t.Fatalf("hub program shutdown: %v\n%s", status, p.Output.String())
			}
		})
	}
}

func TestAReleaseBuildCarriesNoHubRuleTestTag(t *testing.T) {
	data, err := os.ReadFile(testcheckout.In(t, "../../docker/Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	var flags []string
	found := false
	for line := range strings.SplitSeq(string(data), "\n") {
		words := strings.Fields(strings.TrimSuffix(strings.TrimSpace(line), `\`))
		if len(words) == 0 || words[len(words)-1] != "./cmd/fanout" || words[0] != "go" {
			continue
		}
		if found || len(words) < 3 || words[1] != "build" {
			t.Fatalf("ambiguous fanout Dockerfile build: %s", line)
		}
		found = true
		for i := 2; i < len(words)-1; i++ {
			if words[i] == "-o" {
				i++
				continue
			}
			word := words[i]
			if word == `"$build"` {
				word = "-X github.com/sjawhar/envoy/internal/buildversion.commit="
			}
			flags = append(flags, word)
		}
	}
	if !found {
		t.Fatal("Dockerfile holds no fanout build command")
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: name + "-docker-release", Flags: flags})
	_, logged := runProgram(t, binary, map[string]string{"ENVOY_TEST_HUB_RULE": `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}]}`})
	first, _, _ := strings.Cut(logged, "\n")
	if strings.Contains(first, "test build, hub rule") || strings.Contains(first, "ENVOY_TEST_HUB_RULE") {
		t.Fatalf("Dockerfile's release command links the test rule: %s", first)
	}
}
