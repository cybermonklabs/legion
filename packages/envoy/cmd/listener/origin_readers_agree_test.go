package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	origins := []string{contracts.PrivatePrefix + "OPEN"}
	for _, project := range []string{"PRIV", "ACME", "OPEN"} {
		origins = append(origins, contracts.PrivateSubject(project, contracts.DispatchRecordTopicPrefix+project+"."+project+"-1.plan.recorded"))
	}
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

func subjectReading(subject string) string {
	form, isForm := contracts.PerSessionFormOf(subject)
	project, repository, named := contracts.SubjectProject(subject)
	private := strings.HasPrefix(subject, contracts.PrivatePrefix)
	return fmt.Sprintf("%t %t %+v %q %q %t %q %q", private, isForm, form, project, repository, named, contracts.SubjectProjects(subject), sessionNamedBy(subject))
}

type firsts map[string]bool

func (f firsts) add(kind, value string) bool {
	key := kind + " " + value
	first := !f[key]
	f[key] = true
	return first
}

type agreementBody struct{ source, payload string }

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
		items = append(items, formsEnvelope(t, dispatchComment(t, project, "an event for the role", contracts.RoleTopicPrefix+"reviewer", "")))
	}
	return append(items, personsMessage(t, previous, "", topics[0]), personsMessage(t, reader, "", topics[0]))
}

// The size rule of the bus decides that a copy may lose its origin, and the private-project rule and the
// edge rule judge the copy without it, each by code of its own: a copy that one of them withholds for its
// origin must be one whose origin the size rule keeps. The three rules read an origin through
// subjectReading, save a private one, which the size rule always keeps, and the edge rule reads the
// repository of a merge-state origin from the copy's payload. So the test judges each origin with the
// first copy of every topic, role mark and payload, and each copy with the first origin of every
// reading, and leaves out the other pairs.
func TestTheSizeRuleDropsNoOriginThatAReaderWithholdsACopyFor(t *testing.T) {
	t.Parallel()
	const reader, previous = "ses_agreement_reader", "ses_agreement_previous"
	own, projects, at := contracts.LegacyAgentSubject(reader), []string{"ACME"}, time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
		"ACME": {repositories: []string{"acme/pub"}, readAt: at},
	}}
	text := agreementBody{"agent", "text"}
	origins, seen := agreementOrigins(previous), firsts{}
	readings := slices.DeleteFunc(slices.Clone(origins), func(origin string) bool { return !seen.add("origin", subjectReading(origin)) })
	for _, rule := range []struct {
		name      string
		bodies    []agreementBody
		withholds func(copyScope) bool
	}{
		{"the private-project rule", []agreementBody{text}, func(scope copyScope) bool {
			if verdict, record := privateRecordVerdict(scope, projects); record {
				return verdict.action != framePass
			}
			private := func() ([]string, bool) { return []string{"PRIV"}, true }
			return privateFrameVerdict(mailAccess{receives: projects, known: true}, private, func() bool { return true }, scope).action != framePass
		}},
		{"the edge rule", []agreementBody{text, {"github", `{"kind":"merge_state","repo":"acme/pub"}`}, {"github", `{"kind":"merge_state","repo":"acme/secret"}`}}, func(scope copyScope) bool {
			return edgeFrameVerdict(repositories, projects, scope).action != framePass
		}},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			decided, wrong, shown := false, 0, firsts{}
			for _, item := range agreementItems(t, reader, previous, rule.bodies) {
				data := marshalListenerEnvelope(t, item)
				if rule.withholds(copyScopeOf(reader, own, own, data)) {
					continue
				}
				newTopic, newRole, newPayload := shown.add("topic", item.Topic), shown.add("role", item.Role), shown.add("payload", item.Payload)
				judged := readings
				if newTopic || newRole || newPayload {
					judged = origins
				}
				for _, origin := range judged {
					keeps := bus.OriginNamesMore(origin, item)
					if keeps && decided {
						continue
					}
					read := bus.KeepOf(own, natsgo.Header{native.HeaderOriginSubject: {origin}}).Origin
					if !rule.withholds(copyScopeOf(reader, own, read, data)) {
						continue
					}
					if keeps {
						decided = true
						continue
					}
					if wrong++; wrong <= 10 {
						t.Errorf("a copy from origin %s with topic %s, role %q, source %s and payload %.60s is withheld with its origin and shown without it, and the size rule may drop it",
							origin, item.Topic, item.Role, item.Source, item.Payload)
					}
				}
			}
			if !decided || wrong > 10 {
				t.Errorf("an origin that the size rule keeps decides a copy: %t; origins that it may drop decide %d copies; want true and none", decided, wrong)
			}
		})
	}
}

func TestARecordJudgesACopyOfEachOriginAsItsDeliveryDoes(t *testing.T) {
	t.Parallel()
	const reader, previous = "ses_agreement_recorded", "ses_agreement_previous"
	own, projects, at := contracts.LegacyAgentSubject(reader), []string{"ACME"}, time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
		"ACME": {repositories: []string{"acme/pub"}, readAt: at},
	}}
	rules, items, judged := newRulesBothWays(t, reader), firsts{}, map[frameAction]int{}
	bodies := []agreementBody{{"agent", "text"}, {"github", `{"kind":"merge_state","repo":"acme/pub"}`}, {"github", `{"kind":"merge_state","repo":"acme/secret"}`}}
	for _, item := range agreementItems(t, reader, previous, bodies) {
		if item.Role != "" && item.Role != "ACME.reviewer" || !items.add("item", item.Topic+" "+item.Role+" "+item.Payload) {
			continue
		}
		data := marshalListenerEnvelope(t, item)
		for _, subject := range []string{own, item.Topic} {
			judged[rules.message(t, repositories, projects, bus.SessionMessage{Subject: subject, Data: data}).action]++
		}
	}
	former := listenerTestEnvelope(contracts.AgentSubject(contracts.NoProject, previous), "agreement")
	former.Role = "ACME.reviewer"
	for _, item := range []contracts.Envelope{listenerTestEnvelope(own, "agreement"), former} {
		data, passes := marshalListenerEnvelope(t, item), 0
		for _, origin := range agreementOrigins(previous) {
			msg := bus.SessionMessage{Subject: own, Header: natsgo.Header{native.HeaderOriginSubject: {origin}}, Data: data}
			verdict := rules.message(t, repositories, projects, msg)
			judged[verdict.action]++
			if verdict.action == framePass {
				passes++
			}
		}
		if passes == 0 {
			t.Errorf("a copy with the topic %s passes from no origin, want one that lets it through", item.Topic)
		}
	}
	if judged[framePass] == 0 || judged[frameDrop] == 0 {
		t.Errorf("the rows are judged %v, want some that pass and some that are withheld", judged)
	}
}
