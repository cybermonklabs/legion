package githubrate

import (
	"bytes"
	"io"
	"net/http"
)

// ReadGitAnswer reads an answer of github.com, the host git fetches and pushes over, by the
// refusal rule's rate evidence alone, as its body passes, unchanged, to whoever reads the body it
// returns. A 403 there is no rate refusal by its status, as an API answer's is (ReadAnswer):
// github.com answers a credential it will not take for a repository with a 403 whose text names
// no limit. So a 403 is a refusal only where its answer names a limit: primary for
// X-RateLimit-Remaining 0, else secondary for any Retry-After, else the limit a documented rate
// message of its body names, its JSON envelope's message or a line of its text that starts with
// one, trimmed of the space around it ("API rate limit exceeded" or "API rate limit already
// exceeded" primary, "You have exceeded a secondary rate limit" or "You have triggered an abuse
// detection mechanism" secondary). A 403 whose body names a documented non-rate message
// ("Resource not accessible by integration", "Must have admin rights") and no rate message is no
// refusal, whatever its headers say, and any other 403 has no class: nothing in it says why it was
// refused. The body is read to the 64 KiB inspection limit; a body that is cut off, passes that
// limit or has an encoding the reader does not read is left to the headers, and the reading names
// that gap. Any other answer, a 429 and a 200's pack among them, is returned as it was, unread,
// and its reading names neither.
func ReadGitAnswer(status int, header http.Header, body io.ReadCloser) (io.ReadCloser, *AnswerReading) {
	reading := &AnswerReading{status: status, header: header, git: true}
	if status != http.StatusForbidden {
		reading.finish(quotaBodyResult{NoLimit, true})
		return body, reading
	}
	if body == nil || body == http.NoBody {
		reading.finish(quotaBodyResult{gitKind(status, header, ruleBody{read: true}), true})
		return body, reading
	}
	unread := quotaBodyResult{gitKind(status, header, ruleBody{}), false}
	compressed, supported := quotaBodyEncoding(header)
	if !supported {
		reading.finish(unread)
		return body, reading
	}
	response := &http.Response{StatusCode: status, Header: header, Body: body}
	observeQuotaBody(response, func(reader io.Reader) quotaBodyResult {
		text, whole := peekRuleBody(reader, compressed)
		if !whole {
			return unread
		}
		return quotaBodyResult{gitKind(status, header, parseGitBody(text)), true}
	}, reading.finish)
	return response.Body, reading
}

func gitKind(status int, header http.Header, body ruleBody) LimitKind {
	if status != http.StatusForbidden {
		return NoLimit
	}
	if kind := ruleKind(status, header, body); kind != UnclassifiedLimit {
		return kind
	}
	return NoLimit
}

func parseGitBody(body []byte) ruleBody {
	read := parseRuleBody(body)
	for line := range bytes.Lines(body) {
		read.note("", string(bytes.TrimSpace(line)))
	}
	return read
}
