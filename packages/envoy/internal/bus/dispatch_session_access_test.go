package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func exactSessionCredential() bus.SessionCredential {
	projects, ownProjects := []string{"Raw", "SCOPE"}, []string{"Own"}
	return bus.SessionCredential{
		Person: "alice", Projects: []string{"SCOPE"}, Broker: true, HeldTo: "SCOPE",
		SessionUse: &oauthwire.NumberedUse{
			Number: 7, Kind: oauthwire.UseRecord, Session: "receiving", Principal: new("original-principal"),
			TokenUse: oauthwire.TokenUse{
				Person: new("Alice"), Service: new("service"), HeldFor: new("Original Holder"),
				ProjectScope: new("person"), Projects: &projects, FirstTokenAt: new(time.Unix(1, 2).UTC()),
			},
			Principals: []string{"first", "second"}, UseNumber: new(int64(3)), CoveredBy: []int64{4, 5},
			Own: &oauthwire.OwnSessionUse{
				Number: 6, Kind: oauthwire.OwnUseRecord, Session: "own-session", SessionSHA256: new("original-hash"),
				Person: new("own-person"), Projects: &ownProjects, Unresolved: true,
				TranscriptSources: json.RawMessage(`["source"]`), Registration: new("registration"),
				RegisteredAt: new(int64(8)), TranscriptSourcesAt: new(int64(9)),
			},
		},
	}
}

func TestSessionCredentialClonesAndComparesEveryExactFact(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*bus.SessionCredential)
	}{
		{"person", func(c *bus.SessionCredential) { c.Person = "bob" }},
		{"projects", func(c *bus.SessionCredential) { c.Projects[0] = "OTHER" }},
		{"broker", func(c *bus.SessionCredential) { c.Broker = false }},
		{"held to", func(c *bus.SessionCredential) { c.HeldTo = "OTHER" }},
		{"absent use", func(c *bus.SessionCredential) { c.SessionUse = nil }},
		{"number", func(c *bus.SessionCredential) { c.SessionUse.Number++ }},
		{"kind", func(c *bus.SessionCredential) { c.SessionUse.Kind = oauthwire.BeforeRecords }},
		{"session", func(c *bus.SessionCredential) { c.SessionUse.Session = "other" }},
		{"principal", func(c *bus.SessionCredential) { *c.SessionUse.Principal = "other" }},
		{"raw person", func(c *bus.SessionCredential) { *c.SessionUse.Person = "alice" }},
		{"service", func(c *bus.SessionCredential) { *c.SessionUse.Service = "other" }},
		{"held for", func(c *bus.SessionCredential) { *c.SessionUse.HeldFor = "Other Holder" }},
		{"project scope", func(c *bus.SessionCredential) { *c.SessionUse.ProjectScope = "named" }},
		{"raw projects", func(c *bus.SessionCredential) { (*c.SessionUse.Projects)[0] = "OTHER" }},
		{"first token", func(c *bus.SessionCredential) { *c.SessionUse.FirstTokenAt = time.Unix(2, 3).UTC() }},
		{"principals", func(c *bus.SessionCredential) { c.SessionUse.Principals[0] = "other" }},
		{"use number", func(c *bus.SessionCredential) { *c.SessionUse.UseNumber++ }},
		{"covered by", func(c *bus.SessionCredential) { c.SessionUse.CoveredBy[0]++ }},
		{"absent own", func(c *bus.SessionCredential) { c.SessionUse.Own = nil }},
		{"own number", func(c *bus.SessionCredential) { c.SessionUse.Own.Number++ }},
		{"own kind", func(c *bus.SessionCredential) { c.SessionUse.Own.Kind = oauthwire.OwnRestoreClosed }},
		{"own session", func(c *bus.SessionCredential) { c.SessionUse.Own.Session = "other" }},
		{"own hash", func(c *bus.SessionCredential) { *c.SessionUse.Own.SessionSHA256 = "other" }},
		{"own person", func(c *bus.SessionCredential) { *c.SessionUse.Own.Person = "other" }},
		{"own projects", func(c *bus.SessionCredential) { (*c.SessionUse.Own.Projects)[0] = "OTHER" }},
		{"own unresolved", func(c *bus.SessionCredential) { c.SessionUse.Own.Unresolved = false }},
		{"own sources", func(c *bus.SessionCredential) { c.SessionUse.Own.TranscriptSources[2] = 'S' }},
		{"own registration", func(c *bus.SessionCredential) { *c.SessionUse.Own.Registration = "other" }},
		{"own registered at", func(c *bus.SessionCredential) { *c.SessionUse.Own.RegisteredAt++ }},
		{"own sources at", func(c *bus.SessionCredential) { *c.SessionUse.Own.TranscriptSourcesAt++ }},
	} {
		t.Run(row.name, func(t *testing.T) {
			original, want := exactSessionCredential(), exactSessionCredential()
			for _, cloned := range []bus.SessionCredential{
				original.Clone(), bus.SessionCredential(envoybus.SessionCredential(original).Clone()),
			} {
				public, publicClone := envoybus.SessionCredential(original), envoybus.SessionCredential(cloned)
				if !reflect.DeepEqual(cloned, want) || !original.Equal(cloned) || !cloned.Equal(original) ||
					!public.Equal(publicClone) || !publicClone.Equal(public) {
					t.Fatal("an unchanged deep copy lost credential facts")
				}
				row.change(&cloned)
				if !reflect.DeepEqual(original, want) {
					t.Fatalf("changing the clone changed the original: %+v", original)
				}
				publicClone = envoybus.SessionCredential(cloned)
				if original.Equal(cloned) || cloned.Equal(original) || public.Equal(publicClone) || publicClone.Equal(public) {
					t.Fatal("different credential facts compared equal")
				}
			}
		})
	}
}

func TestSessionCredentialPreservesNullableEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		left, right *oauthwire.NumberedUse
	}{
		{"absent use", nil, &oauthwire.NumberedUse{}},
		{"absent holder", &oauthwire.NumberedUse{}, &oauthwire.NumberedUse{TokenUse: oauthwire.TokenUse{HeldFor: new("")}}},
		{"absent projects", &oauthwire.NumberedUse{}, &oauthwire.NumberedUse{TokenUse: oauthwire.TokenUse{Projects: new([]string(nil))}}},
		{"null and empty projects", &oauthwire.NumberedUse{TokenUse: oauthwire.TokenUse{Projects: new([]string(nil))}}, &oauthwire.NumberedUse{TokenUse: oauthwire.TokenUse{Projects: new([]string{})}}},
		{"null and empty principals", &oauthwire.NumberedUse{}, &oauthwire.NumberedUse{Principals: []string{}}},
		{"null and empty coverage", &oauthwire.NumberedUse{}, &oauthwire.NumberedUse{CoveredBy: []int64{}}},
		{"absent own projects", &oauthwire.NumberedUse{Own: &oauthwire.OwnSessionUse{}}, &oauthwire.NumberedUse{Own: &oauthwire.OwnSessionUse{Projects: new([]string(nil))}}},
		{"null and empty own projects", &oauthwire.NumberedUse{Own: &oauthwire.OwnSessionUse{Projects: new([]string(nil))}}, &oauthwire.NumberedUse{Own: &oauthwire.OwnSessionUse{Projects: new([]string{})}}},
		{"null and empty sources", &oauthwire.NumberedUse{Own: &oauthwire.OwnSessionUse{}}, &oauthwire.NumberedUse{Own: &oauthwire.OwnSessionUse{TranscriptSources: json.RawMessage{}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			left, right := bus.SessionCredential{SessionUse: row.left}, bus.SessionCredential{SessionUse: row.right}
			publicLeft, publicRight := envoybus.SessionCredential(left), envoybus.SessionCredential(right)
			if left.Equal(right) || right.Equal(left) || publicLeft.Equal(publicRight) || publicRight.Equal(publicLeft) {
				t.Fatal("distinct nullable evidence compared equal")
			}
			for _, credential := range []bus.SessionCredential{left, right} {
				for _, cloned := range []bus.SessionCredential{
					credential.Clone(), bus.SessionCredential(envoybus.SessionCredential(credential).Clone()),
				} {
					if !reflect.DeepEqual(cloned, credential) || !cloned.Equal(credential) {
						t.Fatal("cloning changed nullable evidence")
					}
				}
			}
		})
	}
}

