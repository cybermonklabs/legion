package approval

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// scopeReport is a dry-run report carrying one profile_scopes entry, written here by hand in the
// shape the dry run writes, so the page is read against the producer's contract and not against
// whatever this package would have produced for itself.
func scopeReport(entry string) []byte {
	return []byte(`{"base_revision":"12","counts":{"request_decision_replay":{"state":"complete","dropped":0,"since":"2026-12-20T09:30:00Z"}},"entries":[],"profile_scopes":[` + entry + `]}`)
}

const (
	scopeBefore = `"before":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read"},"allow":null,` +
		`"released":"a token for this profile alone","tier":"human",` +
		`"placement":"behind the proxy kind github","kind":{"name":"github","hosts":["api.github.com"],"headers":["authorization"],"ways":["mint"],"allow":["GET /repos/*"]}}`
	scopeAfterWider = `"after":{"accounts":["acme"],"repositories":null,"permissions":{"contents":"read"},"allow":null,` +
		`"released":"the App itself","tier":"agent",` +
		`"placement":"behind the proxy kind github","kind":{"name":"github","hosts":["api.github.com"],"headers":["authorization"],"ways":["mint"],"allow":["GET /repos/*"]}}`
	scopeAfterNarrower = `"after":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read"},"allow":[],` +
		`"placement":"behind the proxy kind github","kind":{"name":"github","hosts":["api.github.com"],"headers":["authorization"],"ways":["mint"],"allow":["GET /repos/*"]}}`
)

