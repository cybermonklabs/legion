package api

// rls_sight_shortcuts_test.go holds the rows of a reader's sight and the lists' shortcuts: an
// issue's comment list, a document's comment list and an issue's activity feed show what their
// reader's sight decides beyond the list's own rows - each delivery to a session the reader does
// not see masked, each ask's referenced_by_count without the backlinks it may not see - and that
// sight moves with no write the lists' validators of metadata read. So a reader that does not see
// every project takes neither shortcut, the 304 under the validator of metadata or the kept answer
// (list_answers.go, sightBound), on /api/v1 or on /api/v2, while a reader that sees every project
// keeps both, byte for byte.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// sightList is one read of a list on one API version: version is "v1" or "v2", the version
// target is a path of.
type sightList struct {
	version, target string
}

// feedEvents is the events of a feed's answer: /api/v1's array, or the items of /api/v2's page.
func feedEvents(t *testing.T, list sightList, response *httptest.ResponseRecorder) []model.Event {
	t.Helper()
	if list.version == "v1" {
		return decodeBody[[]model.Event](t, response)
	}
	return decodeBody[page[model.Event]](t, response).Items
}

// payloadsAbout is the payload of each of events of kind whose member key is id, in the feed's
// order.
func payloadsAbout(events []model.Event, kind, key, id string) []map[string]any {
	payloads := []map[string]any{}
	for _, event := range events {
		payload, _ := event.Payload.(map[string]any)
		if event.Type == kind && payload[key] == id {
			payloads = append(payloads, payload)
		}
	}
	return payloads
}

// listedDeliveries is the attempts of comment id in a comment list's answer: /api/v1's array, or
// the items of /api/v2's page.
func listedDeliveries(t *testing.T, list sightList, response *httptest.ResponseRecorder, id string) []model.CommentDelivery {
	t.Helper()
	var comments []shapedComment
	if list.version == "v1" {
		comments = decodeBody[[]shapedComment](t, response)
	} else {
		comments = decodeBody[page[shapedComment]](t, response).Items
	}
	for _, comment := range comments {
		if comment.ID == id {
			return comment.Deliveries
		}
	}
	t.Fatalf("%s lists no comment %s", list.target, id)
	return nil
}

// requireNoShortcutOutlivesTheSight is one row of this file: reader reads each of lists, and
// shows holds that each answer shows what the reader sees (seen true); change then takes it out of
// the reader's sight, with no event on the list's owner; and each list read again, holding the tag
// the first read gave and holding none, is answered 200 with what the reader sees now (shows with
// seen false), never a 304 and never the kept bytes of the read before. A /api/v2 answer carries the
// conditional-read layer's tag, the hash of the bytes it sends, and its Cache-Control, not the
// route's tag of metadata; and on both versions the read keeps its conditional read: the tag of
// the answer after the change, held, is answered 304.
func (w *sendsWorld) requireNoShortcutOutlivesTheSight(t *testing.T, reader string, lists []sightList,
	shows func(t *testing.T, list sightList, response *httptest.ResponseRecorder, seen bool), change func(t *testing.T)) {
	t.Helper()
	held := map[string]string{}
	for _, list := range lists {
		first := w.readHolding(t, reader, list.target, "")
		held[list.target] = listETagOf(t, first, reader+"'s read of "+list.target+" before the change")
		shows(t, list, first, true)
	}
	change(t)
	for _, list := range lists {
		kept := w.served.listAnswers.answered()
		// fresh is the answer to the read holding no tag, whose own tag the last read holds.
		var fresh *httptest.ResponseRecorder
		for _, etag := range []string{held[list.target], ""} {
			what := fmt.Sprintf("%s's read of %s after the change, holding the tag %q", reader, list.target, etag)
			response := w.readHolding(t, reader, list.target, etag)
			if response.Code != http.StatusOK {
				t.Errorf("%s: status=%d, want 200 with what %s sees now, not the answer of the sight before", what, response.Code, reader)
				continue
			}
			if etag == "" {
				fresh = response
			}
			shows(t, list, response, false)
			if list.version == "v2" {
				if got, want := response.Header().Get("ETag"), bodyETag(response.Body.Bytes()); got != want {
					t.Errorf("%s carries ETag %s, want the conditional-read layer's hash of its bytes %s", what, got, want)
				}
				if got := response.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
					t.Errorf("%s carries Cache-Control %q, want %q", what, got, taggedAnswerCacheControl)
				}
			}
		}
		if written := w.served.listAnswers.answered() - kept; written != 0 {
			t.Errorf("%s: %d of %s's reads after the change were written a kept answer, want none", list.target, written, reader)
		}
		if fresh == nil {
			continue
		}
		tag := listETagOf(t, fresh, reader+"'s read of "+list.target+" holding no tag")
		again := w.readHolding(t, reader, list.target, tag)
		requireNotModified(t, again, tag, reader+"'s read of "+list.target+" holding the tag of its fresh answer")
		if list.version == "v2" {
			if got := again.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
				t.Errorf("the 304 of %s carries Cache-Control %q, want %q", list.target, got, taggedAnswerCacheControl)
			}
		}
	}
}

