package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// identifierSelectActor is the actor B stores on an event: its kind ("session" or "user") and id.
type identifierSelectActor struct {
	Kind, ID string
}

// sameSession reports whether a is the session id: model.Actor.SameAs of a and that session
// (model/model.go:370-378 at 58d974a3), which compares the kind and then the id.
func (a identifierSelectActor) sameSession(id string) bool {
	return a.Kind == "session" && a.ID == id
}

// identifierSelectEvent is one event a write's answer names, as B's selection reads it: its type;
// events.notify; whether it has an owner (an issue, document or project: a write event with none
// gets no route, outbox/write_recipients.go:50-51,87-90 at 58d974a3) and whether that owner is an
// issue; a message.created or message.answered whose payload names a target (targeted); an
// ask.edited or ask.resolved whose payload is quiet; and a comment event whose payload names an
// ask_id (on an ask).
type identifierSelectEvent struct {
	Kind     string
	Notify   bool
	Owned    bool
	OnIssue  bool
	Targeted bool
	Quiet    bool
	OnAsk    bool
}

// identifierRecipientSeeds is what a refusal-build builder's seeds give B's recipient selection
// for the request it builds: the events B's answer names, and each value the selection rules read
// from stored rows, as the builder seeded them. A builder fills it only where its seeds name no
// mention, no suppressed route and no role: identifierSelectRecipients predicts none of those.
type identifierRecipientSeeds struct {
	// Events are the events B's answer names (the ids its handler passes writeRecipients), in id
	// order, as the route's handler code appends them; each kind is held to the route's reach in
	// the route event census.
	Events []identifierSelectEvent
	// Unknown is a route whose answer gives an unknown audience by its own code: an interrupt, a
	// deploy's create, a started rewrite.
	Unknown bool
	// Actor is the actor B stores on the events.
	Actor identifierSelectActor
	// Route is the owning issue's route as stored, "session:<id>" or "" for none.
	Route string
	// Claimant is the session whose claim the owning issue holds when the events are selected.
	Claimant string
	// PrimaryDocumentAuthors are the sessions credited on the issue's primary documents where the
	// issue's route and claimant reach the spec credits (threadreach.ReachesSpecCredits).
	PrimaryDocumentAuthors []string
	// AuthorSessions are the sessions the event's author route reads (addAuthorRoutes): a reply's
	// thread recipients or a document comment's credited authors, a resolved or reopened comment's
	// root author, the author of the message replied to, or the session a follower or subscription
	// event names.
	AuthorSessions []string
	// AskFollowers are the sessions following the ask, in the order they followed it.
	AskFollowers []string
	// NamedTargets are the routes an answer's payload names ("session:<id>").
	NamedTargets []string
	// PreviousClaimant is the session the event's previous_claim.actor names.
	PreviousClaimant string
	// Subscribers are the sessions whose interests match one of the events' owner subjects.
	Subscribers []string
	// Deliveries are the delivery attempts the comment or message's deliveries rows hold after the
	// write, as an answer names them (Kept where the row is queued).
	Deliveries []expectedRecipientAttempt
	// MintedMessage is the member of B's answer that names the message the write minted, as object
	// keys and array indexes joined by "." ("id" for an agent's message, "recipients.0.message.id"
	// for a broadcast to one session). A delivery whose ItemID is "" is that message's.
	MintedMessage string
	// ThreadRepliers are the logins of the people who replied in the event's thread and did not
	// dismiss it (user_threads.replied_at set, dismissed_at null).
	ThreadRepliers []string
	// DirectRoot is the root of the conversation the event's message is in, where that root is a
	// person's message to a session with no issue and nothing it replies to; nil otherwise.
	DirectRoot *identifierDirectRoot
	// AnswerUser is the login an ask.answered payload names as its answer's user, "" for none.
	AnswerUser string
	// AskPerson is the person the ask is asked of where the Inbox still lists the ask after the
	// write, "" otherwise.
	AskPerson string
}

