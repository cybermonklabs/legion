import { expect, test } from "bun:test";
import { isEventType } from "@legion/contracts/dispatch-api-constants";
import { QueryClient } from "@tanstack/react-query";

import { eventRefreshTargets } from "./event-refresh";
import {
  issueResultsQuery,
  issueStepsQuery,
  issueVerifiedCloseQuery,
  projectPlansQuery,
} from "./queries";
import { refreshQueries } from "./query-refresh";
import type { DispatchEvent, IssueSteps } from "./types";

function taskWorkflow(issue: string): NonNullable<IssueSteps["task_workflow"]> {
  return {
    issue,
    project: "CORE",
    revision: 4,
    open: true,
    plan: {
      id: `plan-${issue}`,
      issue,
      generation: 1,
      source: "owner",
      artifact_id: null,
      version: null,
      tasks: [],
    },
    tasks: [],
    attempts: [],
    grants: [],
    checks: [],
    pull_requests: [],
    failure_rounds: [],
    defects: [],
    ci_failures: [],
  };
}

test.each([
  { task_key: "parser", workflow: taskWorkflow("CORE-12") },
  { issue: "CORE-12", task_key: "parser", workflow: null },
])(
  "a child report refreshes its Steps page, its bound parent and its project’s finished work",
  (binding) => {
    const child = issueStepsQuery("CORE-12").queryKey;
    const parent = issueStepsQuery("CORE-4").queryKey;
    const other = issueStepsQuery("CORE-7").queryKey;
    const plans = projectPlansQuery("CORE", 25).queryKey;
    const otherProject = projectPlansQuery("OTHER", 25).queryKey;
    const event: DispatchEvent = {
      actor: { id: "test-worker", kind: "session" },
      created_at: "2026-11-16T09:40:00Z",
      id: 12,
      issue_key: "CORE-12",
      notify: false,
      payload: { run: "original-attempt", receipt: "worker-report" },
      project: "CORE",
      seq: 4,
      type: "workflow.report.accepted",
    };
    const cache = new QueryClient();
    try {
      cache.setQueryData(child, {
        issue: "CORE-12",
        tasks: [],
        task_workflow: taskWorkflow("CORE-12"),
      });
      cache.setQueryData(parent, {
        issue: "CORE-4",
        tasks: [],
        task_workflow: {
          ...taskWorkflow("CORE-4"),
          children: [binding],
        },
      });
      cache.setQueryData(other, {
        issue: "CORE-7",
        tasks: [],
        task_workflow: {
          ...taskWorkflow("CORE-7"),
          children: [{ task_key: "parser", workflow: taskWorkflow("CORE-8") }],
        },
      });
      const page = { items: [], limit: 25, offset: 25, total: 25 };
      cache.setQueryData(plans, page);
      cache.setQueryData(otherProject, page);

      expect(isEventType(event.type)).toBe(true);
      refreshQueries(cache, eventRefreshTargets(event));
      const refreshed = [child, parent, other, plans, otherProject].filter(
        (key) => cache.getQueryState(key)?.isInvalidated
      );
      expect(refreshed).toEqual([child, parent, plans]);
    } finally {
      cache.clear();
    }
  }
);

test("an updated check refreshes the matching Steps views, results and verified close only", () => {
  const child = issueStepsQuery("CORE-12").queryKey;
  const parent = issueStepsQuery("CORE-4").queryKey;
  const unrelated = issueStepsQuery("CORE-7").queryKey;
  const results = issueResultsQuery("CORE-12").queryKey;
  const otherResults = issueResultsQuery("CORE-7").queryKey;
  const close = issueVerifiedCloseQuery("CORE-12").queryKey;
  const otherClose = issueVerifiedCloseQuery("CORE-7").queryKey;
  const cache = new QueryClient();
  try {
    cache.setQueryData(child, {
      issue: "CORE-12",
      tasks: [],
      task_workflow: taskWorkflow("CORE-12"),
    });
    cache.setQueryData(parent, {
      issue: "CORE-4",
      tasks: [],
      task_workflow: {
        ...taskWorkflow("CORE-4"),
        children: [{ issue: "CORE-12", task_key: "parser", workflow: null }],
      },
    });
    cache.setQueryData(unrelated, {
      issue: "CORE-7",
      tasks: [],
      task_workflow: taskWorkflow("CORE-7"),
    });
    for (const issue of ["CORE-12", "CORE-7"]) {
      cache.setQueryData(issueResultsQuery(issue).queryKey, {
        issue,
        checks: [],
        verification_artifact_id: "",
      });
      cache.setQueryData(issueVerifiedCloseQuery(issue).queryKey, null);
    }
    const event: DispatchEvent = {
      actor: { id: "dispatch-check-states", kind: "system" },
      created_at: "2026-11-16T09:40:00Z",
      id: 13,
      issue_key: "CORE-12",
      notify: false,
      payload: {
        check: "build",
        check_artifact_id: null,
        check_version: null,
        checks: ["build"],
        ci_case: "",
        head: "a".repeat(40),
        issue: "CORE-12",
        pull_requests: [42],
        reason: "",
        repo: "acme/widgets",
        results: ["recorded-pass"],
        roles: ["tester"],
        serial: 2,
        state: "yes",
      },
      project: "CORE",
      seq: 5,
      type: "check.state_changed",
    };

    refreshQueries(cache, eventRefreshTargets(event));
    const refreshed = [child, parent, unrelated, results, otherResults, close, otherClose].filter(
      (key) => cache.getQueryState(key)?.isInvalidated
    );
    expect(refreshed).toEqual([child, parent, results, close]);
  } finally {
    cache.clear();
  }
});
