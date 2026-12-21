package apicode

import (
	"fmt"
	"net/http"
	"testing"
)

// All lists the codes by String, so the order Go initializes the files that declare them in does
// not reach a reader, and a code a change adds needs no line beside another code's.
func TestAllIsSortedByCode(t *testing.T) {
	t.Parallel()
	codes := All()
	for i := 1; i < len(codes); i++ {
		if codes[i-1].String() >= codes[i].String() {
			t.Errorf("All() lists %s before %s", codes[i-1], codes[i])
		}
	}
	codes[0] = Code{}
	if All()[0].IsZero() {
		t.Error("All() handed out its own slice: a caller's write changed the codes the next caller reads")
	}
}

// ANSWER_NOT_KEPT answers at the status of the first answer it could not keep, so its problem's
// title is its own: a title read from the call's status would change from call to call, which
// RFC 9457 (section 3.1.3) rules out. Every other code's title is the text of its status.
func TestAProblemsTitleDoesNotChangeWithTheCallsStatus(t *testing.T) {
	title := AnswerNotKept.Title()
	if title == "" {
		t.Fatal("ANSWER_NOT_KEPT has no title of its own")
	}
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		if title == http.StatusText(status) {
			t.Errorf("ANSWER_NOT_KEPT's title %q is the text of the call's status %d", title, status)
		}
	}
	if got, want := ParentCycle.Title(), http.StatusText(ParentCycle.Status()); got != want {
		t.Errorf("ISSUE_CYCLE's title = %q, want its status's text %q", got, want)
	}
	if got := APIV1Ended.Title(); got != "" {
		t.Errorf("API_V1_ENDED, which /api/v2 does not answer, has the title %q", got)
	}
}

// A kept refusal names its code by the /api/v2 name it was written under, and its replay finds
// the code again by that name (ByName).
func TestEachV2NameNamesItsCode(t *testing.T) {
	for _, code := range All() {
		if !code.InV2() {
			continue
		}
		named, found := ByName(code.Name())
		if !found || named.Name() != code.Name() || named.Status() != code.Status() || named.Title() != code.Title() {
			t.Errorf("ByName(%q) = %s, %t, want a code of that name, status and title", code.Name(), named, found)
		}
	}
	for _, name := range []string{"", "NOT_A_CODE", APIV1Ended.V1Name(), SigninFailed.ServerName()} {
		if named, found := ByName(name); found {
			t.Errorf("ByName(%q) = %s, want no code: /api/v2 answers none under that name", name, named)
		}
	}
}

// v2NameClashes names each v2 name two of codes answer at two statuses.
func v2NameClashes(codes []Code) []string {
	var clashes []string
	first := map[string]Code{}
	for _, code := range codes {
		if !code.InV2() {
			continue
		}
		if earlier, seen := first[code.Name()]; seen && earlier.Status() != code.Status() {
			clashes = append(clashes, fmt.Sprintf("%s answers %d as %s and %d as %s", code.Name(), earlier.Status(), earlier, code.Status(), code))
			continue
		}
		first[code.Name()] = code
	}
	return clashes
}

// A v2 name answers with one status wherever it is written, so the v2 document can list each name
// once with its status, and a client can read a code without its status: two constants may share a
// v2 name (ParentCycle and DependencyCycle are ISSUE_CYCLE) only at one status.
func TestAV2NameHasOneStatus(t *testing.T) {
	for _, clash := range v2NameClashes(All()) {
		t.Error(clash)
	}
	t.Run("a second status for a v2 name fails it", func(t *testing.T) {
		scratch := Code{name: ParentCycle.Name(), status: http.StatusBadRequest, v1Name: "SCRATCH", v1Status: http.StatusBadRequest}
		if clashes := v2NameClashes(append(All(), scratch)); len(clashes) != 1 {
			t.Fatalf("a scratch constant answering %s at 400 beside the two at 409: clashes %q, want one", ParentCycle.Name(), clashes)
		}
	})
}
