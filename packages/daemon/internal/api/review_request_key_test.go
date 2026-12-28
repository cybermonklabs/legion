package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// preFeatureReviewRequestKey is the key exactly as this daemon encoded it before a stopped
// reviewer could approve. Every key already stored was made by it, so a live submission's key must
// still equal it, byte for byte.
func preFeatureReviewRequestKey(submitted record.SubmittedReview, req ReviewSubmitRequest) string {
	encoded, err := json.Marshal(struct {
		Claim    claim.Token        `json:"claim"`
		Repo     string             `json:"repo"`
		Number   int                `json:"number"`
		Head     string             `json:"head"`
		Entry    int64              `json:"entry"`
		Event    record.ReviewEvent `json:"event"`
		Body     string             `json:"body"`
		Comments []ReviewComment    `json:"comments"`
	}{submitted.Claim, strings.ToLower(submitted.Repo), submitted.Number, submitted.Head, submitted.Entry, req.Event, req.Body, req.Comments})
	if err != nil {
		t := "api: encode a review submission's key: " + err.Error()
		panic(t)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func TestALiveReviewKeepsItsStoredKey(t *testing.T) {
	t.Parallel()
	submitted := record.SubmittedReview{
		Claim:   claim.Token("legion-acme-acme-7-reviewer-2"),
		Session: "a-stopped-session",
		Repo:    "Acme/Legion",
		Number:  314,
		Head:    "0123456789abcdef0123456789abcdef01234567",
		Entry:   9,
	}
	req := ReviewSubmitRequest{
		Event:    record.ReviewApprove,
		Body:     "the head reads as described",
		Comments: []ReviewComment{{Path: "a/b.go", Body: "a line"}},
	}
	live, stored := reviewRequestKey(submitted, req, false), preFeatureReviewRequestKey(submitted, req)
	if live != stored {
		t.Errorf("a live submission's key is %s, and the key already stored for it is %s: every stored key would miss", live, stored)
	}
	stopped := reviewRequestKey(submitted, req, true)
	if stopped == live {
		t.Errorf("a stopped reviewer's key equals the live key (%s), so one would take the other's record", stopped)
	}
	noSession := submitted
	noSession.Session = ""
	if got := reviewRequestKey(noSession, req, true); got != live {
		t.Errorf("a stopped submission with no recorded session keyed %s, want the live key %s: an empty session must not change the encoding", got, live)
	}
}
