package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// hostStartWait bounds the credential wait of the starts TestAHostsListenerReadsTheStreamAndMakesNone
// runs: each start meets no refusal of its credential, so the bound only shortens a start that
// waits one out, as an owning start under the host's grant would wait out the refusal of its
// create.
const hostStartWait = 5 * time.Second

// A host's listener (ENVOY_LISTENER_ROLE=host) connects as the user that every session on its
// host shares, whose grant (natsgrant.Host) holds no create or update of any stream, so it owns
// none: its start reads the notification stream and changes nothing of it. On a server that holds
// no stream the start ends at once naming the missing stream, having sent no create; a listener
// with a user of its own (natsgrant.Listener), which owns the stream, then creates it, and the
// host's listener's start connects and leaves the stream's configuration as it found it.
func TestAHostsListenerReadsTheStreamAndMakesNone(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv.
	hostSeed, hostPublic := testnkeys.User(t)
	ownerSeed, ownerPublic := testnkeys.User(t)
	host, owner := natsgrant.Host("host-a"), natsgrant.Listener("hub-a")
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: hostPublic, Publish: host.Publish, Subscribe: host.Subscribe},
		testnats.StaticUser{NKey: ownerPublic, Publish: owner.Publish, Subscribe: owner.Subscribe},
	), []string{"-js"}, false)
	hostCfg := config.Service{NATSURLs: []string{uri}, HostListener: true}

	t.Setenv(bus.NkeySeedEnvVar, hostSeed)
	client, err := connectListenerBus(hostCfg, nil, listenerTryInstance, newNATSStart(hostStartWait))
	if err == nil {
		client.Close()
		t.Fatal("a host's listener's start connected on a server with no stream")
	}
	if want := "the server holds no " + bus.Stream + " stream, and a host's listener may not create it"; !strings.Contains(err.Error(), want) {
		t.Fatalf("a host's listener's start ended with %q, want it to name the missing stream (%q)", err, want)
	}

	t.Setenv(bus.NkeySeedEnvVar, ownerSeed)
	shared, err := connectListenerBus(config.Service{NATSURLs: []string{uri}}, nil, "hub-a", newNATSStart(hostStartWait))
	if err != nil {
		t.Fatalf("connect the listener that owns the stream: %v", err)
	}
	made, err := shared.JS().StreamInfo(bus.Stream)
	shared.Close()
	if err != nil {
		t.Fatalf("read the stream its owner made: %v", err)
	}

	t.Setenv(bus.NkeySeedEnvVar, hostSeed)
	client, err = connectListenerBus(hostCfg, nil, listenerTryInstance, newNATSStart(hostStartWait))
	if err != nil {
		t.Fatalf("a host's listener's start on a server holding the stream: %v", err)
	}
	t.Cleanup(client.Close)
	found, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream as the host's listener: %v", err)
	}
	if !reflect.DeepEqual(found.Config, made.Config) {
		t.Fatalf("the host's listener's start changed the stream from %+v to %+v", made.Config, found.Config)
	}
}
