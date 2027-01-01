package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAListenersRenderedGrantStoresAndReadsItsNotice(t *testing.T) {
	t.Parallel()
	for _, gateOn := range []bool{true, false} {
		t.Run(noticeGateName(gateOn), func(t *testing.T) {
			t.Parallel()
			grant := natsgrant.Listener("notice-writer", storeWords)
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}})
			var adminOptions, writerOptions, rigOptions []bus.ConnectOption
			if gateOn {
				provisionOriginSizeNoticeStream(t, server.AdminURL)
				adminOptions, writerOptions, rigOptions = originSizeGateOnOptions(), originSizeAdmissionOptions(), originSizeGateOnOptions()
			}
			admin := relayRigClient(t, server.AdminURL, adminOptions...)
			addStreamSubject(t, admin.JS(), native.NoticePrefix+">")
			writer, err := bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{bus.WithName("notice-writer"), bus.WithCredential(testnats.SeedOption(t, seed), nil)}, writerOptions...)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(writer.Close)
			rig := newHourRigOn(t, server.AdminURL, rigOptions...)
			cfg := rig.listeners[0].cfg
			cfg.client, cfg.publishDeadLetter = writer, writer.PublishOwnNotice
			if gateOn {
				enableOriginSizeNoticeAdmission(t, &cfg, admin)
			}
			item := listenerCopy("notice-grant", "ses_notice_grant", "the message")
			ended := endedOriginCopy{path: originCopyLane, role: "notice-grant", origin: item.Topic, item: item, refusal: errors.New("too large")}
			if err := ended.end(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			lane := "notifications.envoy.notice._." + item.SourceSession
			if !gateOn {
				requireGateOffNoticeRefused(t, admin, rig.listeners[0].harness.logs.String(), item, lane, contracts.LegacyAgentSubject(item.SourceSession))
				return
			}
			stored, err := writer.LastStoredMessage(testwait.Context(t), lane)
			if err != nil {
				t.Fatal(err)
			}
			if letter := requireNoticeIdentity(t, stored); letter.SourceEventID != item.EventID {
				t.Fatalf("writer stored the wrong letter: %+v", letter)
			}
			requirePermittedNotice(t, stored)
			if first, err := writer.NextStoredMessage(testwait.Context(t), lane, 0); err != nil || first.Sequence != stored.Sequence {
				t.Fatalf("the lane's first notice is %+v, %v; want only the one at %d", first, err, stored.Sequence)
			}
		})
	}
}

func TestAnEdgeSenderGetsTheLetterOfAPublicRoleOutsideItsToken(t *testing.T) {
	t.Parallel()
	srv := startLaneServer(t)
	rig := newNoticeIsolationRig(t, srv.admin, 1<<20, false)
	const sender, role = "ses_edge_notice_sender", "OTHER.reviewer"
	client := rig.open(t, sender, "PRIV")
	rig.register(t, sender)
	cfg := rig.owner.harness.config
	item := listenerCopy(role, sender, "a message to the public role")
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := readKeptRoleAt(t.Context(), cfg.client, role, kept.sequence)
	if err != nil {
		t.Fatal(err)
	}
	var sent contracts.Envelope
	publish := cfg.publishDeadLetter
	cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, msgID string) error {
		sent = notice
		if subject != "notifications.envoy.notice._."+sender {
			t.Errorf("letter is stored under %s, want the session's no-project notice lane", subject)
		}
		return publish(ctx, subject, notice, msgID)
	}
	if err := walkNoticeRole(t, cfg, role, func() time.Time { return stored.Time.Add(2 * time.Hour) }); err != nil {
		t.Fatal(err)
	}
	frame := client.next(listenerWaitBound(t))
	var got contracts.Envelope
	if frame.Op != "msg" || json.Unmarshal(frame.data(t), &got) != nil || got.EventID != sent.EventID || got.SourceEventID != item.EventID {
		t.Fatalf("edge sender received %.500s, want its letter %s", frame.raw, sent.EventID)
	}
	client.pub(frame.Reply, bus.RelayReplyDone)
	rig.requireMarkerNext(t, client, sender)
	if _, err := cfg.client.LastStoredMessage(t.Context(), "notifications.envoy.notice.OTHER."+sender); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("letter also stored under the role project: %v", err)
	}
}