func scopePage(t *testing.T, report []byte, login string) string {
	t.Helper()
	p, f := policyPageFixture()
	f.change.Report = report
	w := httptest.NewRecorder()
	p.ServePolicyChange(w, policyRequest("GET", "/policy/changes/"+f.change.ID.String(), f.change.ID, nil), policyBrowser(login))
	if w.Code != http.StatusOK {
		t.Fatalf("the change page answered %d: %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// scopeSection is the page's own section on scopes. The report's JSON is printed whole further
// down, where it holds each of these values and null as well, so a check of the whole page would
// find there what the section leaves out.
func scopeSection(t *testing.T, body string) string {
	t.Helper()
	_, after, found := strings.Cut(body, "<h2>What this change alters</h2>")
	section, _, closed := strings.Cut(after, "</section>")
	if !found || !closed {
		t.Fatalf("the page has no section on what the change alters: %s", body)
	}
	return section
}

// requireScopeSection requires every want in the section and no avoid there. Markup among avoid is
// looked for in the whole page, since a value nobody escaped does its harm wherever it is.
func requireScopeSection(t *testing.T, body string, wants, avoids []string) {
	t.Helper()
	section := scopeSection(t, body)
	for _, want := range wants {
		if !strings.Contains(section, want) {
			t.Errorf("the section does not show %q: %s", want, section)
		}
	}
	for _, avoid := range avoids {
		if strings.Contains(section, avoid) || strings.HasPrefix(avoid, "<") && strings.Contains(body, avoid) {
			t.Errorf("the page shows %q, which it must not: %s", avoid, body)
		}
	}
}

// unproxiedSection is the page's own section on the tokens it hands out, read apart from the rest
// for the reason scopeSection is: the report's JSON is printed whole further down, where
// "scope":null and every value of an entry stand, so a check of the whole page would find there
// what the section itself leaves out.
func unproxiedSection(t *testing.T, body string) string {
	t.Helper()
	_, after, found := strings.Cut(body, "<h2>Tokens Cipher hands over</h2>")
	section, _, closed := strings.Cut(after, "</section>")
	if !found || !closed {
		t.Fatalf("the page has no section on the tokens it hands over: %s", body)
	}
	return section
}

// requireUnproxiedSection requires every want in that section and no avoid there. Markup among
// avoid is looked for in the whole page, since a value nobody escaped does its harm wherever it
// is.
func requireUnproxiedSection(t *testing.T, body string, wants, avoids []string) {
	t.Helper()
	section := unproxiedSection(t, body)
	for _, want := range wants {
		if !strings.Contains(section, want) {
			t.Errorf("the section does not show %q: %s", want, section)
		}
	}
	for _, avoid := range avoids {
		if strings.Contains(section, avoid) || strings.HasPrefix(avoid, "<") && strings.Contains(body, avoid) {
			t.Errorf("the page shows %q, which it must not: %s", avoid, body)
		}
	}
}

// TestPolicyPageShowsEachProfileScope reads the section a person decides on. The control is the
// last case: the same page built from a report with no profile_scopes member shows none of the
// section's words, so a page that printed the section's headings whatever the report held would
// fail here.
func TestPolicyPageShowsEachProfileScope(t *testing.T) {
	for _, c := range []struct {
		name, entry string
		want, avoid []string
	}{
		{
			name:  "a profile that reaches more",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":["its repositories list is removed: every repository of the installation is reachable"],` + scopeBefore + `,` + scopeAfterWider + `}`,
			want: []string{
				"These profiles reach more than they did",
				"its repositories list is removed: every repository of the installation is reachable",
				"github.legion.read", "GITHUB_APP",
				"acme/widgets", "every repository of the installation",
				"contents: read", "behind the proxy kind github",
				"<td>Hands out</td><td>a token for this profile alone</td><td>the App itself</td>",
				"<td>Tier</td><td>human</td><td>agent</td>",
				"These profiles change what they can reach, whatever the replayed decisions below say.",
			},
			avoid: []string{"null", "No profile reaches more than it did"},
		},
		{
			name:  "a profile that reaches less",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":[],` + scopeBefore + `,` + scopeAfterNarrower + `}`,
			want:  []string{"No profile reaches more than it did", "every request the kind allows", "no request"},
			avoid: []string{"null", "These profiles reach more than they did"},
		},
		{
			name:  "a profile the change adds",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":["the profile is new: it reaches acme/widgets"],"before":null,` + scopeAfterWider + `}`,
			want:  []string{"not served before", "the profile is new: it reaches acme/widgets"},
			avoid: []string{"null", "no longer served"},
		},
		{
			name:  "a profile the change removes",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":[],` + scopeBefore + `,"after":null}`,
			want:  []string{"no longer served", "No profile reaches more than it did"},
			avoid: []string{"null", "not served before"},
		},
		{
			name:  "a value holding HTML",
			entry: `{"profile":"<script>alert(1)</script>","credential":"GITHUB_APP","wider":["<img src=x onerror=alert(2)>"],` + scopeBefore + `,` + scopeAfterWider + `}`,
			want:  []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "onerror=alert(2)&gt;"},
			avoid: []string{"<script>alert(1)</script>", "<img src=x onerror="},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireScopeSection(t, scopePage(t, scopeReport(c.entry), policyAuthor), c.want, c.avoid)
		})
	}

	t.Run("the control, a report with no scope section", func(t *testing.T) {
		body := scopePage(t, []byte(`{"base_revision":"12","counts":{},"entries":[]}`), policyAuthor)
		for _, avoid := range []string{"What this change alters", "No profile reaches more than it did", "These profiles reach more than they did"} {
			if strings.Contains(body, avoid) {
				t.Fatalf("a report with no profile_scopes still shows %q, so this test cannot fail on a page that leaves the section out: %s", avoid, body)
			}
		}
	})
}

// TestPolicyScopesReachTheOwnerWhoApproves holds the owner's page to the author's: an owner
// decides on what the author decided on, and a section only the author saw would be an approval
// given on something else.
func TestPolicyScopesReachTheOwnerWhoApproves(t *testing.T) {
	report := scopeReport(`{"profile":"github.legion.read","credential":"GITHUB_APP","wider":["its repositories list is removed: every repository of the installation is reachable"],` + scopeBefore + `,` + scopeAfterWider + `}`)
	author, owner := scopePage(t, report, policyAuthor), scopePage(t, report, policyOwner)
	for _, want := range []string{"These profiles reach more than they did", "its repositories list is removed: every repository of the installation is reachable", "every repository of the installation"} {
		if !strings.Contains(owner, want) {
			t.Fatalf("the owner's page does not show %q: %s", want, owner)
		}
		if !strings.Contains(author, want) {
			t.Fatalf("the author's page does not show %q: %s", want, author)
		}
	}
}

// TestPolicyScopesSayWhenTheyCannotBeRead holds a report whose scope section this build cannot
// read to a warning. Showing no section would read as a change that alters no profile, which is
// the one answer the page must never invent.
func TestPolicyScopesSayWhenTheyCannotBeRead(t *testing.T) {
	body := scopePage(t, []byte(`{"counts":{},"entries":[],"profile_scopes":{"profile":"github.legion.read"}}`), policyAuthor)
	if !strings.Contains(body, "Cipher could not read the profile scopes in this report") {
		t.Fatalf("a scope section this build cannot read is not reported: %s", body)
	}
	clean := scopePage(t, []byte(`{"counts":{},"entries":[]}`), policyAuthor)
	if strings.Contains(clean, "Cipher could not read the profile scopes in this report") {
		t.Fatalf("a report with no scope section warns all the same, so the warning says nothing: %s", clean)
	}
}

// TestPolicyScopesShowAnUnreadSide reads what the page says when the dry run itself could not
// read one side of a profile. The sentence that must never appear in any of these is "No profile
// reaches more than it did": nobody knows that of a side nobody could read. The control is the
// last case, a page built from the same entries with both unread members dropped, which does say
// it — so a page that ignored the two fields fails here.
func TestPolicyScopesShowAnUnreadSide(t *testing.T) {
	const beforeWhy = "profile github.legion.read: the profile's proxy kind is ambiguous"
	const afterWhy = "profile github.legion.read: its credential has no row"
	const wider = "what it reached before cannot be read, so everything it reaches now is to be read as new"
	for _, c := range []struct {
		name, entry string
		want, avoid []string
	}{
		{
			name: "the old side could not be read",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":["` + wider + `"],"before":null,"before_unread":"` + beforeWhy + `",` +
				scopeAfterWider + `}`,
			want:  []string{html.EscapeString(beforeWhy), "Before: ", "could not be read", wider},
			avoid: []string{"No profile reaches more than it did", "not served before", "null"},
		},
		{
			name:  "the new side could not be read",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":[],` + scopeBefore + `,"after":null,"after_unread":"` + afterWhy + `"}`,
			want:  []string{afterWhy, "After: ", "could not be read", "acme/widgets"},
			avoid: []string{"No profile reaches more than it did", "no longer served", "null"},
		},
		{
			name: "neither side could be read",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":[],"before":null,"before_unread":"` + beforeWhy + `",` +
				`"after":null,"after_unread":"` + afterWhy + `"}`,
			want:  []string{html.EscapeString(beforeWhy), afterWhy, "Cipher could not read one or both sides"},
			avoid: []string{"No profile reaches more than it did", "not served before", "no longer served", "<th>Before</th>", "null"},
		},
		{
			name: "a reason holding HTML",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","wider":[],"before":null,` +
				`"before_unread":"<img src=x onerror=alert(3)>",` + scopeAfterWider + `}`,
			want:  []string{"onerror=alert(3)&gt;"},
			avoid: []string{"<img src=x onerror=", "No profile reaches more than it did"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireScopeSection(t, scopePage(t, scopeReport(c.entry), policyAuthor), c.want, c.avoid)
		})
	}

	t.Run("the control, a page that ignores the unread members", func(t *testing.T) {
		body := scopePage(t, scopeReport(`{"profile":"github.legion.read","credential":"GITHUB_APP","wider":[],`+scopeBefore+`,"after":null}`), policyAuthor)
		if !strings.Contains(body, "No profile reaches more than it did") {
			t.Fatalf("an entry with no unread member does not say that no profile reaches more, so the cases above cannot fail on a page that ignores those members: %s", body)
		}
	})
}

// TestPolicyPageShowsTheCasesItCouldNotCompare reads the count beside the dropped-records
// warning. A report that compared every case shows none of it, which is the control: without that
// case a page printing the warning whatever the counts held would pass.
func TestPolicyPageShowsTheCasesItCouldNotCompare(t *testing.T) {
	report := func(counts string) []byte {
		return []byte(`{"base_revision":"12","counts":{"request_decision_replay":{"state":"complete","dropped":0,"since":"2026-12-20T09:30:00Z"}` + counts + `},"entries":[]}`)
	}
	t.Run("cases it could not compare", func(t *testing.T) {
		body := scopePage(t, report(`,"not_compared":{"count":9,"names":7,"cases":["GITHUB_APP.read, 3 sessions: its requester could not be read","GITHUB_APP.read, 2 recorded requests: its profile has no row"]}`), policyAuthor)
		for _, want := range []string{"could not compare 9 case(s) of 7 name(s)", "may miss a loss or a gain of access", "GITHUB_APP.read, 3 sessions: its requester could not be read", "GITHUB_APP.read, 2 recorded requests: its profile has no row"} {
			if !strings.Contains(body, want) {
				t.Errorf("the page does not show %q: %s", want, body)
			}
		}
	})
	t.Run("a count with no name count beside it", func(t *testing.T) {
		body := scopePage(t, report(`,"not_compared":{"count":9,"cases":["GITHUB_APP.read, 3 sessions: its requester could not be read"]}`), policyAuthor)
		if !strings.Contains(body, "could not compare 9 case(s), so") {
			t.Fatalf("the page does not say the count alone where the report gave no name count: %s", body)
		}
		if strings.Contains(body, "name(s)") {
			t.Fatalf("the page names a count of names it was never given: %s", body)
		}
	})
	t.Run("a reason holding HTML", func(t *testing.T) {
		body := scopePage(t, report(`,"not_compared":{"count":1,"cases":["<img src=x onerror=alert(4)>"]}`), policyAuthor)
		if !strings.Contains(body, "onerror=alert(4)&gt;") || strings.Contains(body, "<img src=x onerror=") {
			t.Fatalf("the page does not escape an uncompared case's reason: %s", body)
		}
	})
	t.Run("the control, a report that compared every case", func(t *testing.T) {
		for _, counts := range []string{"", `,"not_compared":{"count":0,"cases":[]}`} {
			body := scopePage(t, report(counts), policyAuthor)
			if strings.Contains(body, "could not compare") || strings.Contains(body, "may miss a loss or a gain of access") {
				t.Fatalf("a report that compared every case still warns, so this test cannot fail on a page that always warns: %s", body)
			}
		}
	})
}

// unproxiedReport is a dry-run report carrying one unproxied_profiles entry, written here by hand
// in the shape the dry run writes, so the page is read against the producer's contract.
func unproxiedReport(entry string) []byte {
	return []byte(`{"base_revision":"12","counts":{},"entries":[],"unproxied_profiles":[` + entry + `]}`)
}

const unproxiedScope = `"scope":{"accounts":["acme"],"repositories":null,"permissions":{"contents":"read"},"allow":null,` +
	`"placement":"handed to the session, with no host limiting it","kind":null}`

// TestPolicyPageNamesTokensCipherHandsOver reads the section a person decides on before they take
// a policy on a whole App for a limit on every profile of it. The control is the last case: a
// report with no unproxied_profiles member shows none of the section's words, so a page that
// printed the section whatever the report held would fail there.
func TestPolicyPageNamesTokensCipherHandsOver(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, entry string
		want, avoid []string
	}{
		{
			name: "a profile a policy cannot limit",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP",` + unproxiedScope +
				`,"not_enforced":[{"policy":"team/get-only","fields":["method","path"]}]}`,
			want: []string{
				"Tokens Cipher hands over", "github.legion.read", "GITHUB_APP",
				"sees none of the requests made with the token",
				"team/get-only", "method, path",
				"every repository of the installation", "contents: read",
				"put the profile behind a proxy kind and take away any",
				"app-field",
				"permit of its credential, list its repositories, or lower its permissions",
			},
			avoid: []string{"null", "No policy of this revision limits this profile"},
		},
		{
			name:  "a profile no policy covers",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP",` + unproxiedScope + `,"not_enforced":[]}`,
			want:  []string{"No policy of this revision limits this profile by anything of a request"},
			avoid: []string{"null", "do not limit it"},
		},
		{
			name:  "a scope that could not be read",
			entry: `{"profile":"github.legion.read","credential":"GITHUB_APP","scope":null,"scope_unread":"its credential GITHUB_APP has no row in that revision","not_enforced":[]}`,
			want:  []string{"its credential GITHUB_APP has no row in that revision"},
			avoid: []string{"null", "<th>What the token reaches</th>"},
		},
		{
			name: "a name holding HTML",
			entry: `{"profile":"<script>alert(5)</script>","credential":"GITHUB_APP",` + unproxiedScope +
				`,"not_enforced":[{"policy":"<img src=x onerror=alert(6)>","fields":["method"]}]}`,
			want:  []string{"&lt;script&gt;alert(5)&lt;/script&gt;", "onerror=alert(6)&gt;"},
			avoid: []string{"<script>alert(5)</script>", "<img src=x onerror="},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireUnproxiedSection(t, scopePage(t, unproxiedReport(c.entry), policyAuthor), c.want, c.avoid)
		})
	}

	t.Run("the control, a report with no unproxied member", func(t *testing.T) {
		body := scopePage(t, []byte(`{"base_revision":"12","counts":{},"entries":[]}`), policyAuthor)
		for _, avoid := range []string{"Tokens Cipher hands over", "hand their token out"} {
			if strings.Contains(body, avoid) {
				t.Fatalf("a report with no unproxied_profiles still shows %q, so this test cannot fail on a page that leaves the section out: %s", avoid, body)
			}
		}
	})
}

