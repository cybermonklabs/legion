//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnHTTPWriteWaitsOnNoProcessButTheOwner(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	options := dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour}
	pair.a = startTaggedRole(t, pair.database, "owner-write-a", "api,rooms", options)
	pair.b = startTaggedRole(t, pair.database, "owner-write-b", "api", options)
	c := startTaggedRole(t, pair.database, "owner-write-c", "rooms", options)
	for _, process := range []*dispatchProcess{pair.a, pair.b, c} {
		process.waitHealthy(t)
	}
	project := uniqueProjectKey(t, "OWNR")
	pair.b.createProject(t, project, "HTTP write with a stopped room")
	_, artifactID := pair.b.createIssueIn(t, project, "Only the owner answers", "Initial paragraph.")
	waitForSettlementOwed(t, pair.database, artifactID, false)
	pair.a.openEditorAs(t, dispatchTestLogin, artifactID, "Initial paragraph.\n")
	aID, cID := roleProcessID(t, pair.a), roleProcessID(t, c)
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
	c.openEditorAs(t, "bob", artifactID, "Initial paragraph.\n")
	pair.b.documentText(t, artifactID)

	rooms, err := envoybus.ConnectRooms(t.Name()+"/tap", []string{pair.nats}, func(string) (string, bool) { return "", false }, auth.SingleSigningKey(multiprocessSigningKey).Derive("dispatch document rooms v1"))
	if err != nil {
		t.Fatalf("connect the room bus tap: %v", err)
	}
	defer rooms.Close()
	testwait.Eventually(t, "the room bus tap to connect", rooms.Connected)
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
	observer, err := pgx.Connect(testwait.Context(t), pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect the legacy query observer: %v", err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(testwait.Context(t), `listen dispatch_doc_query; listen dispatch_doc_answer; listen owner_write_barrier`); err != nil {
		t.Fatalf("listen for legacy questions and answers: %v", err)
	}

	c.signal(t, syscall.SIGSTOP)
	defer func() { _ = c.Cmd.Process.Signal(syscall.SIGCONT) }()
	waitFrozen(t, c, time.Second)
	const queryWait = 500 * time.Millisecond
	markers := []string{"owner-write-first-marker", "owner-write-second-marker"}
	for _, marker := range markers {
		body := fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, marker+"\n")
		started := time.Now()
		answer := pair.b.send(t, http.MethodPost, editPath(artifactID), body, asUser(dispatchTestLogin))
		elapsed := time.Since(started)
		if answer.status != http.StatusOK {
			t.Fatalf("HTTP write through B while C is stopped: %v, want 200", answer)
		}
		if elapsed >= queryWait {
			t.Fatalf("HTTP write through B took %v while non-owner C was stopped, want less than %v", elapsed, queryWait)
		}
	}
	if _, err := pair.database.Pool.Exec(testwait.Context(t), `select pg_notify('owner_write_barrier', '')`); err != nil {
		t.Fatal(err)
	}
	for {
		notification, err := observer.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if notification.Channel == "owner_write_barrier" {
			break
		}
		t.Errorf("HTTP writes sent a legacy room message on %s: %s", notification.Channel, notification.Payload)
	}
	if err := rooms.Publish(barrierSubject, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the tap to receive every preceding query", barrier)
	mu.Lock()
	observed := append([]envoybus.RoomMessage(nil), questions...)
	mu.Unlock()
	for _, message := range observed {
		var query struct {
			Room  string `json:"r"`
			Owner string `json:"o"`
			Kind  string `json:"k"`
		}
		if err := json.Unmarshal(message.Data, &query); err != nil {
			t.Fatal(err)
		}
		if query.Room != artifactID || query.Kind == "probe" {
			continue
		}
		if query.Owner != aID || strings.Contains(message.Subject, "."+cID+".") {
			t.Errorf("HTTP write asked %s with owner %s, want owner A (%s)", message.Subject, query.Owner, aID)
		}
	}
	stored := pair.b.documentText(t, artifactID)
	for _, marker := range markers {
		if count := strings.Count(stored, marker); count != 1 {
			t.Errorf("stored document contains %q %d times, want once: %s", marker, count, stored)
		}
	}
}
