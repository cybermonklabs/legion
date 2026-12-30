package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheListenerPublishesBodiesOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	body := recordedDelivery(t, "pull_request-opened")
	for _, row := range []struct {
		name string
		env  []string
		on   bool
	}{
		{name: "unset"},
		{name: "on", env: []string{"ENVOY_GITHUB_BODIES=on"}, on: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			conn := testnats.Connect(t, uri)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			listener := startCILaneListener(t, uri, "github-bodies-"+row.name, true, ciLaneListenerEnv(row.env...)...)
			requireDelivered(t, listener, "pull_request", uuid.NewString(), body)
			held := map[string][]byte{}
			var subjects []string
			for _, msg := range streamMessages(t, js, bus.Stream) {
				if strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) {
					held[msg.Subject] = msg.Data
					subjects = append(subjects, msg.Subject)
				}
			}
			const own, copied = "notifications.github.scrubbed-login-1.Hello-World.pr.2", "notifications.github.scrubbed-login-1.Hello-World.body"
			want := []string{own}
			if row.on {
				want = append(want, copied)
			}
			if !slices.Equal(subjects, want) {
				t.Fatalf("%s holds GitHub's lane messages on %q, want %q", bus.Stream, subjects, want)
			}
			var stored contracts.Envelope
			if err := json.Unmarshal(held[own], &stored); err != nil {
				t.Fatalf("decode the stored envelope: %v", err)
			}
			if !row.on {
				if stored.GithubEvent != "" || stored.GithubBody != "" || stored.GithubBodyOmitted != nil {
					t.Fatalf("the stored envelope carries event %q, %d bytes of body and marker %v, want none", stored.GithubEvent, len(stored.GithubBody), stored.GithubBodyOmitted)
				}
				return
			}
			var bodyCopy contracts.Envelope
			if err := json.Unmarshal(held[copied], &bodyCopy); err != nil {
				t.Fatalf("decode the stored body copy: %v", err)
			}
			whole, err := githubbody.Project("pull_request", body)
			if err != nil {
				t.Fatal(err)
			}
			slim, err := githubbody.ProjectSlim("pull_request", body)
			if err != nil {
				t.Fatal(err)
			}
			if stored.GithubBody != slim || bodyCopy.GithubBody != whole || len(slim) >= len(whole) {
				t.Errorf("the pull request's envelope carries %d bytes of body and its copy %d, want the cut body of %d and the whole projection of %d", len(stored.GithubBody), len(bodyCopy.GithubBody), len(slim), len(whole))
			}
			identity := bodyCopy
			identity.Topic, identity.GithubBody = stored.Topic, stored.GithubBody
			if !reflect.DeepEqual(identity, stored) {
				t.Errorf("the body copy differs from the pull request's envelope beyond its subject and body:\n copy %+v\n own  %+v", bodyCopy, stored)
			}
			decode := func(envelope contracts.Envelope) githubbody.PullRequestEvent {
				t.Helper()
				body, err := githubbody.Of(envelope)
				if err != nil {
					t.Fatal(err)
				}
				event, err := githubbody.PullRequestOf(body)
				if err != nil {
					t.Fatal(err)
				}
				return event
			}
			original := bodyCopy
			original.GithubBody = string(body)
			if got, want := decode(bodyCopy), decode(original); !reflect.DeepEqual(got, want) {
				t.Errorf("the body copy's pull request = %+v, want %+v", got, want)
			}
			for _, item := range []contracts.Envelope{stored, bodyCopy} {
				var projected struct {
					Repository map[string]json.RawMessage
				}
				if err := json.Unmarshal([]byte(item.GithubBody), &projected); err != nil {
					t.Fatal(err)
				}
				if projected.Repository["url"] != nil {
					t.Errorf("the projection on %s retains repository.url", item.Topic)
				}
			}
		})
	}
}

