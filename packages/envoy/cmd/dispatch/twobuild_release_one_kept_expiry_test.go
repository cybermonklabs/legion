package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func releaseOneAttemptOf(t *testing.T, database *store.Store, post, target string, attempt int) releaseOneAttempt {
	t.Helper()
	attempts := releaseOneAttempts(t, database, post)
	for _, one := range attempts {
		if one.Target == target && one.Attempt == attempt {
			return one
		}
	}
	t.Fatalf("%s has no attempt %d to %s: %+v", post, attempt, target, attempts)
	return releaseOneAttempt{}
}

func releaseOneAnsweredAttempt(t *testing.T, answer httpAnswer) int {
	t.Helper()
	var read struct {
		Attempt int `json:"attempt"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.Attempt == 0 {
		t.Fatalf("the Retry's answer names no attempt: %v: %s", err, answer)
	}
	return read.Attempt
}

type releaseOneKeptCopy struct {
	post     listenerwire.DispatchPost
	role     string
	attempt  int
	envelope string
	key      string
}

func awaitReleaseOneKeptCopy(t *testing.T, roll *releaseOneRoll, sender, kind, post, role string, attempt int) releaseOneKeptCopy {
	t.Helper()
	kept := func() []releaseOneSend {
		var kept []releaseOneSend
		for _, send := range roll.listener.sendsOf(post, sender) {
			if send.kept {
				kept = append(kept, send)
			}
		}
		return kept
	}
	testwait.Until(t, fmt.Sprintf("the %s build's publish of %s to role %s to be kept for its next holder", sender, post, role), func() ([]releaseOneSend, bool) {
		sends := kept()
		return sends, len(sends) > 0
	})
	envelope := testwait.Until(t, fmt.Sprintf("attempt %d of %s to role %s to read queued under its kept copy's envelope", attempt, post, role), func() (string, bool) {
		var envelope string
		releaseOneScan(t, roll.database, "read the envelope of attempt "+fmt.Sprint(attempt)+" of "+post, `
			select coalesce((select envelope_id from comment_deliveries
			                 where comment_id = $1::uuid and target = $2 and attempt = $3 and state = 'queued'), '')`,
			[]any{post, "role:" + role, attempt}, &envelope)
		return envelope, envelope != ""
	})
	sends := kept()
	return releaseOneKeptCopy{post: listenerwire.DispatchPost{Kind: kind, ID: post}, role: role, attempt: attempt, envelope: envelope, key: sends[len(sends)-1].key}
}

func endReleaseOneKeptCopy(t *testing.T, roll *releaseOneRoll, kept releaseOneKeptCopy, forwardUnconfirmed bool) uint64 {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "Kept for the role's next holder."},
		contracts.RoleTopicPrefix+kept.role, bus.PublishDedupePrefix+kept.key)
	item.EventID, item.SourceEventID = kept.envelope, bus.DispatchPostEventID(kept.post)
	sequence := storeReleaseOneOnStream(t, roll, bus.KeptRoleSubject(kept.role), bus.KeptMsgID(item.DedupeKey, kept.role), item)
	now := time.Now()
	return storeReleaseOneOnStream(t, roll, bus.KeptExpiredSubject(kept.role), bus.KeptExpiryMsgID(kept.role, sequence), bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: kept.role, Attempt: 1, DedupeKey: item.DedupeKey,
		Sequence: sequence, KeptAt: now.Add(-time.Hour).UnixMilli(), DroppedAt: now.UnixMilli(), ForwardUnconfirmed: forwardUnconfirmed,
	})
}

func storeReleaseOneOnStream(t *testing.T, roll *releaseOneRoll, subject, msgID string, value any) uint64 {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := roll.js.Publish(subject, data, natsgo.MsgId(msgID), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %s on %s: %v", msgID, subject, err)
	}
	return ack.Sequence
}

func releaseOneKeptExpiryCursor(t *testing.T, database *store.Store) uint64 {
	t.Helper()
	return uint64(releaseOneCount(t, database, "read the expiry notices' cursor",
		`select coalesce((select sequence from outbox_kept_expiry_cursor), 0)`))
}

func releaseOneKeptRecords(t *testing.T, database *store.Store, kept releaseOneKeptCopy) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the records of the end of "+kept.post.ID+"'s kept copy", `
		select post_kind from kept_delivery_expiries where envelope_id = $1 and role = $2 and post_id = $3::uuid order by post_kind`,
		kept.envelope, kept.role, kept.post.ID)
}

func releaseOneFailedReceipts(t *testing.T, database *store.Store, post, target string, attempt int) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the failed receipts of attempt "+fmt.Sprint(attempt)+" of "+post, `
		select coalesce(payload->>'error', '') from events
		where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'target' = $2
		  and (payload->>'attempt')::int = $3 and payload->>'state' = 'failed'
		order by id`, post, target, attempt)
}

func holdReleaseOneOwnerLock(t *testing.T, database *store.Store, issue string) (pid int, letGo func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	letGo = func() { _ = holder.Rollback(ctx) }
	t.Cleanup(letGo)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", issue, err)
	}
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend that holds the owner lock of %s: %v", issue, err)
	}
	return pid, letGo
}
