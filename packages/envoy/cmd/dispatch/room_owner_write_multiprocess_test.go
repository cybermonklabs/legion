//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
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
	var fenced bool
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `select exists(select from pg_attribute where attrelid = 'doc_room_state'::regclass and attname = 'owner' and not attisdropped)`).Scan(&fenced); err != nil {
		t.Fatal(err)
	}
	if fenced {
		testwait.Until(t, "A to own the document before C opens it", func() (string, bool) {
			var owner string
			if err := pair.database.Pool.QueryRow(testwait.Context(t), `select coalesce(to_jsonb(state)->>'owner', '') from doc_room_state state where artifact_id = $1`, artifactID).Scan(&owner); err != nil {
				t.Fatal(err)
			}
			return owner, owner == aID
		})
	}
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

	rooms, err := envoybus.ConnectRooms(t.Name()+"/tap", []string{pair.nats}, func(string) (string, bool) { return "", false }, natscred.Credential{}, auth.SingleSigningKey(multiprocessSigningKey).Derive("dispatch document rooms v1"))
	if err != nil {
		t.Fatalf("connect the room bus tap: %v", err)
	}
	defer rooms.Close()
	testwait.Eventually(t, "the room bus tap to connect", rooms.Connected)
	type question struct {
		subject string
		Sender  string `json:"s"`
		Room    string `json:"r"`
		Owner   string `json:"o"`
		Kind    string `json:"k"`
	}
	var mu sync.Mutex
	var questions []question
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
			asked := question{subject: message.Subject}
			if err := json.Unmarshal(message.Data, &asked); err != nil {
				t.Errorf("decode the room question on %s: %v", message.Subject, err)
			}
			mu.Lock()
			questions = append(questions, asked)
			mu.Unlock()
		}
	}, nil)
	if err != nil {
		t.Fatalf("subscribe the room bus tap: %v", err)
	}
	defer subscription.Close()
	observer, err := pgx.Connect(testwait.Context(t), pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect the legacy query observer: %v", err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(testwait.Context(t), `listen dispatch_doc_query; listen dispatch_doc_answer; listen owner_write_barrier`); err != nil {
		t.Fatalf("listen for legacy questions and answers: %v", err)
	}
	takeQuestions := func() []question {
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
	ownerSubject, err := envoybus.RoomSubject(aID, "owner")
	if err != nil {
		t.Fatal(err)
	}

	c.signal(t, syscall.SIGSTOP)
	defer func() { _ = c.Cmd.Process.Signal(syscall.SIGCONT) }()
	waitFrozen(t, c, time.Second)
	takeQuestions()
	ctx := testwait.Context(t)
	for _, marker := range []string{"owner-write-first-marker", "owner-write-second-marker"} {
		body := fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, marker+"\n")
		written := make(chan error, 1)
		started := time.Now()
		go func() {
			answer, err := pair.b.trySend(http.MethodPost, editPath(artifactID), body, asUser(dispatchTestLogin))
			if err == nil && answer.status != http.StatusOK {
				err = fmt.Errorf("the write answered %s, want 200", answer)
			}
			_, notifyErr := pair.database.Pool.Exec(ctx, `select pg_notify('owner_write_barrier', '')`)
			written <- errors.Join(err, notifyErr)
		}()
		notification, err := observer.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("the HTTP write through B did not answer while non-owner C was stopped: %v", err)
		}
		if notification.Channel != "owner_write_barrier" {
			t.Fatalf("the HTTP write through B sent a legacy room message on %s: %s", notification.Channel, notification.Payload)
		}
		if err := testwait.Receive(t, "the HTTP write's result", written); err != nil {
			t.Fatalf("HTTP write through B while C is stopped: %v", err)
		}
		elapsed := time.Since(started)
		if elapsed >= 500*time.Millisecond {
			t.Errorf("HTTP write through B took %s while C was stopped, want less than the 500 ms room query wait", elapsed)
		}
		waitFrozen(t, c, time.Second)
		asked := 0
		for _, query := range takeQuestions() {
			if query.Room != artifactID || query.Kind == "probe" {
				continue
			}
			if query.Owner != aID || strings.Contains(query.subject, "."+cID+".") {
				t.Errorf("HTTP write asked %s with owner %s, want owner A (%s)", query.subject, query.Owner, aID)
			}
			if query.subject == ownerSubject && query.Sender == bID && query.Kind == "share" {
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