// TestARestrictedReadersListTakesNoShortcutItsSightCanOutdate holds three rows, S1 to S3, each
// on both versions of each list. rlsHush is private, so bob (rlsMember) sees rlsOpen and not
// every project, and sendsOutside, which acted in rlsOpen alone, is a session he sees.
//
//   - S1: the feed's receipt of rlsOwner's message to sendsOutside reads sent; once sendsOutside
//     acts in rlsHush, which bob does not see, it reads as the receipt of her message to
//     sendsUnknown, an id nothing holds.
//   - S2: the same for a mention's delivery attempt, in an issue's comment list and in a project
//     document's.
//   - S3: an ask's referenced_by_count counts a comment of rlsVeil that cites it while rlsVeil is
//     public, and none once rlsVeil is private and bob is not on its list.
//
// No change appends an event to the issue whose lists are read: the sessions' change appends
// none at all, and the switch to private appends to rlsVeil alone.
func TestARestrictedReadersListTakesNoShortcutItsSightCanOutdate(t *testing.T) {
	t.Parallel()
	bob := rlsMember
	// sessionLeaves is S1's and S2's change: sendsOutside acts in rlsHush, which bob does not see,
	// and nothing is appended to any log.
	sessionLeaves := func(w *sendsWorld) func(t *testing.T) {
		return func(t *testing.T) {
			if !w.agentsListed(t, bob, sendsOutside) {
				t.Fatalf("bob does not see %s before the change: the row proves nothing", sendsOutside)
			}
			head := eventHead(t, w.database)
			placeSessions(t, w.database, rlsHush, sendsOutside)
			if w.agentsListed(t, bob, sendsOutside) {
				t.Fatalf("bob still sees %s once it acted in %s: the row proves nothing", sendsOutside, rlsHush)
			}
			if after := eventHead(t, w.database); after != head {
				t.Fatalf("the change appended events %d to %d: the row proves nothing", head, after)
			}
		}
	}
	t.Run("S1_the_feeds_receipt_of_a_session_that_left_the_readers_sight", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		open := w.issue[rlsOpen]
		seen := w.messageTo(t, rlsOwner, rlsOpen, "session:"+sendsOutside)
		missing := w.messageTo(t, rlsOwner, rlsOpen, "session:"+sendsUnknown)
		shape := func(payload map[string]any, session string) string { return receiptShape(t, payload, session) }
		w.requireNoShortcutOutlivesTheSight(t, bob, []sightList{
			{"v1", "/api/v1/issues/" + open + "/events"},
			{"v2", "/api/v2/issues/" + open + "/events"},
		}, func(t *testing.T, list sightList, response *httptest.ResponseRecorder, before bool) {
			t.Helper()
			events := feedEvents(t, list, response)
			receipts := payloadsAbout(events, "message.delivery", "message_id", seen)
			if before {
				if len(receipts) == 0 || receipts[len(receipts)-1]["state"] != "sent" || receipts[len(receipts)-1]["session_id"] != sendsOutside {
					t.Fatalf("%s: bob reads the receipts %v of the message to %s, want it sent to the session he sees: the row proves nothing", list.target, receipts, sendsOutside)
				}
				return
			}
			sameReads(t, list.target+"'s message.delivery receipt", sendsOutside, sendsUnknown,
				receipts, payloadsAbout(events, "message.delivery", "message_id", missing), shape)
		}, sessionLeaves(w))
	})
	t.Run("S2_the_comment_lists_receipt_of_a_session_that_left_the_readers_sight", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		open := w.issue[rlsOpen]
		guide := createProjectDocument(t, w.handler, rlsOpen, "guide.md", "# Guide\n\nThe guide the remarks are on.\n")
		onGuide := func(route string) string {
			_, name, _ := strings.Cut(route, ":")
			posted := w.as(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+guide.ID+"/comments", map[string]any{
				"body": "Over to " + name + ".", "mentions": []map[string]string{{"target": route}}, "delivery": "btw",
			})
			if posted.Code != http.StatusCreated {
				t.Fatalf("a remark on %s mentioning %s: %d %s, want 201", guide.ID, route, posted.Code, cutBody(posted.Body.String()))
			}
			w.awaitWork(t)
			return decodeBody[model.Comment](t, posted).ID
		}
		mentions := map[string][2]string{
			"issue":    {w.mention(t, rlsOwner, rlsOpen, "session:"+sendsOutside, "btw"), w.mention(t, rlsOwner, rlsOpen, "session:"+sendsUnknown, "btw")},
			"document": {onGuide("session:" + sendsOutside), onGuide("session:" + sendsUnknown)},
		}
		owners := map[string]string{}
		lists := []sightList{}
		for _, list := range []struct{ owner, path string }{
			{"issue", "/issues/" + open + "/comments"},
			{"document", "/artifacts/" + guide.ID + "/comments"},
		} {
			for _, version := range []string{"v1", "v2"} {
				target := "/api/" + version + list.path
				owners[target] = list.owner
				lists = append(lists, sightList{version, target})
			}
		}
		w.requireNoShortcutOutlivesTheSight(t, bob, lists, func(t *testing.T, list sightList, response *httptest.ResponseRecorder, before bool) {
			t.Helper()
			pair := mentions[owners[list.target]]
			attempts := listedDeliveries(t, list, response, pair[0])
			if before {
				if len(attempts) != 1 || attempts[0].State != "sent" || deref(attempts[0].SessionID) != sendsOutside {
					t.Fatalf("%s: bob reads the attempts %+v of the mention of %s, want it sent to the session he sees: the row proves nothing", list.target, attempts, sendsOutside)
				}
				return
			}
			sameReads(t, list.target+"'s mention attempts", sendsOutside, sendsUnknown,
				attempts, listedDeliveries(t, list, response, pair[1]), mentionReadShape)
		}, sessionLeaves(w))
	})
	t.Run("S3_an_asks_backlink_count_whose_source_project_left_the_readers_sight", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		open := w.issue[rlsOpen]
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": rlsVeil, "name": "The " + rlsVeil + " project"}, http.StatusCreated)
		veiled := createdIssue(t, "file "+rlsVeil+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": rlsVeil, "title": "The " + rlsWord[rlsVeil] + " issue",
		})).Key
		ask := decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+open+"/asks", map[string]any{
			"question": "Is the lantern lit?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, http.StatusCreated)).ID
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+veiled+"/comments", map[string]any{
			"body": "Waiting on dispatch://" + open + "/ask/" + ask + ".",
		}, http.StatusCreated)
		w.awaitWork(t)
		w.requireNoShortcutOutlivesTheSight(t, bob, []sightList{
			{"v1", "/api/v1/issues/" + open + "/events"},
			{"v2", "/api/v2/issues/" + open + "/events"},
		}, func(t *testing.T, list sightList, response *httptest.ResponseRecorder, before bool) {
			t.Helper()
			opened := payloadsAbout(feedEvents(t, list, response), "ask.opened", "id", ask)
			if before {
				if len(opened) != 1 || opened[0][model.ReferencedByCountKey] != 1.0 {
					t.Fatalf("%s: bob reads the ask.opened payloads %v while he sees %s, want one counting the backlink from it: the row proves nothing",
						list.target, opened, rlsVeil)
				}
				return
			}
			if len(opened) != 1 || opened[0][model.ReferencedByCountKey] != 0.0 {
				t.Errorf("%s: bob reads the ask.opened payloads %v once he does not see %s, want one counting no backlink",
					list.target, opened, rlsVeil)
			}
		}, func(t *testing.T) {
			before := issueLastSeq(t, w.database, open)
			makeRLSPrivate(t, w.database, w.deps.Events, rlsVeil)
			if hidden := w.as(t, bob, http.MethodGet, "/api/v1/issues/"+veiled, nil); hidden.Code != http.StatusNotFound {
				t.Fatalf("bob reads %s %d once %s is private, want 404: the row proves nothing", veiled, hidden.Code, rlsVeil)
			}
			if after := issueLastSeq(t, w.database, open); after != before {
				t.Fatalf("the switch to private appended to %s (last_seq %d, then %d): the row proves nothing", open, before, after)
			}
		})
	})
}

