package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// keptResultOf is the bytes of the related-item check's result in body, a keyed write's answer,
// at path: each step names a member of an object, or, as a number, the place of an element of a
// list. No step is the answer itself.
func keptResultOf(t *testing.T, body []byte, path ...string) json.RawMessage {
	t.Helper()
	value := json.RawMessage(body)
	for _, step := range path {
		if place, err := strconv.Atoi(step); err == nil {
			var list []json.RawMessage
			if err := json.Unmarshal(value, &list); err != nil || place >= len(list) {
				t.Fatalf("the answer holds no element %d at %v (%v): %s", place, path, err, body)
			}
			value = list[place]
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(value, &object); err != nil || object[step] == nil {
			t.Fatalf("the answer holds no member %q at %v (%v): %s", step, path, err, body)
		}
		value = object[step]
	}
	return value
}

// keptRelatedOf is the related items of result, a check's result as an answer holds it: each as
// "kind id", and each one's own bytes in that answer.
func keptRelatedOf(t *testing.T, result json.RawMessage) (items []string, raw []json.RawMessage) {
	t.Helper()
	var held struct {
		Related []json.RawMessage `json:"related"`
	}
	if err := json.Unmarshal(result, &held); err != nil {
		t.Fatalf("decode the check's result %s: %v", result, err)
	}
	for _, offer := range held.Related {
		var item struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(offer, &item); err != nil {
			t.Fatalf("decode the offer %s: %v", offer, err)
		}
		items = append(items, item.Kind+" "+item.ID)
	}
	return items, held.Related
}

// TestAKeyedCreateReplayedAfterTheCallerLosesAccessToOneOfferAnswersTheOthers: a repeat of a
// keyed write whose kept answer holds a related-item check's result is answered from the kept
// bytes less each item the check offered that a reader may not read now (answerLessUnreadableOffers).
//
// Each row is one write that answers a check, in each place an answer holds the result: a
// create's advice (an issue create on /api/v1 and on /api/v2, and an ask create), a document
// edit's decision-block checks, and the whole answer of the two related routes that write nothing.
// The project holds two issues the write's text shares its rare words with, so the first answer
// offers both. The row repeats the write under its key three times:
//
//   - at once, and is answered the first answer byte for byte, so the layer changes nothing of an
//     answer whose every offer is still readable;
//   - after one offered issue's node is seeded as reserved for its author
//     (reserveForItsAuthor): the replay offers the other issue and not that one, under
//     the first answer's status, and its bytes are the first answer's with that one offer and
//     the comma beside it cut out, so nothing else of the answer moved and it keeps its shape;
//   - after the other is reserved too: the list is empty and still a list.
//
// The caller is bob, who wrote neither issue. The check reads as a reader that proves no author,
// so the same replay is what the reserved issue's own author would be answered.
//
// The last row is the class of project access: a question's check through POST
// /api/v1/projects/{key}/related offers the answered questions of two other projects
// (other_projects), and one of those projects is then made private with bob off its list
// (makeProjectPrivate). The replay offers the other project's question and not that one, and its
// bytes are the first answer's with that one offer and the comma beside it cut out: the replay
// binds the caller's projects as the check binds them (relatedInput.viewer,
// store.ReadableOffersQuery).
//
// Negative control, run once and not kept: with replayAnswer's call of answerLessUnreadableOffers
// taken out, so that a replay answers the stored body byte for byte, every row fails at its
// second repeat: "the replay offers [issue KEPT-2 issue KEPT-1], want [issue KEPT-1]".
func TestAKeyedCreateReplayedAfterTheCallerLosesAccessToOneOfferAnswersTheOthers(t *testing.T) {
	t.Parallel()
	const project = "KEPT"
	const question = "Should the zymurgy ledger totals round down?"
	type write struct {
		method, target string
		body           map[string]any
		status         int
		result         []string
	}
	for _, row := range []struct {
		name string
		// write is the keyed write, given the issue an ask may be opened on and that issue's
		// primary document.
		write func(host, document string) write
	}{
		{"an issue create on /api/v1", func(string, string) write {
			return write{http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": "Zymurgy ledger totals are wrong", "force": true},
				http.StatusCreated, []string{"advice", "suggestions"}}
		}},
		{"an issue create on /api/v2", func(string, string) write {
			return write{http.MethodPost, "/api/v2/issues",
				map[string]any{"project": project, "title": "Zymurgy ledger totals are wrong", "force": true},
				http.StatusCreated, []string{"advice", "suggestions"}}
		}},
		{"an ask create", func(host, _ string) write {
			return write{http.MethodPost, "/api/v1/issues/" + host + "/asks",
				map[string]any{"question": question},
				http.StatusCreated, []string{"advice", "suggestions"}}
		}},
		{"a document edit that adds a decision block", func(_, document string) write {
			return write{http.MethodPost, "/api/v1/artifacts/" + document + "/edits",
				insertAtEnd(":::ask{#rounding}\n" + question + "\n:::"),
				http.StatusOK, []string{"advice", "decision_block_checks", "0", "suggestions"}}
		}},
		{"POST /api/v1/projects/{key}/related", func(string, string) write {
			return write{http.MethodPost, "/api/v1/projects/" + project + "/related",
				map[string]any{"title": "Zymurgy ledger totals are wrong"},
				http.StatusOK, nil}
		}},
		{"POST /api/v2/projects/{key}/related-searches", func(string, string) write {
			return write{http.MethodPost, "/api/v2/projects/" + project + "/related-searches",
				map[string]any{"title": "Zymurgy ledger totals are wrong"},
				http.StatusOK, nil}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createSuggestionProject(t, handler, project)
			stays := createSearchIssue(t, handler, project, "Zymurgy ledger totals drift each quarter", "")
			goes := createSearchIssue(t, handler, project, "Zymurgy ledger totals lose a batch", "")
			spec := "# Spec\n\nPlanning notes.\n"
			host := createAdviceIssue(t, handler, project, "Quarterly planning", &spec)
			indexRelatedItems(t, database)

			sent := row.write(host.Key, host.PrimaryArtifactID)
			const key = "kept-offers-replay"
			send := func(what string) *httptest.ResponseRecorder {
				t.Helper()
				response := keyedRequest(t, handler, sent.method, sent.target, sent.body, "bob", key)
				if response.Code != sent.status {
					t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), sent.status)
				}
				return response
			}
			first := send("the first request")
			if replayed(first) {
				t.Fatalf("the first request was answered as a replay: %s", first.Body.String())
			}
			kept := first.Body.Bytes()
			offered, offers := keptRelatedOf(t, keptResultOf(t, kept, sent.result...))
			if want := []string{"issue " + stays, "issue " + goes}; !slices.Equal(slices.Sorted(slices.Values(offered)), want) {
				t.Fatalf("the first answer offers %v, want the two issues %v: a replay that leaves one out proves nothing without both", offered, want)
			}

			again := send("the repeat with nothing reserved")
			if !replayed(again) || !bytes.Equal(again.Body.Bytes(), kept) {
				t.Fatalf("the repeat with nothing reserved (replayed %t) answers\n  %s\nwant the first answer byte for byte\n  %s",
					replayed(again), again.Body.String(), kept)
			}

			// The first answer less the offer of goes: its own bytes and the one comma that
			// separates it from the offer beside it.
			at := slices.Index(offered, "issue "+goes)
			cut := append([]byte(","), offers[at]...)
			if at == 0 {
				cut = append(slices.Clone([]byte(offers[at])), ',')
			}
			if bytes.Count(kept, cut) != 1 {
				t.Fatalf("the first answer holds the offer of %s %d times, want once: %s", goes, bytes.Count(kept, cut), kept)
			}
			less := bytes.Replace(kept, cut, nil, 1)

			reserveForItsAuthor(t, database, graphstore.KindIssue, goes)
			replay := send("the repeat once " + goes + " is reserved for its author")
			if !replayed(replay) {
				t.Fatalf("the repeat once %s is reserved ran the write again: %s", goes, replay.Body.String())
			}
			if got, _ := keptRelatedOf(t, keptResultOf(t, replay.Body.Bytes(), sent.result...)); !slices.Equal(got, []string{"issue " + stays}) {
				t.Fatalf("the replay offers %v, want %v: the first answer's offers %v less %s, which is reserved for its author now",
					got, []string{"issue " + stays}, offered, goes)
			}
			if !bytes.Equal(replay.Body.Bytes(), less) {
				t.Fatalf("the replay answers\n  %s\nwant the first answer with the offer of %s cut out and nothing else moved\n  %s",
					replay.Body.String(), goes, less)
			}
			if replay.Header().Get("Content-Type") != first.Header().Get("Content-Type") {
				t.Fatalf("the replay's Content-Type = %q, want the first answer's %q",
					replay.Header().Get("Content-Type"), first.Header().Get("Content-Type"))
			}

			reserveForItsAuthor(t, database, graphstore.KindIssue, stays)
			empty := send("the repeat once both are reserved")
			var none struct {
				Related json.RawMessage `json:"related"`
			}
			if err := json.Unmarshal(keptResultOf(t, empty.Body.Bytes(), sent.result...), &none); err != nil || string(none.Related) != "[]" {
				t.Fatalf("the replay once both are reserved holds related %s (%v), want the empty list []", none.Related, err)
			}
			if want := bytes.Replace(less, offers[1-at], nil, 1); !bytes.Equal(empty.Body.Bytes(), want) {
				t.Fatalf("the replay once both are reserved answers\n  %s\nwant the first answer with both offers cut out and nothing else moved\n  %s",
					empty.Body.String(), want)
			}
		})
	}

	t.Run("an offer of a project the caller loses: POST /api/v1/projects/{key}/related offering two other projects' answered questions", func(t *testing.T) {
		t.Parallel()
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
			embedder: hiddenRowsEmbedder{hiddenMarker: hiddenStepsMarker}, relatedBound: meaningVerdictBound(t),
		})
		seedExec(t, database, "alice and bob, full members", `update people set member_kind = 'full' where email in ('alice', 'bob')`)
		createInteractionIssue(t, handler, project, "Quarterly planning", "")
		answered := func(other string) string {
			host := createInteractionIssue(t, handler, other, "Host of "+other, "")
			id := createSearchAsk(t, handler, host.Key, "Concealed weir sluice question of "+other+"?", "Yes", "No")
			answerSearchAsk(t, handler, id, map[string]any{"text": "Concealed answer: open the weir sluice at dawn."})
			return id
		}
		stays, goes := answered("OTHA"), answered("OTHB")
		awaitBackgroundWrites(t, served)
		settleHiddenRowsRig(t, database, deps, hiddenRowsEmbedder{hiddenMarker: hiddenStepsMarker})

		const key = "kept-offers-replay-project"
		body := map[string]any{"title": "Weir sluice timing", "text": "When is the weir sluice opened?"}
		send := func(what string) *httptest.ResponseRecorder {
			t.Helper()
			response := keyedRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/related", body, "bob", key)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
			}
			return response
		}
		otherProjectsOf := func(answer []byte) (items []string, raw []json.RawMessage) {
			t.Helper()
			if err := json.Unmarshal(keptResultOf(t, answer, "other_projects"), &raw); err != nil {
				t.Fatalf("decode other_projects of %s: %v", answer, err)
			}
			for _, offer := range raw {
				var item struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				}
				if err := json.Unmarshal(offer, &item); err != nil {
					t.Fatalf("decode the offer %s: %v", offer, err)
				}
				items = append(items, item.Kind+" "+item.ID)
			}
			return items, raw
		}
		first := send("the first request")
		kept := first.Body.Bytes()
		offered, offers := otherProjectsOf(kept)
		if want := []string{"ask " + stays, "ask " + goes}; !slices.Equal(slices.Sorted(slices.Values(offered)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("the first answer offers %v of the other projects, want the two answered questions %v: a replay that leaves one out proves nothing without both", offered, want)
		}
		at := slices.Index(offered, "ask "+goes)
		cut := append([]byte(","), offers[at]...)
		if at == 0 {
			cut = append(slices.Clone([]byte(offers[at])), ',')
		}
		if bytes.Count(kept, cut) != 1 {
			t.Fatalf("the first answer holds the offer of %s %d times, want once: %s", goes, bytes.Count(kept, cut), kept)
		}
		less := bytes.Replace(kept, cut, nil, 1)

		makeProjectPrivate(t, database, deps, "OTHB")
		replay := send("the repeat once OTHB is private and bob is off its list")
		if !replayed(replay) {
			t.Fatalf("the repeat once OTHB is private ran the check again: %s", replay.Body.String())
		}
		if got, _ := otherProjectsOf(replay.Body.Bytes()); !slices.Equal(got, []string{"ask " + stays}) {
			t.Fatalf("the replay offers %v of the other projects, want %v: the first answer's offers %v less %s, whose project bob may no longer read",
				got, []string{"ask " + stays}, offered, goes)
		}
		if !bytes.Equal(replay.Body.Bytes(), less) {
			t.Fatalf("the replay answers\n  %s\nwant the first answer with the offer of %s cut out and nothing else moved\n  %s",
				replay.Body.String(), goes, less)
		}
	})
}

