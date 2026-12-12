/** Builders for the reads of Dispatch's GitHub REST proxy (`/api/github/rest/**`) that a pull
 *  request link makes (`web/src/features/issue/GitHubLink.tsx`): the pull request, then the check
 *  runs and the workflow runs of its head commit. The types are the ones the page reads
 *  (`web/src/api/github-rest.ts`), so a builder carries what the page draws and no more. */
import { defineBuilder } from "../answer";

/** `GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}`: by default an open pull request
 *  that is not merged. */
export const githubPull = defineBuilder(
  {
    name: "githubPull",
    route: "/api/github/rest/repos/{owner}/{repo}/pulls/{number}",
    method: "GET",
    status: 200,
  },
  {
    head: { sha: "a".repeat(40) },
    merged: false,
    state: "open",
    title: "Ship the release",
  }
);

/** `GET /api/github/rest/repos/{owner}/{repo}/commits/{ref}/check-runs`: by default no run. */
export const githubCheckRuns = defineBuilder(
  {
    name: "githubCheckRuns",
    route: "/api/github/rest/repos/{owner}/{repo}/commits/{ref}/check-runs",
    method: "GET",
    status: 200,
  },
  { check_runs: [] }
);

/** `GET /api/github/rest/repos/{owner}/{repo}/actions/runs`: by default no workflow run. */
export const githubWorkflowRuns = defineBuilder(
  {
    name: "githubWorkflowRuns",
    route: "/api/github/rest/repos/{owner}/{repo}/actions/runs",
    method: "GET",
    status: 200,
  },
  { total_count: 0, workflow_runs: [] }
);
