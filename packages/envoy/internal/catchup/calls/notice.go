package calls

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolenotice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type publication struct {
	sender  string
	project string
	lane    string
	subject string
	eventID string
}

func publicationOf(project, subject string, envelope []byte) publication {
	fields, _ := native.ReadEnvelope(envelope)
	sent := publication{project: project, subject: subject}
	_ = json.Unmarshal(fields["event_id"], &sent.eventID)
	sender := native.StatedSender(envelope)
	lane, err := native.NoticeSubject(project, sender)
	if err != nil {
		sent.project = contracts.NoProject
		if lane, err = native.NoticeSubject(contracts.NoProject, sender); err != nil {
			return sent
		}
	}
	sent.sender, sent.lane = sender, lane
	return sent
}

func recordOf(caller Caller, streamID string, entry copies.Entry, sent publication, reason native.DeadLetterReason) native.DeadLetter {
	form := native.DeadLetterFormSession
	if entry.Session != caller.Session {
		form = native.DeadLetterFormInherited
	}
	return native.DeadLetter{
		Form:            form,
		Identity:        native.DeadLetterCopyIdentity{Context: caller.ContextID, MailboxSubject: entry.Subject, MailboxSeq: entry.Seq},
		Recipient:       native.DeadLetterRecipient{SessionID: caller.Session, Context: caller.ContextID},
		MailboxStreamID: streamID,
		Reason:          reason,
		SenderRouting:   native.DeadLetterSenderRouting{SessionID: sent.sender, Subject: sent.lane},
	}
}

var refusalTexts = map[string]string{
	native.RefuseKindNewerFormat: "The format of the message is newer than the program of that session.",
	native.RefuseKindUnreadable:  "The program of that session could not read the message.",
	native.AgentInputRefused:     "The program of that session may not run the instruction in the message.",
	native.RefuseKindHostRefused: "The program of that session cannot take the message.",
}

func noticeOf(word string, sent publication, reason native.DeadLetterReason, now time.Time) contracts.Envelope {
	source := rolenotice.ShownEventID(sent.eventID)
	text := []string{
		"A session refused your message for good, so Envoy does not give the message to that session again.",
		"The event ID of the message is " + source + ".",
		"The topic of the message is " + sent.subject + ".",
	}
	if why := refusalTexts[reason.Kind]; why != "" {
		text = append(text, why)
	}
	return contracts.Envelope{
		EventID:        word,
		Source:         "envoy",
		SourceEventID:  source,
		Topic:          contracts.LegacyAgentSubject(sent.sender),
		DedupeKey:      word,
		IssuedAt:       now.UnixMilli(),
		PayloadSummary: "A session refused your message for good.",
		Payload:        strings.Join(text, "\n"),
		TraceID:        id.Keyed(word),
	}
}
