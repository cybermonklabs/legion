package bus_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session reply subject is <inbox>.<session id>.<token>, the token 26 characters of
// crypto/rand.Text and new on every call, and the session's grant entry admits it and no other
// session's.
func TestASessionReplySubjectNamesItsSessionAndARandomToken(t *testing.T) {
	t.Parallel()
	inbox := natsgo.NewInbox()
	first, second := bus.SessionReplySubject(inbox, "ses_one"), bus.SessionReplySubject(inbox, "ses_one")
	for _, reply := range []string{first, second} {
		token, ok := strings.CutPrefix(reply, inbox+".ses_one.")
		if !ok || len(token) != 26 || strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			t.Fatalf("reply subject %q, want %s.ses_one.<26 characters of base32>", reply, inbox)
		}
	}
	if first == second {
		t.Fatalf("two reply subjects of one session are both %q", first)
	}
	if !bus.SubjectContains(bus.SessionReplies("ses_one"), first) {
		t.Fatalf("%s does not admit %s", bus.SessionReplies("ses_one"), first)
	}
	if bus.SubjectContains(bus.SessionReplies("ses_two"), first) {
		t.Fatalf("%s admits ses_one's %s", bus.SessionReplies("ses_two"), first)
	}
}

// An edge-bound session's subjects spell the agent token's id and the session's id: its relay
// subject is notifications.envoy.deliver.<token id>.<session id>, two tokens after the prefix where
// a session's plain relay subject has one, and its reply subject <inbox>.<token id>.<session
// id>.<token>, the token 26 characters of crypto/rand.Text and new on every call. The publish entry
// of that token and session admits its reply subjects, and neither another token's nor another
// session's, nor a session's plain reply subject; the session's plain relay subject and its plain
// reply entry reach neither of its edge-bound subjects. Each builder answers an error naming the
// id, and no subject, for an id that is not one subject token, in either place; the reply
// subject's builder does for an inbox that is not _INBOX. and one token too.
func TestEdgeBoundSessionSubjectsSpellTheTokenAndTheSession(t *testing.T) {
	t.Parallel()
	const tokenID, sessionID = "00000000-0000-4000-8000-000000000001", "ses_one"
	deliver := mustEdgeSubject(t)(bus.EdgeDeliverSubject(tokenID, sessionID))
	if deliver != "notifications.envoy.deliver."+tokenID+"."+sessionID {
		t.Fatalf("EdgeDeliverSubject(%q, %q) = %q, want notifications.envoy.deliver.%s.%s", tokenID, sessionID, deliver, tokenID, sessionID)
	}
	if bus.SubjectContains(bus.DeliverSubject(sessionID), deliver) || bus.SubjectContains(deliver, bus.DeliverSubject(sessionID)) {
		t.Fatalf("the plain relay subject %s and the edge-bound %s reach each other", bus.DeliverSubject(sessionID), deliver)
	}
	if mustEdgeSubject(t)(bus.EdgeDeliverSubject("tok-two", sessionID)) == deliver || mustEdgeSubject(t)(bus.EdgeDeliverSubject(tokenID, "ses_two")) == deliver {
		t.Fatalf("another token's or another session's relay subject is %s", deliver)
	}

	inbox := natsgo.NewInbox()
	first, second := mustEdgeSubject(t)(bus.EdgeSessionReplySubject(inbox, tokenID, sessionID)), mustEdgeSubject(t)(bus.EdgeSessionReplySubject(inbox, tokenID, sessionID))
	for _, reply := range []string{first, second} {
		token, ok := strings.CutPrefix(reply, inbox+"."+tokenID+"."+sessionID+".")
		if !ok || len(token) != 26 || strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			t.Fatalf("reply subject %q, want %s.%s.%s.<26 characters of base32>", reply, inbox, tokenID, sessionID)
		}
	}
	if first == second {
		t.Fatalf("two reply subjects of one edge-bound session are both %q", first)
	}
	own := mustEdgeSubject(t)(bus.EdgeSessionReplies(tokenID, sessionID))
	if own != "_INBOX.*."+tokenID+"."+sessionID+".>" {
		t.Fatalf("EdgeSessionReplies(%q, %q) = %q, want _INBOX.*.%s.%s.>", tokenID, sessionID, own, tokenID, sessionID)
	}
	if !bus.SubjectContains(own, first) {
		t.Fatalf("%s does not admit %s", own, first)
	}
	for _, other := range []string{mustEdgeSubject(t)(bus.EdgeSessionReplies("tok-two", sessionID)), mustEdgeSubject(t)(bus.EdgeSessionReplies(tokenID, "ses_two")), bus.SessionReplies(sessionID)} {
		if bus.SubjectContains(other, first) {
			t.Fatalf("%s admits %s, the reply subject of session %s under token %s", other, first, sessionID, tokenID)
		}
	}
	if plain := bus.SessionReplySubject(inbox, sessionID); bus.SubjectContains(own, plain) {
		t.Fatalf("%s admits the plain reply subject %s", own, plain)
	}

	for _, bad := range []string{"", "a.b", "*", ">", "a b", "a\tb", "a\x00b"} {
		if !bus.SubjectToken(tokenID) || bus.SubjectToken(bad) {
			t.Fatalf("SubjectToken takes %q or refuses %q", bad, tokenID)
		}
		for _, ids := range [][2]string{{bad, sessionID}, {tokenID, bad}} {
			for name, build := range map[string]func() (string, error){
				"EdgeDeliverSubject":      func() (string, error) { return bus.EdgeDeliverSubject(ids[0], ids[1]) },
				"EdgeSessionReplySubject": func() (string, error) { return bus.EdgeSessionReplySubject(inbox, ids[0], ids[1]) },
				"EdgeSessionReplies":      func() (string, error) { return bus.EdgeSessionReplies(ids[0], ids[1]) },
			} {
				if got, err := build(); got != "" || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", bad)) {
					t.Fatalf("%s(%q, %q) = %q, %v; want no subject and an error naming %q", name, ids[0], ids[1], got, err, bad)
				}
			}
		}
	}
	for _, bad := range []string{"", "_INBOX", "_INBOX.", "_INBOX.a.b", "_INBOX.*", "relay.reply"} {
		if got, err := bus.EdgeSessionReplySubject(bad, tokenID, sessionID); got != "" || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", bad)) {
			t.Fatalf("EdgeSessionReplySubject(%q, %q, %q) = %q, %v; want no subject and an error naming the inbox", bad, tokenID, sessionID, got, err)
		}
	}
}

