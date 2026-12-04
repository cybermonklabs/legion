/** Response shapes the dashboard reads from Dispatch's GitHub REST proxy (`/api/github/rest/**`).
 *  Moved here from `GitHubLink.tsx` and `Unfurl.tsx` so both UI components and the stubbed
 *  browser-test builders share one type definition. */

export interface GitHubReference {
  head?: { sha?: string };
  merged?: boolean;
  state: string;
  title: string;
}

export interface GitHubIssue {
  body?: string | null;
  title?: string;
}

export interface CheckRun {
  app?: { id: number } | null;
  check_suite?: { id: number } | null;
  conclusion: string | null;
  id: number;
  name: string;
  status: string;
}

export interface WorkflowRun {
  check_suite_id: number;
  event: string;
  name: string;
}

export interface CheckRunsResponse {
  check_runs: CheckRun[];
}

export interface WorkflowRunsResponse {
  total_count: number;
  workflow_runs: WorkflowRun[];
}
