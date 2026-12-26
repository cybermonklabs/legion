package githubtest

import (
	"io"
	"net/http"
)

const secondaryLimitMessage = `"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."`

func WriteSecondaryLimit(w http.ResponseWriter, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, `{`+secondaryLimitMessage+`,"documentation_url":"https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api#exceeding-the-rate-limit"}`+"\n")
}