// identifierSelectRecipients is the items of the write_recipients value B's answer carries for
// seeds, predicted by B's selection rules as written at 58d974a3, never by B's code. Each line
// cited holds at e510ed74 too; only the direct conversation's person differs there
// (identifierRecordedRecipients). Per event, in
// the answer's order (api/write_recipients.go writeRecipients, :234-325): the routed sessions of
// outbox/publisher.go selectEventDestinations (:1332-1371), a destination once per event
// (:1180-1189); then subscribed sessions (:267-287); then the recorded recipients of
// addRecordedWriteRecipients (:327-427). Across events an item is named once, a second naming
// merging its attempts (:249-262, mergeWriteRecipientAttempts :666-678). An error names a seed the
// rules predict nothing for: a role route, a named role or a delivery to a role.
func identifierSelectRecipients(seeds identifierRecipientSeeds) ([]expectedRecipientItem, error) {
	for _, attempt := range seeds.Deliveries {
		if !strings.HasPrefix(attempt.Target, "session:") {
			return nil, fmt.Errorf("the delivery to %q is no session's, which the prediction does not follow", attempt.Target)
		}
	}
	items := []expectedRecipientItem{}
	index := map[string]int{}
	add := func(item expectedRecipientItem) {
		key := item.Kind + ":" + item.ID
		if i, seen := index[key]; seen {
			items[i].Attempts = identifierMergeAttempts(items[i].Attempts, item.Attempts)
			return
		}
		index[key] = len(items)
		items = append(items, item)
	}
	for _, ev := range seeds.Events {
		routed, err := identifierSelectRouted(ev, seeds)
		if err != nil {
			return nil, err
		}
		for _, session := range routed {
			add(expectedRecipientItem{Kind: "session", ID: session, State: "routed"})
		}
		// Interests are read for the owner subjects, skipping the event's own session actor
		// (:267-287); an event with no owner has no subject (outbox/write_recipients.go:87-90).
		if ev.Owned && ev.Kind != "message.withdrawn" {
			for _, session := range seeds.Subscribers {
				if !seeds.Actor.sameSession(session) {
					add(expectedRecipientItem{Kind: "session", ID: session, State: "subscribed"})
				}
			}
		}
		for _, item := range identifierRecordedRecipients(ev, seeds) {
			add(item)
		}
	}
	return items, nil
}

