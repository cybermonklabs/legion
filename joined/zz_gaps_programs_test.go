package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func (s sender) zzSend(t *testing.T, item contracts.Envelope) (native.RoleSendAnswer, bool) {
	role, err := contracts.RoleClaimOf(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	require.NoError(t, err)
	envelope, err := json.Marshal(item)
	require.NoError(t, err)
	body, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: role.Role, Project: role.Project, Projects: []string{role.Project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &s.scope},
	})
	require.NoError(t, err)
	reply := s.replies + "." + id.New()
	answers, err := s.conn.SubscribeSync(reply)
	require.NoError(t, err)
	defer func() { _ = answers.Unsubscribe() }()
	require.NoError(t, s.conn.PublishMsg(&nats.Msg{Subject: s.subject, Reply: reply, Data: body}))
	message, err := answers.NextMsg(5 * time.Second)
	if err != nil || len(message.Data) == 0 {
		return native.RoleSendAnswer{}, false
	}
	answer, err := native.DecodeRoleSendAnswer(message.Data)
	require.NoError(t, err, "%s", message.Data)
	return answer, true
}

func (s *session) zzReceipt(t *testing.T, role string, epoch uint64, c native.RoleMailCopy) string {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	require.NoError(t, err)
	question, err := native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{
		HeldRole: native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: epoch}, Copy: c.Copy, Seq: c.Seq,
	})
	require.NoError(t, err)
	data, err := s.call(t, native.RoleCallVerbReceipt, question)
	require.NoError(t, err)
	answer, err := native.DecodeRoleEndAnswer(data)
	require.NoError(t, err, "%s", data)
	return answer.Result
}

func TestZZAProcessIsKilledAndThePassPushesAgain(t *testing.T) {
	p, holder := startSides(t)
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	role := p.role(openProject)
	epoch := p.takes(t, holder, role)

	written := func() uint64 {
		info, err := p.stream.StreamInfo("KV_" + bus.RoleLeasesBucket)
		require.NoError(t, err)
		return info.State.LastSeq
	}
	before, record := written(), p.written(t, bus.RoleLeasesBucket, role)
	require.NotZero(t, record)
	for range 20 {
		status, body := p.heartbeat(t, holder)
		require.Equal(t, http.StatusOK, status, "%s", body)
		_, err := presence.Write(testwait.Context(t), p.admin, holder.identity, native.Presence{
			SessionID: holder.identity, ClientInstanceID: "process-1", Plugin: "scene", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
		})
		require.NoError(t, err)
	}
	t.Logf("20 heartbeats of each kind: the last write to the leases was %d and is %d", before, written())
	require.Equal(t, before, written(), "a heartbeat wrote to the leases")
	require.Equal(t, record, p.written(t, bus.RoleLeasesBucket, role))
	p.requireHolder(t, role, holder, epoch)
	native1, err := holder.tryClaim(t, role)
	require.NoError(t, err)
	require.Equal(t, native.RoleClaimResultHeld, native1.Result)
	epoch = native1.HolderEpoch
	t.Logf("after a claim of another process of the holder the last write is %d", written())
	require.Greater(t, written(), before, "a claim writes, so the count sees a write")

	contextID, err := holder.scope.ContextID(holder.identity)
	require.NoError(t, err)
	live, err := native.SessionLiveSubject(holder.identity, contextID)
	require.NoError(t, err)
	pushes, err := p.admin.SubscribeSync(live)
	require.NoError(t, err)
	require.NoError(t, p.admin.FlushWithContext(testnats.Context(t)))
	missed := messageOf(p.open)(t, role)
	answer, ok := p.open.zzSend(t, missed)
	require.True(t, ok)
	require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%+v", answer)
	sent := time.Now()
	_, err = pushes.NextMsg(10 * time.Second)
	require.NoError(t, err, "the push at the send")
	_, err = pushes.NextMsg(2 * time.Minute)
	require.NoError(t, err, "a second push within two minutes")
	t.Logf("the holder passed over the first push; the next one came %s after the send", time.Since(sent).Round(100*time.Millisecond))
	require.LessOrEqual(t, time.Since(sent), 2*time.Minute)
	page, err := holder.tryRead(t, role, epoch)
	require.NoError(t, err)
	require.Len(t, page.Copies, 1)
	require.Contains(t, page.Copies[0].Body, missed.PayloadSummary)
	require.Equal(t, native.RoleEndResultDone, holder.zzReceipt(t, role, epoch, page.Copies[0]))
	for {
		if _, err := pushes.NextMsg(time.Second); err != nil {
			break
		}
	}
	if _, err := pushes.NextMsg(75 * time.Second); err == nil {
		t.Error("a push came although the message has its receipt")
	}

	first := p.service
	p.startRoleService(t, p.tokenFile(t, roleServiceAccount, hubAudience, ""))
	const messages, atOnce = 200, 4
	items := make([]contracts.Envelope, messages)
	for i := range items {
		items[i] = messageOf(p.open)(t, role)
	}
	var accepted, repeats atomic.Int64
	var senders sync.WaitGroup
	kill := sync.OnceFunc(func() {
		require.NoError(t, first.Cmd.Process.Kill())
		<-first.Exited
		t.Logf("one process of the role service was killed after %d messages: %s", accepted.Load(), first.Cmd.ProcessState)
	})
	for from := range atOnce {
		senders.Go(func() {
			for i := from; i < messages; i += atOnce {
				for {
					got, ok := p.open.zzSend(t, items[i])
					if ok && (got.Outcome == native.RoleSendOutcomeDelivered || got.Outcome == native.RoleSendOutcomeStored) {
						break
					}
					if ok && got.Outcome == native.RoleSendOutcomeRefused {
						t.Errorf("message %d is refused: %+v", i, got)
						break
					}
					if repeats.Add(1) > 2000 {
						t.Errorf("message %d is not taken: %+v", i, got)
						return
					}
				}
				if accepted.Add(1) == messages/2 {
					go kill()
				}
			}
		})
	}
	senders.Wait()
	kill()
	t.Logf("%d messages were accepted, %d sends were repeated", accepted.Load(), repeats.Load())
	again, err := holder.tryClaim(t, role)
	require.NoError(t, err)
	require.Equal(t, native.RoleClaimResultHeld, again.Result)
	require.Equal(t, epoch, again.HolderEpoch, "the epoch after the death of a process")
	heard, last := map[string]int{}, uint64(0)
	for {
		page, err := holder.tryRead(t, role, epoch)
		require.NoError(t, err)
		require.Equal(t, native.RoleCatchupResultPage, page.Result, "%+v", page)
		if len(page.Copies) == 0 {
			break
		}
		for _, c := range page.Copies {
			require.Greater(t, c.Seq, last, "the stored order")
			last = c.Seq
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal([]byte(c.Body), &item))
			heard[item.PayloadSummary]++
			require.Equal(t, native.RoleEndResultDone, holder.zzReceipt(t, role, epoch, c))
		}
	}
	twice := 0
	for i, item := range items {
		if n := heard[item.PayloadSummary]; n == 0 {
			t.Errorf("message %d was accepted and never read", i)
		} else if n > 1 {
			twice++
		}
	}
	t.Log(fmt.Sprintf("the holder read %d messages in stored order, %d of them twice", len(heard), twice))
}
