package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file is a disposable overlay. The original test bodies and their normal-path assertions
// remain in the binary. The parent runs one original body in the existing bounded child driver.
var socketCleanupControl = struct {
	started, delivery, allowReturn, completed chan struct{}
	startOnce, deliveryOnce, releaseOnce sync.Once
	joined atomic.Bool
	client *relaySocketClient
}{started: make(chan struct{}), delivery: make(chan struct{}), allowReturn: make(chan struct{}), completed: make(chan struct{})}

func socketCleanupActive(site string) bool {
	selected := os.Getenv("ENVOY_SOCKET_CLEANUP_SITE")
	return selected == site || site == "shared" && strings.HasPrefix(selected, "shared-")
}

// Deferred after the native done-channel defer, this holds only the worker's return. The real
// body, sends and error branches still run. A native join releases this scheduling gate only
// after its release/cancel and close actions. The old fixture has no such join.
func socketCleanupWorker(site string) func() {
	if !socketCleanupActive(site) { return func() {} }
	socketCleanupControl.startOnce.Do(func() { close(socketCleanupControl.started) })
	return func() {
		<-socketCleanupControl.allowReturn
		fmt.Println("SOCKET-CLEANUP worker-complete " + os.Getenv("ENVOY_SOCKET_CLEANUP_SITE"))
		close(socketCleanupControl.completed)
	}
}

func socketCleanupReleased(site string) {
	if socketCleanupActive(site) { fmt.Println("SOCKET-CLEANUP released " + os.Getenv("ENVOY_SOCKET_CLEANUP_SITE")) }
}

func socketCleanupJoin(site string) {
	if !socketCleanupActive(site) { return }
	socketCleanupControl.joined.Store(true)
	fmt.Println("SOCKET-CLEANUP join-entry " + os.Getenv("ENVOY_SOCKET_CLEANUP_SITE"))
	if os.Getenv("ENVOY_SOCKET_CLEANUP_MODE") != "never" {
		socketCleanupControl.releaseOnce.Do(func() { close(socketCleanupControl.allowReturn) })
	}
}

func socketCleanupConfigure(client *relaySocketClient) {
	if !socketCleanupActive("shared") { return }
	socketCleanupControl.client = client
	switch os.Getenv("ENVOY_SOCKET_CLEANUP_SITE") {
	case "shared-frames": client.frames = make(chan relayFrameRead)
	case "shared-pongs": client.pongs = make(chan time.Time)
	case "shared-readerror", "shared-jsonerror": client.closed = make(chan error)
	}
}

func socketCleanupDelivery(site string) {
	if socketCleanupActive(site) {
		socketCleanupControl.deliveryOnce.Do(func() { close(socketCleanupControl.delivery) })
	}
}

func socketCleanupSentinel(t *testing.T, site string) {
	t.Helper()
	if !socketCleanupActive(site) { return }
	ready := socketCleanupControl.started
	if strings.HasPrefix(site, "shared-") { ready = socketCleanupControl.delivery }
	testwait.Receive(t, "the cleanup control's actual worker or delivery to start", ready)
	t.Fatal("SOCKET-CLEANUP early-fatal " + site)
}

// Registered at the real HTTP fixture's close, after all later native worker cleanups. The
// fallback runs only after recording missing join ordering; it lets an old worker finish so the
// observation itself leaks nothing. It does not supply the missing join to the proof.
func socketCleanupFixture(t *testing.T) {
	if os.Getenv("ENVOY_SOCKET_CLEANUP_SITE") == "" { return }
	select {
	case <-socketCleanupControl.completed:
	default:
		fmt.Println("SOCKET-CLEANUP fixture-before-worker " + os.Getenv("ENVOY_SOCKET_CLEANUP_SITE"))
		if !socketCleanupControl.joined.Load() && socketCleanupControl.client != nil {
			client := socketCleanupControl.client
			switch os.Getenv("ENVOY_SOCKET_CLEANUP_SITE") {
			case "shared-frames": _, _ = testwait.Within(client.frames, testwait.CleanupShare())
			case "shared-pongs": _, _ = testwait.Within(client.pongs, testwait.CleanupShare())
			case "shared-readerror", "shared-jsonerror": _, _ = testwait.Within(client.closed, testwait.CleanupShare())
			}
		}
		socketCleanupControl.releaseOnce.Do(func() { close(socketCleanupControl.allowReturn) })
		if _, done := testwait.Within(socketCleanupControl.completed, testwait.CleanupShare()); !done {
			t.Error("the cleanup control's fallback could not retire its worker")
		}
	}
	fmt.Println("SOCKET-CLEANUP fixture-close " + os.Getenv("ENVOY_SOCKET_CLEANUP_SITE"))
}

