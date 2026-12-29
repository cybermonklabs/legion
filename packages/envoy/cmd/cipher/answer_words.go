package main

import (
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

func reportPending(stderr io.Writer, base cipheraddr.Address, shownID string, approver *string, brokerPage string, judging bool, wait time.Duration, src source) {
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s is waiting for approval; waiting up to %s\n", shownID, src, wait)
	fmt.Fprintf(stderr, "agent-secrets: %s\n", waitingOn(base, approver, brokerPage, judging))
}

// waitingOn is the sentence that says whom a pending request waits on and where they decide it:
// the approver its credential record names (a person's login, or anyone signed in for a shared
// secret), and the page where that person decides it. That page is brokerPage, the record's page
// on the secrets broker, which the broker's answer carries as approve_url. It is the one place a
// line of this command names the broker's own host, and it names it because a person must open
// that page: the host is the one AGENT_SECRETS_URL already names, and no other line says where an
// answer came from (source_test.go's TestNoSessionLineNamesAHostOrAStoreID). The approver alone
// chooses the wording, so one switch writes all three sentences and the page is the suffix that
// switch appends: a broker from before that page carries none, the suffix is empty, and the same
// sentence names the approver alone, with no page - the request waits on the same person, who
// opens the broker themselves. The broker names an approver for every pending request; one from
// before it did names none, and the sentence says so rather than guessing. The page and the
// approver are the broker's, so each prints as the broker's address base lets its answer print
// (cipheraddr.Address.Words): on one line beside a clean address, Go-quoted where a control
// character in it would start a line of its own, and not at all beside one that carries a
// credential.
//
// A request the model judge holds (judging, the answer's judge_deciding) carries no page: its
// keys are ones the judge decides, so the sentence says the judge is deciding it and that nobody
// is asked, and never that its approver must approve it. If the judge cannot decide it, a later
// answer carries the page, and the exec form says so.
func waitingOn(base cipheraddr.Address, approver *string, brokerPage string, judging bool) string {
	if judging {
		return "the model judge is deciding it; nobody is asked to approve it unless the judge cannot decide it"
	}
	where := ""
	if brokerPage != "" {
		where = ": " + base.Words(brokerPage)
	}
	switch {
	case approver == nil:
		return "waiting for approval on the secrets broker" + where + "; the broker does not say whose"
	case *approver == record.AnyoneApprover:
		return "waiting for anyone signed in to the secrets broker to approve it" + where
	default:
		return "waiting for " + base.Words(*approver) + " to approve it on the secrets broker" + where
	}
}

// deniedBecause is what the exec form's denied line adds to name why: ": " and the broker's own
// sentence about the refusal (RequestResult.Detail), which names the secret that refused the
// request and the rule that did, as ": GCLOUD_DEMO: requester-not-listed". An agent reading that
// line on stderr then knows which secret it may not have and that asking again will not help,
// rather than only that something was denied. A broker that recorded no detail, and one from
// before the field, adds nothing, so such a denial reads exactly as it always has. The sentence
// prints as the broker's address base lets its answer print (cipheraddr.Address.Words).
func deniedBecause(base cipheraddr.Address, detail *string) string {
	if detail == nil {
		return ""
	}
	return ": " + base.Words(*detail)
}

func pilotGrantDecisionWords(base cipheraddr.Address, result RequestResult) string {
	switch result.State {
	case "pending":
		return "the pilot grant is pending approval; the relay will not wait"
	case "denied":
		detail := result.Detail
		if detail != nil {
			detail = new(record.ClipArgument(*detail))
		}
		return "the broker denied the pilot grant" + deniedBecause(base, detail)
	case "cancelled":
		return "the broker cancelled the pilot grant request"
	case "expired":
		return "the pilot grant request expired"
	case "granted":
		return "the broker granted the request without a valid grant ID"
	default:
		return "the broker returned an unexpected state for the pilot grant request"
	}
}

func printDetail(stdout io.Writer, base cipheraddr.Address, detail *string) {
	if detail == nil {
		return
	}
	fmt.Fprintf(stdout, "detail: %s\n", base.Words(*detail))
}

var brokerIDShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func idWords(base cipheraddr.Address, id string) string {
	if !base.Clean() && brokerIDShape.MatchString(id) && plainAddress(base) && !addressHolds(base, id) {
		return id
	}
	return base.Words(id)
}

func plainAddress(base cipheraddr.Address) bool {
	raw := base.Raw()
	parsed, err := url.Parse(raw)
	return err == nil && parsed.User == nil && parsed.RawQuery == "" && !parsed.ForceQuery &&
		parsed.Fragment == "" && !strings.ContainsAny(raw, "%@?#")
}

func addressHolds(base cipheraddr.Address, id string) bool {
	bare := strings.ReplaceAll(id, "-", "")
	return strings.Contains(strings.ReplaceAll(strings.ToLower(base.Raw()), "-", ""), bare)
}

func statusHint(base cipheraddr.Address, requestID string) string {
	shown := idWords(base, requestID)
	switch {
	case shown == requestID:
		return "Check it with: agent-secrets status " + shellword.Word(requestID)
	case base.Clean():
		return "Check it with: agent-secrets status " + shown
	}
	return "Check it with agent-secrets status and the request's id, which is not printed: the broker's address is not clean, and the id is no UUID the broker makes apart from the address's own text"
}