// TestUnproxiedProfilesReachTheOwnerWhoApproves holds the owner's page to the author's: an
// approval given without this section is an approval given on something else.
func TestUnproxiedProfilesReachTheOwnerWhoApproves(t *testing.T) {
	t.Parallel()
	report := unproxiedReport(`{"profile":"github.legion.read","credential":"GITHUB_APP",` + unproxiedScope +
		`,"not_enforced":[{"policy":"team/get-only","fields":["method"]}]}`)
	for login, who := range map[string]string{policyAuthor: "the author", policyOwner: "an owner"} {
		body := scopePage(t, report, login)
		for _, want := range []string{"Tokens Cipher hands over", "team/get-only", "github.legion.read"} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s's page does not show %q: %s", who, want, body)
			}
		}
	}
}

// TestUnproxiedProfilesSayWhenTheyCannotBeRead holds a member this build cannot read to a
// warning. Showing none would read as a change whose every affected profile is one Cipher still
// carries the requests of, which is the one answer the page must never invent.
func TestUnproxiedProfilesSayWhenTheyCannotBeRead(t *testing.T) {
	t.Parallel()
	body := scopePage(t, []byte(`{"counts":{},"entries":[],"unproxied_profiles":{"profile":"github.legion.read"}}`), policyAuthor)
	if !strings.Contains(body, "Cipher could not read which of these profiles hand their tokens over") {
		t.Fatalf("a member this build cannot read is not reported: %s", body)
	}
	clean := scopePage(t, []byte(`{"counts":{},"entries":[]}`), policyAuthor)
	if strings.Contains(clean, "Cipher could not read which of these profiles hand their tokens over") {
		t.Fatalf("a report with no such member warns all the same, so the warning says nothing: %s", clean)
	}
}

