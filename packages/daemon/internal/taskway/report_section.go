package taskway

// ReportCommand is the command that sends the report of an agent's task. It adds the task's launch
// and binding itself, so the agent gives neither.
const ReportCommand = "dispatch report"

// ReportSection is the end of an implementer's task text: how to report the task with ReportCommand.
const ReportSection = "### Report your result\n\n" +
	"Push first. Then report the commit that `origin` holds. `git ls-remote origin <branch>` shows it.\n\n" +
	"Send one report, in this form, with your own values:\n\n" +
	"```sh\n" + ReportCommand + ` --body "$(cat <<'REPORT'
{
  "summary": "The worker's retry loop now stops after five tries. A sixth try is an error.",
  "commit": "4f0c2b7a9d1e6835c7f2a0b94d8e13562c7b9fa0",
  "body": "{\"inputs\": [{\"repository\": \"acme/widgets\", \"commit\": \"9b1d3e5f7a2c4b6d8e0f1a3c5b7d9e2f4a6c8b0d\"}], \"checks\": [\"go test ./retry\"]}",
  "pull_request": {"repository": "acme/widgets", "number": 17, "repository_id": 7340125, "pull_id": 2291746803}
}
REPORT
)"` + "\n```\n\n" +
	"- `summary`: what the next worker needs to know.\n" +
	"- `commit`: the full ID of the commit that `origin` holds. If the task needed no change, give the commit that you checked and say in `summary` why it needs none.\n" +
	"- `body`: one JSON object, written as text. Name the inputs that you used and their commits, also inputs from other repositories.\n" +
	"- `pull_request`: only if you opened or reused a pull request. In GitHub's answer, `repository_id` is `base.repo.id` and `pull_id` is `id`.\n\n" +
	"If the command refuses the report, correct what it names and run it again. After the report, end your turn."
