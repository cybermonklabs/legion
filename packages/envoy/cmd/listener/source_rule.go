package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const topicMismatchReason = "topic_mismatch"

const sourceRefusedSend = "send"

const sourceRefusedLine = "listener refused a message before delivery: its source may not publish on its subject, its source_session is a publisher's name, or its topic does not match its subject"

var sourceRuleSources = listenerwire.EnvelopeSources()

type sourceJudgment struct {
	reason, source, sender, topic, event, role string
	missing                                    bool
}

func newSourceRefusedCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter("envoy_source_messages_refused_total",
		"Copies refused before delivery, forwarding or handover, by reason (forged_source or topic_mismatch), the claimed source, other for one outside the envelope's source list, and path, the reader that refused: relay, durable, lane, drain, takeover or handover, or send for a send that the route answered 404 with nothing stored for a reader. Each reader judges the copy it reads, so one message counts once for each reader of it. Each refusal has an INFO line, and a publisher copy missing its required origin header also has an ERROR line",
		metrics.Label{Name: "reason", Values: []string{native.ForgedSourceReason, topicMismatchReason}},
		metrics.Label{Name: "source", Values: sourceRuleSources},
		metrics.Label{Name: "path", Values: []string{originCopyRelay, laneRefusedDurable, originCopyLane, originCopyDrain, originCopyTakeover, originCopyHandover, sourceRefusedSend}})
}

func sourceSessionNamesPublisher(session string) bool {
	session = strings.TrimFunc(session, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
	return slices.ContainsFunc(sourceRuleSources, func(source string) bool { return strings.EqualFold(source, session) })
}

func sourceForged(source, sourceSession, subject string, sourceProven bool) bool {
	return !sourceProven && !native.PublisherSourceAllowed(source, subject) || sourceSessionNamesPublisher(sourceSession)
}

func requestForged(client *bus.Client, item contracts.Envelope) bool {
	return client.SourceCheckEnabled() && sourceForged(item.Source, item.SourceSession, item.Topic, item.Source == "dispatch")
}

func sourceTopicChecked(subject string) bool {
	if bus.OriginHeaderTrusted(subject) || contracts.UnderPerSessionFormPrefix(subject) {
		return false
	}
	for _, source := range sourceRuleSources {
		if source != "agent" && native.PublisherSourceAllowed(source, subject) {
			return false
		}
	}
	return true
}

func sourceTopicsEqual(subject, topic string) bool {
	storedRole, storedIsRole := strings.CutPrefix(subject, contracts.RoleTopicPrefix)
	topicRole, topicIsRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	if storedIsRole || topicIsRole {
		if !storedIsRole || !topicIsRole {
			return false
		}
		storedClaim, storedErr := contracts.RoleClaimOf(storedRole)
		topicClaim, topicErr := contracts.RoleClaimOf(topicRole)
		return storedErr == nil && topicErr == nil && storedClaim.Key == topicClaim.Key
	}
	storedAgent, storedIsAgent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	topicAgent, topicIsAgent := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if storedIsAgent || topicIsAgent {
		if !storedIsAgent || !topicIsAgent {
			return false
		}
		storedProject, storedSession, storedProjectForm := strings.Cut(storedAgent, ".")
		topicProject, topicSession, topicProjectForm := strings.Cut(topicAgent, ".")
		if !storedProjectForm {
			storedSession = storedProject
		}
		if !topicProjectForm {
			topicSession = topicProject
		}
		return storedSession != "" && storedSession == topicSession && (!storedProjectForm || !topicProjectForm || storedProject == topicProject)
	}
	return subject == topic
}

func sourceKeyFolds(key []byte, name string) bool {
	if bytes.IndexByte(key, '\\') < 0 {
		return bytes.EqualFold(key[1:len(key)-1], []byte(name))
	}
	return strings.EqualFold(roleframe.JSONKey(key), name)
}

func judgeSource(cfg listenerDeliveryHandlerConfig, subject, origin string, data []byte) sourceJudgment {
	if !cfg.client.SourceCheckEnabled() {
		return sourceJudgment{}
	}
	var source, sender, topic, event, mark json.RawMessage
	var sourceKeys, topicKeys int
	body := roleframe.TrimBOM(data)
	if err := roleframe.EachTopLevelField(body, func(key, value []byte) {
		switch {
		case sourceKeyFolds(key, "source"):
			sourceKeys++
			if roleframe.KeyNames(key, "source") {
				source = value
			}
		case sourceKeyFolds(key, "topic"):
			topicKeys++
			if roleframe.KeyNames(key, "topic") {
				topic = value
			}
		case roleframe.KeyNames(key, "source_session"):
			sender = value
		case roleframe.KeyNames(key, "event_id"):
			event = value
		case roleframe.KeyNames(key, "role"):
			mark = value
		}
	}); err != nil {
		if json.Valid(body) {
			return sourceJudgment{reason: native.ForgedSourceReason, source: "other"}
		}
		return sourceJudgment{}
	}
	sourceAmbiguous := sourceKeys > 1 || sourceKeys == 1 && source == nil
	topicAmbiguous := topicKeys > 1 || topicKeys == 1 && topic == nil
	judged := sourceJudgment{}
	var err error
	judged.source, err = roleframe.FieldText("source", source)
	if err != nil || string(source) == "null" || sourceAmbiguous && source == nil {
		judged.source = "other"
	}
	if judged.source == "envoy" && !sourceAmbiguous && bus.IsLegionWakeSubject(subject) {
		return sourceJudgment{}
	}
	judged.topic, _ = roleframe.FieldText("topic", topic)
	judged.event, _ = roleframe.FieldText("event_id", event)
	if sourceTopicChecked(subject) {
		judged.role, _ = roleframe.RoleOfTopic(subject)
	} else if role, ok := roleframe.RoleOfTopic(judged.topic); ok {
		judged.role = role
	} else if role, err := roleframe.FieldText("role", mark); err == nil {
		claim, _ := contracts.RoleClaimOf(role)
		judged.role = claim.Key
	}
	judged.sender, _ = roleframe.FieldText("source_session", sender)
	judged.missing = origin == subject && judged.source != "" && judged.source != "agent" && bus.OriginHeaderTrusted(subject)
	switch {
	case sourceAmbiguous || sourceForged(judged.source, judged.sender, origin, false):
		judged.reason = native.ForgedSourceReason
	case sourceTopicChecked(subject) && topicAmbiguous:
		judged.reason = topicMismatchReason
	case sourceTopicChecked(subject) && !sourceTopicsEqual(subject, judged.topic):
		judged.reason = topicMismatchReason
	}
	return judged
}

func (cfg listenerDeliveryHandlerConfig) refusedPublication(msgID, streamID string, sequence uint64) string {
	publication, _ := native.SourcePublicationID(msgID, streamID, sequence)
	if publication.Kind != native.PublicationIDKindPosition || streamID != "" {
		return publication.Text
	}
	if sequence == 0 {
		return ""
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), relayLaneReReadWait)
	defer cancel()
	streamID, err := cfg.client.LastReadStreamID(ctx)
	if err != nil {
		return ""
	}
	return native.PositionPublicationID(streamID, sequence).Text
}

