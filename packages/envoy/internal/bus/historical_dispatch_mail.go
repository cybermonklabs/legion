package bus

import (
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// HistoricalDirectMailboxSession returns the session named by a stored direct mailbox subject.
func HistoricalDirectMailboxSession(subject string) (string, bool) {
	if !ConcreteSubject(subject) {
		return "", false
	}
	if session, ok := subjectnames.SessionOfSubject(subject); ok {
		return session, true
	}
	if rest, ok := strings.CutPrefix(subject, native.SessionMailboxPrefix); ok {
		session, context, hasContext := strings.Cut(rest, ".")
		return session, hasContext && native.ValidNativeSessionID(session) && native.ValidContextID(context)
	}
	return "", false
}

// HistoricalDispatchMail describes a pre-classification Dispatch copy. Author is the actor claimed
// by the saved payload. Deliberate is true only for the old issue-less direct message frame.
type HistoricalDispatchMail struct {
	Envelope   contracts.Envelope
	IssueKey   string
	Author     string
	Deliberate bool
}

// ReadHistoricalDispatchMail separates historical mail from marked traffic and canonical feeds.
// It recognizes the serving endpoint's issue-less direct aside for a plain user.
// Malformed details never qualify a historical copy for automatic delivery.
func ReadHistoricalDispatchMail(subject string, data []byte, header nats.Header) (HistoricalDispatchMail, bool, error) {
	var mail HistoricalDispatchMail
	session, direct := HistoricalDirectMailboxSession(subject)
	if !direct {
		return mail, false, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return mail, false, err
	}
	if source, _, err := roleframe.JSONString(data, "source"); err != nil || source != "dispatch" {
		return mail, false, nil
	}
	item, envelopeErr := listenerwire.DecodeDeliveryEnvelope(data)
	if _, feed := ControllerFeedOf(item); feed || (envelopeErr == nil && item.DispatchDeliveryClass() != "") {
		return mail, false, nil
	}
	mail, frame, payloadErr := historicalDispatchDetails(item)
	key := frame.Event.Payload.ID + ":aside"
	sourceID, sourceIDErr := hex.DecodeString(item.SourceEventID)
	topic, idSubject := sessionCopyOn(subject)
	mail.Deliberate = envelopeErr == nil && payloadErr == nil && item.Topic == topic && item.SourceSession == "" &&
		item.Role == "" && sourceIDErr == nil && len(sourceID) == 16 && item.EventID != "" && header != nil &&
		header.Get(ControllerDeliveryEpochHeader) == "" && header.Get(nats.MsgIdHdr) == KeyedMsgID(item, idSubject) &&
		frame.Event.Type == "message.created" && frame.Event.IssueKey == "" && frame.Event.Actor.Kind == "user" &&
		frame.Event.Actor.ID != "" && len(frame.Event.Actor.Act) == 0 && FirstHandlingKey(frame.Event.Payload.ID) &&
		frame.Event.Payload.Target == "session:"+session && frame.Delivery.Attempt == 1 && frame.Delivery.Mode == "aside" &&
		item.DedupeKey == contracts.AgentSendDedupeKey(session, key)
	return mail, true, nil
}

// HistoricalKeptDispatchRole identifies a kept lane belonging to a controller role.
func HistoricalKeptDispatchRole(subject string) (string, bool) {
	role, _, ok := historicalKeptDispatchLane(subject)
	return role, ok
}

func historicalKeptDispatchLane(subject string) (role, cursor string, ok bool) {
	role, keepFor, kept := ParseKeptRoleSubject(subject)
	if !kept || !ConcreteSubject(subject) {
		return "", "", false
	}
	if _, controller := ControllerNoticeLane(role); !controller {
		return "", "", false
	}
	switch {
	case subject == KeptRoleOrdinarySubject(role):
		cursor = KeptRoleOrdinaryCursorSubject(role)
	case keepFor > 0:
		cursor = KeptRoleForCursorSubject(keepFor, role)
	default:
		cursor = KeptRoleCursorSubject(role)
	}
	return role, cursor, true
}

// ReadHistoricalKeptDispatchMail reads classless Dispatch mail on a controller's kept lane.
// The retained broker subject supplies the role address even when the payload topic is stale.
func ReadHistoricalKeptDispatchMail(subject string, data []byte) (HistoricalDispatchMail, bool, error) {
	if _, kept := HistoricalKeptDispatchRole(subject); !kept {
		return HistoricalDispatchMail{}, false, nil
	}
	data = roleframe.TrimBOM(data)
	if err := roleframe.EachTopLevelField(data, func(_, _ []byte) {}); err != nil {
		return HistoricalDispatchMail{}, false, err
	}
	item := (roleframe.Frame{Data: data}).Envelope()
	if _, feed := ControllerFeedOf(item); item.Source != "dispatch" || feed {
		return HistoricalDispatchMail{}, false, nil
	}
	class := item.DispatchDeliveryClass()
	if item.ValidateDispatchDeliveryClass() == nil &&
		(contracts.IsDispatchDeliveryClass(class) || class == contracts.ControllerDeliveryArchitect) {
		return HistoricalDispatchMail{}, false, nil
	}
	mail, _, _ := historicalDispatchDetails(item)
	return mail, true, nil
}

type historicalDispatchPayload struct {
	Event struct {
		Type     string `json:"type"`
		IssueKey string `json:"issue_key"`
		Actor    struct {
			Kind string          `json:"kind"`
			ID   string          `json:"id"`
			Act  json.RawMessage `json:"act"`
		} `json:"actor"`
		Payload struct {
			ID     string `json:"id"`
			Target string `json:"target"`
		} `json:"payload"`
	} `json:"event"`
	Delivery struct {
		Attempt int    `json:"attempt"`
		Mode    string `json:"mode"`
	} `json:"delivery"`
}

func historicalDispatchDetails(item contracts.Envelope) (HistoricalDispatchMail, historicalDispatchPayload, error) {
	mail := HistoricalDispatchMail{Envelope: item}
	var frame historicalDispatchPayload
	payloadErr := json.Unmarshal([]byte(item.Payload), &frame)
	mail.IssueKey, mail.Author = frame.Event.IssueKey, frame.Event.Actor.ID
	if mail.Author == "" || mail.IssueKey == "" {
		var event struct {
			IssueKey string `json:"issue_key"`
			Actor    struct {
				ID string `json:"id"`
			} `json:"actor"`
		}
		_ = json.Unmarshal([]byte(item.Payload), &event)
		if mail.IssueKey == "" {
			mail.IssueKey = event.IssueKey
		}
		if mail.Author == "" {
			mail.Author = event.Actor.ID
		}
	}
	return mail, frame, payloadErr
}
