//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
)

// A private repository and two members who see its project. GitHub shows the repository to the
// App's installation and to the token of the one member's linked account, and not to the other's.
// tourSteps sorts by name, so the member who may see it reads first and the file is cached when the
// other reads.
const (
	TourSealedStep       = "a private repository, as the member GitHub"
	TourSealedRepository = "tour/sealed-widgets"
	TourSealedCommit     = "5eed5eed5eed5eed5eed5eed5eed5eed5eed5eed"
	TourSealedPath       = "sealed.go"
	TourSealedText       = "package sealed\n\nfunc Sealed() {}\n"
)

func TourGitHubJSON(t *testing.T, status int, body any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode GitHub's answer: %v", err)
		}
	}
}
