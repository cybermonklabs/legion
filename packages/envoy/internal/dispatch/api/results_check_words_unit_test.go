package api

import "testing"

func TestCheckBlockIgnoresOnlyTheBranchesAttribute(t *testing.T) {
	t.Parallel()
	const before = `:::check{#k1 run="env branches='before' go test ./..." branches="work"}` + "\nRun with branches=before.\n:::"
	for _, row := range []struct {
		name, after string
		equal       bool
	}{
		{"branches only", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=before.\n:::", true},
		{"attribute value", `:::check{#k1 run="env branches='after' go test ./..."}` + "\nRun with branches=before.\n:::", false},
		{"body text", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=after.\n:::", false},
		{"malformed block", `:::check{#k1 run="env branches='before' go test ./..."` + "\nRun with branches=before.\n:::", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := equalCheckWords(before, row.after); got != row.equal {
				t.Errorf("equalCheckWords = %t, want %t", got, row.equal)
			}
		})
	}
}