func TestTheListenerPublishesRepositoryCacheNotificationsOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	const own = "notifications.github.acme.widgets.push.branch.main"
	push := []byte(`{"ref":"refs/heads/main","repository":{"full_name":"acme/widgets","id":541},"sender":{"login":"octocat","type":"User"}}`)
	for _, row := range []struct {
		name string
		env  []string
		want []string
	}{
		{name: "unset", want: []string{own}},
		{name: "on", env: []string{"ENVOY_GITHUB_REPOSITORY_CACHE=on"}, want: []string{own, "notifications.github.repository_cache"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			listener := startCILaneListener(t, uri, "github-repository-cache-"+row.name, true, ciLaneListenerEnv(row.env...)...)
			requireDelivered(t, listener, "push", uuid.NewString(), push)
			if got := githubLaneSubjects(t, js); !slices.Equal(got, row.want) {
				t.Fatalf("%s holds GitHub's lane messages on %q, want %q", bus.Stream, got, row.want)
			}
		})
	}
}

func TestOnlyASessionThatNamesTheBodySubjectReceivesTheBodyCopy(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const repository = "notifications.github.acme.widgets"
	for _, row := range []struct {
		session, topic string
	}{
		{"ses_body_wide", repository + ".>"},
		{"ses_body_kind", repository + ".*"},
		{"ses_body_named", repository + "." + contracts.GithubBodyKind},
	} {
		registerFollowedSession(t, rig, row.session, row.session, contracts.LegacyAgentSubject(row.session), row.topic)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, row.session)
	}
	bodySeq := rig.store(t, repository+"."+contracts.GithubBodyKind)
	prSeq := rig.store(t, repository+".pr.7")
	ctx := testwait.Context(t)
	for _, row := range []struct {
		session string
		want    []uint64
	}{
		{"ses_body_wide", []uint64{prSeq}},
		{"ses_body_kind", nil},
		{"ses_body_named", []uint64{bodySeq}},
	} {
		pull, err := rig.consumers.Pull(ctx, row.session, fixedConsumerName(t, row.session))
		if err != nil {
			t.Fatalf("pull the consumer of %s: %v", row.session, err)
		}
		for _, want := range row.want {
			msg, err := pull.Next(ctx)
			if err != nil {
				t.Fatalf("%s: pull sequence %d: %v", row.session, want, err)
			}
			if msg.StreamSeq != want {
				t.Fatalf("%s: delivered sequence %d, want %d (body copy=%d, PR=%d)", row.session, msg.StreamSeq, want, bodySeq, prSeq)
			}
			if err := msg.Ack(); err != nil {
				t.Fatal(err)
			}
		}
		rig.awaitPending(t, row.session, 0)
		pull.Stop()
	}
}

