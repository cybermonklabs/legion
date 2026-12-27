package main

import (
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

func agreementItems(t *testing.T, reader, previous string) []contracts.Envelope {
	t.Helper()
	topics := []string{contracts.LegacyAgentSubject(reader), contracts.LegacyAgentSubject(previous), "notifications.slack.workspace.message", "notifications.team.example"}
	marks := []string{"", "reviewer"}
	for _, project := range []string{"PRIV", "ACME", "OPEN"} {
		token := strings.ToLower(project)
		claimed := "legion-" + token + "-" + token + "-1-tester"
		roles := []string{project + ".reviewer", project + ".reviewer.x", claimed, contracts.NoProject + "." + claimed}
		marks = append(marks, roles...)
		for _, role := range append(roles, "reviewer") {
			topics = append(topics, contracts.RoleTopicPrefix+role)
		}
		topics = append(topics, contracts.AgentSubject(project, reader), contracts.DispatchIssueSubject(project, project+"-1", "comment.created"))
	}
	for _, repository := range []string{"acme.pub", "acme.secret"} {
		topics = append(topics, contracts.GithubTopicPrefix+repository+".push", native.GithubMergeStatePrefix+reader+"."+repository+".7")
	}
	var items []contracts.Envelope
	for _, topic := range topics {
		for _, mark := range marks {
			for _, body := range []struct{ source, payload string }{
				{"agent", "text"},
				{"github", `{"kind":"merge_state","repo":"acme/pub"}`},
				{"github", `{"kind":"merge_state","repo":"acme/secret"}`},
			} {
				item := listenerTestEnvelope(topic, "agreement")
				item.Role, item.Source, item.Payload = mark, body.source, body.payload
				items = append(items, item)
			}
		}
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
	origins, items := agreementOrigins(previous), agreementItems(t, reader, previous)
	for name, withholds := range map[string]func(copyScope) bool{
		"the private-project rule": func(scope copyScope) bool {
			private := func() ([]string, bool) { return []string{"PRIV"}, true }
			return privateFrameVerdict(sessionScope{projects: projects, known: true}, private, scope).action != framePass
		},
		"the edge rule": func(scope copyScope) bool {
			return edgeFrameVerdict(repositories, projects, scope).action != framePass
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kept, wrong := 0, 0
			for _, item := range items {
				data := marshalListenerEnvelope(t, item)
				if withholds(copyScopeOf(reader, own, own, data)) {
					continue
				}
				for _, origin := range origins {
					read := bus.KeepOf(own, natsgo.Header{native.HeaderOriginSubject: {origin}}).Origin
					if !withholds(copyScopeOf(reader, own, read, data)) {
						continue
					}
					if bus.OriginNamesMore(origin, item) {
						kept++
						continue
					}
					if wrong++; wrong <= 10 {
						t.Errorf("a copy from origin %s with topic %s, role %q, source %s and payload %.60s is withheld with its origin and shown without it, and the size rule may drop it",
							origin, item.Topic, item.Role, item.Source, item.Payload)
					}
				}
			}
			if kept == 0 || wrong > 10 {
				t.Errorf("%d copies are withheld for an origin that the size rule keeps and %d for one that it may drop, want some and none", kept, wrong)
			}
			t.Logf("%d copies are withheld for their origin alone", kept)
		})
	}
}