// TestPolicyPageSaysWhenItCannotReadTheCounts: a counts member that does not decode leaves the
// replay and the uncompared cases nil. A page that printed neither and said nothing of it would
// show an owner a clean replay and a complete comparison that nobody computed.
//
// The control is the second half: a readable report must still print its replay state, so this
// cannot pass on a page that warns about every report.
func TestPolicyPageSaysWhenItCannotReadTheCounts(t *testing.T) {
	t.Parallel()
	const warning = "Cipher could not read this report's counts"
	// The owner reads the page here, not the author: the fixture's change waits for that owner,
	// and the page offers the author nothing while anyone is still waiting (ServePolicyChange).
	// So an owner's approve form is the decision this test is about withholding.
	body := scopePage(t, []byte(`{"base_revision":"12","counts":[],"entries":[]}`), policyOwner)
	if !strings.Contains(body, warning) {
		t.Fatalf("a counts member this build cannot read is not reported: %s", body)
	}
	if strings.Contains(body, "Request decisions replayed") {
		t.Fatalf("the page states a replay it could not read: %s", body)
	}
	if strings.Contains(body, `/confirm"`) || strings.Contains(body, `/approve"`) {
		t.Fatalf("the page offers a decision on a report it could not read: %s", body)
	}

	clean := scopePage(t, []byte(`{"base_revision":"12","counts":{"request_decision_replay":{"state":"complete","dropped":0,"since":"2026-12-20T09:30:00Z"}},"entries":[]}`), policyOwner)
	if strings.Contains(clean, warning) {
		t.Fatalf("a readable report warns all the same, so the warning says nothing: %s", clean)
	}
	if !strings.Contains(clean, "Request decisions replayed: complete") {
		t.Fatalf("a readable report does not state its replay: %s", clean)
	}
	if !strings.Contains(clean, `/approve"`) {
		t.Fatalf("a readable report offers the owner no decision, so the case above says nothing about withholding one: %s", clean)
	}
}