// The listener sends a body copy whole only while its envelope fits the hub's max payload less
// contracts.GithubBodyHeadroom, the room its headers and a session relay's frame take. Past that it
// sends the copy as the omitted marker and logs the copy's omission, the delivery's own envelope
// keeps its cut body, and the delivery is still answered.
func TestABodyCopyPastTheHubsLimitWithItsHeadersGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	const maxPayload = 64 << 10
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", maxPayload), []string{"-js"}, true)
	conn := testnats.Connect(t, uri)
	if got := conn.MaxPayload(); got != maxPayload {
		t.Fatalf("UNKNOWN: the server advertises a max payload of %d bytes, not the %d it was configured with", got, maxPayload)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	listener := startCILaneListener(t, uri, "github-body-limit", true, ciLaneListenerEnv("ENVOY_GITHUB_BODIES=on")...)
	recorded := recordedDelivery(t, "pull_request-opened")
	const own, copied = "notifications.github.scrubbed-login-1.Hello-World.pr.2", "notifications.github.scrubbed-login-1.Hello-World.body"
	// A label's name is kept by the copy's projection and by no field of the capped payload or of the
	// cut body, so each byte of it is one more byte of the copy's github_body and nothing else.
	deliver := func(t *testing.T, label int) (string, []byte, map[string]*natsgo.RawStreamMsg) {
		t.Helper()
		decoder := json.NewDecoder(bytes.NewReader(recorded))
		decoder.UseNumber()
		var fields map[string]any
		if err := decoder.Decode(&fields); err != nil {
			t.Fatal(err)
		}
		fields["pull_request"].(map[string]any)["labels"] = []any{map[string]any{"name": strings.Repeat("x", label)}}
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		delivery := uuid.NewString()
		requireDelivered(t, listener, "pull_request", delivery, body)
		stored := map[string]*natsgo.RawStreamMsg{}
		for _, msg := range streamMessages(t, js, bus.Stream) {
			var item contracts.Envelope
			if strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) && json.Unmarshal(msg.Data, &item) == nil && item.SourceEventID == delivery {
				stored[msg.Subject] = msg
			}
		}
		if len(stored) != 2 || stored[own] == nil || stored[copied] == nil {
			t.Fatalf("the delivery %s stored %d messages, want its envelope on %s and its copy on %s", delivery, len(stored), own, copied)
		}
		return delivery, body, stored
	}
	omittedLines := func(delivery string) int {
		return strings.Count(listener.Output.String(), fmt.Sprintf("github body copy omitted delivery=%q", delivery))
	}
	const calibration = 1 << 10
	_, _, calibrated := deliver(t, calibration)
	headers := inventoryMessageBytes(&natsgo.Msg{Header: calibrated[copied].Header})
	if headers == 0 || calibrated[copied].Header.Get(natsgo.MsgIdHdr) == "" {
		t.Fatalf("UNKNOWN: the stored copy has %d bytes of headers and Nats-Msg-Id %q, want some", headers, calibrated[copied].Header.Get(natsgo.MsgIdHdr))
	}
	limit := maxPayload - contracts.GithubBodyHeadroom
	atLimit := calibration + limit - len(calibrated[copied].Data)
	if past := maxPayload - headers + 1; past <= limit || past > maxPayload {
		t.Fatalf("UNKNOWN: with %d bytes of headers no copy fits the hub's max payload of %d alone, misses it with its headers and is past the listener's limit of %d", headers, maxPayload, limit)
	}
	for _, row := range []struct {
		name      string
		label     int
		data      int
		projected bool
	}{
		{"at the limit", atLimit, limit, true},
		{"one byte past the limit", atLimit + 1, limit + 1, false},
		{"under the hub's max payload alone, past it with its headers", atLimit + maxPayload - headers + 1 - limit, maxPayload - headers + 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			delivery, body, stored := deliver(t, row.label)
			var items [2]contracts.Envelope
			for i, subject := range []string{own, copied} {
				msg := stored[subject]
				if size := inventoryMessageBytes(&natsgo.Msg{Header: msg.Header, Data: msg.Data}); size > maxPayload {
					t.Errorf("%s holds a message of %d bytes with its headers, past the hub's %d", subject, size, maxPayload)
				}
				if err := json.Unmarshal(msg.Data, &items[i]); err != nil {
					t.Fatalf("decode %s: %v", subject, err)
				}
			}
			slim, err := githubbody.ProjectSlim("pull_request", body)
			if err != nil {
				t.Fatal(err)
			}
			if items[0].GithubBody != slim || items[0].GithubBodyOmitted != nil {
				t.Errorf("%s carries %d bytes of body and marker %+v, want the cut body of %d bytes", items[0].Topic, len(items[0].GithubBody), items[0].GithubBodyOmitted, len(slim))
			}
			bodyCopy := items[1]
			if row.projected {
				if len(stored[copied].Data) != row.data {
					t.Fatalf("UNKNOWN: the copy holds %d bytes, not the %d the calibration aimed at", len(stored[copied].Data), row.data)
				}
				if whole, err := githubbody.Project("pull_request", body); err != nil || bodyCopy.GithubBody != whole || bodyCopy.GithubBodyOmitted != nil {
					t.Errorf("%s carries %d bytes of body and marker %+v, want the whole projection (%v)", bodyCopy.Topic, len(bodyCopy.GithubBody), bodyCopy.GithubBodyOmitted, err)
				}
			} else if marker := bodyCopy.GithubBodyOmitted; bodyCopy.GithubBody != "" || marker == nil || marker.BodyBytes != int64(len(body)) || marker.Delivery != delivery {
				t.Errorf("%s carries %d bytes of body and marker %+v, want the marker of the %d-byte delivery %s", bodyCopy.Topic, len(bodyCopy.GithubBody), marker, len(body), delivery)
			}
			bodyCopy.Topic, bodyCopy.GithubBody, bodyCopy.GithubBodyOmitted = items[0].Topic, items[0].GithubBody, items[0].GithubBodyOmitted
			if !reflect.DeepEqual(bodyCopy, items[0]) {
				t.Errorf("the stored copy differs from the delivery's envelope beyond its subject and body:\n copy %+v\n own  %+v", items[1], items[0])
			}
			if lines, want := omittedLines(delivery), map[bool]int{true: 0, false: 1}[row.projected]; lines != want {
				t.Errorf("the listener logged %d lines of the copy's omission, want %d\n%s", lines, want, listener.Output.String())
			}
		})
	}
}

