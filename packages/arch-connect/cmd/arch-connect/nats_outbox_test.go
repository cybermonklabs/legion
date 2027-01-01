package main

import (
	"maps"
	"strings"
	"testing"
)

func TestNATSOutboxOwnerTopics(t *testing.T) {
	w := fixtureModule(t, busPkg, "", `
const (
	Stream = "FIXTURE_EVENTS"
	DispatchIssueTopicPrefix = "notifications.dispatch.issue."
	AgentTopicPrefix         = "notifications.agent."
)

type Envelope struct {
	Topic   string
	Payload string
}

type Sender interface {
	PublishAsync(item Envelope) <-chan error
	PublishStoredAsync(subject string, item Envelope, msgID string) <-chan error
}

type Event struct {
	Project  string
	IssueKey *string
	Type     string
}

func DispatchIssueSubject(project, issueKey, typ string) string {
	return DispatchIssueTopicPrefix + project + "." + issueKey + "." + typ
}

func LegacyAgentSubject(session string) string { return AgentTopicPrefix + session }

type destination struct {
	subject string
	label   string
}

type destinations struct{ list []destination }

func (d *destinations) add(subject, label string) {
	d.list = append(d.list, destination{subject: subject, label: label})
}

func (d *destinations) addSession(session string) {
	d.list = append(d.list, destination{subject: LegacyAgentSubject(session), label: "session"})
}

type batchEvent struct {
	event Event
	item  Envelope
}

func envelope(event Event) Envelope {
	topic := "notifications.dispatch.project." + event.Project + "." + event.Type
	if event.IssueKey != nil {
		topic = "notifications.dispatch.legacy." + *event.IssueKey + "." + event.Type
	}
	return Envelope{Topic: topic}
}

func ownerSubjects(event Event, item Envelope) []string {
	if event.IssueKey != nil && event.Project != "" {
		return []string{item.Topic, DispatchIssueSubject(event.Project, *event.IssueKey, event.Type)}
	}
	return []string{item.Topic}
}

func eventDestinations(item *batchEvent, runtime string) *destinations {
	d := &destinations{}
	for _, subject := range ownerSubjects(item.event, item.item) {
		d.add(subject, "owner topic")
	}
	d.addSession(item.event.Project)
	d.add(runtime, "runtime")
	return d
}

type chainSend struct {
	dest    destination
	standIn *Envelope
}

func (s *chainSend) copyEnvelope() Envelope { return Envelope{Topic: "notifications.killed.copy"} }

func Publish(sender Sender, events []*batchEvent, runtime string) {
	for _, event := range events {
		event.item = envelope(event.event)
		for _, dest := range eventDestinations(event, runtime).list {
			send := &chainSend{dest: dest}
			issue := func() <-chan error {
				routed := send.copyEnvelope()
				if send.standIn != nil {
					routed = *send.standIn
				}
				routed.Topic = send.dest.subject
				return publishCopy(sender, routed)
			}
			issue()
		}
	}
}

func publishCopy(sender Sender, item Envelope) <-chan error {
	old := item
	if old.Topic = "old." + item.Topic; old.Topic != item.Topic {
		return sender.PublishStoredAsync(item.Topic, item, old.Topic)
	}
	return sender.PublishAsync(item)
}
`)
	var sends []map[string]bool
	for _, r := range w.nats() {
		call := r.From[0].Expr
		if !strings.HasPrefix(call, "sender.Publish") {
			continue
		}
		names := map[string]bool{}
		var owner, project, agent, runtime bool
		for _, v := range r.Via {
			if v.Medium != "jetstream" || v.Store != "FIXTURE_EVENTS" || v.Role != "publish" || v.Waits {
				t.Errorf("%s: wrong transport %+v", call, v)
			}
			if v.Open != "" {
				if v.Name != "" {
					t.Errorf("%s: an open alternative carries a subject: %+v", call, v)
				}
				runtime = runtime || strings.Contains(v.Open, "parameter runtime")
				continue
			}
			names[v.Name] = true
			if v.Pattern != strings.ContainsAny(v.Name, "*>") {
				t.Errorf("%s: pattern flag disagrees with %q", call, v.Name)
			}
			if strings.HasPrefix(v.Name, "notifications.killed.") {
				t.Errorf("%s: a store no path brings to the read became a subject: %+v", call, v)
			}
			if !strings.Contains(v.How, "publishCopy") || !strings.Contains(v.How, "destination.subject") {
				t.Errorf("%s: the alternative does not name its route: %+v", call, v)
			}
			switch {
			case strings.HasPrefix(v.Name, "notifications.dispatch.issue."):
				owner = owner || strings.Contains(v.How, "ownerSubjects") && strings.Contains(v.How, "DispatchIssueSubject")
			case strings.HasPrefix(v.Name, "notifications.dispatch.project."):
				project = project || strings.Contains(v.How, "ownerSubjects") && strings.Contains(v.How, "batchEvent.item")
			case strings.HasPrefix(v.Name, "notifications.agent."):
				agent = true
			}
		}
		if !owner || !project || !agent || !runtime {
			t.Errorf("%s: owner builder %v, envelope topic %v, session %v, runtime kept open %v in %+v",
				call, owner, project, agent, runtime, r.Via)
		}
		sends = append(sends, names)
	}
	if len(sends) != 2 {
		t.Fatalf("found %d Sender sends, want 2", len(sends))
	}
	if !maps.Equal(sends[0], sends[1]) {
		t.Errorf("both sends of publishCopy carry the same item, but their subjects differ: %v and %v", sends[0], sends[1])
	}
}
