//go:build testhooks

package apitest

import (
	"slices"
	"testing"
)

type ListedCommentMentions struct {
	ID       string `json:"id"`
	Mentions []struct {
		Target string `json:"target"`
	} `json:"mentions"`
}

func MentionTargetsOf(t *testing.T, read string, listed []ListedCommentMentions, comment string) []string {
	t.Helper()
	index := slices.IndexFunc(listed, func(listed ListedCommentMentions) bool { return listed.ID == comment })
	if index < 0 {
		t.Fatalf("GET %s lists no comment %s", read, comment)
	}
	var targets []string
	for _, mention := range listed[index].Mentions {
		targets = append(targets, mention.Target)
	}
	return slices.Sorted(slices.Values(targets))
}
