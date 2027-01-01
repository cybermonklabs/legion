package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const hostStartWait = 5 * time.Second

func TestAHostsListenerReadsTheStreamAndMakesNone(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv.
	hostSeed, hostPublic := testnats.User(t)
	ownerSeed, ownerPublic := testnats.User(t)
	host, owner := natsgrant.Host("host-a"), natsgrant.Listener("hub-a", storeWords)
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

func TestAHostsListenerSendsOneSearchOfTheKeptMessagesAtATime(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	owner, err := connectListenerBus(config.Service{NATSURLs: []string{url}}, nil, "hub-a", newNATSStart(hostStartWait))
	if err != nil {
		t.Fatalf("connect the listener that owns the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	kept := keepUnended(t, owner, "kept-host-turns")
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	host, err := connectListenerBus(config.Service{NATSURLs: []string{relay.URL()}, HostListener: true}, nil, listenerTryInstance, newNATSStart(hostStartWait))
	if err != nil {
		t.Fatalf("connect the host's listener: %v", err)
	}
	t.Cleanup(host.Close)
	ctx, held := testwait.Context(t), make(chan struct{})
	answer := sync.OnceFunc(func() { close(held) })
	t.Cleanup(answer)
	relay.HoldNext(held)
	first := make(chan error, 1)
	go func() {
		_, err := host.NextKeptOfAnyRole(ctx, kept)
		first <- err
	}()
	testwait.Until(t, "the first search to reach the relay", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})

	waits, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := host.NextKeptOfAnyRole(waits, kept); !errors.Is(err, context.DeadlineExceeded) || relay.Sent() != 1 {
		t.Errorf("with the first search of a host's listener unanswered another one ended with %v and %d were sent, want it to wait until its context ended, unsent", err, relay.Sent())
	}

	answer()
	if err := testwait.Receive(t, "the first search to end once it is answered", first); err != nil {
		t.Errorf("the first search: %v", err)
	}
}
