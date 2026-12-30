package githubrate

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

// cutBody gives its bytes and then fails, as a body the connection broke off does.
type cutBody struct{ io.Reader }

func (b *cutBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (*cutBody) Close() error { return nil }

const (
	ruleSecondary  = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	rulePrimary    = `{"message":"API rate limit exceeded for installation ID 7.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`
	rulePermission = `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`
	ruleTyped      = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`
	ruleValidation = `{"message":"Validation Failed","errors":[{"resource":"Issue","code":"invalid","field":"title"}],"documentation_url":"https://docs.github.com/rest/issues/issues#create-an-issue"}`
	// ruleTooQuick is the 422 GitHub answers a burst of content creation with.
	ruleTooQuick = `{"message":"Validation Failed","errors":[{"resource":"IssueComment","code":"unprocessable","field":"data","message":"was submitted too quickly"}],"documentation_url":"https://docs.github.com/rest/issues/comments#create-an-issue-comment"}`
)

// TestTheRefusalRuleReadsEachAnswer holds the rule every classifier of GitHub's answers keeps
// (ReadAnswer): whether an answer is a refusal, of which kind, and whether the body the rule needed
// was anything but GitHub's envelope decoded whole (gap): a REST error's object with its message,
// or with errors each naming its type or its message; a query's object with data or errors, each of
// its errors naming its type or its message. A body that is empty, cut off, past the inspection
// limit, stops short of its JSON, or names no message and holds an error that names neither (an
// empty error object) is a gap. A 422 is read by a 403's rate evidence and is a refusal on it
// alone, whatever its message: a 422 of a validation failure, or of a permission's message, with no
// rate evidence is no refusal, one with X-RateLimit-Remaining 0, a Retry-After or a message that
// names a limit is a refusal of that class, and one whose body was cut off is a gap of the class
// its headers name, if any (the named revert: githubrate-rule-drops-the-422-branch). NonRate is the
// kind of a 403's refusal of no rate, empty for every other answer, any 422 among them. A 403 whose
// top-level message is one of GitHub's non-rate messages (rule (A): on a 403 alone) is no rate
// refusal, whatever its headers name, and its NonRate is that message's kind, unless its body
// carries rate evidence: a documented rate message, the top-level one or an error's, or an error
// typed RATE_LIMITED. Then the rate evidence wins, as on main (POLL 64d65476: the tie goes to
// counting): the answer is a refusal of the class its headers name, else of the limit its body
// names, else unclassified, with no NonRate (the named revert:
// githubrate-rule-non-rate-before-limit-words). A non-rate message that an error alone carries
// makes no answer one of no rate: GitHub's documented exclusion is of a 403's top-level message
// (rule (A)), so a 403 of no message whose one error is a permission's message is a rate refusal of
// the kind its headers name, else unclassified. A query's 200 whose errors hold a RATE_LIMITED
// entry is a rate refusal whatever error is beside it, a FORBIDDEN one of a missing permission
// among them: a parity row with #13698's reader, not a difference. The body passes on unchanged. A
// row with no body is sent as http.NoBody, as net/http hands on an answer of Content-Length 0. A
// 422 whose message, the top-level one or an error's, says it was submitted too quickly (GitHub's
// limit on content creation) is a refusal of the secondary limit, unless its headers name a class
// first (POLL efb4438d); a 403 that says it is read as any other 403, since that message counts on
// a 422 alone (the named revert: githubrate-rule-drops-submitted-too-quickly).
func TestTheRefusalRuleReadsEachAnswer(t *testing.T) {
	t.Parallel()
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(ruleSecondary))
	_ = writer.Close()
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	waited := http.Header{"Retry-After": {"60"}, "X-Ratelimit-Remaining": {"4000"}}
	left := http.Header{"X-Ratelimit-Remaining": {"4000"}}
	padded := `{"message":"You have exceeded a secondary rate limit.","documentation_url":"` + strings.Repeat("a", limitPeek) + `"}`
	longData := `{"data":{"viewer":{"login":"` + strings.Repeat("a", 3*limitPeek) + `"}},"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`
	spentReset := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"1900000060"}}
	// beside is a body whose top-level message is message and whose errors array names the
	// secondary limit.
	beside := func(message string) string {
		return `{"message":"` + message + `","errors":[{"message":"You have exceeded a secondary rate limit"}]}`
	}
	for _, row := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		cut     bool
		graphQL bool
		class   string
		gap     bool
		nonRate string
	}{
		{"a 429 with no header and no documented message", http.StatusTooManyRequests, http.Header{}, `{"message":"slow down"}`, false, false, "unclassified", false, ""},
		{"a 429 with no body", http.StatusTooManyRequests, http.Header{}, "", false, false, "unclassified", true, ""},
		{"a 429 with Retry-After and no body", http.StatusTooManyRequests, http.Header{"Retry-After": {"30"}}, "", false, false, "secondary", true, ""},
		{"a 429 with no request remaining whose body names the secondary limit", http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"30"}}, ruleSecondary, false, false, "primary", false, ""},
		{"a 403 with no request remaining", http.StatusForbidden, spent, rulePrimary, false, false, "primary", false, ""},
		{"a headerless 403 naming the installation's limit", http.StatusForbidden, http.Header{}, rulePrimary, false, false, "primary", false, ""},
		{"a headerless 403 naming the limit as already exceeded", http.StatusForbidden, http.Header{}, `{"message":"API rate limit already exceeded for user ID 3."}`, false, false, "primary", false, ""},
		{"a headerless 403 naming the secondary limit", http.StatusForbidden, http.Header{}, ruleSecondary, false, false, "secondary", false, ""},
		{"a 403 naming abuse detection", http.StatusForbidden, left, `{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}`, false, false, "secondary", false, ""},
		{"a 403 with Retry-After naming the installation's limit", http.StatusForbidden, waited, rulePrimary, false, false, "secondary", false, ""},
		{"a permission's 403 with no request remaining", http.StatusForbidden, spent, rulePermission, false, false, "", false, "permission"},
		{"a permission's 403 with Retry-After", http.StatusForbidden, waited, rulePermission, false, false, "", false, "permission"},
		{"an admin-rights 403 with no request remaining", http.StatusForbidden, spent, `{"message":"Must have admin rights to Repository."}`, false, false, "", false, "permission"},
		{"a permission's 403 that quotes a limit's name", http.StatusForbidden, spent, `{"message":"Resource not accessible by integration for 'secondary rate limit'."}`, false, false, "", false, "permission"},
		{"a fine-grained token's permission 403 with no request remaining", http.StatusForbidden, spent, `{"message":"Resource not accessible by personal access token","documentation_url":"https://docs.github.com/rest"}`, false, false, "", false, "permission"},
		{"a SAML enforcement 403 with no request remaining", http.StatusForbidden, spent, `{"message":"Resource protected by organization SAML enforcement. You must grant your Personal Access Token access to this organization."}`, false, false, "", false, "saml_enforcement"},
		{"a SAML enforcement 403 with requests remaining", http.StatusForbidden, left, `{"message":"Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization."}`, false, false, "", false, "saml_enforcement"},
		{"an IP allow list 403 with no request remaining", http.StatusForbidden, spent, "{\"message\":\"Although you appear to have the correct authorization credentials, the `o` organization has an IP allow list enabled, and your IP address is not permitted to access this resource.\"}", false, false, "", false, "ip_allow_list"},
		{"a suspended installation's 403 with Retry-After", http.StatusForbidden, waited, `{"message":"This installation has been suspended","documentation_url":"https://docs.github.com/rest/apps/apps#create-an-installation-access-token-for-an-app"}`, false, false, "", false, "suspended_installation"},
		{"a 403 that quotes a non-rate text after its own words", http.StatusForbidden, left, `{"message":"Repository access blocked: This installation has been suspended"}`, false, false, "unclassified", false, ""},
		{"a 403 of an undocumented message with requests remaining", http.StatusForbidden, left, `{"message":"Repository access blocked"}`, false, false, "unclassified", false, ""},
		{"a 403 of an undocumented message with no request remaining", http.StatusForbidden, spent, `{"message":"Repository access blocked"}`, false, false, "primary", false, ""},
		{"a 403 whose body is no JSON", http.StatusForbidden, http.Header{}, "<html>busy</html>", false, false, "unclassified", true, ""},
		{"a primary 403 whose JSON stops short, read to its end", http.StatusForbidden, spent, rulePrimary[:60], false, false, "primary", true, ""},
		{"a 403 whose JSON names no message", http.StatusForbidden, left, `{"documentation_url":"https://docs.github.com/rest"}`, false, false, "unclassified", true, ""},
		{"a 403 whose body was cut off", http.StatusForbidden, http.Header{}, ruleSecondary[:30], true, false, "unclassified", true, ""},
		{"a permission's 403 whose body was cut off, with no request remaining", http.StatusForbidden, spent, rulePermission[:20], true, false, "primary", true, ""},
		{"a 403 whose secondary message is past the inspection limit", http.StatusForbidden, http.Header{}, padded, false, false, "unclassified", true, ""},
		{"a 403 with Retry-After whose message is past the inspection limit", http.StatusForbidden, waited, padded, false, false, "secondary", true, ""},
		{"a gzipped 403 naming the secondary limit", http.StatusForbidden, http.Header{"Content-Encoding": {"gzip"}}, zipped.String(), false, false, "secondary", false, ""},
		{"a 403 of an encoding the reader does not read", http.StatusForbidden, http.Header{"Content-Encoding": {"br"}}, "\x1b\x00", false, false, "unclassified", true, ""},
		{"a 403 whose error names neither type nor message", http.StatusForbidden, left, `{"errors":[{}]}`, false, false, "unclassified", true, ""},
		{"a 429 whose message is empty", http.StatusTooManyRequests, http.Header{}, `{"message":""}`, false, false, "unclassified", true, ""},
		{"a 403 naming the secondary limit beside an error that names nothing", http.StatusForbidden, http.Header{}, `{"message":"You have exceeded a secondary rate limit.","errors":[{"code":"abuse"}]}`, false, false, "secondary", false, ""},
		// POLL 64d65476: rate evidence in the body wins over a 403's top-level non-rate message, as on
		// main: the headers name the class first, then the limit the body names, else unclassified.
		{"a permission's 403 whose errors name the secondary limit", http.StatusForbidden, http.Header{}, beside("Resource not accessible by integration"), false, false, "secondary", false, ""},
		{"a SAML enforcement 403 whose errors name the secondary limit", http.StatusForbidden, http.Header{},
			beside("Resource protected by organization SAML enforcement. You must grant your Personal Access Token access to this organization."), false, false, "secondary", false, ""},
		{"an IP allow list 403 whose errors name the secondary limit", http.StatusForbidden, http.Header{},
			beside("Although you appear to have the correct authorization credentials, the `o` organization has an IP allow list enabled, and your IP address is not permitted to access this resource."), false, false, "secondary", false, ""},
		{"a suspended installation's 403 whose errors name the secondary limit", http.StatusForbidden, http.Header{}, beside("This installation has been suspended"), false, false, "secondary", false, ""},
		{"a permission's 403 whose errors name the secondary limit, with no request remaining until the reset", http.StatusForbidden, spentReset, beside("Resource not accessible by integration"), false, false, "primary", false, ""},
		{"a permission's 403 whose errors name the secondary limit, with Retry-After", http.StatusForbidden, waited, beside("Resource not accessible by integration"), false, false, "secondary", false, ""},
		{"a permission's 403 whose errors name the installation's limit", http.StatusForbidden, http.Header{},
			`{"message":"Resource not accessible by integration","errors":[{"message":"API rate limit exceeded for installation ID 7."}]}`, false, false, "primary", false, ""},
		{"a permission's 403 whose error is typed RATE_LIMITED and names no limit", http.StatusForbidden, http.Header{},
			`{"message":"Resource not accessible by integration","errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`, false, false, "unclassified", false, ""},
		{"a permission's 403 whose error is typed RATE_LIMITED and names no limit, with Retry-After", http.StatusForbidden, waited,
			`{"message":"Resource not accessible by integration","errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`, false, false, "secondary", false, ""},
		{"a 403 naming the secondary limit beside an error of a permission's message", http.StatusForbidden, http.Header{}, `{"message":"You have exceeded a secondary rate limit","errors":[{"message":"Resource not accessible by integration"}]}`, false, false, "secondary", false, ""},
		// Rule (A): only the top-level message counts, so an error's permission message names no kind.
		{"a 403 of no message whose one error is a permission's message", http.StatusForbidden, http.Header{}, `{"errors":[{"message":"Resource not accessible by integration"}]}`, false, false, "unclassified", false, ""},
		{"a 403 of no message whose one error is a permission's message, with no request remaining", http.StatusForbidden, spent, `{"errors":[{"message":"Resource not accessible by integration"}]}`, false, false, "primary", false, ""},
		{"a 403 of no message whose one error is a SAML enforcement message, with Retry-After", http.StatusForbidden, waited,
			`{"errors":[{"type":"FORBIDDEN","message":"Resource protected by organization SAML enforcement. You must grant your Personal Access Token access to this organization."}]}`, false, false, "secondary", false, ""},
		{"a query's 200 typed RATE_LIMITED with no header", http.StatusOK, http.Header{}, ruleTyped, false, true, "primary", false, ""},
		{"a query's 200 typed RATE_LIMITED naming the secondary limit", http.StatusOK, http.Header{}, `{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit."}]}`, false, true, "secondary", false, ""},
		{"a query's 200 typed RATE_LIMITED naming no limit", http.StatusOK, http.Header{}, `{"errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`, false, true, "unclassified", false, ""},
		{"a query's 200 typed RATE_LIMITED with Retry-After", http.StatusOK, http.Header{"Retry-After": {"60"}}, ruleTyped, false, true, "secondary", false, ""},
		{"a query's 200 typed RATE_LIMITED past the inspection limit", http.StatusOK, http.Header{}, longData, false, true, "primary", false, ""},
		{"a query's 200 typed RATE_LIMITED cut off", http.StatusOK, http.Header{}, ruleTyped[:40], true, true, "", true, ""},
		{"a query's 200 that spends the last point", http.StatusOK, spent, `{"data":{"viewer":{"login":"RATE_LIMITED"}}}`, false, true, "", false, ""},
		{"a query's 200 with another error", http.StatusOK, spent, `{"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository"}]}`, false, true, "", false, ""},
		{"a query's 200 with no body", http.StatusOK, http.Header{}, "", false, true, "", true, ""},
		{"a query's 200 of an empty object", http.StatusOK, http.Header{}, `{}`, false, true, "", true, ""},
		{"a query's 200 with neither data nor errors", http.StatusOK, http.Header{}, `{"extensions":{"cost":1}}`, false, true, "", true, ""},
		{"a query's 200 of null data and no error", http.StatusOK, http.Header{}, `{"data":null,"errors":[]}`, false, true, "", true, ""},
		{"a query's 200 of an empty error object", http.StatusOK, http.Header{}, `{"errors":[{}]}`, false, true, "", true, ""},
		{"a query's 200 whose error names neither type nor message", http.StatusOK, http.Header{}, `{"errors":[{"path":["repository"],"locations":[{"line":1,"column":2}]}]}`, false, true, "", true, ""},
		{"a query's 200 whose error's type and message are null", http.StatusOK, http.Header{}, `{"errors":[{"type":null,"message":null}]}`, false, true, "", true, ""},
		{"a query's 200 of data and an empty error object", http.StatusOK, http.Header{}, `{"data":{"viewer":{"login":"a"}},"errors":[{}]}`, false, true, "", true, ""},
		{"a query's 200 of a repository not found", http.StatusOK, http.Header{}, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"locations":[{"line":1,"column":2}],"message":"Could not resolve to a Repository with the name 'o/r'."}]}`, false, true, "", false, ""},
		{"a query's 200 whose errors are a permission's FORBIDDEN and a RATE_LIMITED", http.StatusOK, http.Header{},
			`{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"},{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`, false, true, "primary", false, ""},
		{"a REST 200 holding the words", http.StatusOK, spent, ruleTyped, false, false, "", false, ""},
		{"a 422 with no request remaining", http.StatusUnprocessableEntity, spent, ruleValidation, false, false, "primary", false, ""},
		{"a 422 with Retry-After", http.StatusUnprocessableEntity, waited, ruleValidation, false, false, "secondary", false, ""},
		{"a headerless 422 naming the secondary limit", http.StatusUnprocessableEntity, http.Header{}, ruleSecondary, false, false, "secondary", false, ""},
		{"a headerless 422 naming the installation's limit", http.StatusUnprocessableEntity, http.Header{}, rulePrimary, false, false, "primary", false, ""},
		{"a 422 of a validation failure", http.StatusUnprocessableEntity, left, ruleValidation, false, false, "", false, ""},
		{"a 422 of a permission's message with requests remaining", http.StatusUnprocessableEntity, left, rulePermission, false, false, "", false, ""},
		// Rule (A): GitHub's non-rate messages count on a 403 alone, so a 422 of one is read by its
		// rate evidence, as any 422 is.
		{"a 422 of a permission's message whose errors name the secondary limit", http.StatusUnprocessableEntity, http.Header{}, beside("Resource not accessible by integration"), false, false, "secondary", false, ""},
		{"a 422 of a permission's message with no request remaining", http.StatusUnprocessableEntity, spent, rulePermission, false, false, "primary", false, ""},
		{"a 422 of a permission's message with Retry-After", http.StatusUnprocessableEntity, waited, rulePermission, false, false, "secondary", false, ""},
		{"a 422 of a permission's message with no rate evidence", http.StatusUnprocessableEntity, http.Header{}, rulePermission, false, false, "", false, ""},
		// POLL efb4438d: on a 422, "was submitted too quickly" is a secondary limit's message.
		{"a headerless 422 whose error says it was submitted too quickly", http.StatusUnprocessableEntity, http.Header{}, ruleTooQuick, false, false, "secondary", false, ""},
		{"a 422 whose error says it was submitted too quickly, with no request remaining", http.StatusUnprocessableEntity, spent, ruleTooQuick, false, false, "primary", false, ""},
		{"a headerless 422 whose message ends saying it was submitted too quickly", http.StatusUnprocessableEntity, http.Header{},
			`{"message":"Could not clone: was submitted too quickly"}`, false, false, "secondary", false, ""},
		{"a headerless 403 whose error says it was submitted too quickly", http.StatusForbidden, http.Header{}, ruleTooQuick, false, false, "unclassified", false, ""},
		{"a 422 whose body was cut off", http.StatusUnprocessableEntity, http.Header{}, ruleValidation[:30], true, false, "", true, ""},
		{"a 422 with no request remaining whose body was cut off", http.StatusUnprocessableEntity, spent, ruleValidation[:30], true, false, "primary", true, ""},
		{"a 404", http.StatusNotFound, spent, rulePrimary, false, false, "", false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var body io.ReadCloser = io.NopCloser(strings.NewReader(row.body))
			switch {
			case row.cut:
				body = &cutBody{strings.NewReader(row.body)}
			case row.body == "":
				body = http.NoBody
			}
			passed, reading := ReadAnswer(row.status, row.header, body, row.graphQL)
			got, err := io.ReadAll(passed)
			if string(got) != row.body || (err != nil) != row.cut {
				t.Fatalf("the body passed on as %d bytes (error %v); want the %d bytes GitHub sent", len(got), err, len(row.body))
			}
			_ = passed.Close()
			if class, gap := reading.Class(); class != row.class || gap != row.gap {
				t.Errorf("Class() = %q, gap %t; want %q, gap %t", class, gap, row.class, row.gap)
			}
			if nonRate := reading.NonRate(); nonRate != row.nonRate {
				t.Errorf("NonRate() = %q; want %q", nonRate, row.nonRate)
			}
		})
	}
}

