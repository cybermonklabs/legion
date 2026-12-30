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

	IntentPastBoundFormat      = "not sent: the relay could not send it within %d hours of its write"
	IntentPastBoundTriedFormat = "delivery may already have been delivered; the relay could not settle it within %d hours of its write"

	ListenerUnreachablePrefix  = "envoy listener: "
	ListenerAnsweredPrefix     = "envoy listener answered: "
	ListenerAccountTokenPrefix = "envoy listener account token: "
)

var attemptTextsOfNoAgent = append([]string{
	contracts.DeletedPostDeliveryError,
	UntriedSupersededText, PossiblySentSupersededText,
	UntriedReplacedText, PossiblySentReplacedText,
	UndeliverableDocumentGone, UndeliverableMentionGone,
}, rolesend.PossiblyDeliveredCauses...)

var attemptPrefixesOfNoAgent = []string{
	textBeforeHours(IntentPastBoundFormat), textBeforeHours(IntentPastBoundTriedFormat),
	ListenerUnreachablePrefix, ListenerAnsweredPrefix, ListenerAccountTokenPrefix,
}

func textBeforeHours(format string) string {
	before, _, _ := strings.Cut(format, "%d")
	return before
}

var (
	agentInText = regexp.MustCompile(`(?s)` +
		contracts.NoLiveSession + ` ([^\s;,()/"?]+)` +
		`|/v1/(?:registry|sessions)/([^\s;,()/"?]+)` +
		`|\ba send(?: for role \S+)? to ([^\s;,()/"?]+)` +
		`|\bsession ([^\s;,()/"?]+)(?: \(.*\))? (?:does not advertise|sent a delivery mode)` +
		`|\bholder ([^\s;,()/"?]+) lapsed`)
	titleInText = regexp.MustCompile(`(?s)\bsession ([^\s;,()/"?]+)( \(.*\)) (?:does not advertise|sent a delivery mode)`)
)

func agentsInText(text string) []string {
	var agents []string
	for _, found := range agentInText.FindAllStringSubmatch(text, -1) {
		for form, agent := range found[1:] {
			agent = strings.TrimRight(agent, ":")
			if form == 1 {
				if plain, err := url.PathUnescape(agent); err == nil {
					agent = plain
				}
			}
			if agent != "" {
				agents = append(agents, agent)
			}
		}
	}
	return agents
}

// attemptNames is what a delivery attempt, or a mention, tells of the agent that it went to.
type attemptNames struct {
	target                                 string
	session, envelope, failure, resolution *string
}

func (names attemptNames) agents() []string {
	var agents []string
	if session, direct := strings.CutPrefix(names.target, "session:"); direct {
		agents = append(agents, session)
	}
	if session := Deref(names.session); session != "" {
		agents = append(agents, session)
	}
	return append(append(agents, agentsInText(Deref(names.failure))...), agentsInText(Deref(names.resolution))...)
}

// shownTo leaves out what sight withholds. An attempt at a hidden agent reads as one at an id that
// names no session, and an attempt at a role that a hidden agent holds as one at a role that nobody
// holds. viaService says that posts for a role go through Envoy's role service.
func (names attemptNames) shownTo(sight AgentSight, viaService bool) attemptNames {
	if !slices.ContainsFunc(names.agents(), sight.Hides) {
		names.failure, names.resolution = sight.withoutTitle(names.failure), sight.withoutTitle(names.resolution)
		return names
	}
	if sight.Hides(Deref(names.session)) {
		names.session, names.envelope = nil, nil
	}
	target := strings.TrimPrefix(names.target, "session:")
	resolution := strings.TrimSpace(contracts.NoLiveSession + " " + target)
	failure := resolution
	if role, routed := strings.CutPrefix(names.target, "role:"); routed {
		resolution = roleholder.UnclaimedText(role)
		failure = resolution
		if viaService {
			failure = rolesend.Words(roleholder.Unclaimed)
		}
	}
	names.failure = sight.textOfNoAgent(names.failure, target, failure)
	names.resolution = sight.textOfNoAgent(names.resolution, target, resolution)
	return names
}

func (sight AgentSight) textOfNoAgent(text *string, target, instead string) *string {
	if text == nil {
		return nil
	}
	namesAnother := slices.ContainsFunc(agentsInText(*text), func(agent string) bool {
		return agent != target && sight.Hides(agent)
	})
	tellsNothing := strings.HasPrefix(*text, instead) || slices.Contains(attemptTextsOfNoAgent, *text) ||
		slices.ContainsFunc(attemptPrefixesOfNoAgent, func(prefix string) bool { return strings.HasPrefix(*text, prefix) })
	if tellsNothing && !namesAnother && !titleInText.MatchString(*text) {
		return text
	}
	return &instead
}

func (sight AgentSight) withoutTitle(text *string) *string {
	if text == nil {
		return nil
	}
	found := titleInText.FindStringSubmatchIndex(*text)
	if found == nil || !sight.HidesTitle((*text)[found[2]:found[3]]) {
		return text
	}
	return new((*text)[:found[4]] + (*text)[found[5]:])
}
