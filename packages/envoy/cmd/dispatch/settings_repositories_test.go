package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_REPOSITORY_SETTINGS": func(t *testing.T) {
		for _, value := range []string{"", "  "} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_REPOSITORY_SETTINGS": value}); len(boot.RepositorySettings) != 0 {
				t.Errorf("DISPATCH_REPOSITORY_SETTINGS=%q: RepositorySettings = %v, want none, which takes no report", value, boot.RepositorySettings)
			}
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_REPOSITORY_SETTINGS": `{"Example-Org/Widgets": {"id": 42, "default_branch": "main", ` +
			`"publisher": ".github/workflows/test-report.yaml", "producers": [{"workflow": ".github/workflows/ci.yaml", "timeout": "3h", "merge_group": true}]}}`})
		repository, ok := boot.RepositorySettings.Of("example-org/widgets")
		if !ok || repository.ID != 42 || repository.DefaultBranch != "main" || repository.Publisher != ".github/workflows/test-report.yaml" {
			t.Fatalf("RepositorySettings.Of(example-org/widgets) = %+v, %t, want id 42 at main with the publisher", repository, ok)
		}
		if producer, ok := repository.Producer(".github/workflows/ci.yaml"); !ok || producer.Timeout != 3*time.Hour || !producer.MergeGroup {
			t.Errorf("producer = %+v, %t, want ci.yaml with a 3h timeout and merge groups", producer, ok)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); len(options.RepositorySettings) != 1 {
			t.Errorf("the router is handed %d repositories' settings, want 1", len(options.RepositorySettings))
		}
		for _, value := range []string{
			"x",
			`{"example-org/widgets": {"id": 0, "default_branch": "main", "publisher": ".github/workflows/p.yaml", "producers": [{"workflow": ".github/workflows/ci.yaml", "timeout": "3h"}]}}`,
			`{"example-org/widgets": {"id": 42, "default_branch": "main", "publisher": ".github/workflows/p.yaml", "producers": [{"workflow": ".github/workflows/ci.yaml", "timeout": "3h"}], "extra": 1}}`,
		} {
			refusedWith(t, map[string]string{"DISPATCH_REPOSITORY_SETTINGS": value}, "DISPATCH_REPOSITORY_SETTINGS")
		}
	},
})
