package leakguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/fault"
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
	// RateLimit has already handled the headers and body that signal a limit.
	if fault.GitHub(fault.GitHubForkRepository, status, nil, "") != fault.NoFault {
		said := fmt.Sprintf("GitHub answered the read of %s with the status %d", slug, status)
		if answer.Message != "" {
			said += " (" + answer.Message + ")"
		}
		if location := headers["location"]; location != "" {
			said += ", pointing at " + location + ", a redirect that is not followed"
		}
		return RepositoryAnswer{}, errors.New(said)
	}
	switch {
	case decodeErr != nil:
		return RepositoryAnswer{}, fmt.Errorf("GitHub's answer for %s is not JSON of one repository: %v", slug, decodeErr)
	case !strings.EqualFold(answer.FullName, slug):
		return RepositoryAnswer{}, fmt.Errorf("GitHub answered the read of %s with another repository, %q", slug, answer.FullName)
	}
	return answer.RepositoryAnswer, nil
}
