package main

import (
	"testing"
)

func TestWriterFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"day-pass", 0, ""},
		{"missing-entry", 1, "enqueue"},
		{"missing-dequeue", 1, "dequeue"},
		{"non-manual-removal", 1, "MERGED"},
		{"non-manual-removal-pass", 0, ""},
		{"bypass-actor", 1, `ruleset bypass actor Integration 123 in mode "always" is not RepositoryRole 5 in mode "pull_request"`},
		{"bypass-admin-always", 1, `ruleset bypass actor RepositoryRole 5 in mode "always" is not`},
		{"bypass-admin-pull-request", 0, ""},
		{"no-queue-read", 3, "queue read"},
		{"disagreeing-reads", 3, "disagree"},
		{"group-sha-not-head", 0, ""},
		{"writer-bypass-field-absent", 3, "bypass_actors"},
		{"writer-bypass-field-null", 3, "bypass_actors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "writer", tc)
		})
	}
}
