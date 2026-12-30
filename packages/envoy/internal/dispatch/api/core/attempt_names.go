package core

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/roleholder"
)

const (
	UntriedSupersededText      = "not sent: a later attempt of this mention superseded it"
	PossiblySentSupersededText = "superseded by a later attempt of this mention; it may already have been delivered"
	UntriedReplacedText        = "not sent: replaced by a retry in another mode"
	PossiblySentReplacedText   = "superseded by a retry in another mode; it may already have been delivered"
	UndeliverableDocumentGone  = "not sent: the document is gone"
	UndeliverableMentionGone   = "not sent: the comment no longer mentions this target"
	StaleFixFindingText        = "the recorded session no longer holds the active CI fix for this finding"

	IntentPastBoundFormat      = "not sent: the relay could not send it within %d hours of its write"
	IntentPastBoundTriedFormat = "delivery may already have been delivered; the relay could not settle it within %d hours of its write"

	ListenerUnreachablePrefix  = "envoy listener: "
	ListenerAnsweredPrefix     = "envoy listener answered: "
	ListenerAccountTokenPrefix = "envoy listener account token: "
	ListenerNotConfiguredText  = ListenerUnreachablePrefix + "ENVOY_URL is not configured"

	withheldReason = "the reason is not shown to you"
)

var attemptTextsOfNoAgent = append([]string{
	contracts.DeletedPostDeliveryError, contracts.NoLiveSession,
	UntriedSupersededText, PossiblySentSupersededText, UntriedReplacedText, PossiblySentReplacedText,
	UndeliverableDocumentGone, UndeliverableMentionGone, StaleFixFindingText, ListenerNotConfiguredText,
}, rolesend.PossiblyDeliveredCauses...)

var (
	pastBoundText = regexp.MustCompile(`^(?:` + strings.ReplaceAll(regexp.QuoteMeta(IntentPastBoundFormat)+`|`+regexp.QuoteMeta(IntentPastBoundTriedFormat), "%d", `\d+`) + `)$`)

	listenerPrefixes = []string{ListenerUnreachablePrefix, ListenerAnsweredPrefix, ListenerAccountTokenPrefix}
)

const (
	agentForm    = `([^\s;,()/"?]+)`
	subjectToken = `[^\s;,()/"?.]+`
)

var (
	agentInText = regexp.MustCompile(`(?s)` +
		contracts.NoLiveSession + ` ` + agentForm +
		`|\bsession ` + agentForm + `(?: \(.*\))? (?:does not advertise|sent a delivery mode)` +
		`|\bholder ` + agentForm + ` lapsed` +
		`|\ba send(?: for role \S+)? to ` + agentForm +
		`|/v1/(?:registry|sessions)/` + agentForm +
		`|\bread session ` + agentForm +
		`|(?:` + strings.Join(subjectsEndingInAnAgent(), `|`) + `)(?:` + subjectToken + `\.)*(` + subjectToken + `)` +
		`|\bnotifications\.envoy\.takeover\.(?:` + subjectToken + `\.){1,2}(` + subjectToken + `)\.(?:(?:handover|notice)-(` + subjectToken + `))?` +
		`|\benvoy\.private\.direct_send\.` + subjectToken + `\.(` + subjectToken + `)` +
		`|\$KV\.(?:envoy_interests|envoy_known_sessions|envoy_last_seen\.seen|envoy_sessions|legion_agents\.session)\.(` + subjectToken + `)`)

	subjectInText = regexp.MustCompile(`\bnotifications(?:\.` + subjectToken + `)+`)

	unknownSessionText = regexp.MustCompile(`^` + contracts.NoLiveSession + ` ` + agentForm +
		`(?:; this listener does not know when it last registered)?$`)
	unfitModeText = regexp.MustCompile(`(?s)^session ` + agentForm +
		`( \(.*\))? (?:does not advertise (?:aside|btw|steer)|sent a delivery mode that cannot be read unambiguously)$`)
	lapsedHolderText = regexp.MustCompile(`^role (\S+) holder ` + agentForm + ` lapsed; claim retained \(last seen (?:unavailable|\d+)\)$`)
)

