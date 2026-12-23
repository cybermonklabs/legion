package leakguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type RepositoryAnswer struct {
	FullName string             `json:"full_name"`
	Fork     *bool              `json:"fork"`
	Parent   RepositoryUpstream `json:"parent"`
	Source   RepositoryUpstream `json:"source"`
}

type RepositoryUpstream struct {
	FullName   string     `json:"full_name"`
	Visibility Visibility `json:"visibility"`
}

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
