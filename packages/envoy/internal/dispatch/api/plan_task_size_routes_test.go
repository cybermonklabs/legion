package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// sizeRoutesPlan is a plan of tasks a and b, each opening with the attributes attrs gives it.
func sizeRoutesPlan(a, b string) string {
	opener := func(id, attrs string) string {
		if attrs == "" {
			return "{#" + id + "}"
		}
		return "{#" + id + " " + attrs + "}"
	}
	return ":::plan_task" + opener("a", a) + "\nFirst task.\n:::\n\n:::plan_task" + opener("b", b) + "\nSecond task.\n:::\n\nNotes.\n"
}

// Until the raise that creates plan_task's size, every API write route sets and changes a size as
// legion-envoy-v37.0.0, the version-16 build production serves, does, and stores it as that build
// does, its count followed by one `m`: an upload of a new document spelling it 90m, 1h30m or 2h, an
// upload replacing a document that holds a size with others, an `/edits` insert of a sized task and
// a retype giving a task a size, 0 and 10001 among them, and an accepted suggestion adding a sized
// task. This build also takes the plain count (90), which that build refuses, and refuses what no
// build takes (1d), 400 INVALID_MARKDOWN. A retype giving a size that build refuses (-1, 1.5, the
// string "90m", 2^53) is refused, 400 INVALID_OP on attributes, in that build's words, and changes
// nothing.
func TestEveryWriteRouteSetsASizeAsTheReleaseBeforeDoes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SIZEW", "Sizes every write route sets", sizeRoutesPlan("", "")+"\nIvory kettles hum.\n")
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	stored := func(what, artifactID string, want ...string) {
		t.Helper()
		live, version := documentTexts(t, handler, artifactID)
		for _, opener := range want {
			if !strings.Contains(version, opener) || !strings.Contains(live, opener) {
				t.Errorf("after %s the document's newest version reads %q and its text %q, want both to hold %s", what, version, live, opener)
			}
		}
	}

	for _, row := range []struct{ written, stored string }{
		{"90m", "90m"}, {"1h30m", "90m"}, {"2h", "120m"}, {"90", "90m"},
	} {
		name := "new-" + row.written + ".md"
		id := seedUploadedDocument(t, handler, issue.Key, name, sizeRoutesPlan(`size="`+row.written+`"`, ""))
		stored("the upload of a new document whose task a spells "+row.written, id, `{#a size="`+row.stored+`"}`, "{#b}")
	}
	refused := postUpload(t, handler, issue.Key, map[string]any{"name": "new-1d.md", "content": sizeRoutesPlan(`size="1d"`, "")})
	expectRefusal(t, "the upload of a new document whose task a spells 1d", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`attribute "size" must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)`)

	held := seedUploadedDocument(t, handler, issue.Key, "held.md", sizeRoutesPlan(`size="90m"`, ""))
	replaced := postUpload(t, handler, issue.Key, map[string]any{
		"name": "held.md", "content": sizeRoutesPlan(`size="45m"`, `size="30m"`), "precondition": uploadBaseNamed(t, handler, owner, "held.md"),
	})
	if replaced.Code != http.StatusCreated {
		t.Fatalf("the upload replacing a document whose task a holds 90, changing it to 45m and giving b 30m: status=%d body=%s, want 201", replaced.Code, replaced.Body.String())
	}
	stored("the upload changing a's size and giving b one", held, `{#a size="45m"}`, `{#b size="30m"}`)

	edit := func(what string, op map[string]any) {
		t.Helper()
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+held+"/edits", map[string]any{"actor": sessionActor(), "ops": []map[string]any{op}})
		if response.Code != http.StatusOK {
			t.Fatalf("the edit %s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
		}
	}
	edit("inserting task c of size 30m", map[string]any{"op": "insert", "after": "end", "markdown": ":::plan_task{#c size=\"30m\"}\nThird task.\n:::\n"})
	stored("the insert", held, `{#c size="30m"}`)
	edit("retyping task b with size 15", map[string]any{"op": "retype", "block": "b", "type": "plan_task", "attributes": map[string]any{"size": 15}})
	stored("the retype", held, `{#a size="45m"}`, `{#b size="15m"}`)
	for _, minutes := range []int{0, 10001} {
		edit(fmt.Sprintf("retyping task b with size %d", minutes), map[string]any{"op": "retype", "block": "b", "type": "plan_task", "attributes": map[string]any{"size": minutes}})
		stored(fmt.Sprintf("the retype giving b %d", minutes), held, fmt.Sprintf(`{#b size="%dm"}`, minutes))
	}
	const heldRefusal = `operation 0: invalid document operation field "attributes": outside Proof schema: typed block "plan_task" attribute "size": attribute "size" must be a non-negative safe whole number of minutes`
	for _, minutes := range []any{-1, 1.5, "90m", float64(1 << 53)} {
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+held+"/edits", map[string]any{"actor": sessionActor(), "ops": []map[string]any{
			{"op": "retype", "block": "b", "type": "plan_task", "attributes": map[string]any{"size": minutes}},
		}})
		if code, text := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_OP" || text != heldRefusal {
			t.Errorf("the retype giving b the size %#v: status=%d code=%s text=%q, want 400 INVALID_OP %q", minutes, response.Code, code, text, heldRefusal)
		}
	}
	stored("the refused retypes", held, `{#b size="10001m"}`)

	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Add a task.", "anchor": map[string]any{"artifact": "spec", "quote": "Ivory kettles hum."}, "actor": sessionActor(),
		"suggestion": map[string]string{"replace_with": "Ivory kettles hum.\n\n:::plan_task{#d size=\"30m\"}\nFourth task.\n:::"},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("the suggestion adding a sized task: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	accepted := dispatchRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/comments/%s/accept", comment), map[string]any{}, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("the accept of the suggestion adding a task of size 30m: status=%d body=%s, want 200", accepted.Code, accepted.Body.String())
	}
	stored("the accepted suggestion", issue.PrimaryArtifactID, `{#d size="30m"}`)
}
