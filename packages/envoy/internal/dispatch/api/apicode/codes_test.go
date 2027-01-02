package apicode

import (
	"fmt"
	"net/http"
	"testing"
)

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

func TestAProblemsTitleDoesNotChangeWithTheCallsStatus(t *testing.T) {
	t.Parallel()
	fromCall := 0
	for _, code := range All() {
		if !code.StatusFromCall() {
			continue
		}
		fromCall++
		if code.Title() == "" {
			t.Errorf("%s has no title of its own", code)
		}
		for status := 200; status < 600; status++ {
			if text := http.StatusText(status); text != "" && code.Title() == text {
				t.Errorf("the title %q of %s is the text of the call's status %d", text, code, status)
			}
		}
	}
	if fromCall == 0 {
		t.Fatal("no code takes its status from the call")
	}
	if got, want := ParentCycle.Title(), http.StatusText(ParentCycle.Status()); got != want {
		t.Errorf("ISSUE_CYCLE's title = %q, want its status's text %q", got, want)
	}
	if got := APIV1Ended.Title(); got != "" {
		t.Errorf("API_V1_ENDED, which /api/v2 does not answer, has the title %q", got)
	}
}

func TestEachV2NameNamesItsCode(t *testing.T) {
	t.Parallel()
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

func TestAV2NameHasOneStatus(t *testing.T) {
	t.Parallel()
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
