//go:build multiprocess && testhooks

package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnHTTPWriteWaitsOnNoProcessButTheOwner(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	options := dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour,
		Env: map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String()}}
	pair.a = startTaggedRole(t, pair.database, "owner-write-a", "api,rooms", options)
	pair.b = startTaggedRole(t, pair.database, "owner-write-b", "api", options)
	c := startTaggedRole(t, pair.database, "owner-write-c", "rooms", options)
	for _, process := range []*dispatchProcess{pair.a, pair.b, c} {
		process.waitHealthy(t)
	}
	project := uniqueProjectKey(t, "OWNR")
	pair.b.createProject(t, project, "HTTP write with a stopped room")
	_, artifactID := pair.b.createIssueIn(t, project, "Only the owner answers", "Initial paragraph.")
	browserA := currentRoomProofBrowser(t, pair.a, artifactID, dispatchTestLogin)
	aID, bID, cID := roleProcessID(t, pair.a), roleProcessID(t, pair.b), roleProcessID(t, c)
	testwait.Until(t, "A to own the document before C opens it", func() (string, bool) {
		owner, _ := roomProofOwner(t, pair, artifactID)
		return owner, owner == aID
	})
	browserC := currentRoomProofBrowser(t, c, artifactID, "bob")
	browsers := []*roomProofBrowser{browserA, browserC}
	var markers []string
	for index := range 3 {
		for side, browser := range browsers {
			marker := fmt.Sprintf("owner-write-browser-%d-%dx", side, index)
			browser.append(t, marker)
			markers = append(markers, marker)
		}
	}
	for _, browser := range browsers {
		for _, marker := range markers {
			browser.contains(t, marker)
		}
	}
	pair.b.documentText(t, artifactID)

	rooms := connectRoomBus(t, pair.nats, "tap", auth.SingleSigningKey(multiprocessSigningKey))
	defer rooms.Close()
	var mu sync.Mutex
	var questions []envoybus.RoomMessage
	barrierSubject, err := envoybus.RoomSubject(artifactID, "observed")
	if err != nil {
		t.Fatal(err)
	}
	barrier := make(chan struct{}, 1)
	pattern, err := envoybus.RoomPattern("*", "*")
	if err != nil {
		t.Fatalf("name every room subject: %v", err)
	}
	subscription, err := rooms.Subscribe(pattern, envoybus.QueueBound{Messages: 1024, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		if message.Subject == barrierSubject {
			barrier <- struct{}{}
		}
		if strings.HasSuffix(message.Subject, ".query") || strings.HasSuffix(message.Subject, ".owner") {
			mu.Lock()
			questions = append(questions, message)
			mu.Unlock()
		}
	}, nil)
	if err != nil {
		t.Fatalf("subscribe the room bus tap: %v", err)
	}
	defer subscription.Close()
	takeQuestions := func() []envoybus.RoomMessage {
		t.Helper()
		if err := rooms.Publish(barrierSubject, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the tap to receive every preceding query", barrier)
		mu.Lock()
		defer mu.Unlock()
		taken := questions
		questions = nil
		return taken
	}
	ownerSubject := roomSubject(t, aID, roombus.KindOwner)

	c.signal(t, syscall.SIGSTOP)
	defer func() { _ = c.Cmd.Process.Signal(syscall.SIGCONT) }()
	waitFrozen(t, c, time.Second)
	takeQuestions()
	for _, marker := range []string{"owner-write-first-marker", "owner-write-second-marker"} {
		body := fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, marker+"\n")
		type timedAnswer struct {
			answer  httpAnswer
			err     error
			elapsed time.Duration
		}
		answered := make(chan timedAnswer, 1)
		path, header := editPath(artifactID), asUser(dispatchTestLogin)
		go func() {
			started := time.Now()
			answer, err := pair.b.trySend(http.MethodPost, path, body, header)
			elapsed := time.Since(started)
			answered <- timedAnswer{answer: answer, err: err, elapsed: elapsed}
		}()
		sent := testwait.Receive(t, "the HTTP write through B while non-owner C is stopped", answered)
		if sent.err != nil {
			t.Fatalf("HTTP write through B while C is stopped: %v", sent.err)
		}
		answer, elapsed := sent.answer, sent.elapsed
		if elapsed >= 500*time.Millisecond {
			t.Errorf("HTTP write through B took %s while C was stopped, want less than the 500 ms room query wait", elapsed)
		}
		if answer.status != http.StatusOK {
			t.Fatalf("HTTP write through B while C is stopped: %v, want 200", answer)
		}
		waitFrozen(t, c, time.Second)
		asked := 0
		for _, message := range takeQuestions() {
			query := decodeRoomMessage[roombus.Query](t, message.Data)
			if query.Room != artifactID || query.Kind == "probe" {
				continue
			}
			if query.Owner != aID || strings.Contains(message.Subject, "."+cID+".") {
				t.Errorf("HTTP write asked %s with owner %s, want owner A (%s)", message.Subject, query.Owner, aID)
			}
			if message.Subject == ownerSubject && query.Sender == bID && query.Kind == roombus.QueryShare {
				asked++
			}
		}
		if asked == 0 {
			t.Errorf("the HTTP write of %s through B did not ask the owner A (%s)", marker, aID)
		}
		t.Logf("HTTP write of %s through B while C was stopped: elapsed=%s questions to owner A=%d", marker, elapsed, asked)
		markers = append(markers, marker)
	}

	stored := storedText(t, pair, artifactID)
	for _, marker := range markers {
		if count := strings.Count(stored, marker); count != 1 {
			t.Errorf("stored document contains %q %d times, want once: %s", marker, count, stored)
		}
	}
}
