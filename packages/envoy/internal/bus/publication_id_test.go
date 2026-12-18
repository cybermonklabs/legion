package bus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

// An agent send's publication id names the session's agent subject in the old form whatever form
// the send is stored in: under a project, under no project, or in the old form itself. The
// wildcard project's form, which nothing is stored on, and every other topic keep their own
// subject, and an envelope whose dedupe key does not name its event gets no id. On the stream, a
// send stored in one form and the same delivery sent again in another are one message, in either
// order and through either publish path: the publish that answers the stream's verdict
// (publishJetStream) and a window's (window.PublishAsync).
func TestAnAgentSendsPublicationIDIsItsOldFormSubjects(t *testing.T) {
	t.Parallel()
	const key = "agent.ses_pubid.message-1:steer"
	for _, row := range []struct{ name, topic, source, want string }{
		{"the old form", "notifications.agent.ses_pubid", "dispatch", key + ":notifications.agent.ses_pubid"},
		{"a project's form", "notifications.agent.INFRA.ses_pubid", "dispatch", key + ":notifications.agent.ses_pubid"},
		{"no project's form", "notifications.agent._.ses_pubid", "dispatch", key + ":notifications.agent.ses_pubid"},
		{"the wildcard project's form", "notifications.agent.*.ses_pubid", "dispatch", key + ":notifications.agent.*.ses_pubid"},
		{"a role lane", "notifications.role.INFRA.legion-infra-architect", "dispatch", key + ":notifications.role.INFRA.legion-infra-architect"},
		{"an issue event", "notifications.dispatch.issue.INFRA.INFRA-12.comment.created", "dispatch", key + ":notifications.dispatch.issue.INFRA.INFRA-12.comment.created"},
		{"a key that does not name its event", "notifications.agent.INFRA.ses_pubid", "agent", ""},
	} {
		if got := envelopeMsgID(contracts.Envelope{Source: row.source, Topic: row.topic, DedupeKey: key}); got != row.want {
			t.Errorf("%s: envelopeMsgID on %s = %q, want %q", row.name, row.topic, got, row.want)
		}
	}

	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, order := range []struct{ name, first, second string }{
		{"the old form first", "", "INFRA"},
		{"a project's form first", "INFRA", ""},
		{"no project's form first", contracts.NoProject, ""},
	} {
		session := "ses_pubid_" + id.New()
		send := func(project string) contracts.Envelope {
			return contracts.AgentSendEnvelope(session, project, "message-1:steer", contracts.Message{Source: "dispatch", Text: "one delivery"})
		}
		if duplicate, err := client.PublishReportingDuplicate(send(order.first)); err != nil || duplicate {
			t.Fatalf("%s: the first publish = duplicate %t, %v; want it stored", order.name, duplicate, err)
		}
		if duplicate, err := client.PublishReportingDuplicate(send(order.second)); err != nil || !duplicate {
			t.Fatalf("%s: the second publish = duplicate %t, %v; want the stream's duplicate verdict", order.name, duplicate, err)
		}
		if err := <-client.WindowUntil(nil).PublishAsync(send(contracts.NoProject)); err != nil {
			t.Fatalf("%s: the window's publish: %v", order.name, err)
		}
		stored := 0
		for _, form := range contracts.TopicForms(contracts.LegacyAgentSubject(session)) {
			info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: form})
			if err != nil {
				t.Fatalf("%s: read the stream on %s: %v", order.name, form, err)
			}
			for _, count := range info.State.Subjects {
				stored += int(count)
			}
		}
		if stored != 1 {
			t.Fatalf("%s: the stream holds %d messages on %s's agent subject in its forms, want the one", order.name, stored, session)
		}
	}
}

// publicationIDSites are the functions that publish an envelope to its own topic, or count its
// size, under the id the stream knows it by: every one of them calls envelopeMsgID.
var publicationIDSites = []string{"Client.TooLargeToPublish", "Client.publishJetStream", "window.PublishAsync"}

// Every publication id of an envelope in internal/bus comes from one function: read from the
// package's non-test files, no ForwardMsgID call takes an envelope's dedupe key or its topic but
// envelopeMsgID's, and each site that publishes an envelope to its own topic or counts its size
// calls envelopeMsgID (publicationIDSites).
func TestEveryPublicationIDSiteUsesOneFunction(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read the package: %v", err)
	}
	files := token.NewFileSet()
	var calling []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			owner := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				receiver := fn.Recv.List[0].Type
				if star, ok := receiver.(*ast.StarExpr); ok {
					receiver = star.X
				}
				if ident, ok := receiver.(*ast.Ident); ok {
					owner = ident.Name + "." + owner
				}
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				switch callee.Name {
				case "envelopeMsgID":
					if !slices.Contains(calling, owner) {
						calling = append(calling, owner)
					}
				case "ForwardMsgID":
					if owner == "envelopeMsgID" {
						return true
					}
					for _, arg := range call.Args {
						if selector, ok := arg.(*ast.SelectorExpr); ok && (selector.Sel.Name == "DedupeKey" || selector.Sel.Name == "Topic") {
							t.Errorf("%s: %s calls ForwardMsgID with an envelope's %s; its publication id is envelopeMsgID's", files.Position(call.Pos()), owner, selector.Sel.Name)
						}
					}
				}
				return true
			})
		}
	}
	slices.Sort(calling)
	want := slices.Sorted(slices.Values(publicationIDSites))
	if !slices.Equal(calling, want) {
		t.Errorf("envelopeMsgID is called by %q, want the publication id sites %q", calling, want)
	}
}