// TestAReaderOfEveryProjectKeepsBothListShortcuts is the control of those rows: with no
// project private, bob (rlsMember) sees every project, and each list on each version - the issue's
// feed, the issue's comment list and a project document's comment list - answers him under the
// route's own validator of metadata, the tag the route's validator function gives for the basis
// its statement reads, never the layer's hash of the bytes; a second read with no tag is written
// the kept bytes, the same bytes; and a read holding the tag is answered 304.
func TestAReaderOfEveryProjectKeepsBothListShortcuts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	w := newRLSServer(t, database, rlsServerConfig{})
	w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": rlsOpen, "name": "The " + rlsOpen + " project"}, http.StatusCreated)
	key := createdIssue(t, "file "+rlsOpen+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The " + rlsWord[rlsOpen] + " issue",
	})).Key
	createThreadComment(t, w.handler, key, map[string]any{"body": "A remark the lists show."}, rlsOwner)
	guide := createProjectDocument(t, w.handler, rlsOpen, "guide.md", "# Guide\n\nThe guide the remarks are on.\n")
	w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+guide.ID+"/comments", map[string]any{"body": "A remark the document's lists show."}, http.StatusCreated)
	w.awaitWork(t)
	bob := rlsMember
	viewer := personViewer(t, database, bob)
	if !viewer.SeesEveryProject() {
		t.Fatalf("bob's viewer %+v does not see every project with none private: the control proves nothing", viewer)
	}
	ctx := store.WithViewer(context.Background(), viewer)
	lastSeq, createdAt, held, err := w.served.issueEventSequence(ctx, key)
	if err != nil || !held {
		t.Fatalf("read %s's event sequence: held=%t err=%v", key, held, err)
	}
	basis, err := w.served.readCommentListBasis(ctx, issueOwner(key))
	if err != nil {
		t.Fatalf("read %s's comment list basis: %v", key, err)
	}
	guideBasis, err := w.served.readCommentListBasis(ctx, documentOwner(guide.ID))
	if err != nil {
		t.Fatalf("read %s's comment list basis: %v", guide.ID, err)
	}
	feedV1 := "/api/v1/issues/" + key + "/events"
	options, err := parseEventListOptions(httptest.NewRequest(http.MethodGet, feedV1, nil))
	if err != nil {
		t.Fatalf("read the feed's paging query: %v", err)
	}
	for _, list := range []struct {
		sightList
		want string
	}{
		{sightList{"v1", feedV1}, w.served.eventFeedETag(lastSeq, createdAt, options, false)},
		{sightList{"v2", "/api/v2/issues/" + key + "/events?limit=20"},
			w.served.eventFeedV2ETag(lastSeq, createdAt, ownerEventsRead{page: pageQuery{Limit: 20}}, false)},
		{sightList{"v1", "/api/v1/issues/" + key + "/comments"}, w.served.commentListETag(issueOwner(key), "", basis, false, nil)},
		{sightList{"v2", "/api/v2/issues/" + key + "/comments?limit=20"},
			w.served.issueCommentsV2ETag(key, "", basis, pageQuery{Limit: 20}, false)},
		{sightList{"v1", "/api/v1/artifacts/" + guide.ID + "/comments"}, w.served.commentListETag(documentOwner(guide.ID), "", guideBasis, false, nil)},
		{sightList{"v2", "/api/v2/artifacts/" + guide.ID + "/comments?limit=20"},
			w.served.artifactCommentsV2ETag(guide.ID, guideBasis, pageQuery{Limit: 20}, false)},
	} {
		first := w.readHolding(t, bob, list.target, "")
		tag := listETagOf(t, first, "bob's first read of "+list.target)
		if tag != list.want {
			t.Errorf("bob's read of %s carries ETag %s, want the route's validator of metadata %s", list.target, tag, list.want)
		}
		if tag == bodyETag(first.Body.Bytes()) {
			t.Errorf("bob's read of %s carries the hash of its bytes %s, want the route's validator of metadata", list.target, tag)
		}
		kept := w.served.listAnswers.answered()
		second := w.readHolding(t, bob, list.target, "")
		if second.Code != http.StatusOK || !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) || second.Header().Get("ETag") != tag {
			t.Errorf("bob's second read of %s: status=%d ETag %s, want 200 with the first read's bytes under %s",
				list.target, second.Code, second.Header().Get("ETag"), tag)
		}
		if written := w.served.listAnswers.answered() - kept; written != 1 {
			t.Errorf("bob's second read of %s was written %d kept answers, want the one the first read kept", list.target, written)
		}
		again := w.readHolding(t, bob, list.target, tag)
		requireNotModified(t, again, tag, "bob's read of "+list.target+" holding its tag")
		if list.version == "v2" {
			if got := again.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
				t.Errorf("the 304 of %s carries Cache-Control %q, want %q", list.target, got, taggedAnswerCacheControl)
			}
		}
	}
}