// TestTheOffersAReaderMayReadHoldAnAuthorOnlyItemToTheAuthorTheCredentialProved holds the read of
// a kept answer's offers (store.ReadableOfferPlaces) to the one rule of a node reserved for its
// author, over the acting credential as refs.VisibilityArg binds it: the author that credential
// proved (graphstore.ActingCredential), compared as graphstore.AuthorIsSQL compares it. Alice
// files two issues and the second is reserved for its author (reserveForItsAuthor). Every reader
// below may read every project, so project access leaves out nothing, and each reader is answered
// the places, from 1, of the offers [public issue, reserved issue] that it may read:
//
//   - alice's cookie, and a session that names alice its owner, both prove alice: both offers;
//   - bob's cookie proves another author: the public issue alone;
//   - a reader who proves no author, as the replay itself reads (answerLessUnreadableOffers): the
//     public issue alone.
//
// A predicate that compared the credential's own kind and id, rather than the author it proved,
// would answer neither of alice's credentials her own reserved issue.
func TestTheOffersAReaderMayReadHoldAnAuthorOnlyItemToTheAuthorTheCredentialProved(t *testing.T) {
	t.Parallel()
	const project = "OFRA"
	handler, database := newTestHandlerWithStore(t)
	createSuggestionProject(t, handler, project)
	public := createSearchIssue(t, handler, project, "Weir sluice notes for every reader", "")
	reserved := createSearchIssue(t, handler, project, "Weir sluice notes for alice alone", "")
	reserveForItsAuthor(t, database, graphstore.KindIssue, reserved)

	alice := "alice"
	kinds, ids := []string{"issue", "issue"}, []string{public, reserved}
	readers := []struct {
		name  string
		actor model.Actor
		want  []int
	}{
		{"author_cookie", model.Actor{Kind: "user", ID: "alice"}, []int{1, 2}},
		{"author_owned_session", model.Actor{Kind: "session", ID: "session-0123456789abcdef", Owner: &alice}, []int{1, 2}},
		{"other_author", model.Actor{Kind: "user", ID: "bob"}, []int{1}},
		{"nobody", model.Actor{}, []int{1}},
	}
	// Finish setup and every database read before the assertion leaves. A connection or
	// fixture failure must not count as an ownership-assertion failure in the old-query control.
	places := make([][]int, len(readers))
	for index, reader := range readers {
		var err error
		places[index], err = database.ReadableOfferPlaces(t.Context(), kinds, ids, refs.VisibilityArg(reader.actor), everyProjectArgument)
		if err != nil {
			t.Fatalf("%s: read the offers it may read: %v", reader.name, err)
		}
		slices.Sort(places[index])
	}
	for index, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			if !slices.Equal(places[index], reader.want) {
				t.Errorf("%s may read the offers at places %v of [%s, public; %s, reserved for alice], want %v",
					reader.name, places[index], public, reserved, reader.want)
			}
		})
	}
}
