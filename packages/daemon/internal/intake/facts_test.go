package intake

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// A Legion role appends a footer to a pull-request review it submits, naming the session that
// wrote it. LegionSession finds the last one, since a review may quote an earlier footer
// (a reply, a reviewer's own draft) before appending its own: workflow's byReviewer tells the
// reviewer's own review-App session from any other's by it.
func TestLegionSessionFindsTheLastFooterInAReviewsBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{
			name: "a footer at the end, after a multi-line body",
			body: "Looks good.\n\nA few nits, but nothing blocking.\n\n<!-- legion: {\"session\":\"01a11940-9d2f-723c-b7de-d65a2e3ce427\",\"phase\":\"review\"} -->",
			want: "01a11940-9d2f-723c-b7de-d65a2e3ce427",
		},
		{name: "no footer", body: "Looks good.", want: ""},
		{
			name: "two footers; the last one wins",
			body: "<!-- legion: {\"session\":\"earlier\",\"phase\":\"review\"} -->\n\nActually, one more thing.\n\n<!-- legion: {\"session\":\"later\",\"phase\":\"review\"} -->",
			want: "later",
		},
		{name: "malformed JSON", body: "<!-- legion: {not json} -->", want: ""},
		{
			name: "a CRLF body",
			body: "Looks good.\r\n\r\n<!-- legion: {\"session\":\"crlf-session\",\"phase\":\"review\"} -->",
			want: "crlf-session",
		},
		{
			name: "the footer is not the body's last text; the last occurrence still wins",
			body: "<!-- legion: {\"session\":\"the-session\",\"phase\":\"review\"} -->\n\nedit: fixed a typo above.",
			want: "the-session",
		},
		{name: "an empty session field", body: "<!-- legion: {\"session\":\"\",\"phase\":\"review\"} -->", want: ""},
		{name: "the body is exactly the footer", body: "<!-- legion: {\"session\":\"only-thing-here\",\"phase\":\"review\"} -->", want: "only-thing-here"},
		{
			// The daemon's answer loop adds the answer key to a stopped agent's footer
			// (internal/ghtool); the session is still the agent's.
			name: "a footer carrying the answer loop's answer key",
			body: "Approved at the head.\n\n<!-- legion: {\"session\":\"stopped-reviewer\",\"phase\":\"review\",\"answer\":\"dispatch:m-1.2\"} -->",
			want: "stopped-reviewer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review := PullRequestReview{Body: tc.body}
			if got := review.LegionSession(); got != tc.want {
				t.Fatalf("LegionSession() of %q = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

// The same footer names the head the review read, which is the only word a review has for the
// code it saw: GitHub moves a review's commit_id to the pull request's current head
// (dispatch://INFRA-1557), so the workflow holds a review-App review to its footer's head
// instead (workflow's refusesRound). Only a whole commit name counts - 40 lowercase hexadecimal
// characters - since a prefix or a branch name names no commit to compare with the head.
func TestLegionHeadReadsTheHeadTheReviewSaysItRead(t *testing.T) {
	t.Parallel()
	const head = "8848896da05779c592221b1199ee55ddb11cc3f3"
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{
			name: "the head the review read",
			body: "Round 2: APPROVE.\n\n<!-- legion: {\"session\":\"ses-reviewer\",\"phase\":\"review\",\"head\":\"" + head + "\"} -->",
			want: head,
		},
		{
			name: "a short head names nothing",
			body: "<!-- legion: {\"session\":\"ses-reviewer\",\"head\":\"" + head[:39] + "\"} -->",
			want: "",
		},
		{
			name: "an upper-case head names nothing: GitHub spells every head it reports in lower case",
			body: "<!-- legion: {\"session\":\"ses-reviewer\",\"head\":\"8848896DA05779C592221B1199EE55DDB11CC3F3\"} -->",
			want: "",
		},
		{name: "a footer with no head", body: "<!-- legion: {\"session\":\"ses-reviewer\",\"phase\":\"review\"} -->", want: ""},
		{name: "no footer", body: "Ship it.", want: ""},
		{
			name: "two footers; the last one wins",
			body: "<!-- legion: {\"session\":\"ses-reviewer\",\"head\":\"1111111111111111111111111111111111111111\"} -->\n\nedit: re-read at the new head.\n\n<!-- legion: {\"session\":\"ses-reviewer\",\"head\":\"" + head + "\"} -->",
			want: head,
		},
		{name: "broken JSON", body: "<!-- legion: {\"session\":\"ses-reviewer\",\"head\":\"" + head + "\" -->", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review := PullRequestReview{Body: tc.body}
			if got := review.LegionHead(); got != tc.want {
				t.Fatalf("LegionHead() of %q = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

// The reviewer's footer names the entry of the round its review is of, the number its task names
// (reviewround.EntryLabel), and only a review that names the entry that stands moves the
// commit the reviewer read (workflow's review). LegionEntry reads it as a positive whole number
// written as a JSON integer or as a JSON string of digits, which is the form the reviewer's texts
// give (`"entry":"<entry>"`), so a placeholder left as it is keeps the footer JSON. It answers 0
// for anything else. An entry it cannot read costs the entry alone: the session and the head of
// the same footer still read, since they decide the round. A footer that is not JSON at all, an
// unquoted placeholder `"entry":<entry>` among them, still reads as no footer: its session and its
// head read empty too.
func TestLegionEntryReadsTheEntryTheReviewSaysItIsOf(t *testing.T) {
	t.Parallel()
	const head = "8848896da05779c592221b1199ee55ddb11cc3f3"
	footer := func(entry string) string {
		return "Round 2: APPROVE.\n\n<!-- legion: {\"session\":\"ses-reviewer\",\"phase\":\"review\",\"head\":\"" + head + "\",\"entry\":" + entry + "} -->"
	}
	for _, tc := range []struct {
		name string
		body string
		want int64
		// notJSON is a body whose last footer is no JSON object, or that carries no footer: it
		// names no session and no head either.
		notJSON bool
	}{
		{name: "the entry the review is of", body: footer("7"), want: 7},
		{name: "the entry as a string of digits", body: footer("\"7\""), want: 7},
		{name: "the entry with space around it", body: "<!-- legion: {\"session\":\"ses-reviewer\",\"head\":\"" + head + "\", \"entry\" :  12 } -->", want: 12},
		{name: "the largest entry int64 holds", body: footer("9223372036854775807"), want: 9223372036854775807},
		{name: "the largest entry int64 holds as a string", body: footer("\"9223372036854775807\""), want: 9223372036854775807},
		{name: "a footer with no entry", body: "<!-- legion: {\"session\":\"ses-reviewer\",\"phase\":\"review\",\"head\":\"" + head + "\"} -->", want: 0},
		{name: "no footer", body: "Ship it.", want: 0, notJSON: true},
		{name: "zero", body: footer("0"), want: 0},
		{name: "a negative entry", body: footer("-3"), want: 0},
		{name: "a fraction", body: footer("3.5"), want: 0},
		{name: "a whole number written as a fraction", body: footer("3.0"), want: 0},
		{name: "an exponent", body: footer("3e0"), want: 0},
		{name: "one past int64", body: footer("9223372036854775808"), want: 0},
		{name: "one past int64 as a string", body: footer("\"9223372036854775808\""), want: 0},
		{name: "the placeholder left unfilled", body: footer("\"<entry>\""), want: 0},
		{name: "an empty string", body: footer("\"\""), want: 0},
		{name: "digits and a word", body: footer("\"07x\""), want: 0},
		{name: "zero as a string", body: footer("\"0\""), want: 0},
		{name: "a negative entry as a string", body: footer("\"-1\""), want: 0},
		{name: "a signed entry as a string", body: footer("\"+7\""), want: 0},
		{name: "a fraction as a string", body: footer("\"1.5\""), want: 0},
		{name: "null", body: footer("null"), want: 0},
		{name: "true", body: footer("true"), want: 0},
		{name: "an array", body: footer("[]"), want: 0},
		{name: "an object", body: footer("{\"n\":3}"), want: 0},
		{
			name: "two footers; the last one wins",
			body: footer("2") + "\n\nedit: re-read in the next round.\n\n" + footer("3"),
			want: 3,
		},
		{name: "broken JSON", body: "<!-- legion: {\"session\":\"ses-reviewer\",\"entry\":3 -->", want: 0, notJSON: true},
		{name: "an unquoted placeholder", body: footer("<entry>"), want: 0, notJSON: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review := PullRequestReview{Body: tc.body}
			if got := review.LegionEntry(); got != tc.want {
				t.Fatalf("LegionEntry() of %q = %d, want %d", tc.body, got, tc.want)
			}
			if tc.notJSON {
				if review.LegionSession() != "" || review.LegionHead() != "" {
					t.Fatalf("the body %q reads the session %q and the head %q, want neither: it carries no footer that is JSON",
						tc.body, review.LegionSession(), review.LegionHead())
				}
				return
			}
			if review.LegionSession() != "ses-reviewer" || review.LegionHead() != head {
				t.Fatalf("the footer %q reads the session %q and the head %q, want ses-reviewer and %s: an entry costs no more than itself",
					tc.body, review.LegionSession(), review.LegionHead(), head)
			}
		})
	}
}

// Each footer the reviewer is given (reviewround.Contract), its own pull request's and one for each
// pull request its task names beside its own, copied as the task shows it into the end of a
// review's body, reads back as the session, head and entry it was filled in with, so a review that
// copies it decides its round and moves the commit its reviewer read.
func TestTheFooterEachReviewerTaskGivesReadsBackAsItWasFilledIn(t *testing.T) {
	t.Parallel()
	const (
		session = "01a11940-9d2f-723c-b7de-d65a2e3ce427"
		head    = "8848896da05779c592221b1199ee55ddb11cc3f3"
		linked  = "6990699069906990699069906990699069906990"
	)
	for _, entry := range []int64{7, 0} {
		contract := reviewround.Contract(session, head, entry, []reviewround.Linked{{Name: "acme/deploy#6990", Head: linked}}, false)
		var heads []string
		for rest := contract; ; {
			_, line, ok := strings.Cut(rest, "`<!-- legion:")
			if !ok {
				break
			}
			line, rest, ok = strings.Cut(line, "-->`")
			if !ok {
				t.Fatalf("the contract %q opens a footer line it does not close", contract)
			}
			review := PullRequestReview{Body: "Round 2: APPROVE.\n\n<!-- legion:" + line + "-->"}
			if review.LegionSession() != session || review.LegionEntry() != entry {
				t.Fatalf("the footer the contract gives, %q, reads the session %q and the entry %d, want %s and %d",
					line, review.LegionSession(), review.LegionEntry(), session, entry)
			}
			heads = append(heads, review.LegionHead())
		}
		if want := []string{head, linked}; !slices.Equal(heads, want) {
			t.Fatalf("the footers the contract gives read the heads %q, want %q: its own pull request's, then the linked one's: %q", heads, want, contract)
		}
	}
}

// The rule of who approved reads Dispatch's record of the review, never its reason: a review is
// Dispatch's carry of an earlier approval where its `carries_version` is set, whatever its reason
// says, so the words of a carry's reason with the key present and null, or with no key at all (a
// review stored before Dispatch recorded carries), are no carry, and a carry whose reason says
// anything else is one. An approval opens a gate where its actor is a
// `user` that names an id and its kind is `person` or absent, the default of Dispatch's column;
// any other kind, the empty one a null or no string reads as among them, opens nothing, and so does
// a `user` with no id, which names no person. A person's own approval (PersonApproval), the one
// that can queue a parked root, is one that opens and is no carry.
func TestTheRuleOfWhoApprovedReadsDispatchsRecordNotTheReason(t *testing.T) {
	t.Parallel()
	smoke := dispatch.Actor{Kind: "user", ID: "smoke"}
	const carryWords = "Carried forward from the approval of version 1: the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it."
	for _, tc := range []struct {
		name                    string
		review                  DispatchArtifact
		opens, carry, ownAndNew bool
	}{
		{name: "the words of a carry with carries_version present and null are no carry",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, Reason: carryWords, ReviewKind: new("person"), CarryKnown: true},
			opens:  true, ownAndNew: true},
		{name: "the words of a carry with no carries_version key are no carry",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, Reason: carryWords, ReviewKind: new("person")},
			opens:  true, ownAndNew: true},
		{name: "other words with carries_version set are a carry",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, Reason: "Approved", ReviewKind: new("person"), CarriesVersion: new(1), CarryKnown: true},
			opens:  true, carry: true},
		{name: "a user's approval with no kind key opens",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, CarryKnown: true},
			opens:  true, ownAndNew: true},
		{name: "a user's approval of kind person opens",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new("person"), CarryKnown: true},
			opens:  true, ownAndNew: true},
		{name: "a user's approval of a kind present and empty opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new(""), CarryKnown: true}},
		{name: "a user's approval of kind plan_review opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new("plan_review"), CarryKnown: true}},
		{name: "a user's approval of another kind opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: smoke, ReviewKind: new("reviewer"), CarryKnown: true}},
		{name: "an approval by a user with an empty id opens nothing",
			review: DispatchArtifact{Kind: DispatchArtifactApproved, Actor: dispatch.Actor{Kind: "user"}, ReviewKind: new("person"), CarryKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.review.OpensGate(); got != tc.opens {
				t.Errorf("OpensGate() = %t, want %t", got, tc.opens)
			}
			if got := tc.review.Carry(); got != tc.carry {
				t.Errorf("Carry() = %t, want %t", got, tc.carry)
			}
			if got := tc.review.PersonApproval(); got != tc.ownAndNew {
				t.Errorf("PersonApproval() = %t, want %t: a person's own approval is one that opens and is no carry", got, tc.ownAndNew)
			}
		})
	}
}

func TestApplyHandlersCarriesTheStartedRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		roles [][]claim.Role
		want  []claim.Role
	}{
		{name: "no start", roles: [][]claim.Role{nil, nil}},
		{name: "the first start survives later handlers", roles: [][]claim.Role{nil, {claim.RoleImplementer}, nil, {claim.RoleTester}},
			want: []claim.Role{claim.RoleImplementer}},
		{name: "the roles of a join stay one list", roles: [][]claim.Role{{claim.RoleTester, claim.RoleReviewer}, {claim.RoleImplementer}},
			want: []claim.Role{claim.RoleTester, claim.RoleReviewer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handlers := make([]Handler, len(tc.roles))
			for i, roles := range tc.roles {
				handlers[i] = handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{Started: roles}, nil })
			}
			got, err := ApplyHandlers(t.Context(), nil, HandoffComplete{}, handlers)
			if err != nil || !slices.Equal(got.Started, tc.want) {
				t.Fatalf("ApplyHandlers = started %v, error %v; want %v and no error", got.Started, err, tc.want)
			}
		})
	}
}