func TestInboxAndCountTagsFollowTheirReadersSight(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"project_turns_private", "reader_leaves_access_list"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			w := newSendsWorld(t, sendsSessions, nil)
			if change == "project_turns_private" {
				w.exec(t, `update projects set visibility = 'public' where key = $1`, rlsHush)
			} else {
				w.seeHush(t, true)
			}
			token := inboxSightToken(t, w.rlsServer)
			ids := map[string][]string{}
			for _, project := range []string{rlsOpen, rlsHush} {
				session := sendsOutside
				if project == rlsHush {
					session = sendsHidden
				}
				document := createProjectDocument(t, w.handler, project, "inbox-sight.md", "# Inbox sight\n\nWhich route?\n")
				ids[project] = []string{
					openInboxSightAsk(t, w.rlsServer, token, "/api/v1/issues/"+w.issue[project]+"/asks", rlsMember, session),
					openInboxSightAsk(t, w.rlsServer, token, "/api/v1/artifacts/"+document.ID+"/asks", rlsMember, session),
				}
			}
			w.awaitWork(t)
			all := append(slices.Clone(ids[rlsOpen]), ids[rlsHush]...)
			requireInboxSightIDs(t, w.rlsServer, rlsMember, "/api/v2/asks?state=open", all)
			projects, publicTags := map[string]string{}, map[string]string{}
			lists := []sightList{{"v1", "/api/v1/inbox"}}
			for _, version := range []string{"v1", "v2"} {
				prefix := "/api/" + version
				lists = append(lists, sightList{version, prefix + "/me/asks/waiting-count"}, sightList{version, prefix + "/me/asks/by-session"})
				target := prefix + "/projects/" + rlsHush + "/asks/waiting-count"
				first := w.readHolding(t, rlsMember, target, "")
				projects[target] = listETagOf(t, first, "the visible private project's count")
				if count := decodeBody[asksWaitingCount](t, first).Count; count != 2 {
					t.Fatalf("%s counts %d before sight changes, want its issue and document asks", target, count)
				}
				public := prefix + "/projects/" + rlsOpen + "/asks/waiting-count"
				response := w.readHolding(t, rlsMember, public, "")
				publicTags[public] = listETagOf(t, response, "the public project's count")
				if count := decodeBody[asksWaitingCount](t, response).Count; count != 2 {
					t.Fatalf("%s counts %d, want 2", public, count)
				}
			}
			w.requireNoShortcutOutlivesTheSight(t, rlsMember, lists, func(t *testing.T, list sightList, response *httptest.ResponseRecorder, seen bool) {
				want := 2
				if seen {
					want = 4
				}
				switch {
				case strings.HasSuffix(list.target, "/inbox"):
					rows := decodeBody[[]model.Ask](t, response)
					got := make([]string, 0, len(rows))
					for _, row := range rows {
						got = append(got, row.ID)
					}
					expected := ids[rlsOpen]
					if seen {
						expected = all
					}
					slices.Sort(got)
					expected = slices.Clone(expected)
					slices.Sort(expected)
					if !slices.Equal(got, expected) {
						t.Errorf("%s lists %v, want exactly %v", list.target, got, expected)
					}
				case strings.HasSuffix(list.target, "/waiting-count"):
					if got := decodeBody[asksWaitingCount](t, response).Count; got != want {
						t.Errorf("%s counts %d, want %d", list.target, got, want)
					}
				default:
					answer := decodeBody[sessionAskCountsRead](t, response)
					if len(answer.Sessions) != want/2 {
						t.Errorf("%s lists %d session tallies, want %d", list.target, len(answer.Sessions), want/2)
					}
					for _, project := range []string{rlsOpen, rlsHush} {
						session := sendsOutside
						if project == rlsHush {
							session = sendsHidden
						}
						index := slices.IndexFunc(answer.Sessions, func(row sessionAskCount) bool { return row.SessionID == session })
						if project == rlsHush && !seen {
							if index >= 0 {
								t.Errorf("%s keeps hidden session tally %+v", list.target, answer.Sessions[index])
							}
							continue
						}
						if index < 0 {
							t.Errorf("%s misses visible tally %s", list.target, session)
							continue
						}
						row := answer.Sessions[index]
						if row.WaitingOnYou != 2 || row.WaitingOnAgent != 0 || !slices.Equal(row.IssueKeys, []string{w.issue[project]}) {
							t.Errorf("%s %s tally = %+v, want 2 waiting on bob, 0 on agent and [%s]", list.target, project, row, w.issue[project])
						}
					}
				}
			}, func(t *testing.T) {
				if change == "project_turns_private" {
					makeRLSPrivate(t, w.database, w.deps.Events, rlsHush)
				} else {
					w.seeHush(t, false)
				}
			})
			for target, tag := range projects {
				missing := strings.Replace(target, rlsHush, rlsMissingProject, 1)
				for _, held := range []string{tag, ""} {
					requireMissingProjectCount(t, w.readHolding(t, rlsMember, target, held), w.readHolding(t, rlsMember, missing, held))
				}
			}
			for target, tag := range publicTags {
				requireNotModified(t, w.readHolding(t, rlsMember, target, tag), tag, "unchanged visible "+target)
			}
			requireInboxSightIDs(t, w.rlsServer, rlsMember, "/api/v2/asks?state=open", ids[rlsOpen])
			requireInboxSightIDs(t, w.rlsServer, rlsMember, "/api/v2/asks?state=open&project="+rlsHush+"&waiting_on=me", nil)
		})
	}
}