// mustEdgeSubject is a check of an edge-bound session's subject builder that refuses nothing in
// its row: it fails the test on a builder's error and answers the subject.
func mustEdgeSubject(t *testing.T) func(string, error) string {
	return func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("an edge-bound session's subject of ids that are subject tokens: %v", err)
		}
		return subject
	}
}

// ParseEdgeSessionReply reads every reply subject EdgeSessionReplySubject makes back to the inbox,
// the token's id, the session's id and the frame's token it was made of, and reads nothing else as
// one: a session's plain reply subject (one token fewer), a subject with a token past the frame's,
// one under another prefix, one with an empty token and one with a wildcard. The control is the
// round trip, which a parser that refused everything would fail.
func TestAnEdgeSessionReplySubjectReadsBackAsWhatItWasMadeOf(t *testing.T) {
	t.Parallel()
	const tokenID, sessionID = "00000000-0000-4000-8000-000000000001", "ses_one"
	inbox := natsgo.NewInbox()
	reply := mustEdgeSubject(t)(bus.EdgeSessionReplySubject(inbox, tokenID, sessionID))
	got, ok := bus.ParseEdgeSessionReply(reply)
	if !ok || got.Inbox != inbox || got.TokenID != tokenID || got.SessionID != sessionID || reply != inbox+"."+tokenID+"."+sessionID+"."+got.Token {
		t.Fatalf("ParseEdgeSessionReply(%q) = %+v, %t; want inbox %s, token id %s, session %s and the frame's token", reply, got, ok, inbox, tokenID, sessionID)
	}
	for _, refused := range []string{
		bus.SessionReplySubject(inbox, sessionID),
		reply + ".more",
		"relay.reply." + tokenID + "." + sessionID + "." + got.Token,
		strings.TrimPrefix(reply, "_"),
		inbox + "." + tokenID + ".." + got.Token,
		inbox + "." + tokenID + "." + sessionID + ".",
		inbox + ".*." + sessionID + "." + got.Token,
		inbox + "." + tokenID + ".>",
		"_INBOX." + tokenID + "." + sessionID + "." + got.Token,
		"",
	} {
		if parsed, ok := bus.ParseEdgeSessionReply(refused); ok {
			t.Errorf("ParseEdgeSessionReply(%q) = %+v, want no edge-bound session's reply", refused, parsed)
		}
	}
}

