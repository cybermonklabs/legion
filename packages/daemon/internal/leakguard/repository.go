package leakguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// RepositoryAnswer is the part of GitHub's repository answer needed to identify a fork and its
// upstream repositories. Fork is nil if GitHub omits the field, so callers can distinguish that
// answer from an explicit false.
type RepositoryAnswer struct {
	FullName string             `json:"full_name"`
	Fork     *bool              `json:"fork"`
	Parent   RepositoryUpstream `json:"parent"`
	Source   RepositoryUpstream `json:"source"`
}

// RepositoryUpstream is the name and visibility GitHub reports for a fork's direct parent or
// the root of its fork network. An absent parent or source leaves both fields empty.
type RepositoryUpstream struct {
	FullName   string     `json:"full_name"`
	Visibility Visibility `json:"visibility"`
}

// ReadRepositoryAnswer is GitHub's answer to `GET /repos/<slug>` as Guard.CurlGet read it, where
// it is a 200 for slug, and an error naming the answer otherwise. In order: a curl that got no
// answer (CurlResponse.Unreached) or that failed after it heard one, a rate limit, with its reset
// or its wait (CurlResponse.RateLimit), no status line, any status but 200, with GitHub's message
// and, for a redirect, where it points, since curl follows none; and, of a 200, a body that is not
// JSON and an answer for another repository than slug (a full_name that differs from it beyond
// case). Whether the repository is a fork is its caller's to judge. cmd/legion's credential helper
// (its readForkAnswer) and the guard's read of a fork's parent both read GitHub's answer here, so
// the two read it the same way.
//
// Each value of GitHub's answer an error names is GitHub's word, read with no record of the
// token the read carried, so it prints only in a shape that holds no credential: a message of
// plain words (gitHubWords), a redirect to a repository by its id (gitHubRedirect), a full name
// that is `owner/name` as GitHub names one (ghrepo.Parse). A value of any other shape is named by
// what it is and not printed.
func ReadRepositoryAnswer(response CurlResponse, slug string) (RepositoryAnswer, error) {
	if response.Exit != 0 {
		if unreached := response.Unreached(); unreached != nil {
			return RepositoryAnswer{}, fmt.Errorf("the read of %s failed: %w", slug, unreached)
		}
		return RepositoryAnswer{}, fmt.Errorf("curl's read of %s exited %d: %s", slug, response.Exit, strings.TrimSpace(response.Stderr))
	}
	if limited := response.RateLimit(); limited != nil {
		return RepositoryAnswer{}, fmt.Errorf("GitHub refused the read of %s: %w", slug, limited)
	}
	status, headers := response.Status()
	if status == 0 {
		return RepositoryAnswer{}, fmt.Errorf("curl printed no status line for the read of %s", slug)
	}
	var answer struct {
		RepositoryAnswer
		Message string `json:"message"`
	}
	decodeErr := json.Unmarshal([]byte(response.Body()), &answer)
	if status != http.StatusOK {
		said := fmt.Sprintf("GitHub answered the read of %s with the status %d", slug, status)
		switch {
		case gitHubWords.MatchString(answer.Message):
			said += " (" + answer.Message + ")"
		case answer.Message != "":
			said += " (with a message that is more than plain words, which is not printed)"
		}
		switch location := headers["location"]; {
		case gitHubRedirect.MatchString(location):
			said += ", pointing at " + location + ", a redirect that is not followed"
		case location != "":
			said += ", pointing at an address that names no repository by its id, a redirect that is not followed"
		}
		return RepositoryAnswer{}, errors.New(said)
	}
	switch {
	case decodeErr != nil:
		return RepositoryAnswer{}, fmt.Errorf("GitHub's answer for %s is not JSON of one repository: %v", slug, decodeErr)
	case !strings.EqualFold(answer.FullName, slug):
		if another, err := ghrepo.Parse("GitHub's full_name", answer.FullName); err == nil {
			return RepositoryAnswer{}, fmt.Errorf("GitHub answered the read of %s with another repository, %q", slug, another.String())
		}
		return RepositoryAnswer{}, fmt.Errorf("GitHub answered the read of %s with a full_name that names no repository GitHub could hold", slug)
	}
	return answer.RepositoryAnswer, nil
}

// gitHubWords is a message of GitHub's that is plain words: letters, spaces and a sentence's
// punctuation, at most 200 characters, the shape of each message GitHub's REST API writes for a
// read it refuses ("Not Found", "Bad credentials", "Moved Permanently"). A digit, a slash, a colon
// or an underscore is none of it, so no URL and no token GitHub mints has the shape.
var gitHubWords = regexp.MustCompile(`^[A-Za-z][A-Za-z ,.'()-]{0,199}$`)

// gitHubRedirect is where GitHub's redirect for a repository that moved points: the repository
// by its id on api.github.com, with no user information, query or fragment.
var gitHubRedirect = regexp.MustCompile(`^https://api\.github\.com/repositories/[0-9]+$`)
