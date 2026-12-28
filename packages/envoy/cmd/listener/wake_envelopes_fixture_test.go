package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateWakeEnvelopes = flag.Bool("update-wake-envelopes", false,
	"rewrite packages/contracts/fixtures/legion-wake-envelopes.json from the copies TestTheWakeEnvelopesFixtureIsWhatTheListenerStores stores")

const wakeEnvelopesFixture = "../../../contracts/fixtures/legion-wake-envelopes.json"

type wakeEnvelopesRecord struct {
	About string              `json:"about"`
	Wakes []wakeEnvelopesCase `json:"wakes"`
}

type wakeEnvelopesCase struct {
	Kind   string             `json:"kind"`
	Lane   string             `json:"lane"`
	Copies []wakeEnvelopeCopy `json:"copies"`
}

type wakeEnvelopeCopy struct {
	Subject  string          `json:"subject"`
	MsgID    string          `json:"msg_id"`
	Envelope json.RawMessage `json:"envelope"`
}

func TestTheWakeEnvelopesFixtureIsWhatTheListenerStores(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	at := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	private := &legionHandoff{}
	routePrivateWakes(t, private, "ACME")
	computed := wakeEnvelopesRecord{
		About: "The copies of each project wake kind envoy-listener stores: on notifications.legion.wake and the public project lane, and, for a project ENVOY_PRIVATE_WAKE_PROJECTS names (ACME here), on its private lane alone, " +
			"as packages/envoy/cmd/listener's TestTheWakeEnvelopesFixtureIsWhatTheListenerStores stores them; -update-wake-envelopes rewrites this file. " +
			"Each report's trace id and time are the test's.",
	}
	for _, lane := range []string{"public", "private"} {
		role := "legion-acme-acme-1-reviewer"
		agent, follower := "ses_fixture_agent_"+lane, "ses_fixture_follower_"+lane
		if lane == "private" {
			role = "legion-acme-acme-2-reviewer"
		}
		const topic = "notifications.team.fixture"
		for _, wake := range []struct {
			report  wakeReport
			key     string
			project wakeProject
		}{
			{wakeReport{Kind: wakeKindRole, Role: role, At: at.UnixMilli(), Kept: true}, sweptRoleWakeID(role, at), roleWakeProject(role)},
			{wakeReport{Kind: wakeKindAgent, Session: agent, At: at.UnixMilli()}, agentWakeID(agent, messageKeyOf("fixture-message")), projectWake("acme")},
			{wakeReport{Kind: wakeKindFollowed, Session: follower, Topic: topic, At: at.UnixMilli()}, followedWakeID(follower, topic, at), projectWake("acme")},
		} {
			store := wakeStore{}
			if lane == "private" {
				store = private.wakeStore()
			}
			item, ok := wakeReportEnvelope(logging.New("test"), wake.report, keyedEventID(wake.key), wake.key)
			if !ok {
				t.Fatalf("build the %s report", wake.report.Kind)
			}
			item.TraceID = "legion-wake-envelopes-fixture"
			var subjects []string
			if _, err := storeWakeCopies(testwait.Context(t), clock.Real(), client, &item, store.route(wake.project), wake.report, &subjects, time.Time{}); err != nil {
				t.Fatalf("store the %s report's copies: %v", wake.report.Kind, err)
			}
			stored := wakeEnvelopesCase{Kind: wake.report.Kind, Lane: lane}
			for _, copy := range storedWakeReports(t, client) {
				if copy.item.DedupeKey == wake.key {
					stored.Copies = append(stored.Copies, wakeEnvelopeCopy{Subject: copy.subject, MsgID: copy.msgID, Envelope: copy.data})
				}
			}
			want := map[string]int{"public": 2, "private": 1}[lane]
			if len(stored.Copies) != want || lane == "private" && stored.Copies[0].Subject != owedPrivateLane {
				t.Fatalf("the %s report on the %s lane stored %+v, want %d copies, a private one on %s alone", wake.report.Kind, lane, stored.Copies, want, owedPrivateLane)
			}
			computed.Wakes = append(computed.Wakes, stored)
		}
	}
	out, err := json.MarshalIndent(computed, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	out = append(out, '\n')
	if *updateWakeEnvelopes {
		if err := os.WriteFile(wakeEnvelopesFixture, out, 0o644); err != nil {
			t.Fatalf("write %s: %v", wakeEnvelopesFixture, err)
		}
		return
	}
	recorded, err := os.ReadFile(wakeEnvelopesFixture)
	if err != nil {
		t.Fatalf("read %s (-update-wake-envelopes writes it): %v", wakeEnvelopesFixture, err)
	}
	if !bytes.Equal(recorded, out) {
		t.Fatalf("%s is not what the listener stores now (-update-wake-envelopes rewrites it):\nstored now:\n%s", wakeEnvelopesFixture, out)
	}
}
