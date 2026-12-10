package cipherclient

import "testing"

// TestOnlyANamedWholeBoundIsReadFromALifetimeRefusal reads the bound a GRANT_REQUIRES_LIFETIME
// refusal names, and none from every other body: the same refusal of a broker from before
// max_lifetime_seconds, which leaves a client nothing to ask within, so it stays refused; a bound
// that is no whole number of at least a second; another code carrying the member; and a body that
// is no JSON object.
func TestOnlyANamedWholeBoundIsReadFromALifetimeRefusal(t *testing.T) {
	t.Parallel()
	const message = `"error":"a requested secret requires a shorter grant lifetime: KEY allows at most 1h; ask with agent-secrets --ttl 1h"`
	for _, row := range []struct {
		name string
		body string
		want int
	}{
		{"a refusal naming its bound", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":3600,"answer_id":"a"}`, 3600},
		{"a one-second bound", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":1}`, 1},
		{"a broker from before the member", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"answer_id":"a"}`, 0},
		{"a null bound", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":null}`, 0},
		{"a zero bound", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":0}`, 0},
		{"a negative bound", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":-5}`, 0},
		{"a fractional bound", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":1.5}`, 0},
		{"a bound written as text", `{"code":"GRANT_REQUIRES_LIFETIME",` + message + `,"max_lifetime_seconds":"3600"}`, 0},
		{"another code", `{"code":"UNKNOWN_SECRET","error":"no such secret","max_lifetime_seconds":3600}`, 0},
		{"no JSON", `404 page not found`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := LifetimeBound([]byte(row.body))
			switch {
			case row.want == 0 && got != nil:
				t.Fatalf("LifetimeBound(%s) = %d seconds, want no bound", row.body, got.MaxLifetimeSeconds)
			case row.want != 0 && (got == nil || got.MaxLifetimeSeconds != row.want):
				t.Fatalf("LifetimeBound(%s) = %v, want %d seconds", row.body, got, row.want)
			}
		})
	}
}

// TestOnlyTheEndlessCodeReadsAsGrantNeverEnds reads the successor refusal of a grant with no end,
// and nothing from a body of another code or no JSON.
func TestOnlyTheEndlessCodeReadsAsGrantNeverEnds(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		`{"code":"GRANT_NEVER_ENDS","error":"replaces names a grant that lasts until its session ends, which needs no successor","answer_id":"a"}`: true,
		`{"code":"NOT_FOUND","error":"no such grant"}`:                             false,
		`{"code":"GRANT_REQUIRES_LIFETIME","error":"x","max_lifetime_seconds":60}`: false,
		`404 page not found`: false,
	} {
		if got := GrantNeverEnds([]byte(body)) != nil; got != want {
			t.Errorf("GrantNeverEnds(%s) = %t, want %t", body, got, want)
		}
	}
}
