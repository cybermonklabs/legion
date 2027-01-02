package results

var goingResultWords = map[string]string{
	"check": "check", "commit": "commit", "excluded": "excluded", "failed": "failed", "negative_control": "negative control",
	"observed": "observed", "role": "role", "run": "run", "run_branch": "run branch", "skipped": "skipped", "surface": "surface",
	"ran": "attempt ran", "request_id": "answered request",
}

var goingResultUnfilled = map[string]string{
	"request_id": "it names the request an agent's attempt answered, and a person's result answers no request",
	"ran":        "it marks an agent's attempt that did not run, and a person records the check they saw run",
}
