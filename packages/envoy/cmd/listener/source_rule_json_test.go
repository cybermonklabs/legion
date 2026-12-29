package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestSourceRuleRefusesNonStringSources(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	const sid = "ses_source_types"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	rig.register(t, sid, nil)
	subject := "notifications.agent.PP." + sid
	for _, value := range []string{`["dispatch"]`, `42`, `null`} {
		item := listenerTestEnvelope(subject, "typed-source-"+id.New())
		data := strings.Replace(string(marshalListenerEnvelope(t, item)), `"source":"agent"`, `"source":`+value, 1)
		if _, err := rig.harness.client.JS().Publish(subject, []byte(data), natsgo.Context(sourceRuleContext(t))); err != nil {
			t.Fatal(err)
		}
	}
	sourceRuleMarker(t, rig, standIn, sid)
	requireSourceRuleCount(t, rig.harness, "forged_source", "other", 3)
}

func TestSourceRuleRefusesASourceHiddenAfterAnAgentKey(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	const sid = "ses_source_duplicate"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	rig.register(t, sid, nil)
	subject := "notifications.agent.PP." + sid
	item := listenerTestEnvelope(subject, "duplicate-source-"+id.New())
	data := strings.TrimSuffix(string(marshalListenerEnvelope(t, item)), "}") + `,"source":"dispatch"}`
	if _, err := rig.harness.client.JS().Publish(subject, []byte(data), natsgo.Context(sourceRuleContext(t))); err != nil {
		t.Fatal(err)
	}
	sourceRuleMarker(t, rig, standIn, sid)
	requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 1)
}

func TestSourceRuleMissingHeaderReportsTheCopyAndItsDestination(t *testing.T) {
	t.Parallel()
	rig := sourceRuleRig(t, true)
	const sid, role = "ses_missing_source_role", "PP.source-missing"
	standIn := startSessionStandIn(t, rig.url, sid, answerDone)
	rig.register(t, sid, nil)
	for _, source := range []string{"dispatch", "human", "other"} {
		item := listenerTestEnvelope("notifications.role."+role, "missing-log-"+id.New())
		item.Source = source
		sourceRuleStore(t, rig.harness.client, contracts.LegacyAgentSubject(sid), item, "")
		sourceRuleMarker(t, rig, standIn, sid)
		requireSourceRuleLog(t, rig.harness, "ERROR", sid, item.EventID, contracts.LegacyAgentSubject(sid))
		var found bool
		for _, line := range strings.Split(rig.harness.logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "ERROR" && record["event_id"] == item.EventID {
				if record["role"] != role {
					t.Error("missing-header ERROR does not name the role the copy was for")
				}
				if source != "dispatch" && !strings.Contains(line, "no publisher row") {
					t.Errorf("missing-header line does not explain rowless sources: %s", line)
				}
				found = true
			}
		}
		if !found {
			t.Error("missing-header ERROR is absent")
		}
	}
}

func TestSourceRuleMalformedBodiesKeepTheirExistingOutcomes(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"relay", "core", "durable", "takeover", "handover", "drain"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			type result struct {
				action          frameAction
				handled         bool
				kept, successor int
			}
			var outcomes [2][]result
			for index, on := range []bool{false, true} {
				_, url := testnats.Start(t)
				harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, url, on))
				const sid, role = "ses_source_malformed", "source-malformed"
				cfg := harness.config
				cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
				for _, row := range []struct {
					name            string
					change          func([]byte) []byte
					object, scanned bool
				}{
					{"bom", func(data []byte) []byte { return append([]byte{0xef, 0xbb, 0xbf}, data...) }, true, true},
					{"trailing", func(data []byte) []byte { return append(data, []byte(" trailing")...) }, false, false},
					{"bad-key-escape", func(data []byte) []byte { return []byte(strings.TrimSuffix(string(data), "}") + `,"bad\q":1}`) }, false, false},
					{"array", func(data []byte) []byte { return append(append([]byte{'['}, data...), ']') }, false, false},
				} {
					item := listenerTestEnvelope("notifications.role."+role, "malformed-"+id.New())
					data := row.change(marshalListenerEnvelope(t, item))
					var object map[string]any
					if got := json.Unmarshal(roleframe.TrimBOM(data), &object) == nil && object != nil; got != row.object {
						t.Fatal("JSON.parse object oracle disagrees with the row")
					}
					if err := roleframe.EachTopLevelField(roleframe.TrimBOM(data), func([]byte, []byte) {}); (err == nil) != row.scanned {
						t.Fatalf("scanner for %s: %v", row.name, err)
					}
					if !row.object && json.Valid(roleframe.TrimBOM(data)) {
						if on {
							subject := contracts.LegacyAgentSubject(sid)
							if path == "core" {
								subject = item.Topic
							}
							if path == "drain" {
								subject = bus.KeptRoleSubject(role)
							}
							judged := judgeSource(cfg, subject, nil, data)
							if judged.reason != "forged_source" || judged.source != "other" {
								t.Errorf("%s: parseable non-object judgment %+v, want forged_source/other", row.name, judged)
							}
						}
						continue
					}
					out := result{}
					switch path {
					case "relay":
						relays := &sessionRelays{cfg: cfg, logger: cfg.logger}
						verdict, taken := relays.judgeFrame(sourceRuleContext(t), sid, bus.Stream, bus.SessionMessage{Subject: contracts.LegacyAgentSubject(sid), Data: data, StoredAt: time.Now(), SessionAcker: &countingAcker{}}, framePasses(), nil)
						out.action, out.handled = verdict.action, taken.handled
					case "core":
						coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: data})
					case "durable":
						jetStreamDeliveryHandler(cfg)(&natsgo.Msg{Subject: contracts.LegacyAgentSubject(sid), Data: data})
					case "drain", "takeover", "handover":
						subject := contracts.LegacyAgentSubject(sid)
						if path == "drain" {
							subject = bus.KeptRoleSubject(role)
						}
						if _, err := harness.client.JS().Publish(subject, data, natsgo.Context(sourceRuleContext(t))); err != nil {
							t.Fatal(err)
						}
						if path == "drain" {
							if err := drainKeptRole(sourceRuleContext(t), cfg, role, time.Now); err != nil {
								t.Fatal(err)
							}
						} else {
							rig := &sizedRig{harness: harness, cfg: cfg, writer: harness.client}
							sourceRulePass(t, rig, path == "handover", role, sid, "ses_source_malformed_successor")
						}
					}
					harness.config.roleForwards.settled(t)
					out.kept = len(callerKeyStored(t, harness.client, bus.KeptRoleSubject(role)))
					out.successor = len(callerKeyStored(t, harness.client, contracts.LegacyAgentSubject("ses_source_malformed_successor")))
					outcomes[index] = append(outcomes[index], out)
					if !row.object && out.handled {
						t.Errorf("non-object %s caused a relay copy", row.name)
					}
					if out.successor != 0 {
						t.Errorf("%s caused %d successor forwards", row.name, out.successor)
					}
				}
			}
			for i, off := range outcomes[0] {
				if on := outcomes[1][i]; off != on {
					t.Errorf("body %d: rule off %+v, on %+v", i, off, on)
				}
			}
		})
	}
}
