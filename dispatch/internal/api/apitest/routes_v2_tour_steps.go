//go:build testhooks

package apitest

func TourStepStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
		"generation": 1, "started_at": "2026-11-16T10:00:00Z",
	}
}

func TourStepEnd() map[string]any {
	return map[string]any{"result": "passed", "ended_at": "2026-11-16T10:25:00Z"}
}

func TourRetroStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 0, "kind": "retro", "role": "implementer", "generation": 1,
		"started_at": "2026-11-16T11:00:00Z",
	}
}

func TourRating() map[string]any {
	return map[string]any{"rating": 4, "rating_reason": "The plan put the tests before the review."}
}

func TourExperiment() map[string]any {
	return map[string]any{"experiment": "planning", "variant": "b"}
}

func TourCommits() map[string]any {
	return map[string]any{"start_commit": HeadX, "end_commit": HeadY, "fix_check": "k-ci"}
}

func TourDefaultPlan() map[string]any {
	return map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer"}}},
	}
}

func TourTwoTaskPlan(document string) map[string]any {
	return map[string]any{
		"generation": 1, "source": "owner", "artifact_id": document, "version": 1,
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
			{"id": "b", "steps": []string{"tester"}, "needs": []string{"a"}},
		},
	}
}

func TourTaskStart(task string, place int) map[string]any {
	start := TourStepStart()
	start["task"], start["step"] = task, place
	return start
}
