package main

import (
	"testing"

	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestAnAPIProcessKeepsRepositoryAnswersAndOthersDoNot(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		roles string
		keeps bool
	}{
		{"api", true},
		{"api,rooms", true},
		{"api,worker", true},
		{"all", true},
		{"worker", false},
		{"rooms", false},
		{"rooms,worker", false},
	} {
		set, err := dispatchroles.Parse(test.roles)
		if err != nil {
			t.Fatalf("parse roles %q: %v", test.roles, err)
		}
		if keeps := newGitHubConditional(set).KeepsRepositories(); keeps != test.keeps {
			t.Errorf("a process with roles %q kept repository answers apart: %t, want %t", test.roles, keeps, test.keeps)
		}
	}
}
