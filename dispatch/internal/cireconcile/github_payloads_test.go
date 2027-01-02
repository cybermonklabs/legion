package cireconcile

import (
	"fmt"
	"strings"
)

func checkRun(id int64, name, status, conclusion string, appID int, observedAt string) object {
	return object{
		"id":           id,
		"name":         name,
		"status":       status,
		"conclusion":   conclusion,
		"head_sha":     headSHA,
		"completed_at": observedAt,
		"started_at":   observedAt,
		"html_url":     fmt.Sprintf("https://github.com/%s/actions/runs/1/job/%d", gitHubRepository, id),
		"app":          object{"id": appID},
		"check_suite":  object{"id": 900},
	}
}

func checkSuite(id int64, status, conclusion string, appID int, observedAt string) object {
	return object{
		"id":                      id,
		"status":                  status,
		"conclusion":              conclusion,
		"head_sha":                headSHA,
		"app":                     object{"id": appID},
		"updated_at":              observedAt,
		"latest_check_runs_count": 1,
	}
}

func inActionsSuite(id int64, run object) object {
	run["app"], run["check_suite"] = object{"id": githubActionsApp}, object{"id": id}
	return run
}

func atHead(repository, sha string, item object) object {
	item["head_sha"] = sha
	item["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/1/job/%v", repository, item["id"])
	return item
}

func listsPulls(item object, base string, numbers ...int64) object {
	_, name, _ := strings.Cut(base, "/")
	pulls := make([]any, 0, len(numbers))
	for _, number := range numbers {
		pulls = append(pulls, object{
			"number": number,
			"base":   object{"repo": object{"name": name, "url": "https://api.github.com/repos/" + base}},
		})
	}
	item["pull_requests"] = pulls
	return item
}
