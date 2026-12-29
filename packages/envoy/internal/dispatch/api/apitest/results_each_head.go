//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
)

const (
	EachHeadH1 = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
)

type eachHeadAnswer struct {
	Checks []eachHeadCheck `json:"checks"`
}

type eachHeadCheck struct {
	BlockID    string `json:"block_id"`
	PassStands struct {
		Answer   string            `json:"answer"`
		Reason   string            `json:"reason"`
		Roles    []string          `json:"roles"`
		Results  []string          `json:"results"`
		Subjects []eachHeadSubject `json:"subjects"`
	} `json:"pass_stands"`
}

type eachHeadSubject struct {
	Basis struct {
		Kind        string `json:"kind"`
		Commit      string `json:"commit"`
		PullRequest *int   `json:"pull_request"`
		Merged      bool   `json:"merged"`
		Repo        string `json:"repo"`
	} `json:"basis"`
	Answer  string          `json:"answer"`
	Reason  string          `json:"reason"`
	Roles   []string        `json:"roles"`
	Results []string        `json:"results"`
	CI      json.RawMessage `json:"ci"`
}

func EachHeadRead(t *testing.T, handler http.Handler, issue, blockID, at string) eachHeadCheck {
	t.Helper()
	target := "/api/v1/issues/" + issue + "/results"
	if at != "" {
		target += "?at=" + at
	}
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read eachHeadAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v (body %s)", issue, err, response.Body.String())
	}
	for _, check := range read.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the read of %s holds no check %s: %s", issue, blockID, response.Body.String())
	return eachHeadCheck{}
}

func EachHeadAt(t *testing.T, check eachHeadCheck, commit string) eachHeadSubject {
	t.Helper()
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit == commit {
			return subject
		}
	}
	t.Fatalf("%s's pass_stands %+v names no subject at %s", check.BlockID, check.PassStands, commit)
	return eachHeadSubject{}
}

func EachHeadWants(t *testing.T, what string, subject eachHeadSubject, answer, reason string) {
	t.Helper()
	if subject.Answer != answer || subject.Reason != reason {
		t.Fatalf("%s: the head at %s reads %q (reason %q), want %q (reason %q)",
			what, subject.Basis.Commit, subject.Answer, subject.Reason, answer, reason)
	}
}