func TestSocketCleanupSharedChild(t *testing.T) {
	site := os.Getenv("ENVOY_SOCKET_CLEANUP_SITE")
	if !strings.HasPrefix(site, "shared-") { t.Fatal("the disposable shared-reader child needs its selected site") }
	rig := newRelaySocketRig(t)
	const session = "ses_cleanup_shared_reader"
	client, _ := rig.open(t, session)
	socket := rig.openSocket(t, session)
	switch site {
	case "shared-frames":
		client.pub(bus.RelayReplyPrefix+"never.forwarded", bus.RelayReplyDone)
	case "shared-pongs":
		client.ping()
	case "shared-readerror":
		socket.end(websocket.CloseNormalClosure, "")
	case "shared-jsonerror":
		socket.writeMu.Lock()
		err := socket.conn.WriteMessage(websocket.TextMessage, []byte("not JSON"))
		socket.writeMu.Unlock()
		if err != nil { t.Fatalf("send the control's actual malformed server frame: %v", err) }
	default:
		t.Fatalf("unrecognized disposable reader site %s", site)
	}
	socketCleanupSentinel(t, site)
}

func TestSocketCleanupFragmentreaderNever(t *testing.T) {
	t.Log("FORCED cleanup-fragmentreader-never")
	// The child's two-minute timeout is only its hang guard; its native cleanup joins give up
	// thirty seconds before it. The outer forced invocation keeps another minute for reporting.
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], 2*time.Minute, "^TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame$",
		"ENVOY_SOCKET_CLEANUP_SITE=fragmentreader", "ENVOY_SOCKET_CLEANUP_MODE=never")
	all := stdout + "\nstderr:\n" + stderr
	t.Logf("actual child stdout:\n%s\nactual child stderr:\n%s", stdout, stderr)
	if err == nil || !strings.Contains(all, "SOCKET-CLEANUP early-fatal fragmentreader") || strings.Contains(all, "panic:") || strings.Contains(all, "fatal error:") || strings.Contains(all, "--- SKIP:") {
		t.Fatalf("the cleanup child did not reach its intended early-failure sentinel: %v\n%s", err, all)
	}
	if "never" == "never" {
		if !strings.Contains(all, "gave up waiting for the fragment client's reader to stop") {
			t.Fatalf("missing named cleanup join for fragmentreader\n%s", all)
		}
		if !strings.Contains(all, "SOCKET-CLEANUP join-entry fragmentreader") {
			t.Fatalf("missing named cleanup join for fragmentreader\n%s", all)
		}
		return
	}
	if strings.Contains(all, "gave up waiting") || strings.Contains(all, "SOCKET-CLEANUP fixture-before-worker fragmentreader") {
		t.Fatalf("fixture closed before fragmentreader worker completion\n%s", all)
	}
	last := -1
	for _, marker := range []string{
		"SOCKET-CLEANUP released fragmentreader",
		"SOCKET-CLEANUP join-entry fragmentreader",
		"SOCKET-CLEANUP worker-complete fragmentreader",
		"SOCKET-CLEANUP fixture-close fragmentreader",
	} {
		next := strings.Index(all, marker)
		if next <= last { t.Fatalf("fixture closed before fragmentreader worker completion; missing or unordered %s\n%s", marker, all) }
		last = next
	}
}
