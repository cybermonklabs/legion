/** Response shapes the dashboard reads from Dispatch's GitHub REST proxy (`/api/github/rest/**`),
 *  shared by UI components and stubbed browser-test builders. */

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
