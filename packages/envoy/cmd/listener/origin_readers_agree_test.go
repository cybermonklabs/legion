package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/visible"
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
			"role."+project+".reviewer", "role."+claimed, "for.2h0m0s.role."+project+".reviewer", contracts.DispatchIssueTopicPrefix+project+"."+issue,
			token+"."+native.AgentInputSegment+"."+native.AgentInputVersion+"."+previous+"."+native.AgentInputInstruction)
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
	family, _, _ := strings.Cut(strings.TrimPrefix(subject, "notifications."), ".")
	return fmt.Sprintf("%t %t %+v %q %q %t %q %q %q %+v", private, isForm, form, project, repository, named, contracts.SubjectProjects(subject), contracts.SubjectSession(subject),
		family, native.ParseAgentInputSubject(subject))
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
		"notifications.ghostwispr.m1.ready", "notifications.whatsapp.p1.j1.message", "notifications.unknown.event",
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

func TestTheSizeRuleDropsNoOriginThatAReaderWithholdsACopyFor(t *testing.T) {
	t.Parallel()
	const reader, previous = "ses_agreement_reader", "ses_agreement_previous"
	own, projects, at := contracts.LegacyAgentSubject(reader), []string{"ACME"}, time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
		"ACME": {repositories: []string{"acme/pub"}, readAt: at},
	}}
	private := visible.PrivateList{State: visible.ListWhole, Projects: []string{"PRIV"}}
	successor := visible.Reader{Session: reader, Addressed: []string{previous}, Replaced: []string{previous}, Projects: projects, RightsKnown: true, Member: visible.LimitedMember, ScopeOpensMail: true}
	limited := func(channel []string) func(copyScope) bool {
		return func(scope copyScope) bool {
			copied := scope.copied
			copied.Projects = channel
			answer := visible.Judge(successor, private, copied).Answer
			return answer != visible.Whole && answer != visible.Cut
		}
	}
	const event = "github"
	type readerRule struct {
		name        string
		readsEvents bool
		withholds   func(copyScope) bool
		shown       firsts
		mayDrop     map[string]bool
		decided     bool
		wrong       int
	}
	rules := []*readerRule{
		{name: "the private-project rule", withholds: func(scope copyScope) bool {
			return privateFrameVerdict(mailAccess{receives: projects, known: true}, private, scope).action != framePass
		}},
		{name: "a limited member that replaced a session", withholds: limited(nil)},
		{name: "a limited member that replaced a session, with a channel of its own project", withholds: limited(projects)},
		{name: "the edge rule", readsEvents: true, withholds: func(scope copyScope) bool {
			return edgeFrameVerdict(repositories, projects, scope).action != framePass
		}},
	}
	for _, rule := range rules {
		rule.shown, rule.mayDrop = firsts{}, map[string]bool{}
	}
	type storedOrigin struct {
		subject, read string
		newReading    bool
	}
	var origins []storedOrigin
	seen := firsts{}
	for _, origin := range agreementOrigins(previous) {
		read := bus.KeepOf(own, natsgo.Header{native.HeaderOriginSubject: {origin}}).Origin
		origins = append(origins, storedOrigin{origin, read, seen.add("origin", subjectReading(origin))})
	}
	bodies := []agreementBody{{"agent", "text"}, {event, `{"kind":"merge_state","repo":"acme/pub"}`}, {event, `{"kind":"merge_state","repo":"acme/secret"}`}}
	for _, item := range agreementItems(t, reader, previous, bodies) {
		frame, _ := copyrules.ReadStoredFrame(own, marshalListenerEnvelope(t, item))
		without := checkedCopyScope(reader, own, frame)
		role, _ := contracts.RoleClaimOf(item.Role)
		reading := fmt.Sprintf("%s %s %s %s", item.Topic, role.Project, item.Source, item.Payload)
		var onNewReading, onNewTopic []*readerRule
		for _, rule := range rules {
			if item.Source == event && !rule.readsEvents || rule.withholds(without) {
				continue
			}
			newTopic, newReading, newRole := rule.shown.add("topic", item.Topic), rule.shown.add("reading", reading), rule.shown.add("role", item.Role)
			if newReading || newRole {
				onNewReading = append(onNewReading, rule)
			}
			if newTopic {
				onNewTopic = append(onNewTopic, rule)
			}
		}
		for _, origin := range origins {
			judging := onNewReading
			if !origin.newReading {
				judging = nil
				for _, rule := range onNewTopic {
					if !rule.mayDrop[origin.subject] {
						judging = append(judging, rule)
					}
				}
			}
			if len(judging) == 0 {
				continue
			}
			keeps := bus.OriginNamesMore(origin.subject, item)
			if keeps && !slices.ContainsFunc(judging, func(rule *readerRule) bool { return !rule.decided }) {
				continue
			}
			with := checkedCopyScope(reader, origin.read, frame)
			for _, rule := range judging {
				rule.mayDrop[origin.subject] = rule.mayDrop[origin.subject] || !keeps
				if keeps && rule.decided || !rule.withholds(with) {
					continue
				}
				if keeps {
					rule.decided = true
					continue
				}
				if rule.wrong++; rule.wrong <= 10 {
					t.Errorf("%s: a copy from origin %s with topic %s, role %q, source %s and payload %.60s is withheld with its origin and shown without it, and the size rule may drop it",
						rule.name, origin.subject, item.Topic, item.Role, item.Source, item.Payload)
				}
			}
		}
	}
	for _, rule := range rules {
		if !rule.decided || rule.wrong > 10 {
			t.Errorf("%s: an origin that the size rule keeps decides a copy: %t; origins that it may drop decide %d copies; want true and none", rule.name, rule.decided, rule.wrong)
		}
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

func TestEventFamiliesKeepTheOriginsThatDecideVisibility(t *testing.T) {
	t.Parallel()
	const reader = "ses_event_families"
	own := contracts.LegacyAgentSubject(reader)
	private, absent := visible.PrivateList{State: visible.ListWhole}, visible.PrivateList{State: visible.ListAbsent}
	limited := visible.Reader{Session: reader, Projects: []string{"ACME"}, RightsKnown: true, Member: visible.LimitedMember, ScopeOpensMail: true}
	full := visible.Reader{Session: reader, Projects: []string{"ACME"}, RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true}
	waiting := map[bool]visible.Answer{true: visible.NotNow, false: visible.Whole}
	families := []struct {
		name, subject string
		kind          int
	}{
		{"github", "notifications.github._._.push", 1},
		{"slack", "notifications.slack.t1.c1.message", 3},
		{"team", "notifications.team.standup", 2},
		{"meeting", "notifications.ghostwispr.m1.ready", 2},
		{"whatsapp", "notifications.whatsapp.p1.j1.message", 0},
		{"unknown", "notifications.unknown.event", 0},
	}
	for _, origin := range families {
		for _, topic := range families {
			t.Run(origin.name+"/"+topic.name, func(t *testing.T) {
				t.Parallel()
				item := listenerTestEnvelope(topic.subject, "event families")
				item.Source = "agent"
				wantKeep := origin.kind != 0 && origin.kind != topic.kind
				if kept := bus.OriginNamesMore(origin.subject, item); kept != wantKeep {
					t.Errorf("origin kept %t, want %t", kept, wantKeep)
				}
				for _, named := range []bool{false, true} {
					withOrigin := copyScopeOf(reader, own, origin.subject, marshalListenerEnvelope(t, item)).copied
					withoutOrigin := copyScopeOf(reader, own, own, marshalListenerEnvelope(t, item)).copied
					if named {
						withOrigin.Projects, withoutOrigin.Projects = []string{"ACME"}, []string{"ACME"}
					}
					wantWith, wantWithout := visible.Whole, visible.Whole
					if origin.kind == 1 || topic.kind == 1 || !named && (origin.kind >= 2 || topic.kind >= 2) {
						wantWith = visible.Withheld
					}
					if topic.kind == 1 || !named && topic.kind >= 2 {
						wantWithout = visible.Withheld
					}
					with := visible.Judge(limited, private, withOrigin).Answer
					without := visible.Judge(limited, private, withoutOrigin).Answer
					if with != wantWith || without != wantWithout {
						t.Errorf("named project %t: visibility with origin %d, without %d, want %d and %d", named, with, without, wantWith, wantWithout)
					}
					if without == visible.Whole && with != visible.Whole && !bus.OriginNamesMore(origin.subject, item) {
						t.Errorf("named project %t: dropping the origin changes visibility from %d to %d", named, with, without)
					}
					with, without = visible.Judge(full, absent, withOrigin).Answer, visible.Judge(full, absent, withoutOrigin).Answer
					if want, wantDropped := waiting[origin.kind == 3 || topic.kind == 3], waiting[topic.kind == 3]; with != want || without != wantDropped {
						t.Errorf("no list written: the answer with origin is %d, without %d, want %d and %d", with, without, want, wantDropped)
					}
					if with != without && !bus.OriginNamesMore(origin.subject, item) {
						t.Errorf("no list written: dropping the origin changes the answer from %d to %d", with, without)
					}
				}
			})
		}
	}
}
