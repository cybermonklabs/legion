package policyfile

import (
	"strings"
	"testing"
)

func TestPolicyFileStrictDecode(t *testing.T) {
	const valid = `{"format":"cipher-policy/1","policies":[{"id":"widgets/read","text":"permit(principal,action,resource);"}]}`
	file, err := Decode(strings.NewReader(valid))
	if err != nil || len(file.Policies) != 1 || file.Policies[0].ID != "widgets/read" || file.Policies[0].Text != "permit(principal,action,resource);" {
		t.Fatalf("Decode(valid) = %+v, %v", file, err)
	}
	for name, input := range map[string]string{
		"unknown field":         `{"format":"cipher-policy/1","via":"page"}`,
		"derived policy field":  `{"format":"cipher-policy/1","policies":[{"id":"p","text":"permit(principal,action,resource);","effect":"permit"}]}`,
		"unknown removal field": `{"format":"cipher-policy/1","remove":{"rules":["p"]}}`,
		"second object":         valid + ` {}`,
		"wrong format":          `{"format":"cipher-policy/2"}`,
		"missing format":        `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(input)); err == nil {
				t.Fatal("invalid policy file was accepted")
			}
		})
	}
}

func TestPolicySubmissionStrictDecode(t *testing.T) {
	const valid = `{"format":"cipher-policy/1","via":"command","remove":{"policies":["widgets/read"]}}`
	sub, err := DecodeSubmission(strings.NewReader(valid))
	if err != nil || sub.Via != "command" || len(sub.Remove.Policies) != 1 || sub.Remove.Policies[0] != "widgets/read" {
		t.Fatalf("DecodeSubmission(valid) = %+v, %v", sub, err)
	}
	for _, input := range []string{
		`{"format":"cipher-policy/1","via":"page"}`,
		`{"format":"cipher-policy/1","via":"api","revision":"4"}`,
		`{"format":"cipher-policy/1","via":"api","extra":1}`,
		valid + ` {}`,
	} {
		if _, err := DecodeSubmission(strings.NewReader(input)); err == nil {
			t.Errorf("invalid submission accepted: %s", input)
		}
	}
}
