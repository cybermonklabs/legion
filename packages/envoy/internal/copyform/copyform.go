// Package copyform gives a message of the log the form in which a session gets it: its id and digest,
// its publisher, its keys of mentions, its project, and either its text or the word that the text was
// too large. The service that copies messages into mailboxes and the one that shows them straight from
// the log both take them from here, so a session that gets one message in both ways sees one id.
//
// The package judges no reader. Its caller says which text the reader may see.
//
// testdata/stored-messages.json holds stored messages with the form of each. A change of a rule changes
// that table first.
//
// # The id
//
// An id is 64 lowercase hex characters: the SHA-256 over a tag and then fields, by IDWriter. A native
// message, one whose envelope states a sender and that carries a Nats-Msg-Id, takes its publication
// digest. Any other takes the tag envoy-message-id-v1 over its subject and then its envelope's event id.
// No id holds the message's number or the log's identity, so it outlives a restore of the log. A text
// without an event id is no envelope, and nobody gets a copy of it.
package copyform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Message is one stored message of the log: the log's identity and the message's number in it; when the
// log stored it, in nanoseconds since 1970, from the server's own data and never from a header; the name
// under which the log holds it; its header as nats.go decodes it; and its stored bytes.
type Message struct {
	LogID    string
	Seq      uint64
	StoredAt int64
	Subject  string
	Header   map[string][]string
	Data     []byte
}

// Form is a message that has been read once for all its readers. Nothing changes it.
type Form struct {
	message  Message
	envelope contracts.Envelope
	id       string
	common   native.CopyBody
}

// Copy is the message for one reader. Kind is native.SessionMailCopyKindMessage, or
// native.SessionMailCopyKindTooLarge where Envoy's word stands in place of the text. Encoded is Body as a
// mailbox stores it.
type Copy struct {
	Kind    string
	Body    native.CopyBody
	Encoded []byte
}

// Read reads message. first is the name under which it was first stored, which differs from its subject
// where one session's mail was stored again for another. The project goes by first, and a first name that
// is no subject gives none. Everything else goes by the subject, a private project's name included.
//
// An error means that no copy can be made of the message for anybody.
func Read(message Message, first string) (Form, error) {
	envelope, err := listenerwire.DecodeEnvelope(message.Data)
	if err != nil {
		return Form{}, err
	}
	id, digest, err := messageID(message, envelope.EventID)
	if err != nil {
		return Form{}, err
	}
	project, _, _ := contracts.SubjectProject(first)
	if project == contracts.NoProject {
		project = ""
	}
	return Form{
		message:  message,
		envelope: envelope,
		id:       id,
		common: native.CopyBody{
			FirstAt:           uint64(message.StoredAt / 1e6),
			PublicationDigest: digest.String(),
			Publisher:         publisherOf(message.Subject),
			OriginSubject:     message.Subject,
			OriginProject:     project,
		},
	}, nil
}

// ID is the message's id, the same in every copy.
func (f Form) ID() string { return f.id }

// Source is the source that the message's envelope states. Any sender can write one.
func (f Form) Source() string { return f.envelope.Source }

// Whole is the copy for a reader who may see all of the message.
func (f Form) Whole() (Copy, error) {
	text, err := withoutGithubBody(f.message.Data)
	if err != nil {
		return Copy{}, err
	}
	return f.copyOf(text, f.envelope)
}

// Cut is the copy for a reader who may see of the message only text, its envelope without what is hidden
// from that reader. Whether it is too large goes by text alone, and so do the keys of mentions and the
// word in place of the text, its number of bytes too: the reader learns from none of them that something
// is hidden, nor how long it is.
func (f Form) Cut(text []byte) (Copy, error) {
	text, err := withoutGithubBody(text)
	if err != nil {
		return Copy{}, err
	}
	envelope, err := listenerwire.DecodeEnvelope(text)
	if err != nil {
		return Copy{}, err
	}
	return f.copyOf(text, envelope)
}

func (f Form) copyOf(text []byte, envelope contracts.Envelope) (Copy, error) {
	size, tooLarge, err := copyrules.FinishedBody(envelope)
	if err != nil {
		return Copy{}, fmt.Errorf("copyform: measure the message at %d: %w", f.message.Seq, err)
	}
	if !tooLarge {
		if message, err := f.encode(native.SessionMailCopyKindMessage, string(text), envelope.MentionDedupeKeys); err == nil {
			return message, nil
		}
	}
	return f.word(len(text), size, envelope)
}

func (f Form) encode(kind, text string, mentions map[string]string) (Copy, error) {
	body := f.common
	body.Body, body.MentionDedupeKeys = text, mentions
	encoded, err := body.Encode(kind)
	if err != nil && len(body.MentionDedupeKeys) > 0 {
		body.MentionDedupeKeys = map[string]string{}
		encoded, err = body.Encode(kind)
	}
	if err != nil {
		return Copy{}, fmt.Errorf("copyform: encode the message at %d: %w", f.message.Seq, err)
	}
	return Copy{Kind: kind, Body: body, Encoded: encoded}, nil
}

func publisherOf(subject string) string {
	subject = contracts.PublicForm(subject)
	switch {
	case strings.HasPrefix(subject, contracts.GithubRateTopicPrefix):
		return native.CopyPublisherLegionDaemon
	case native.PublisherSourceAllowed(native.CopyPublisherDispatch, subject):
		return native.CopyPublisherDispatch
	case native.PublisherSourceAllowed(native.CopyPublisherGithub, subject):
		return native.CopyPublisherGithub
	case copyrules.OnEnvoyLane(subject):
		return native.CopyPublisherEnvoy
	case native.ParseAgentInputSubject(subject).Class != native.AgentInputOutside:
		return native.CopyPublisherLegionDaemon
	}
	return native.CopyPublisherAgent
}

func withoutGithubBody(text []byte) ([]byte, error) {
	if !bytes.Contains(text, []byte(`"github_body"`)) && !bytes.Contains(text, []byte(`\u`)) {
		return text, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(text, &fields); err != nil {
		return nil, fmt.Errorf("copyform: the message's fields without github_body: %w", err)
	}
	if _, held := fields["github_body"]; !held {
		return text, nil
	}
	delete(fields, "github_body")
	kept, err := contracts.EncodeInStoredOrder(text, fields)
	if err != nil {
		return nil, fmt.Errorf("copyform: the message's text without github_body: %w", err)
	}
	return kept, nil
}