func (cfg listenerDeliveryHandlerConfig) reportSourceRefusal(path, session, role, subject, msgID, streamID string, sequence uint64, judged sourceJudgment) {
	cfg.sourceRefused.Inc(judged.reason, judged.source, path)
	publication := cfg.refusedPublication(msgID, streamID, sequence)
	if role == "" {
		role = judged.role
	}
	attrs := []slog.Attr{
		slog.String("session_id", session), slog.String("role", role), slog.String("subject", subject),
		slog.String("source", judged.source), slog.String("source_session", noticeField(judged.sender)), slog.String("publication_id", publication),
		slog.String("event_id", judged.event), slog.String("reason", judged.reason), slog.String("path", path),
	}
	cfg.logger.LogEvent(slog.LevelInfo, sourceRefusedLine, attrs...)
	if judged.missing {
		cfg.logger.LogEvent(slog.LevelError, "listener ended a copy with a claimed source and no publisher row on its stored subject: its Envoy-Origin-Subject header is missing, malformed or names that same subject", attrs...)
	}
}

func sourceRole(subject string, frame roleframe.Frame) roleframe.Frame {
	if sourceTopicChecked(subject) {
		frame.Role, _ = roleframe.RoleOfTopic(subject)
	}
	return frame
}

func handedToNoSession(subject string) bool {
	if _, noticeLane := bus.ControllerNoticeRole(subject); noticeLane {
		return false
	}
	return strings.HasPrefix(subject, contracts.LegionNoticeTopicPrefix) || isExceptionsTopic(subject)
}

func sourceDeliveryRefused(cfg listenerDeliveryHandlerConfig, message deliveryMessage, header nats.Header) bool {
	if !cfg.client.SourceCheckEnabled() {
		return false
	}
	judged := judgeSource(cfg, message.subject, bus.KeepOf(message.subject, header).Origin, message.data)
	if judged.reason == "" {
		return false
	}
	session, role := "", ""
	if strings.HasPrefix(message.subject, contracts.AgentTopicPrefix) || contracts.UnderPerSessionFormPrefix(message.subject) {
		session = agentSubjectSession(message.subject)
	}
	role, _ = roleframe.RoleOfTopic(message.subject)
	path := laneRefusedDurable
	if message.mode == coreDelivery {
		path = originCopyLane
	}
	cfg.reportSourceRefusal(path, session, role, message.subject, header.Get(nats.MsgIdHdr), "", message.storedSeq(), judged)
	message.finalize(false)
	return true
}