func subjectsEndingInAnAgent() []string {
	prefixes := append(contracts.PerSessionFormPrefixes(), contracts.AgentTopicPrefix, "notifications.envoy.resume.")
	for index, prefix := range prefixes {
		prefixes[index] = `\b` + regexp.QuoteMeta(prefix)
	}
	return append(prefixes, `\bnotifications\.legion\.`+subjectToken+`\.agents\.`)
}

func projectsInText(text string) []string {
	var projects []string
	for _, subject := range subjectInText.FindAllString(text, -1) {
		projects = append(projects, contracts.SubjectProjects(strings.TrimRight(subject, ":"))...)
	}
	return projects
}

func agentsInText(text string) []string {
	var agents []string
	for _, found := range agentInText.FindAllStringSubmatch(text, -1) {
		for _, agent := range found[1:] {
			if agent == "" {
				continue
			}
			if plain, err := url.PathUnescape(strings.TrimRight(agent, ":")); err == nil {
				agent = plain
			}
			agents = append(agents, agent)
		}
	}
	return agents
}

type attemptNames struct {
	target                                 string
	session, envelope, failure, resolution *string
}

func (names attemptNames) agents() []string {
	return slices.Concat(names.recipients(), agentsInText(Deref(names.failure)), agentsInText(Deref(names.resolution)))
}

func (names attemptNames) recipients() []string {
	var recipients []string
	if session, direct := strings.CutPrefix(names.target, "session:"); direct {
		recipients = append(recipients, session)
	}
	if session := Deref(names.session); session != "" {
		recipients = append(recipients, session)
	}
	return recipients
}

func (names attemptNames) wentToHidden(sight AgentSight) bool {
	recipients := names.recipients()
	if len(recipients) == 0 {
		recipients = names.agents()
	}
	return slices.ContainsFunc(recipients, sight.Hides)
}

func (names attemptNames) shownTo(sight AgentSight, viaService bool) attemptNames {
	if !names.wentToHidden(sight) {
		names.failure, names.resolution = names.reasonShown(names.failure, sight), names.reasonShown(names.resolution, sight)
		return names
	}
	names.session, names.envelope = nil, nil
	resolution := contracts.NoLiveSession + " " + strings.TrimPrefix(names.target, "session:")
	failure := resolution
	if role, routed := strings.CutPrefix(names.target, "role:"); routed {
		resolution = roleholder.UnclaimedText(role)
		failure = resolution
		if viaService {
			failure = rolesend.Words(roleholder.Unclaimed)
		}
	}
	names.failure, names.resolution = reasonOfNobody(names.failure, failure), reasonOfNobody(names.resolution, resolution)
	return names
}

func reasonOfNobody(text *string, instead string) *string {
	if text == nil || tellsOfNoAgent(*text) {
		return text
	}
	return &instead
}

func tellsOfNoAgent(text string) bool {
	return slices.Contains(attemptTextsOfNoAgent, text) || pastBoundText.MatchString(text)
}

func (names attemptNames) reasonShown(text *string, sight AgentSight) *string {
	role, routed := strings.CutPrefix(names.target, "role:")
	switch {
	case text == nil, tellsOfNoAgent(*text), rolesend.Tell("", *text).Own, routed && *text == roleholder.UnclaimedText(role):
		return text
	case slices.ContainsFunc(agentsInText(*text), sight.Hides), slices.ContainsFunc(projectsInText(*text), sight.hidesProject):
		return new(withheldReason)
	case !sight.HidesConversation(Deref(names.session)), unknownSessionText.MatchString(*text):
		return text
	}
	if unfit := unfitModeText.FindStringSubmatchIndex(*text); unfit != nil {
		if title := unfit[4:6]; title[0] >= 0 && sight.HidesConversation((*text)[unfit[2]:unfit[3]]) {
			return new((*text)[:title[0]] + (*text)[title[1]:])
		}
		return text
	}
	if lapsed := lapsedHolderText.FindStringSubmatch(*text); lapsed != nil && routed && lapsed[1] == role {
		return text
	}
	for _, prefix := range listenerPrefixes {
		if strings.HasPrefix(*text, prefix) {
			return new(prefix + withheldReason)
		}
	}
	return new(withheldReason)
}
