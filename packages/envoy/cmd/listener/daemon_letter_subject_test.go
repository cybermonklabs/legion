package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
)

// TestOnlyALetterToTheSendersAgentSubjectIsGated holds the kept lane's gate of a dead letter, which
// guards every letter but a daemon's, to the letters that go to the sender's agent subject: a daemon's
// letter goes to its reports subject for every project, because that subject is shorter than its
// agent subject after JSON escaping, so it never falls back to the agent subject ungated.
func TestOnlyALetterToTheSendersAgentSubjectIsGated(t *testing.T) {
	t.Parallel()
	const role = "daemon-letter"
	for _, row := range []struct {
		name, sender     string
		receipts, daemon bool
	}{
		{name: "a daemon", sender: daemonSession, receipts: true, daemon: true},
		{name: "a daemon whose project JSON escapes", sender: ciphertoken.LegionDaemonSessionPrefix + "a<b>&\"c\\\u2028\u2029\x01", receipts: true, daemon: true},
		{name: "a daemon whose project is not UTF-8", sender: ciphertoken.LegionDaemonSessionPrefix + "p\xff\xe2\x80", receipts: true, daemon: true},
		{name: "a daemon with a long project", sender: ciphertoken.LegionDaemonSessionPrefix + strings.Repeat("P", 400), receipts: true, daemon: true},
		{name: "a daemon that asks for no receipts", sender: daemonSession},
		{name: "a session", sender: "ses_daemon_letter", receipts: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerCopy(role, row.sender, "the message")
			stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), MsgID: bus.KeptMsgID(item.DedupeKey, role),
				Keep: bus.Keep{Origin: contracts.RoleTopicPrefix + role, Receipts: row.receipts}}
			stored.Data = marshalListenerEnvelope(t, item)
			letter, _ := keptRoleDeadLetter(role, stored, item, stored.Time.Add(time.Hour+time.Minute), rolenotice.Drop{Reason: rolenotice.Expired})
			_, daemon := daemonReports(item, stored.Keep)
			if daemon != row.daemon {
				t.Fatalf("the sender %q is judged a daemon that asks for reports: %t, want %t", row.sender, daemon, row.daemon)
			}
			toAgent := letter.Topic == contracts.LegacyAgentSubject(row.sender)
			if toAgent == daemon {
				t.Errorf("the letter of %q goes to %q, and its gate is %t: the gate must guard a letter exactly when it goes to the sender's agent subject",
					row.sender, letter.Topic, !daemon)
			}
			if project, _ := strings.CutPrefix(row.sender, ciphertoken.LegionDaemonSessionPrefix); daemon && letter.Topic != bus.LegionReportSubject(project) {
				t.Errorf("the daemon %q's letter goes to %q, want its reports subject %q", row.sender, letter.Topic, bus.LegionReportSubject(project))
			}
		})
	}
}
