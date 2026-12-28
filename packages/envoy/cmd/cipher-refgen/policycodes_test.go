package main

import (
	"strings"
	"testing"
)

// policyCodeTree is the two files checkPolicyCodes reads: the write path, which chooses a refusal
// at run time, and the API, which writes each one's status and code where the reference can read
// them. wrote and answered are their bodies, so a case can leave a code out of either.
func policyCodeTree(wrote, answered string) map[string]string {
	return map[string]string{
		policywriteDir + "/service.go": `package policywrite

import "net/http"

type Refusal struct {
	Status int
	Code   string
	Detail string
}

func refuse(status int, code, detail string) *Refusal { return &Refusal{status, code, detail} }

` + wrote,
		apiDir + "/handlers_policy.go": `package api

import "net/http"

func writePolicyRefusal(w http.ResponseWriter, status int, code, detail string) {}

func writePolicyError(w http.ResponseWriter, detail string) {
	switch detail {
` + answered + `	}
}
`,
	}
}

const (
	wroteStale   = "func stale() *Refusal { return refuse(http.StatusConflict, \"POLICY_REPORT_STALE\", \"stale\") }\n"
	wroteWaiting = "func waiting() *Refusal { return &Refusal{Status: http.StatusConflict, Code: \"POLICY_OWNERS_WAITING\"} }\n"

	answeredStale   = "\tcase \"POLICY_REPORT_STALE\":\n\t\twritePolicyRefusal(w, http.StatusConflict, \"POLICY_REPORT_STALE\", detail)\n"
	answeredWaiting = "\tcase \"POLICY_OWNERS_WAITING\":\n\t\twritePolicyRefusal(w, http.StatusConflict, \"POLICY_OWNERS_WAITING\", detail)\n"
	answeredWrongly = "\tcase \"POLICY_OWNERS_WAITING\":\n\t\twritePolicyRefusal(w, http.StatusForbidden, \"POLICY_OWNERS_WAITING\", detail)\n"
)

// TestPolicyCodesMustReachTheReference is the check that a refusal the write path adds cannot
// reach a caller without reaching the generated reference. Its control is the first case: with
// both codes answered the check passes, so a failure in the others is the missing code and not a
// check that refuses everything it reads.
func TestPolicyCodesMustReachTheReference(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, wrote, answered string
		want                  []string
	}{
		{"every code answered", wroteStale + wroteWaiting, answeredStale + answeredWaiting, nil},
		{"a code the API names nowhere", wroteStale + wroteWaiting, answeredStale, []string{"POLICY_OWNERS_WAITING", "names it nowhere"}},
		{"a code answered with another status", wroteStale + wroteWaiting, answeredStale + answeredWrongly, []string{"POLICY_OWNERS_WAITING", "StatusConflict", "StatusForbidden"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := checkPolicyCodes(writeTree(t, policyCodeTree(c.wrote, c.answered)))
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("a tree whose API answers every code is refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s was not refused; the check cannot catch a refusal the reference never learns of", c.name)
			}
			for _, word := range c.want {
				if !strings.Contains(err.Error(), word) {
					t.Fatalf("%s was refused %q, which names no %s", c.name, err, word)
				}
			}
		})
	}
}
