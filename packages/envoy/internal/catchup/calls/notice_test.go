package calls

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	refuser      = "ses_refuser"
	refusedTopic = "notifications.dispatch.issue.ALPHA-7.comment"
)

func sentBy(sender string) string { return envelopeOn(refusedTopic, sender) }

func TestANoticeSaysNoMoreThanTheSenderKnows(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_798_387_300_000)
	sent := publicationOf("ALPHA", refusedTopic, []byte(sentBy("ses_sender")))
	withoutReason := noticeOf(ownWrite, sent, native.DeadLetterReason{Kind: "later_word"}, now)
	for _, row := range []struct {
		name   string
		reason native.DeadLetterReason
		known  bool
	}{
		{"newer format", native.DeadLetterReason{Kind: native.RefuseKindNewerFormat}, true},
		{"unreadable", native.DeadLetterReason{Kind: native.RefuseKindUnreadable}, true},
		{"refused input", native.DeadLetterReason{Kind: native.AgentInputRefused, Case: "later_case"}, true},
		{"refused by the host", native.DeadLetterReason{Kind: native.RefuseKindHostRefused}, true},
		{"a later word", native.DeadLetterReason{Kind: "later_word"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			notice := noticeOf(ownWrite, sent, row.reason, now)
			require.Equal(t, ownWrite, notice.EventID)
			require.Equal(t, "envoy", notice.Source)
			require.Equal(t, "event-1", notice.SourceEventID)
			require.Equal(t, "notifications.agent.ses_sender", notice.Topic)
			require.Equal(t, now.UnixMilli(), notice.IssuedAt)
			require.Nil(t, notice.Sender, "a refusal of the notice itself has nobody to tell")
			require.Contains(t, notice.Payload, "event-1")
			require.Contains(t, notice.Payload, refusedTopic)
			require.Equal(t, row.known, notice.Payload != withoutReason.Payload)

			body, err := json.Marshal(notice)
			require.NoError(t, err)
			_, err = native.ReadEnvelope(body)
			require.NoError(t, err)
			for _, word := range []string{refuser, "secret", "later_word", "later_case"} {
				require.NotContains(t, string(body), word)
			}
		})
	}
}

func TestOnlyASessionOfThisPathIsTold(t *testing.T) {
	t.Parallel()
	caller := Caller{Session: refuser, ContextID: rightsHash}
	reason := native.DeadLetterReason{Kind: native.RefuseKindUnreadable}
	entryOf := func(session string) copies.Entry {
		subject, err := native.SessionMailboxSubject(session, strings.Repeat("d", 64))
		require.NoError(t, err)
		return copies.Entry{Seq: 7, Session: session, Subject: subject}
	}
	for _, row := range []struct {
		name, mailbox, project, envelope string
		form                             string
		told                             native.DeadLetterSenderRouting
	}{
		{"a session", refuser, "ALPHA", sentBy("ses_sender"), native.DeadLetterFormSession,
			native.DeadLetterSenderRouting{SessionID: "ses_sender", Subject: "notifications.envoy.notice.ALPHA.ses_sender"}},
		{"a message of no project", refuser, "", sentBy("ses_sender"), native.DeadLetterFormSession,
			native.DeadLetterSenderRouting{SessionID: "ses_sender", Subject: "notifications.envoy.notice._.ses_sender"}},
		{"a word that is no project", refuser, "acme", sentBy("ses_sender"), native.DeadLetterFormSession,
			native.DeadLetterSenderRouting{SessionID: "ses_sender", Subject: "notifications.envoy.notice._.ses_sender"}},
		{"the mailbox of a replaced session", "ses_before", "ALPHA", sentBy("ses_sender"), native.DeadLetterFormInherited,
			native.DeadLetterSenderRouting{SessionID: "ses_sender", Subject: "notifications.envoy.notice.ALPHA.ses_sender"}},
		{"no session", refuser, "ALPHA", sentBy(""), native.DeadLetterFormSession, native.DeadLetterSenderRouting{}},
		{"a name that no lane can hold", refuser, "ALPHA", sentBy("legion-daemon:legion"), native.DeadLetterFormSession, native.DeadLetterSenderRouting{}},
		{"a body that is none", refuser, "ALPHA", "no envelope", native.DeadLetterFormSession, native.DeadLetterSenderRouting{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := recordOf(caller, "mail-a", entryOf(row.mailbox), publicationOf(row.project, refusedTopic, []byte(row.envelope)), reason)
			body, err := native.EncodeDeadLetter(record)
			require.NoError(t, err)
			stored, err := native.DecodeDeadLetter(body)
			require.NoError(t, err)
			require.Equal(t, row.form, stored.Form)
			require.Equal(t, native.DeadLetterCopyIdentity{Context: rightsHash, MailboxSubject: entryOf(row.mailbox).Subject, MailboxSeq: 7}, stored.Identity)
			require.Equal(t, native.DeadLetterRecipient{SessionID: refuser, Context: rightsHash}, stored.Recipient)
			require.Equal(t, "mail-a", stored.MailboxStreamID)
			require.Equal(t, reason, stored.Reason)
			require.Equal(t, row.told, stored.SenderRouting)
		})
	}
}