// identifierSelectRouted is the sessions selectEventDestinations routes ev to, in its order
// (outbox/publisher.go:1332-1371): where ev notifies and is not a targeted message, the owner's
// route (addRoute :1385-1402), the claimant (addClaimantRoute :1427-1432), the primary document
// authors (addPrimaryDocumentAuthors :1565-1588) and the author routes (addAuthorRoutes
// :1725-1901); then, whatever Notify says, the ask's followers (addFollowerRoutes :1491-1519), the
// answer's named sessions (addAnswerParties :1535-1551) and the previous claimant
// (addPreviousClaimant :1439-1448). An event with no owner, or a withdrawal, has none
// (outbox/write_recipients.go:87-90).
func identifierSelectRouted(ev identifierSelectEvent, seeds identifierRecipientSeeds) ([]string, error) {
	if !ev.Owned || ev.Kind == "message.withdrawn" {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{}
	addOnce := func(session string) {
		if !seen[session] {
			seen[session] = true
			out = append(out, session)
		}
	}
	// recipientFilter.keep (outbox/recipients.go:152-159): once, and never the actor's session.
	others := func(sessions []string) []string {
		var kept []string
		filtered := map[string]bool{}
		for _, session := range sessions {
			if !filtered[session] && !seeds.Actor.sameSession(session) {
				filtered[session] = true
				kept = append(kept, session)
			}
		}
		return kept
	}
	if ev.Notify && !ev.Targeted {
		switch kind, id, _ := strings.Cut(seeds.Route, ":"); {
		case seeds.Route == "":
		case kind == "session":
			addOnce(id)
		default:
			return nil, fmt.Errorf("the route %q is no session's, which the prediction does not follow", seeds.Route)
		}
		if identifierTakesClaimantRoute(ev, seeds) {
			addOnce(seeds.Claimant)
		}
		if ev.OnIssue && slices.Contains([]string{"comment.created", "comment.edited", "comment.deleted"}, ev.Kind) {
			for _, session := range others(seeds.PrimaryDocumentAuthors) {
				addOnce(session)
			}
		}
		if identifierTakesAuthorRoute(ev) {
			for _, session := range others(seeds.AuthorSessions) {
				addOnce(session)
			}
		}
	}
	if identifierTakesFollowerRoute(ev) {
		// addFollowerRoutes skips each follower that is the actor (:1512-1514).
		for _, session := range seeds.AskFollowers {
			if !seeds.Actor.sameSession(session) {
				addOnce(session)
			}
		}
	}
	if ev.Kind == "ask.answered" {
		for _, target := range seeds.NamedTargets {
			kind, id, _ := strings.Cut(target, ":")
			if kind != "session" {
				return nil, fmt.Errorf("the answer names %q, which the prediction does not follow", target)
			}
			addOnce(id)
		}
	}
	if (ev.Kind == "issue.claimed" || ev.Kind == "issue.released") && seeds.PreviousClaimant != "" && !seeds.Actor.sameSession(seeds.PreviousClaimant) {
		addOnce(seeds.PreviousClaimant)
	}
	return out, nil
}

// identifierTakesClaimantRoute is takesClaimantRoute (outbox/recipients.go:123-134): a person's
// event of one of these kinds on an issue a session claims.
func identifierTakesClaimantRoute(ev identifierSelectEvent, seeds identifierRecipientSeeds) bool {
	if !ev.OnIssue || seeds.Actor.Kind != "user" || seeds.Claimant == "" {
		return false
	}
	return slices.Contains([]string{"ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted"}, ev.Kind)
}

// identifierTakesAuthorRoute is whether addAuthorRoutes reads an author for ev's kind
// (outbox/publisher.go:1802-1897): a comment's create, edit or delete not on an ask, a comment's
// resolution or reopening, a message's create, answer, edit or delete, a follower or subscription
// change, and a person's edit of a document.
func identifierTakesAuthorRoute(ev identifierSelectEvent) bool {
	switch ev.Kind {
	case "comment.created", "comment.edited", "comment.deleted":
		return !ev.OnAsk
	case "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted",
		"subscription.removed", "ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
		"artifact.human_edited":
		return true
	}
	return false
}

// identifierTakesFollowerRoute is whether addFollowerRoutes reads the ask's followers for ev
// (outbox/publisher.go:1493-1502): an ask's edit or resolution that is not quiet, its answer or
// hand-back, and a comment event on the ask.
func identifierTakesFollowerRoute(ev identifierSelectEvent) bool {
	switch ev.Kind {
	case "ask.edited", "ask.resolved":
		return !ev.Quiet
	case "ask.answered", "ask.handed_back":
		return true
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		return ev.OnAsk
	}
	return false
}

// identifierDirectRoot is a person's direct message to a session: its author's login, its body, and
// whether a delivery of it was accepted as the session's user turn.
type identifierDirectRoot struct {
	Author      string
	Body        string
	TakenAsTurn bool
}

// identifierRecordedRecipients is addRecordedWriteRecipients for ev (api/write_recipients.go
// :327-427): a comment's or message's delivery attempts as attempted sessions, Kept where queued
// (:330-404); then addHumanWriteRecipients (:585-664): for a new comment, answer or message, each
// person who replied in its thread but the writer, by login (:597-638), and for a session's message
// in no issue, the person whose direct message roots its conversation, unless that root is a '/'
// or '!' command a delivery took as a user turn (:640-662; myAgentRootFilter,
// api/replies_agent.go:118-131, at 58d974a3: whichever session writes the message, where e510ed74
// named the person only for the session the root targets); then the person an ask is asked of
// while the Inbox lists it (:406-426).
func identifierRecordedRecipients(ev identifierSelectEvent, seeds identifierRecipientSeeds) []expectedRecipientItem {
	var out []expectedRecipientItem
	switch ev.Kind {
	case "comment.created", "comment.delivery", "message.created", "message.delivery":
		for _, attempt := range seeds.Deliveries {
			session, _ := strings.CutPrefix(attempt.Target, "session:")
			attempt.Kept = attempt.State == "queued"
			out = append(out, expectedRecipientItem{Kind: "session", ID: session, State: "attempted", Attempts: []expectedRecipientAttempt{attempt}})
		}
	}
	message := ev.Kind == "message.created" || ev.Kind == "message.answered"
	if message || ev.Kind == "comment.created" || ev.Kind == "comment.answered" || ev.Kind == "ask.answered" {
		writer := ""
		if seeds.Actor.Kind == "user" {
			writer = strings.ToLower(seeds.Actor.ID)
		}
		if ev.Kind == "ask.answered" && seeds.AnswerUser != "" {
			writer = strings.ToLower(seeds.AnswerUser)
		}
		for _, login := range slices.Sorted(slices.Values(seeds.ThreadRepliers)) {
			if login != writer {
				out = append(out, expectedRecipientItem{Kind: "person", ID: login, State: "inbox"})
			}
		}
	}
	if root := seeds.DirectRoot; message && !ev.OnIssue && seeds.Actor.Kind == "session" && root != nil {
		command := strings.HasPrefix(root.Body, "/") || strings.HasPrefix(root.Body, "!")
		if !(command && root.TakenAsTurn) {
			out = append(out, expectedRecipientItem{Kind: "person", ID: strings.ToLower(root.Author), State: "inbox"})
		}
	}
	if seeds.AskPerson != "" && (strings.HasPrefix(ev.Kind, "ask.") || ev.OnAsk) {
		out = append(out, expectedRecipientItem{Kind: "person", ID: seeds.AskPerson, State: "inbox"})
	}
	return out
}

// identifierMergeAttempts is mergeWriteRecipientAttempts (api/write_recipients.go:666-678): an
// attempt of the same item, target and number replaces the earlier one; any other is appended.
func identifierMergeAttempts(existing, incoming []expectedRecipientAttempt) []expectedRecipientAttempt {
	for _, next := range incoming {
		i := slices.IndexFunc(existing, func(prior expectedRecipientAttempt) bool {
			return prior.ItemID == next.ItemID && prior.Target == next.Target && prior.Attempt == next.Attempt
		})
		if i >= 0 {
			existing[i] = next
		} else {
			existing = append(existing, next)
		}
	}
	return existing
}

// identifierSeededPrediction is the prediction of B's answer from seeds: the events it names, each
// bound to B's row of its kind, the items identifierSelectRecipients predicts, and known unless the
// route answers an unknown audience.
func identifierSeededPrediction(seeds identifierRecipientSeeds) (identifierWToBPrediction, error) {
	items, err := identifierSelectRecipients(seeds)
	if err != nil {
		return identifierWToBPrediction{}, err
	}
	events := make([]identifierWToBPredictedEvent, len(seeds.Events))
	for i, ev := range seeds.Events {
		events[i] = wtobPredictedEventOf(ev.Kind)
	}
	p := wtobPredictEvents(events...).with(items...)
	if seeds.Unknown {
		p = p.Unknown()
	}
	return p, nil
}

// TestIdentifierSelectRecipientsFollowsBsRules holds the selection predictor to B's rules, each
// pattern with seeds that give a recipient B's code adds and seeds that give none: the previous
// claimant (another session's claim, and the actor's own); the ask's followers (another follower,
// and the actor alone, or a quiet edit); the author route (an added follower, and the actor adding
// itself, or an event that does not notify); the claimant route (a person's event on a claimed
// issue, and an agent's); the person an ask is asked of (a listed ask, and one the Inbox no longer
// lists), the people who replied (a replier on a new comment, and none on an edit or the writer
// itself), and #11330's person of a direct conversation (its root's author for any session's reply,
// and none for a '/' command taken as a turn or a message on an issue); and the delivery attempts
// (a queued attempt, kept, and none).
func TestIdentifierSelectRecipientsFollowsBsRules(t *testing.T) {
	t.Parallel()
	agent := identifierSelectActor{Kind: "session", ID: "ses-actor"}
	person := identifierSelectActor{Kind: "user", ID: "ada@example.test"}
	issueEvent := func(kind string) identifierSelectEvent {
		return identifierSelectEvent{Kind: kind, Notify: true, Owned: true, OnIssue: true}
	}
	routed := func(ids ...string) []expectedRecipientItem {
		out := []expectedRecipientItem{}
		for _, id := range ids {
			out = append(out, expectedRecipientItem{Kind: "session", ID: id, State: "routed"})
		}
		return out
	}
	inbox := func(login string) expectedRecipientItem {
		return expectedRecipientItem{Kind: "person", ID: login, State: "inbox"}
	}
	attempt := expectedRecipientAttempt{ItemID: "m-1", Target: "session:ses-t", State: "queued", Delivery: "steer", Attempt: 1}
	kept := attempt
	kept.Kept = true
	quiet := issueEvent("ask.edited")
	quiet.Quiet = true
	silent := issueEvent("ask.follower_added")
	silent.Notify = false
	direct := identifierSelectEvent{Kind: "message.answered"}
	for _, c := range []struct {
		name  string
		seeds identifierRecipientSeeds
		want  []expectedRecipientItem
	}{
		{"previous-claimant/another-session's-claim", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("issue.released")}, Actor: agent, PreviousClaimant: "ses-old"}, routed("ses-old")},
		{"previous-claimant/the-actor's-own-claim", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("issue.released")}, Actor: agent, PreviousClaimant: "ses-actor"}, routed()},
		{"followers/another-follower", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.resolved")}, Actor: agent, AskFollowers: []string{"ses-actor", "ses-asker"}}, routed("ses-asker")},
		{"followers/the-actor-alone", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.resolved")}, Actor: agent, AskFollowers: []string{"ses-actor"}}, routed()},
		{"followers/a-quiet-edit", identifierRecipientSeeds{Events: []identifierSelectEvent{quiet}, Actor: agent, AskFollowers: []string{"ses-asker"}}, routed()},
		{"author-route/an-added-follower", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.follower_added")}, Actor: agent, AuthorSessions: []string{"ses-added"}}, routed("ses-added")},
		{"author-route/the-actor-adding-itself", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.follower_added")}, Actor: agent, AuthorSessions: []string{"ses-actor"}}, routed()},
		{"author-route/an-event-that-does-not-notify", identifierRecipientSeeds{Events: []identifierSelectEvent{silent}, Actor: agent, AuthorSessions: []string{"ses-added"}}, routed()},
		{"claimant/a-person's-comment-on-a-claimed-issue", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("comment.deleted")}, Actor: person, Claimant: "ses-claim"}, routed("ses-claim")},
		{"claimant/an-agent's-comment", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("comment.deleted")}, Actor: agent, Claimant: "ses-claim"}, routed()},
		{"person/a-listed-ask", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.opened")}, Actor: agent, AskPerson: "ada@example.test"}, []expectedRecipientItem{inbox("ada@example.test")}},
		{"person/an-ask-no-longer-listed", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.resolved")}, Actor: agent}, routed()},
		{"person/a-thread-replier-on-a-new-comment", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("comment.created")}, Actor: agent, ThreadRepliers: []string{"bo@example.test"}}, []expectedRecipientItem{inbox("bo@example.test")}},
		{"person/a-replier-on-an-edit", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("comment.edited")}, Actor: agent, ThreadRepliers: []string{"bo@example.test"}}, routed()},
		{"person/the-writer-among-the-repliers", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("comment.created")}, Actor: person, ThreadRepliers: []string{"ada@example.test"}}, routed()},
		{"person/a-direct-root's-author-for-any-session's-reply", identifierRecipientSeeds{Events: []identifierSelectEvent{direct}, Actor: agent, DirectRoot: &identifierDirectRoot{Author: "Ada@example.test", Body: "Please look."}},
			[]expectedRecipientItem{inbox("ada@example.test")}},
		{"person/a-direct-root-command-taken-as-a-turn", identifierRecipientSeeds{Events: []identifierSelectEvent{direct}, Actor: agent, DirectRoot: &identifierDirectRoot{Author: "ada@example.test", Body: "/status", TakenAsTurn: true}}, routed()},
		{"person/a-direct-root-on-an-issue's-message", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("message.created")}, Actor: agent, DirectRoot: &identifierDirectRoot{Author: "ada@example.test", Body: "Please look."}}, routed()},
		{"deliveries/a-queued-attempt-named-once-across-events", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("message.created"), issueEvent("message.delivery")}, Actor: agent, Deliveries: []expectedRecipientAttempt{attempt}},
			[]expectedRecipientItem{{Kind: "session", ID: "ses-t", State: "attempted", Attempts: []expectedRecipientAttempt{kept}}}},
		{"deliveries/none-on-an-edit", identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("message.edited")}, Actor: agent, Deliveries: []expectedRecipientAttempt{attempt}}, routed()},
	} {
		got, err := identifierSelectRecipients(c.seeds)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}

	t.Run("order-and-once", func(t *testing.T) {
		seeds := identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.answered")}, Actor: person, Route: "session:ses-route",
			Claimant: "ses-route", AskFollowers: []string{"ses-asker", "ses-route"}, NamedTargets: []string{"session:ses-named"}, Subscribers: []string{"ses-asker", "ses-sub"}}
		got, err := identifierSelectRecipients(seeds)
		want := append(routed("ses-route", "ses-asker", "ses-named"), expectedRecipientItem{Kind: "session", ID: "ses-sub", State: "subscribed"})
		if err != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Fatalf("got %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("no-owner-no-route", func(t *testing.T) {
		ev := issueEvent("issue.released")
		ev.Owned, ev.OnIssue = false, false
		got, err := identifierSelectRecipients(identifierRecipientSeeds{Events: []identifierSelectEvent{ev}, Actor: agent, PreviousClaimant: "ses-old", Subscribers: []string{"ses-sub"}})
		if err != nil || len(got) != 0 {
			t.Fatalf("an event with no owner has no route and no subject, got %+v, %v", got, err)
		}
	})
	t.Run("roles-are-not-predicted", func(t *testing.T) {
		for name, seeds := range map[string]identifierRecipientSeeds{
			"a-role-route": {Events: []identifierSelectEvent{issueEvent("comment.created")}, Actor: agent, Route: "role:reviewer"},
			"a-named-role": {Events: []identifierSelectEvent{issueEvent("ask.answered")}, Actor: agent, NamedTargets: []string{"role:reviewer"}},
			"a-delivery-to-a-role": {Events: []identifierSelectEvent{issueEvent("comment.delivery")}, Actor: agent,
				Deliveries: []expectedRecipientAttempt{{ItemID: "c-1", Target: "role:reviewer", State: "pending", Delivery: "aside", Attempt: 1}}},
		} {
			if _, err := identifierSelectRecipients(seeds); err == nil {
				t.Errorf("%s must be named as not predicted", name)
			}
		}
	})
	t.Run("prediction", func(t *testing.T) {
		p, err := identifierSeededPrediction(identifierRecipientSeeds{Events: []identifierSelectEvent{issueEvent("ask.rewriting")}, Unknown: true, Actor: agent, AskPerson: "ada@example.test"})
		if err != nil || p.Known || len(p.Events) != 1 || p.Events[0].Kind != "ask.rewriting" || len(p.Items) != 1 || p.Items[0].ID != "ada@example.test" {
			t.Fatalf("got %+v, %v", p, err)
		}
	})
}