// TestPolicyPageNamesHowEachTokenLeaves holds the page to both ways a token leaves Cipher. A
// profile behind a proxy whose credential still has an app-field permit hands its token out all
// the same, and a reader who saw only "no proxy kind" would take it for one that does not. The
// control is the last case: an entry whose handed_over is empty prints none of those words, so a
// page that printed a fixed sentence whatever the report held would fail there.
func TestPolicyPageNamesHowEachTokenLeaves(t *testing.T) {
	t.Parallel()
	const noProxy = "no proxy kind stands in front of it, so the session holds its token"
	const field = "through the github_app field, for Person ada@example.com"
	for _, c := range []struct {
		name, handed string
		want, avoid  []string
	}{
		{"behind no proxy", `["` + noProxy + `"]`, []string{"How its token leaves", noProxy}, []string{field}},
		{"through the field", `["` + field + `"]`, []string{"How its token leaves", field}, []string{noProxy}},
		{"both ways at once", `["` + noProxy + `","` + field + `"]`, []string{noProxy, field}, nil},
		{"no way named", `[]`, nil, []string{"How its token leaves", noProxy, field}},
	} {
		t.Run(c.name, func(t *testing.T) {
			entry := `{"profile":"github.legion.read","credential":"GITHUB_APP","handed_over":` + c.handed + `,` + unproxiedScope + `,"not_enforced":[]}`
			requireUnproxiedSection(t, scopePage(t, unproxiedReport(entry), policyAuthor), c.want, c.avoid)
		})
	}
}
