package contracts

import (
	"slices"
	"testing"
)

func TestDispatchClaimHoldersAreHiddenWhereverAClaimNamesThem(t *testing.T) {
	t.Parallel()
	const (
		system  = `{"kind":"system","id":"dispatch"}`
		hidden  = `{"kind":"session","id":"hidden-holder","origin":{"session_title":"A title, with \"} quotes"}}`
		spaced  = `{ "id" : "hidden-holder" , "kind" : "session" }`
		visible = `{"kind":"session","id":"visible-holder"}`
		person  = `{"kind":"user","id":"hidden-holder"}`
		quoted  = `"Readable \"claim\":{\"actor\":{\"kind\":\"session\",\"id\":\"hidden-holder\"}}, \"claimant\":\"hidden-holder\""`
	)
	for _, tc := range []struct{ name, text, want string }{
		{"an issue", `{"key":"A-1","claim":{"actor":` + hidden + `,"at":"2026-12-27T10:00:00Z"},"title":` + quoted + `}`,
			`{"key":"A-1","claim":{"actor":` + system + `,"at":"2026-12-27T10:00:00Z"},"title":` + quoted + `}`},
		{"a list", `[{"claim":{"at":[1,2.5,true],"actor":` + spaced + `}},{"claim":null},{"claim":{"actor":` + visible + `}},{"claim" : {"actor":` + hidden + `}}]`,
			`[{"claim":{"at":[1,2.5,true],"actor":` + system + `}},{"claim":null},{"claim":{"actor":` + visible + `}},{"claim" : {"actor":` + system + `}}]`},
		{"an event", `{"claim":null,"previous_claim":{"actor":` + hidden + `},"reason":"claim"}`, `{"claim":null,"previous_claim":{"actor":` + system + `},"reason":"claim"}`},
		{"a thread", `{"claimant":"hidden-holder","followers":["hidden-holder"]}`, `{"claimant":null,"followers":["hidden-holder"]}`},
		{"an author who holds no claim", `{"author":` + hidden + `,"claim":{"actor":` + person + `},"claimant":null}`, `{"author":` + hidden + `,"claim":{"actor":` + person + `},"claimant":null}`},
		{"claims of other shapes", `{"claim":"The holder waits","nested":{"claim":{"state":"working"}},"claim":{}}`, `{"claim":"The holder waits","nested":{"claim":{"state":"working"}},"claim":{}}`},
		{"malformed text", `{"claim":{"actor":` + hidden, `{"claim":{"actor":` + hidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holders := DispatchClaimHolders([]byte(tc.text))
			for _, holder := range holders {
				if !slices.Contains([]string{"hidden-holder", "visible-holder"}, holder.Session) {
					t.Errorf("the text names the holder %q", holder.Session)
				}
			}
			got, changed := HideDispatchClaimHolders([]byte(tc.text), holders, func(session string) bool { return session == "hidden-holder" })
			if string(got) != tc.want || changed != (tc.want != tc.text) {
				t.Errorf("changed=%t\n got %s\nwant %s", changed, got, tc.want)
			}
		})
	}
}
