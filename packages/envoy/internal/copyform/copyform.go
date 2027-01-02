// Package copyform gives a message of the log the form in which a session gets it: its id and digest,
// its publisher, its keys of mentions, its project, the projects that protect it, and either its text or
// the word that the text was too large. The service that copies messages into mailboxes and the one that
// shows them straight from the log both take them from here, so a session that gets one message in both
// ways sees one id.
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
	"maps"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Message is one stored message of the log: the log's identity and the message's number in it; when the
// log stored it, in nanoseconds since 1970, from the server's own data and never from a header; its
// header as nats.go decodes it; and the name under which the log holds it with its stored bytes, as
// copyrules.ReadStoredFrame admitted them. A caller has a Frame from there alone, and Read refuses an
// empty one.
type Message struct {
	LogID    string
	Seq      uint64
	StoredAt int64
	Header   map[string][]string
	Frame    copyrules.StoredFrame
}

// Form is a message that has been read once for all its readers. Nothing changes it.
type Form struct {
	message  Message
	envelope contracts.Envelope
	id       string
	common   native.CopyBody
}

// Copy is the message for one reader. Kind is native.SessionMailCopyKindMessage, or
// native.SessionMailCopyKindTooLarge where Envoy's word stands in place of the text, which is so only for a
// text over copyrules.MaxFinishedBody by copyrules.FinishedText. Body's keys of mentions are those of the
// text whose name is a session id, and none where these are over native.CopyMentionKeysMaxBytes. Encoded is
// Body as a mailbox stores it.
type Copy struct {
	Kind    string
	Body    native.CopyBody
	Encoded []byte
}

// Read reads message. first is the name under which it was first stored, which differs from its subject
// where one session's mail was stored again for another. The project goes by first, and a first name that
// is no subject gives none. Everything else goes by the subject, a private project's name included.
//
// The projects that protect the message are those that its own text lists (frameprojects.ProtectedProjects),
// so each copy names them, also one of a cut text and one with the word in place of the text.
//
// An error means that no copy can be made of the message for anybody. A message whose list of protecting
// projects cannot be read is such a one, since no copy could say who may see it.
func Read(message Message, first string) (Form, error) {
	if reason := message.Frame.Refusal(); reason != "" {
		return Form{}, fmt.Errorf("copyform: the message at %d is refused: %s", message.Seq, reason)
	}
	envelope, err := decodeEnvelope(message.Frame.Data())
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
	protected, err := frameprojects.ProtectedProjects(message.Frame.Data())
	if err != nil {
		return Form{}, fmt.Errorf("copyform: the message at %d: %w", message.Seq, err)
	}
	return Form{
		message:  message,
		envelope: envelope,
		id:       id,
		common: native.CopyBody{
			FirstAt:           uint64(message.StoredAt / 1e6),
			PublicationDigest: digest.String(),
			Publisher:         publisherOf(message.Frame.Subject()),
			OriginSubject:     message.Frame.Subject(),
			OriginProject:     project,
			ProtectedProjects: protected,
		},
	}, nil
}

// ID is the message's id, the same in every copy.
func (f Form) ID() string { return f.id }

// Source is the source that the message's envelope states. Any sender can write one.
func (f Form) Source() string { return f.envelope.Source }

// Whole is the copy for a reader who may see all of the message.
func (f Form) Whole() (Copy, error) {
	text, err := withoutGithubBody(f.message.Frame.Data())
	if err != nil {
		return Copy{}, err
	}
	return f.copyOf(text, f.envelope, nil)
}

// Cut is the copy for a reader who may see of the message only text, its envelope without what is hidden
// from that reader. Whether it is too large goes by text alone, and so do the keys of mentions and the
// word in place of the text, its number of bytes too: the reader learns from none of them that something
// is hidden, nor how long it is.
//
// sources are the projects that the text speaks of and does not name (visible.Verdict.SourceProjects). A copy
// holds them beside its text, for whoever judges it again. It holds none where they are too many, and none
// beside a word.
func (f Form) Cut(text []byte, sources []string) (Copy, error) {
	text, err := withoutGithubBody(text)
	if err != nil {
		return Copy{}, err
	}
	envelope, err := decodeEnvelope(text)
	if err != nil {
		return Copy{}, err
	}
	if len(sources) > native.CopySourceProjectsMax {
		sources = nil
	}
	return f.copyOf(text, envelope, sources)
}

func decodeEnvelope(text []byte) (contracts.Envelope, error) {
	envelope, err := listenerwire.DecodeEnvelope(text)
	if err != nil {
		return contracts.Envelope{}, err
	}
	maps.DeleteFunc(envelope.MentionDedupeKeys, func(session, _ string) bool { return !native.ValidNativeSessionID(session) })
	return envelope, nil
}

func (f Form) copyOf(text []byte, envelope contracts.Envelope, sources []string) (Copy, error) {
	size, tooLarge := copyrules.FinishedText(text)
	if tooLarge {
		return f.word(text, size, envelope)
	}
	return f.encode(native.SessionMailCopyKindMessage, string(text), envelope.MentionDedupeKeys, sources)
}

func (f Form) encode(kind, text string, mentions map[string]string, sources []string) (Copy, error) {
	body := f.common
	body.Body, body.MentionDedupeKeys, body.SourceProjects = text, mentions, sources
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

// publishersWithLanes is in the order in which publisherOf asks: legion-daemon stands before dispatch,
// which may use the lane of GitHub's rate reports too, and the first of the two gets that lane.
var publishersWithLanes = [...]string{
	native.CopyPublisherLegionDaemon,
	native.CopyPublisherDispatch, native.CopyPublisherGithub, native.CopyPublisherProgram,
	native.CopyPublisherSlack, native.CopyPublisherWhatsapp, native.CopyPublisherGhostwispr,
}

func publisherOf(subject string) string {
	subject = contracts.PublicForm(subject)
	for _, publisher := range publishersWithLanes {
		if native.PublisherSourceAllowed(publisher, subject) {
			return publisher
		}
	}
	switch {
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