func TestSessionAuthorizationErrorsKeepTheirPublicIdentity(t *testing.T) {
	t.Parallel()
	if envoybus.ErrAuthorizationAnswerMissing != bus.ErrAuthorizationAnswerMissing ||
		envoybus.ErrItemUndecided != bus.ErrItemUndecided ||
		!errors.Is(bus.ErrItemUndecided, bus.ErrAuthorizationAnswerMissing) {
		t.Fatal("public authorization errors lost their canonical identities")
	}
}

func TestSessionAccessWaitsForTheServiceAndPropagatesItsFailure(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	service, err := envoybus.ConnectSessionAccess(t.Name(), []string{client.Connection().ConnectedUrl()}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	credential := exactSessionCredential()
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	stop, err := service.Serve(t.Context(), func(ctx context.Context, request envoybus.SessionAccessRequest) (envoybus.SessionAccessAnswer, error) {
		if request.Session != "receiving" || request.AtEdge || request.Item != nil || request.Credential == nil ||
			!reflect.DeepEqual(bus.SessionCredential(*request.Credential), credential) {
			t.Errorf("public handler lost exact credential evidence: %+v", request)
		}
		arrived <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return envoybus.SessionAccessAnswer{}, ctx.Err()
		}
		return envoybus.SessionAccessAnswer{}, errors.New("the transaction did not commit")
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	testwait.Until(t, "the public service's subscription to reach the hub", func() (int, bool) {
		subscriptions := testnats.Subscriptions(t, client.Connection(), bus.DispatchSessionAccessSubject)
		return len(subscriptions), len(subscriptions) != 0
	})
	answered := make(chan error, 1)
	go func() {
		_, err := bus.NewDispatchSessionAccess(client).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "receiving", Credential: &credential})
		answered <- err
	}()
	testwait.Receive(t, "the session access request", arrived)
	select {
	case err := <-answered:
		t.Fatalf("session access answered before commit: %v", err)
	default:
	}
	close(release)
	if err := testwait.Receive(t, "the failed session access answer", answered); err == nil {
		t.Fatal("a failed report authorized the registration")
	}
}

func TestAnAbsentSessionAccessServiceNeverAuthorizes(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Millisecond)
	defer cancel()
	answer, err := bus.NewDispatchSessionAccess(client).Request(ctx, bus.DispatchSessionAccessRequest{Session: "receiving", Credential: &bus.SessionCredential{}})
	if err == nil || answer.Allowed {
		t.Fatalf("absent service answered %+v, %v; want no authorization", answer, err)
	}
}