// The envelopes of an issue, an issue comment, a review comment and a sub_issues delivery carry
// what ctx-memory reads of them (INFRA-3663) only where ENVOY_GITHUB_BODIES is on: then each of
// the delivery's own envelopes, a mention's three among them, carries those fields as GitHub sent
// them, the same on each, and a body that lacks one goes as the omitted marker on each. These kinds
// have no body copy, on or off: their own envelopes carry the whole projection.
func TestTheListenerPublishesWhatCtxReadsOfIssuesAndCommentsOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	const repository = "notifications.github.scrubbed-login-1.Hello-World."
	opened := recordedDelivery(t, "issues-opened")
	comment := recordedDelivery(t, "issue_comment-created")
	variant := func(change func(comment map[string]any)) []byte {
		t.Helper()
		dec := json.NewDecoder(bytes.NewReader(comment))
		dec.UseNumber()
		var body map[string]any
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		change(body["comment"].(map[string]any))
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	incomplete := variant(func(comment map[string]any) { delete(comment, "html_url") })
	mention := variant(func(comment map[string]any) { comment["body"] = "@legion please look" })
	deliveries := []struct {
		event  string
		own    []string
		body   []byte
		read   []string // some of the fields ctx reads, each of which the body holds; none for a body that lacks one
		absent []string // fields the body holds that no envelope may carry
	}{
		{"issues", []string{"issue.1"}, opened, []string{"action", "repository.id", "issue.number", "issue.user.id", "issue.user.type", "issue.assignees.0.login", "issue.updated_at"}, []string{"sender"}},
		{"issue_comment", []string{"issue.1.comment"}, comment, []string{"issue.number", "comment.id", "comment.html_url", "comment.user.id", "comment.user.type"}, []string{"sender", "issue.title"}},
		{"issue_comment", []string{"issue.1.mention", "mention", "issue.1.comment"}, mention, []string{"comment.id", "comment.body", "comment.user.type"}, []string{"sender", "issue.title"}},
		{"pull_request_review_comment", []string{"pr.2.comment"}, recordedDelivery(t, "pull_request_review_comment-created"), []string{"pull_request.number", "comment.id", "comment.user.type", "installation.id"}, []string{"sender", "pull_request.title"}},
		{"sub_issues", []string{"issue.1.sub_issue"}, subIssueAdded(t, opened), []string{"parent_issue.number", "parent_issue.user.type", "parent_issue.assignees.0.login"}, []string{"sender", "sub_issue"}},
		{"issue_comment", []string{"issue.1.comment"}, incomplete, nil, nil},
	}
	for _, d := range deliveries {
		for _, path := range slices.Concat(d.read, d.absent) {
			if _, ok := jsonAt(t, d.body, path); !ok {
				t.Fatalf("the %s delivery holds no %s, so its check could not fail", d.event, path)
			}
		}
	}
	for _, row := range []struct {
		name string
		env  []string
		on   bool
	}{
		{name: "unset"},
		{name: "on", env: []string{"ENVOY_GITHUB_BODIES=on"}, on: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			conn := testnats.Connect(t, uri)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			listener := startCILaneListener(t, uri, "github-ctx-fields-"+row.name, true, ciLaneListenerEnv(row.env...)...)
			ids := make([]string, len(deliveries))
			for i, d := range deliveries {
				ids[i] = uuid.NewString()
				requireDelivered(t, listener, d.event, ids[i], d.body)
			}
			held := map[string][]contracts.Envelope{}
			for _, msg := range streamMessages(t, js, bus.Stream) {
				if !strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) {
					continue
				}
				var item contracts.Envelope
				if err := json.Unmarshal(msg.Data, &item); err != nil {
					t.Fatalf("decode the envelope on %s: %v", msg.Subject, err)
				}
				item.Topic = msg.Subject
				held[item.SourceEventID] = append(held[item.SourceEventID], item)
			}
			for i, d := range deliveries {
				items := held[ids[i]]
				var subjects []string
				for _, item := range items {
					subjects = append(subjects, item.Topic)
				}
				var want []string
				for _, subject := range d.own {
					want = append(want, repository+subject)
				}
				if !slices.Equal(subjects, want) {
					t.Errorf("the %s delivery %d is held on %q, want %q", d.event, i, subjects, want)
					continue
				}
				for _, item := range items {
					switch marker := item.GithubBodyOmitted; {
					case !row.on:
						if item.GithubEvent != "" || item.GithubBody != "" || marker != nil {
							t.Errorf("%s carries event %q, %d bytes of body and marker %v, want none", item.Topic, item.GithubEvent, len(item.GithubBody), marker)
						}
					case d.read == nil:
						if item.GithubBody != "" || marker == nil || marker.BodyBytes != int64(len(d.body)) || marker.Number != "1" || marker.ObjectID != "1000005" || !strings.Contains(marker.BodyOmitted, "comment.html_url") {
							t.Errorf("%s of the comment without its html_url carries %d bytes of body and marker %+v, want the marker of comment 1000005 on issue 1", item.Topic, len(item.GithubBody), marker)
						}
					default:
						if item.GithubEvent != d.event || marker != nil || item.GithubBody != items[0].GithubBody {
							t.Errorf("%s carries event %q and marker %v, and a body other than the delivery's envelope's: %t; want %s and the same body on each", item.Topic, item.GithubEvent, marker, item.GithubBody != items[0].GithubBody, d.event)
						}
						for _, path := range d.read {
							sent, _ := jsonAt(t, d.body, path)
							if kept, ok := jsonAt(t, []byte(item.GithubBody), path); !ok || !reflect.DeepEqual(kept, sent) {
								t.Errorf("%s carries %s = %v (%t), want %v as GitHub sent it", item.Topic, path, kept, ok, sent)
							}
						}
						for _, path := range d.absent {
							if _, ok := jsonAt(t, []byte(item.GithubBody), path); ok {
								t.Errorf("%s carries the delivery's %s", item.Topic, path)
							}
						}
					}
				}
			}
		})
	}
}

