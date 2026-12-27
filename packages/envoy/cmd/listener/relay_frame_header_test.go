package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const relayFrameHandCounted = 12 + 17 + (20 + 20) + (19 + 32) + (19 + 20) + (19 + 30) + (13 + 4) + (20 + 19)

const relayFrameMost = 1<<64 - 1

var relayFrameLatest = time.Date(2026, 11, 26, 20, 1, 14, 748147695, time.UTC)

func longestRelayGapReason() bus.RelayGapReason {
	longest := bus.RelayGapRetention
	for reason := range bus.RelayGapReasonCount {
		if len(reason.Name()) > len(longest.Name()) {
			longest = reason
		}
	}
	return longest
}

func TestTheRelayFrameHeaderBoundIsTheRelaysLargestHeader(t *testing.T) {
	t.Parallel()
	longest := longestRelayGapReason()
	for reason := range bus.RelayGapReasonCount {
		if reason != bus.RelayGapRetention && reason.Name() == "" {
			t.Errorf("the gap reason %d has no name, so a frame marking its gap says it is the stream's retention gap", reason)
		}
	}
	if width := len(relayFrameLatest.Format(time.RFC3339Nano)); width != 30 {
		t.Fatalf("UNKNOWN: the stored time takes %d bytes, want the 30 of nanoseconds with no zero trimmed", width)
	}
	streamID := strings.Repeat("f", bus.StreamIDBytes)
	reasonLine := len(bus.RelayHeaderGapReason+": \r\n") + len(longest.Name())
	for _, subject := range []string{
		contracts.LegacyAgentSubject("ses_header_bound"),
		"notifications.dispatch.issue.ACME-1.comment",
		"notifications.github.cybermonklabs.legion.pull_request.opened",
	} {
		header := bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, relayFrameMost, streamID, relayFrameMost, relayFrameLatest, true, longest)})
		reserved := bus.RelayFrameHeaderBytes(subject)
		if want := relayFrameHandCounted + len(subject); reserved != want {
			t.Errorf("the listener reserves %d bytes for the relay's headers on %s, want %d, the protocol's headers counted by hand", reserved, subject, want)
		}
		if header != reserved {
			t.Errorf("the relay's largest header for %s takes %d bytes and the listener reserves %d: want them equal", subject, header, reserved)
		}
		for _, smaller := range []struct {
			name  string
			block natsgo.Header
			loses int
		}{
			{"a stream sequence of 1", bus.RelayFrameHeader(subject, 1, streamID, relayFrameMost, relayFrameLatest, true, longest), 19},
			{"a delivery count of 1", bus.RelayFrameHeader(subject, relayFrameMost, streamID, 1, relayFrameLatest, true, longest), 19},
			{"a stream identity of one byte", bus.RelayFrameHeader(subject, relayFrameMost, "f", relayFrameMost, relayFrameLatest, true, longest), bus.StreamIDBytes - 1},
			{"a stored time on the second", bus.RelayFrameHeader(subject, relayFrameMost, streamID, relayFrameMost, relayFrameLatest.Truncate(time.Second), true, longest), len(".748147695")},
			{"the stream's retention gap", bus.RelayFrameHeader(subject, relayFrameMost, streamID, relayFrameMost, relayFrameLatest, true, bus.RelayGapRetention), reasonLine},
			{"no gap", bus.RelayFrameHeader(subject, relayFrameMost, streamID, relayFrameMost, relayFrameLatest, false, longest), len(bus.RelayHeaderGap+": true\r\n") + reasonLine},
		} {
			if lost := header - bus.MessageBytes(&natsgo.Msg{Header: smaller.block}); lost != smaller.loses {
				t.Errorf("control: %s for %s takes %d bytes off the block, want %d: the row's largest value there is not what the relay writes", smaller.name, subject, lost, smaller.loses)
			}
		}
	}
}