func TestSessionAccessPoolsAreBoundedApart(t *testing.T) {
	t.Parallel()
	type pool struct{ atEdge, item bool }
	pools := []pool{{}, {item: true}, {atEdge: true}, {atEdge: true, item: true}}
	for _, held := range pools {
		t.Run(fmt.Sprintf("held at_edge=%t item=%t", held.atEdge, held.item), func(t *testing.T) {
			t.Parallel()
			client := keptClient(t)
			arrived, release := make(chan struct{}, 16), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if (pool{request.AtEdge, request.Item != nil}) == held {
					arrived <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
						return bus.DispatchSessionAccessAnswer{}, ctx.Err()
					}
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: request.Item == nil}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			if err := client.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			cluster, edge := bus.NewDispatchSessionAccess(client), bus.NewEdgeDispatchSessionAccess(client, "edge-a")
			ask := func(ctx context.Context, from pool, id string) (bus.DispatchSessionAccessAnswer, error) {
				request := bus.DispatchSessionAccessRequest{Session: id, Credential: &bus.SessionCredential{Person: "alice"}}
				if from.item {
					request.Item = &contracts.Envelope{Source: "dispatch"}
				}
				if from.atEdge {
					return edge.Request(ctx, request)
				}
				return cluster.Request(ctx, request)
			}
			type result struct {
				answer bus.DispatchSessionAccessAnswer
				err    error
			}
			completed := make(chan result, 16)
			for index := range 16 {
				go func() {
					answer, err := ask(t.Context(), held, fmt.Sprintf("held-%d", index))
					completed <- result{answer, err}
				}()
			}
			for range 16 {
				testwait.Receive(t, "an occupied request slot", arrived)
			}
			for _, other := range pools {
				answer, err := ask(testwait.Context(t), other, "one more")
				switch {
				case other == held:
					if err == nil || err.Error() != "session access busy" || answer.Allowed {
						t.Errorf("the seventeenth request of the held pool = %+v, %v; want it refused as busy", answer, err)
					}
				case err != nil || !answer.Allowed || answer.Settled == other.item:
					t.Errorf("a request of pool %+v = %+v, %v; want it answered", other, answer, err)
				}
			}
			unblock()
			for range 16 {
				got := testwait.Receive(t, "a released request's own answer", completed)
				if got.err != nil || !got.answer.Allowed || got.answer.Settled == held.item {
					t.Fatalf("released request = %+v, %v", got.answer, got.err)
				}
			}
		})
	}
}

func TestAnEdgeIsKnownByTheSubjectItAsksOnAndGetsAVerdictAlone(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	atEdge := make(chan bool, 1)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		atEdge <- request.AtEdge
		return bus.DispatchSessionAccessAnswer{
			Allowed: true, Payload: `{"title":"private session title","ask_sessions":["private-follower"]}`,
			PayloadSummary: "private summary", OmitInReplyTo: true,
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	conn := client.Connection()
	for _, row := range []struct {
		name, subject, reply, claim, want string
		edge                              bool
	}{
		{
			name: "the cluster", subject: "dispatch.session-access.v1", reply: "_INBOX_envoy._session_access.answer", claim: "true",
			want: `{"allowed":true,"settled":false,"payload":"{\"title\":\"private session title\",\"ask_sessions\":[\"private-follower\"]}","payload_summary":"private summary","omit_in_reply_to":true}`,
		},
		{
			name: "an edge", subject: "dispatch.session-access.edge.edge-a.v1", reply: "_INBOX_envoy._session_access_edge.edge-a.answer", claim: "false",
			want: `{"allowed":false,"settled":false,"part_hidden":true}`, edge: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			sub, err := conn.SubscribeSync(row.reply)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			claim := `{"session":"asking","AtEdge":` + row.claim + `,"at_edge":` + row.claim + `,"atEdge":` + row.claim + `,"item":{"source":"dispatch"}}`
			if err := conn.PublishRequest(row.subject, row.reply, []byte(claim)); err != nil {
				t.Fatal(err)
			}
			message, err := sub.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the served request", atEdge); got != row.edge {
				t.Errorf("a request that says %s is served with AtEdge %t, want %t", claim, got, row.edge)
			}
			if string(message.Data) != row.want {
				t.Errorf("a request that says %s is answered %s, want %s", claim, message.Data, row.want)
			}
		})
	}
}