// A user whose one publish entry under _INBOX. is a session's (SessionReplies) publishes to that
// session's reply subjects and to no other _INBOX. subject: not another session's, not a plain
// inbox (_INBOX.<id>, which the listener's connection probe asked on before), not nats.go's request
// inbox (_INBOX.<id>.<token>, which Dispatch's agent stream replay asked on before) or the relay's
// old counter token (_INBOX.<id>.<n>, the same shape), and not the session's id with nothing after
// it. The server enforces it: a watcher on _INBOX.> hears exactly the admitted publishes, a second
// admitted one sent after the refused ones among them, and the session's connection is told of
// every refusal, which is the control that the refusals are the grant's and the watcher is not
// deaf.
func TestASessionsReplyGrantAdmitsItsOwnReplySubjectsAlone(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	config := fmt.Sprintf(`authorization {
  users = [
    { user: watcher, password: watcher }
    { nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { allow: ["nothing.here"] } } }
  ]
}
`, public, bus.SessionReplies("ses_one"))
	_, uri := testnats.StartConfig(t, config, nil, false)
	watcher, err := testnats.AwaitConnectSeed(t, uri, "", natsgo.UserInfo("watcher", "watcher"))
	if err != nil {
		t.Fatalf("connect the watcher: %v", err)
	}
	t.Cleanup(watcher.Close)
	heard, err := watcher.SubscribeSync(natsgo.InboxPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe the watcher: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watcher: %v", err)
	}
	var mu sync.Mutex
	var refused []string
	session, err := testnats.AwaitConnectSeed(t, uri, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		mu.Lock()
		defer mu.Unlock()
		refused = append(refused, err.Error())
	}))
	if err != nil {
		t.Fatalf("connect the session: %v", err)
	}
	t.Cleanup(session.Close)

	inbox := natsgo.NewInbox()
	own := bus.SessionReplySubject(inbox, "ses_one")
	others := []string{
		bus.SessionReplySubject(inbox, "ses_two"),
		inbox,
		inbox + ".rH8xg2hl",
		inbox + ".1",
		inbox + ".ses_one",
	}
	// A second reply subject of the session's own, published after the others: one connection's
	// publishes reach a subscriber in the order they were sent, so the watcher hearing it next is
	// the proof that none of the others reached it before it.
	marker := bus.SessionReplySubject(inbox, "ses_one")
	for _, subject := range append(append([]string{own}, others...), marker) {
		if err := session.Publish(subject, []byte("done")); err != nil {
			t.Fatalf("publish to %s: %v", subject, err)
		}
	}
	if err := session.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the session: %v", err)
	}
	// No span of its own: the delivery can come late on a loaded machine with nothing wrong.
	for _, want := range []string{own, marker} {
		msg, err := heard.NextMsgWithContext(testwait.Context(t))
		if err != nil || msg.Subject != want {
			t.Fatalf("the watcher heard %v (%v), want the session's own reply subject %s, and no refused subject before the marker sent after them", msg, err, want)
		}
	}
	got := testwait.Until(t, fmt.Sprintf("the server to refuse each of %v (the last read is the refusals)", others), func() ([]string, bool) {
		mu.Lock()
		got := slices.Clone(refused)
		mu.Unlock()
		missing := slices.DeleteFunc(slices.Clone(others), func(subject string) bool {
			return slices.ContainsFunc(got, func(text string) bool {
				return strings.Contains(text, `Permissions Violation for Publish to "`+subject+`"`)
			})
		})
		return got, len(missing) == 0
	})
	if len(got) != len(others) {
		t.Fatalf("the server refused %v; want exactly one refusal for each of %v", got, others)
	}
}