func TestTheScopeSubjectFitsTheRelaysFrame(t *testing.T) {
	t.Parallel()
	const session, previous = "ses_scope_fits", "ses_scope_fits_previous"
	agent := contracts.LegacyAgentSubject(session)
	const scopeLine = len("Envoy-Scope-Subject: \r\n")
	streamID := strings.Repeat("f", bus.StreamIDBytes)
	for _, row := range []struct {
		name, stored, origin string
		shown, scope         string
	}{
		{"Dispatch's form", "notifications.dispatch.agent.ACME." + session, "", agent, "notifications.dispatch.agent.ACME." + session},
		{"the merge-state form", native.GithubMergeStatePrefix + session + ".acme.pub.1", "", agent, native.GithubMergeStatePrefix + session + ".acme.pub.1"},
		{"the broker's wake", native.BrokerWakePrefix + session, "", agent, native.BrokerWakePrefix + session},
		{"the listener's notice", native.NoticePrefix + "ACME." + session, "", agent, native.NoticePrefix + "ACME." + session},
		{"a hand-over copy whose origin is a predecessor's form", agent, native.NoticePrefix + "ACME." + previous, agent, native.NoticePrefix + "ACME." + previous},
		{"a hand-over copy whose origin is a predecessor's project agent subject", agent, contracts.AgentSubject("ACME", previous), agent, contracts.AgentSubject("ACME", previous)},
		{"a hand-over copy whose origin is a predecessor's no-project agent subject", agent, contracts.AgentSubject(contracts.NoProject, previous), agent, contracts.AgentSubject(contracts.NoProject, previous)},
		{"a drained role copy whose origin is a project agent subject", agent, contracts.AgentSubject("ACME", previous), agent, contracts.AgentSubject("ACME", previous)},
		{"a message on the session's agent subject", agent, "", agent, ""},
		{"a hand-over copy whose origin is a three-token agent subject", agent, contracts.LegacyAgentSubject(previous), agent, contracts.LegacyAgentSubject(previous)},
		{"a role forward whose origin role subject names a project", agent, contracts.RoleTopicPrefix + "ACME.reviewer", agent, contracts.RoleTopicPrefix + "ACME.reviewer"},
		{"a drained role copy whose origin is a project's kept lane", agent, bus.KeptRoleSubject("ACME.reviewer"), agent, bus.KeptRoleSubject("ACME.reviewer")},
		{"a role forward whose origin role subject names no project", agent, contracts.RoleTopicPrefix + "reviewer", agent, ""},
		{"a message on a project agent subject whose origin header is no listener's", contracts.AgentSubject("ACME", session), native.NoticePrefix + "ACME." + previous, contracts.AgentSubject("ACME", session), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := natsgo.Header{}
			if row.origin != "" {
				header.Set(native.HeaderOriginSubject, row.origin)
			}
			shown, scope := bus.RelayFrameSubjects(row.stored, bus.KeepOf(row.stored, header).Origin)
			if shown != row.shown || scope != row.scope {
				t.Fatalf("the relay shows the copy under %q with scope %q, want %q and %q", shown, scope, row.shown, row.scope)
			}
			want := relayFrameHandCounted + len(row.shown)
			if row.scope != "" {
				want += scopeLine + len(row.scope)
			}
			if got := bus.RelayFrameHeaderBytesOf(shown, scope); got != want {
				t.Errorf("the listener reserves %d bytes for the frame, want %d, its headers counted by hand", got, want)
			}
			written := bus.RelayFrameHeader(shown, relayFrameMost, streamID, relayFrameMost, relayFrameLatest, true, longestRelayGapReason())
			bus.MarkRelayScope(written, scope)
			if got := bus.MessageBytes(&natsgo.Msg{Header: written}); got != want {
				t.Errorf("the relay's largest header block for the frame takes %d bytes, want the %d the listener reserves", got, want)
			}
		})
	}
	for _, stored := range []string{agent, "notifications.dispatch.issue.ACME-1.comment", native.NoticePrefix + "ACME." + session} {
		shown, scope := bus.RelayFrameSubjects(stored, stored)
		if got, want := bus.RelayFrameHeaderBytes(stored), bus.RelayFrameHeaderBytesOf(shown, scope); got != want {
			t.Errorf("the bound of a frame stored on %s with no origin is %d bytes, want the %d its shown and scope subjects take", stored, got, want)
		}
	}
}

// TestTheRelayNamesEachOriginItJudgesACopyBy holds the scope subjects to every kind of subject a
// listener's forward or keep can name as a message's origin: the relay names the origin to the edge
// socket exactly where the copy is judged by a project or a session that the origin names, the
// socket reads it back, and the room the listener leaves for it is what it takes.
func TestTheRelayNamesEachOriginItJudgesACopyBy(t *testing.T) {
	t.Parallel()
	const session, previous = "ses_scope_set", "ses_scope_set_previous"
	agent := contracts.LegacyAgentSubject(session)
	origins := []string{
		contracts.LegacyAgentSubject(previous), contracts.AgentSubject(contracts.NoProject, previous), contracts.AgentSubject("ACME", previous),
		"notifications.dispatch.agent.ACME." + previous, "notifications.dispatch.agent._." + previous,
		native.GithubMergeStatePrefix + previous + ".acme.pub.1", native.BrokerWakePrefix + previous, native.NoticePrefix + "ACME." + previous,
	}
	for _, role := range []string{"reviewer", "ACME.reviewer", "legion-acme-acme-5-tester", "_.legion-acme-acme-5-tester", "PUB.legion-acme-acme-5-tester", "ACME." + strings.Repeat("r", 200)} {
		origins = append(origins, contracts.RoleTopicPrefix+role, bus.KeptRoleSubject(role), bus.KeptRoleForSubject(2*time.Hour, role))
	}
	named := 0
	for _, origin := range origins {
		judged := len(contracts.SubjectProjects(origin)) > 0 || sessionNamedBy(origin) != ""
		shown, scope := bus.RelayFrameSubjects(agent, origin)
		want := ""
		if judged {
			want = origin
			named++
		}
		if shown != agent || scope != want {
			t.Errorf("a copy whose origin is %s is shown under %s with scope %q, want %s and %q", origin, shown, scope, agent, want)
			continue
		}
		if stored, read, writes := bus.RelayFrameCopy(shown, scope); judged && (!writes || stored != agent || read != origin) {
			t.Errorf("the socket reads scope %s back as a copy on %q of origin %q (%t), want %s and that origin", scope, stored, read, writes, agent)
		}
		written := bus.RelayFrameHeader(shown, relayFrameMost, strings.Repeat("f", bus.StreamIDBytes), relayFrameMost, relayFrameLatest, true, longestRelayGapReason())
		bus.MarkRelayScope(written, scope)
		if got, room := bus.MessageBytes(&natsgo.Msg{Header: written}), bus.RelayFrameHeaderBytesOf(shown, scope); got != room {
			t.Errorf("the largest header of a frame with scope %q takes %d bytes, and the listener leaves %d", scope, got, room)
		}
	}
	if named == 0 || named == len(origins) {
		t.Fatalf("UNKNOWN: %d of %d origins are named: the table holds only one kind", named, len(origins))
	}
}
