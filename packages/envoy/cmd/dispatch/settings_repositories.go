package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
)

func repositorySettings(env settingValues) (reposettings.Settings, error) {
	settings, err := reposettings.Parse(env.get("DISPATCH_REPOSITORY_SETTINGS"))
	if err != nil {
		return settings, fmt.Errorf("DISPATCH_REPOSITORY_SETTINGS: %w", err)
	}
	return settings, nil
}

var _ = declareSettingGroup(settingGroup{
	Order: 87,
	Settings: []setting{
		{Name: "DISPATCH_REPOSITORY_SETTINGS", Default: "no repository: every test report is refused", Required: "no",
			Description: "The settings of each repository whose CI sends test reports to `POST /api/v2/results` (kind `test_report`), which a pull request cannot change: a JSON object keyed by GitHub `owner/name`, each value " +
				"`{\"id\": <the repository's GitHub ID>, \"default_branch\": \"main\", \"publisher\": \".github/workflows/<reusable workflow>.yaml\", \"producers\": [{\"workflow\": \".github/workflows/<file>.yaml\", \"timeout\": \"3h\", \"merge_group\": false}], \"suite_jobs\": [\"<job>\"]}`. " +
				"A report is taken only from a results token whose `repository_id` is the entry's `id`, whose job runs the publisher at the default branch, and whose calling workflow is a producer; a producer's merge group runs report only with `merge_group` true. " +
				"A value that is not exactly one such object, an unknown member, a key that is not an `owner/name` GitHub allows, a repository, or a member of one entry, named twice in any case, a missing or non-positive `id`, a `default_branch` that is not a branch name Git allows, a publisher that is also a producer, or a timeout that is not a positive Go duration refuses startup. Unset or empty, no repository reports."},
	},
})