// subIssueAdded is a sub_issue_added delivery as GitHub sends it to the parent's repository, with
// both issues in it: octokit/webhooks holds no sub_issues example, so the parent is the issue of
// the issues opened delivery and the sub-issue a copy of it numbered 2.
func subIssueAdded(t *testing.T, opened []byte) []byte {
	t.Helper()
	var parent, child map[string]any
	for _, into := range []*map[string]any{&parent, &child} {
		dec := json.NewDecoder(bytes.NewReader(opened))
		dec.UseNumber()
		if err := dec.Decode(into); err != nil {
			t.Fatal(err)
		}
	}
	sub, issue := child["issue"].(map[string]any), parent["issue"].(map[string]any)
	sub["number"], sub["id"], sub["title"] = json.Number("2"), json.Number("1000009"), "A sub-issue"
	body, err := json.Marshal(map[string]any{
		"action": "sub_issue_added", "parent_issue_id": issue["id"], "parent_issue": issue, "sub_issue_id": sub["id"], "sub_issue": sub,
		"repository": parent["repository"], "sender": parent["sender"],
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// jsonAt is the value at the dotted path in raw, its numbers as sent; a number names an array's item.
func jsonAt(t *testing.T, raw []byte, path string) (any, bool) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	for name := range strings.SplitSeq(path, ".") {
		switch held := value.(type) {
		case map[string]any:
			var ok bool
			if value, ok = held[name]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(name)
			if err != nil || i < 0 || i >= len(held) {
				return nil, false
			}
			value = held[i]
		default:
			return nil, false
		}
	}
	return value, true
}
