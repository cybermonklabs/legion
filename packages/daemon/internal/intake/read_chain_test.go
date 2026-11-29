package intake

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// chainIssues is a fake Dispatch of issues by key, each answering with no key of its own, which
// counts each key ReadChain asks it for.
type chainIssues struct {
	issues map[string]dispatch.Issue
	asked  []string
}

func (c *chainIssues) get(_ context.Context, key string) (dispatch.Issue, error) {
	c.asked = append(c.asked, key)
	issue, found := c.issues[key]
	if !found {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no such issue"}
	}
	return issue, nil
}

// issueUnder is an issue under parent.
func issueUnder(parent string) dispatch.Issue { return dispatch.Issue{Parent: &parent} }

// keysOf is the key each issue of read is named by.
func keysOf(read []dispatch.Issue) []string {
	keys := make([]string, len(read))
	for i, issue := range read {
		keys[i] = issue.Key
	}
	return keys
}

// ReadChain reads a chain up by the parent each answer names, each issue named by the key it was
// asked for, and ends it at a parent of another project, which it never asks for. A second walk
// that shares seen stops where it meets the first, so each issue is read once. A walk reads no
// more than record.MaxChainLinks links above its key, and a failed read ends it, naming the link.
func TestReadChainWalksEachIssueOnceToTheTopOfItsProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &chainIssues{issues: map[string]dispatch.Issue{
		"LEGION-3": issueUnder("LEGION-2"), "LEGION-2": issueUnder("LEGION-1"), "LEGION-1": issueUnder("OTHER-9"),
		"LEGION-4": issueUnder("LEGION-2"), "LEGION-6": issueUnder("LEGION-5"),
	}}
	seen := map[string]bool{}
	read, err := ReadChain(ctx, "LEGION-3", seen, fake.get)
	if want := []string{"LEGION-3", "LEGION-2", "LEGION-1"}; err != nil || !slices.Equal(keysOf(read), want) || !slices.Equal(fake.asked, want) {
		t.Fatalf("the walk from LEGION-3 read %v (%v), asking %v; want %v, and no issue of another project", keysOf(read), err, fake.asked, want)
	}
	fake.asked = nil
	if read, err := ReadChain(ctx, "LEGION-4", seen, fake.get); err != nil || !slices.Equal(keysOf(read), []string{"LEGION-4"}) || !slices.Equal(fake.asked, []string{"LEGION-4"}) {
		t.Fatalf("a second walk from LEGION-4 sharing seen read %v (%v), asking %v; want LEGION-4 alone, its parent read already", keysOf(read), err, fake.asked)
	}

	read, err = ReadChain(ctx, "LEGION-6", map[string]bool{}, fake.get)
	if !slices.Equal(keysOf(read), []string{"LEGION-6"}) || !dispatch.Missing(err) || !strings.Contains(err.Error(), "read LEGION-5") {
		t.Fatalf("the walk from LEGION-6 read %v and failed with %v; want LEGION-6, then the 404 of LEGION-5 naming it", keysOf(read), err)
	}

	long := &chainIssues{issues: map[string]dispatch.Issue{}}
	for n := 1; n <= record.MaxChainLinks+5; n++ {
		long.issues[fmt.Sprintf("LEGION-%d", n)] = issueUnder(fmt.Sprintf("LEGION-%d", n+1))
	}
	if read, err := ReadChain(ctx, "LEGION-1", map[string]bool{}, long.get); err != nil || len(read) != record.MaxChainLinks+1 {
		t.Fatalf("the walk of a chain longer than the bound read %d issues (%v); want the key and %d links", len(read), err, record.MaxChainLinks)
	}
}
