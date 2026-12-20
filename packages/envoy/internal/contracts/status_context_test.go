package contracts

import "testing"

// The GraphQL answer of one status context reads as its newest status: the state lower-cased, a
// Bot creator's login with "[bot]" added and its databaseId as the id, and an unknown creator for a
// null creator or one with no databaseId; an answer naming no such context reads nothing. Mutants:
// "[bot]" dropped; a creator with no databaseId kept (each fails).
func TestAStatusContextAnswerReadsItsNewestStatusWithItsCreator(t *testing.T) {
	t.Parallel()
	answer := func(creator string) []byte {
		return []byte(`{"data":{"repository":{"object":{"status":{"context":{"context":"ci/marked","state":"FAILURE",` +
			`"description":"2 failed","targetUrl":"https://ci.example/1","createdAt":"2026-12-19T10:00:00Z","creator":` + creator + `}}}}}}`)
	}
	for _, tc := range []struct {
		name, creator, login, id string
	}{
		{"a bot", `{"__typename":"Bot","login":"legion-bot","databaseId":77}`, "legion-bot[bot]", "77"},
		{"a bot already marked", `{"__typename":"Bot","login":"legion-bot[bot]","databaseId":77}`, "legion-bot[bot]", "77"},
		{"a user", `{"__typename":"User","login":"alice","databaseId":5}`, "alice", "5"},
		{"no database id", `{"__typename":"Bot","login":"legion-bot"}`, "", ""},
		{"a null creator", `null`, "", ""},
	} {
		obs, ok := DecodeStatusContextAnswer(answer(tc.creator))
		want := StatusObservation{Context: "ci/marked", State: "failure", Description: "2 failed", URL: "https://ci.example/1",
			CreatedAt: "2026-12-19T10:00:00Z", CreatorLogin: tc.login, CreatorID: tc.id}
		if !ok || obs != want {
			t.Errorf("%s: read %+v (%t), want %+v", tc.name, obs, ok, want)
		}
	}
	for _, body := range []string{
		`{"data":{"repository":{"object":{"status":{"context":null}}}}}`,
		`{"data":{"repository":{"object":{"status":null}}}}`,
		`{"data":{"repository":null},"errors":[{"message":"Could not resolve to a Repository"}]}`,
		`not json`,
	} {
		if obs, ok := DecodeStatusContextAnswer([]byte(body)); ok {
			t.Errorf("%s read as %+v, want nothing", body, obs)
		}
	}
}