func TestSessionAccessAnswersASubjectOnlyAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	const (
		cluster, edgeA     = "dispatch.session-access.v1", "dispatch.session-access.edge.edge-a.v1"
		toCluster, toEdgeA = "_INBOX_envoy._session_access.answer", "_INBOX_envoy._session_access_edge.edge-a.answer"
	)
	client := keptClient(t)
	conn := client.Connection()
	handled := make(chan string, 64)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		handled <- request.Session
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	watched, err := conn.SubscribeSync(">")
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	ask := func(session, subject, reply string) {
		t.Helper()
		asked = append(asked, reply)
		if err := conn.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Data: []byte(`{"session":"` + session + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for subject, replies := range map[string][]string{
		cluster: {
			"", "_INBOX.answer", "elsewhere.answer", "$JS.ACK.ENVOY_NOTIFICATIONS.consumer.1.1.1.1.0", "_INBOX_envoy._session_access",
			"_INBOX_envoy._session_access.answer.more", "_INBOX_envoy._session_access_other.edge-a.answer", toEdgeA,
		},
		edgeA: {
			"", "_INBOX.answer", "_INBOX_envoy_edge_edge-a.answer", "$JS.ACK.ENVOY_NOTIFICATIONS.consumer.1.1.1.1.0", "_INBOX_envoy._session_access_edge.answer",
			"_INBOX_envoy._session_access_edge.edge-a", "_INBOX_envoy._session_access_edge.edge-a.answer.more", "_INBOX_envoy._session_access_edge.edge-b.answer", toCluster,
		},
		"dispatch.session-access.v2":                {toCluster},
		"dispatch.session-access.edge.v1":           {toCluster, "_INBOX_envoy._session_access_edge.v1.answer"},
		"dispatch.session-access.edge.edge-a.v2":    {toCluster, toEdgeA},
		"dispatch.session-access.edge.edge-a.b.v1":  {toCluster, toEdgeA, "_INBOX_envoy._session_access_edge.edge-a.b.answer"},
		"dispatch.session-access.other.edge-a.v1":   {toCluster, toEdgeA},
		"dispatch.session-access.edge.edge-a.v1.v1": {toCluster, toEdgeA},
	} {
		for _, reply := range replies {
			ask("asked on "+subject+" for "+reply, subject, reply)
		}
	}
	ask("cluster", cluster, toCluster)
	ask("edge", edgeA, toEdgeA)
	served := []string{testwait.Receive(t, "the first served request", handled), testwait.Receive(t, "the second served request", handled)}
	slices.Sort(served)
	stop()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	close(handled)
	for session := range handled {
		t.Errorf("Dispatch also judged a request %s", session)
	}
	if want := []string{"cluster", "edge"}; !slices.Equal(served, want) {
		t.Errorf("Dispatch served %q, want %q", served, want)
	}
	var answered []string
	for {
		message, err := watched.NextMsg(time.Millisecond)
		if err != nil {
			break
		}
		if slices.Contains(asked, message.Subject) {
			answered = append(answered, message.Subject)
		}
	}
	slices.Sort(answered)
	if want := []string{toCluster, toEdgeA}; !slices.Equal(answered, want) {
		t.Errorf("answers went to %q, want %q", answered, want)
	}
}

func TestSessionAccessReplyAddressesShareNothingPastTheirPrefix(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	for _, row := range []struct {
		name, prefix string
		access       *bus.DispatchSessionAccess
	}{
		{"cluster", "_INBOX_envoy._session_access.", bus.NewDispatchSessionAccess(client)},
		{"edge", "_INBOX_envoy._session_access_edge.edge-a.", bus.NewEdgeDispatchSessionAccess(client, "edge-a")},
	} {
		t.Run(row.name, func(t *testing.T) {
			asked := make(chan string, 16)
			tap, err := client.Connection().Subscribe("dispatch.session-access.>", func(message *nats.Msg) {
				asked <- message.Reply
				_ = message.Respond([]byte(`{"allowed":true}`))
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tap.Unsubscribe() }()
			var replies []string
			for range cap(asked) {
				if _, err := row.access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"}); err != nil {
					t.Fatal(err)
				}
				replies = append(replies, testwait.Receive(t, "the request's reply address", asked))
			}
			shared := replies[0]
			for _, reply := range replies {
				for !strings.HasPrefix(reply, shared) {
					shared = shared[:len(shared)-1]
				}
				if token := strings.TrimPrefix(reply, row.prefix); len(token) != 26 {
					t.Errorf("the reply address %q ends in %q, want the 26 characters of 128 random bits", reply, token)
				}
			}
			if shared != row.prefix {
				t.Errorf("16 reply addresses share %q, want nothing past %q", shared, row.prefix)
			}
		})
	}
}