// TestTheRefusalRuleReadsGitsTextAnswers holds ReadTextAnswer, the rule read on the text that git's
// smart HTTP on github.com answers a 403 or a 429 with: X-RateLimit-Remaining 0 is primary, else
// Retry-After is secondary, else a line that starts with a documented rate message, once trimmed of
// the space around it, names its limit, and one that starts with one of GitHub's non-rate messages
// makes a 403 a refusal of no rate of that message's kind (NonRate), whatever its headers name,
// unless another line names a limit: each line is a message of its own, a top-level one, as a JSON
// envelope's message is, and a rate message wins (POLL 64d65476). A body that is GitHub's JSON
// envelope is read as one, a limit its errors name before its top-level non-rate message. The named
// revert: githubrate-rule-non-rate-before-limit-words. Text in which no line starts with such a
// message, one that quotes a message after words of its own among them, is a gap, but for a 403
// whose X-RateLimit-Remaining 0 or Retry-After names its class, which keeps that class and names no
// gap, since its class needs nothing of its text (a 429's such text is a gap whatever its headers);
// a body that is absent, cut off, past the inspection limit or of an encoding the reader does not
// read is a gap whatever its status and headers. Any other answer, a 200's pack among them, is
// returned as it was, unread. The body passes on unchanged.
func TestTheRefusalRuleReadsGitsTextAnswers(t *testing.T) {
	t.Parallel()
	const (
		abuse      = "You have triggered an abuse detection mechanism. Please wait a few minutes before you try again.\n"
		nameless   = "Something went wrong.\n"
		pack       = "0008NAK\nPACK\x00\x00\x00\x02\x00\x00\x00\x01\x9d\x0ax\x9c\x00\xffYou have triggered an abuse detection mechanism.\n"
		suspended  = "This installation has been suspended\n"
		permission = "Resource not accessible by integration\n"
		secondary  = "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.\n"
	)
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(abuse))
	_ = writer.Close()
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	waited := http.Header{"Retry-After": {"60"}, "X-Ratelimit-Remaining": {"4000"}}
	padded := strings.Repeat("Counting objects.\n", limitPeek/16) + abuse
	for _, row := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		cut     bool
		class   string
		gap     bool
		nonRate string
	}{
		{"a headerless 403 naming abuse detection", http.StatusForbidden, http.Header{}, abuse, false, "secondary", false, ""},
		{"a headerless 403 naming the secondary limit", http.StatusForbidden, http.Header{}, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.\n", false, "secondary", false, ""},
		{"a headerless 403 naming the installation's limit", http.StatusForbidden, http.Header{}, "API rate limit exceeded for installation ID 7.\n", false, "primary", false, ""},
		{"a headerless 403 naming abuse detection on its second line", http.StatusForbidden, http.Header{}, "Your fetch was refused.\n" + abuse, false, "secondary", false, ""},
		{"a headerless 403 naming abuse detection between spaces and a CRLF", http.StatusForbidden, http.Header{}, "  \tYou have triggered an abuse detection mechanism.\r\n", false, "secondary", false, ""},
		{"a headerless 403 naming abuse detection with no line end", http.StatusForbidden, http.Header{}, "You have triggered an abuse detection mechanism", false, "secondary", false, ""},
		{"a headerless 403 quoting abuse detection after words of its own", http.StatusForbidden, http.Header{}, "Your fetch was refused: You have triggered an abuse detection mechanism.\n", false, "unclassified", true, ""},
		{"a headerless 403 whose text names nothing", http.StatusForbidden, http.Header{}, nameless, false, "unclassified", true, ""},
		{"a 403 with Retry-After whose text names nothing", http.StatusForbidden, waited, nameless, false, "secondary", false, ""},
		{"a 403 with no request remaining whose text names nothing", http.StatusForbidden, spent, nameless, false, "primary", false, ""},
		{"a 403 with no request remaining and Retry-After naming abuse detection", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"60"}}, abuse, false, "primary", false, ""},
		{"a 403 with Retry-After naming the installation's limit", http.StatusForbidden, waited, "API rate limit exceeded for installation ID 7.\n", false, "secondary", false, ""},
		{"a permission's 403 with no request remaining", http.StatusForbidden, spent, "Resource not accessible by integration\n", false, "", false, "permission"},
		{"a suspended installation's 403 with Retry-After", http.StatusForbidden, waited, suspended, false, "", false, "suspended_installation"},
		// POLL 64d65476: a line that names a limit wins over a line of a non-rate message.
		{"a 403 naming a suspended installation and then abuse detection", http.StatusForbidden, http.Header{}, suspended + abuse, false, "secondary", false, ""},
		{"a 403 naming a permission and then the secondary limit", http.StatusForbidden, http.Header{}, permission + secondary, false, "secondary", false, ""},
		{"a 403 naming the secondary limit and then a permission", http.StatusForbidden, http.Header{}, secondary + permission, false, "secondary", false, ""},
		{"a 403 of GitHub's JSON envelope of a permission's message whose errors name the secondary limit", http.StatusForbidden, http.Header{},
			`{"message":"Resource not accessible by integration","errors":[{"message":"You have exceeded a secondary rate limit"}]}`, false, "secondary", false, ""},
		{"a 403 of GitHub's JSON envelope naming abuse detection", http.StatusForbidden, http.Header{}, `{"message":"You have triggered an abuse detection mechanism."}`, false, "secondary", false, ""},
		{"a 403 of GitHub's JSON envelope naming no limit", http.StatusForbidden, http.Header{}, `{"message":"Repository access blocked"}`, false, "unclassified", false, ""},
		{"a 403 with no body", http.StatusForbidden, http.Header{}, "", false, "unclassified", true, ""},
		{"a 403 naming abuse detection past the inspection limit", http.StatusForbidden, http.Header{}, padded, false, "unclassified", true, ""},
		{"a 403 naming abuse detection cut off", http.StatusForbidden, http.Header{}, abuse[:40], true, "unclassified", true, ""},
		{"a gzipped 403 naming abuse detection", http.StatusForbidden, http.Header{"Content-Encoding": {"gzip"}}, zipped.String(), false, "secondary", false, ""},
		{"a 403 of an encoding the reader does not read", http.StatusForbidden, http.Header{"Content-Encoding": {"br"}}, "\x1b\x00", false, "unclassified", true, ""},
		{"a bare 429", http.StatusTooManyRequests, http.Header{}, "", false, "unclassified", true, ""},
		{"a 429 whose text names nothing", http.StatusTooManyRequests, http.Header{}, nameless, false, "unclassified", true, ""},
		{"a 429 with Retry-After whose text names nothing", http.StatusTooManyRequests, waited, nameless, false, "secondary", true, ""},
		{"a 429 naming abuse detection", http.StatusTooManyRequests, http.Header{}, abuse, false, "secondary", false, ""},
		{"a 200's pack holding the words", http.StatusOK, spent, pack, false, "", false, ""},
		{"a 404", http.StatusNotFound, spent, abuse, false, "", false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var body io.ReadCloser = io.NopCloser(strings.NewReader(row.body))
			switch {
			case row.cut:
				body = &cutBody{strings.NewReader(row.body)}
			case row.body == "":
				body = http.NoBody
			}
			passed, reading := ReadTextAnswer(row.status, row.header, body)
			if row.status != http.StatusForbidden && row.status != http.StatusTooManyRequests && passed != body {
				t.Errorf("a %d's body was wrapped; want it returned as it was, unread", row.status)
			}
			got, err := io.ReadAll(passed)
			if string(got) != row.body || (err != nil) != row.cut {
				t.Fatalf("the body passed on as %d bytes (error %v); want the %d bytes GitHub sent", len(got), err, len(row.body))
			}
			_ = passed.Close()
			if class, gap := reading.Class(); class != row.class || gap != row.gap {
				t.Errorf("Class() = %q, gap %t; want %q, gap %t", class, gap, row.class, row.gap)
			}
			if nonRate := reading.NonRate(); nonRate != row.nonRate {
				t.Errorf("NonRate() = %q; want %q", nonRate, row.nonRate)
			}
		})
	}
}

