package going

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func mergedSourceProjects(l *goingSourceList) []string {
	keys := l.all().projects()
	slices.Sort(keys)
	return slices.Compact(keys)
}

func TestTheProjectsOfARunsSourcesAreTheProjectsOfTheirMergedSet(t *testing.T) {
	kinds := []string{sourceProject, sourceIssue, sourcePlace, sourceDocument, sourceSession, sourceOwn, sourceUnknown}
	ids := []string{"FERRY", "VAULT", "FERRY-1", "FERRY-2", "VAULT-7", "A-B-3", "-1", "X-", "", "session-1"}
	random := rand.New(rand.NewPCG(1588, 136))
	set := func() goingSources {
		if random.IntN(4) == 0 {
			return nil
		}
		sources := make(goingSources)
		for range random.IntN(6) {
			sources[goingSource{kinds[random.IntN(len(kinds))], ids[random.IntN(len(ids))]}] = true
		}
		return sources
	}
	differs := false
	for range 500 {
		list := &goingSourceList{recorded: set(), saved: set(), unsaved: set()}
		if random.IntN(3) != 0 {
			list.offered = make(map[string]string)
			for range random.IntN(4) {
				list.offered[ids[random.IntN(len(ids))]] = "a name"
			}
		}
		want := mergedSourceProjects(list)
		if got := list.projects(); !slices.Equal(got, want) {
			t.Fatalf("the sources %+v give the projects %v, and their merged set gives %v", list, got, want)
		}
		offered := list.offered
		list.offered = nil
		differs = differs || !slices.Equal(mergedSourceProjects(list), want)
		list.offered = offered
	}
	if !differs {
		t.Fatal("control: no case lists a project only among the offered ones, so the comparison cannot fail for a set it drops")
	}
}
