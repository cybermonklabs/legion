package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func agreementOrigins(previous string) []string {
	var rests []string
	for _, project := range []string{"PRIV", "ACME", "OPEN", contracts.NoProject} {
		token := strings.ToLower(project)
		claimed := "legion-" + token + "-" + token + "-1-tester"
		issue := project + "-1.comment.created"
		rests = append(rests, project, project+".reviewer", project+"."+previous, project+"."+issue, issue, project+".a.b.c",
			claimed, project+"."+claimed, contracts.NoProject+"."+claimed, token+".agents."+previous,
			"role."+project+".reviewer", "role."+claimed, "for.2h0m0s.role."+project+".reviewer", contracts.DispatchIssueTopicPrefix+project+"."+issue)
	}
	for _, repository := range []string{"acme.pub", "acme.secret", "_._", "_.secret", "acme._"} {
		rests = append(rests, repository, repository+".pr.7.opened", previous+"."+repository+".7", contracts.GithubTopicPrefix+repository+".push")
	}
	var origins []string
	for _, family := range contracts.SubjectProjectFamilies() {
		prefix, open := strings.CutSuffix(family, ">")
		if !open {
			origins = append(origins, family)
			continue
		}
		for _, rest := range rests {
			origins = append(origins, prefix+rest)
		}
	}
	return origins
}

type agreementBody struct{ source, payload string }

type agreementOrigin struct{ named, read string }

func originsRead(own string, named []string) []agreementOrigin {
	var origins []agreementOrigin
	for _, origin := range named {
		read := bus.KeepOf(own, natsgo.Header{native.HeaderOriginSubject: {origin}}).Origin
		if read != own {
			origins = append(origins, agreementOrigin{named: origin, read: read})
		}
	}
	return origins
}

func scopeFromOrigin(scope copyScope, origin string) copyScope {
	if scope.source == "dispatch" {
		return copyScopeOf(scope.reader, scope.subject, origin, scope.data)
	}
	scope.origin = origin
	return scope
}

func agreementItems(t *testing.T, reader, previous string, bodies []agreementBody) []contracts.Envelope {
	t.Helper()
	topics := []string{contracts.LegacyAgentSubject(reader), contracts.LegacyAgentSubject(previous), "notifications.slack.workspace.message", "notifications.team.example",
		contracts.RoleTopicPrefix + "reviewer", formSubject(t, contracts.NoProject, reader), native.BrokerWakePrefix + reader}
	marks := []string{"", "reviewer"}
	for _, project := range []string{"PRIV", "ACME", "OPEN"} {
		token := strings.ToLower(project)
		claimed := "legion-" + token + "-" + token + "-1-tester"
		roles := []string{project + ".reviewer", project + ".reviewer.x", claimed, contracts.NoProject + "." + claimed}
		marks = append(marks, roles...)
		for _, role := range roles {
			topics = append(topics, contracts.RoleTopicPrefix+role)
		}
		topics = append(topics, contracts.AgentSubject(project, reader), contracts.DispatchIssueSubject(project, project+"-1", "comment.created"),
			formSubject(t, project, reader), native.NoticePrefix+project+"."+reader)
	}
	for _, repository := range []string{"acme.pub", "acme.secret"} {
		topics = append(topics, contracts.GithubTopicPrefix+repository+".push", native.GithubMergeStatePrefix+reader+"."+repository+".7")
	}
	var items []contracts.Envelope
	for _, topic := range topics {
		for _, mark := range marks {
			for _, body := range bodies {
				item := listenerTestEnvelope(topic, "agreement")
				item.Role, item.Source, item.Payload = mark, body.source, body.payload
				items = append(items, item)
			}
		}
	}
	for _, project := range []string{"PRIV", "ACME", "OPEN"} {
		event := routed(t, issueEvent(project, "comment.created", comment(project+"-1", "an event for the role")), contracts.RoleTopicPrefix+"reviewer", "")
		items = append(items, formsEnvelope(t, event))
	}
	return append(items, personsMessage(t, previous, "", topics[0]), personsMessage(t, reader, "", topics[0]))
}

// The size rule of the bus decides that a copy may lose its origin, and the private-project rule and the
// edge rule judge the copy without it, each by code of its own: a copy that one of them withholds for its
// origin must be one whose origin the size rule keeps.
func TestTheSizeRuleDropsNoOriginThatAReaderWithholdsACopyFor(t *testing.T) {
	t.Parallel()
	const reader, previous = "ses_agreement_reader", "ses_agreement_previous"
	own, projects, at := contracts.LegacyAgentSubject(reader), []string{"ACME"}, time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
		"ACME": {repositories: []string{"acme/pub"}, readAt: at},
	}}
	text := agreementBody{"agent", "text"}
	origins := originsRead(own, agreementOrigins(previous))
	for _, rule := range []struct {
		name      string
		bodies    []agreementBody
		withholds func(copyScope) bool
	}{
		{"the private-project rule", []agreementBody{text}, func(scope copyScope) bool {
			private := func() ([]string, bool) { return []string{"PRIV"}, true }
			return privateFrameVerdict(sessionScope{projects: projects, known: true}, private, scope).action != framePass
		}},
		{"the edge rule", []agreementBody{text, {"github", `{"kind":"merge_state","repo":"acme/pub"}`}, {"github", `{"kind":"merge_state","repo":"acme/secret"}`}}, func(scope copyScope) bool {
			return edgeFrameVerdict(repositories, projects, scope).action != framePass
		}},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			decided, compared, wrong := false, false, 0
			for i, item := range agreementItems(t, reader, previous, rule.bodies) {
				data := marshalListenerEnvelope(t, item)
				scope := copyScopeOf(reader, own, own, data)
				if rule.withholds(scope) {
					continue
				}
				sample := i % len(origins)
				compare := origins[sample : sample+1]
				if !compared && scope.source != "dispatch" {
					compare, compared = origins, true
				}
				for _, origin := range compare {
					if !reflect.DeepEqual(scopeFromOrigin(scope, origin.read), copyScopeOf(reader, own, origin.read, data)) {
						t.Fatalf("the scope of a copy with topic %s, role %q and source %s, given the origin %s after it was read, is not the scope read with that origin", item.Topic, item.Role, item.Source, origin.read)
					}
				}
				for _, origin := range origins {
					keeps := bus.OriginNamesMore(origin.named, item)
					if keeps && decided {
						continue
					}
					if !rule.withholds(scopeFromOrigin(scope, origin.read)) {
						continue
					}
					if keeps {
						decided = true
						continue
					}
					if wrong++; wrong <= 10 {
						t.Errorf("a copy from origin %s with topic %s, role %q, source %s and payload %.60s is withheld with its origin and shown without it, and the size rule may drop it",
							origin.named, item.Topic, item.Role, item.Source, item.Payload)
					}
				}
			}
			if !compared {
				t.Error("no copy was compared with the full read of every origin")
			}
			if !decided || wrong > 10 {
				t.Errorf("an origin that the size rule keeps decides a copy: %t; origins that it may drop decide %d copies; want true and none", decided, wrong)
			}
		})
	}
}