// TestAnAnswerNotYetReadIsClassedByItsHeadersAsAGap: before its body has been read to its end or
// closed, a 403 is classed by its headers alone and named a gap; once read, by its body too.
func TestAnAnswerNotYetReadIsClassedByItsHeadersAsAGap(t *testing.T) {
	t.Parallel()
	passed, reading := ReadAnswer(http.StatusForbidden, http.Header{}, io.NopCloser(strings.NewReader(ruleSecondary)), false)
	if class, gap := reading.Class(); class != "unclassified" || !gap {
		t.Errorf("before the body was read, Class() = %q, gap %t; want unclassified, gap true", class, gap)
	}
	if _, err := io.Copy(io.Discard, passed); err != nil {
		t.Fatal(err)
	}
	if class, gap := reading.Class(); class != "secondary" || gap {
		t.Errorf("once the body was read, Class() = %q, gap %t; want secondary, gap false", class, gap)
	}
	var none *AnswerReading
	if class, gap := none.Class(); class != "" || gap {
		t.Errorf("a nil reading's Class() = %q, gap %t; want none", class, gap)
	}
	closed, reading := ReadAnswer(http.StatusForbidden, http.Header{"Retry-After": {"5"}}, io.NopCloser(strings.NewReader(ruleSecondary)), false)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if class, gap := reading.Class(); class != "secondary" || !gap {
		t.Errorf("a body closed unread: Class() = %q, gap %t; want secondary from Retry-After, gap true", class, gap)
	}
}
