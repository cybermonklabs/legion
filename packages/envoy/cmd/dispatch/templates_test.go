package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
	dispatchversions "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

var restoreTemplate = storetest.Filled{Key: "the restore test's short specs of each version kind", Fill: fillRestoreTemplate}

var restoreKinds textversionstest.VersionKinds

func fillRestoreTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		kinds = textversionstest.WriteVersionKinds(t, database, events.NewBroker())
	}); err != nil {
		return fmt.Errorf("write the versions of each kind: %w", err)
	}
	if err := filltest.ToHorizon(ctx, database, events.NewHorizon(database.Pool), dispatchversions.HeadForm); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	restoreKinds = kinds
	return nil
}

var issueListTemplate = storetest.Filled{Key: "the issue list's corpus and its changes past a page", Fill: fillIssueListTemplate}

var issueListRows struct {
	corpus  issuelistseed.Corpus
	changed builtChangedAfterRows
}

func fillIssueListTemplate(ctx context.Context, database *store.Store) error {
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		return fmt.Errorf("seed AccessTree: %w", err)
	}
	var changed builtChangedAfterRows
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		changed = arrangeChangedAfterPages(t, database)
	}); err != nil {
		return fmt.Errorf("arrange the changes past a page: %w", err)
	}
	issueListRows.corpus, issueListRows.changed = corpus, changed
	return nil
}

func openIssueListCorpus(t *testing.T) (*store.Store, issuelistseed.Corpus, builtChangedAfterRows) {
	t.Helper()
	database := openTemplate(t, issueListTemplate)
	return database, issueListRows.corpus, issueListRows.changed
}

var templateTests = []struct {
	template storetest.Filled
	tests    []string
}{
	{restoreTemplate, []string{"TestKeywordVersionsRestoreWritesEachWholeVectorBack"}},
	{issueListTemplate, []string{
		"TestTheV2IssueFiltersAnswerOnABuiltServer",
		"TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer",
		"TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServerPart2",
		"TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServerPart3",
	}},
}

func openTemplate(t *testing.T, template storetest.Filled) *store.Store {
	t.Helper()
	test, _, _ := strings.Cut(t.Name(), "/")
	for _, opened := range templateTests {
		if opened.template.Key == template.Key && slices.Contains(opened.tests, test) {
			return storetest.OpenFilled(t, template)
		}
	}
	t.Fatalf("templateTests does not name %s for the template %q: name it there, or TestMain does not make the template and its seed runs in the test's own time; name a test of the issue list's corpus in the cases of dispatch_issue_list_test in BUILD.bazel too, or every shard of dispatch_test writes that corpus", test, template.Key)
	return nil
}

func selectedTemplates() []storetest.Filled {
	var selected []storetest.Filled
	for _, opened := range templateTests {
		if slices.ContainsFunc(opened.tests, selectedTopLevel) {
			selected = append(selected, opened.template)
		}
	}
	return selected
}
