import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { ApiError } from "./client";
import { eventRefreshTargets } from "./event-refresh";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries, trackQueryFetches } from "./query-refresh";

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

async function advance(ms: number): Promise<void> {
  for (let elapsed = 0; elapsed < ms; elapsed += 10) {
    jest.advanceTimersByTime(Math.min(10, ms - elapsed));
    for (let index = 0; index < 20; index += 1) {
      await Promise.resolve();
    }
  }
}

function issueEvent(type: "issue.created" | "issue.updated", key: string): DispatchEvent {
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-11-03T00:00:00Z",
    id: 1,
    issue_key: key,
    notify: true,
    payload: { key },
    project: key.slice(0, key.lastIndexOf("-")),
    seq: 1,
    type,
  };
  return event as unknown as DispatchEvent;
}

test("a key whose summary answered 404 is not asked again on issue.updated, and is on issue.created", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  trackQueryFetches(queryClient);
  let fetches = 0;
  const observer = new QueryObserver(queryClient, {
    queryFn: () => {
      fetches += 1;
      return Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no issue" }));
    },
    queryKey: ["issue-summary", "CORE-404"],
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stop = observer.subscribe(() => {});

  try {
    await advance(10);
    expect(fetches).toBe(1);
    expect(observer.getCurrentResult().error).toBeInstanceOf(ApiError);

    refreshQueries(queryClient, eventRefreshTargets(issueEvent("issue.updated", "CORE-404")));
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    expect(fetches).toBe(1);

    refreshQueries(queryClient, eventRefreshTargets(issueEvent("issue.created", "CORE-404")));
    await advance(MIN_REFETCH_INTERVAL_MS + 100);
    expect(fetches).toBe(2);
  } finally {
    stop();
  }
});

const PLAN = ["issue-document", "CORE-1", "plan-md"];
const NOTES = ["issue-document", "CORE-1", "notes.md"];
const GONE = ["issue-document", "CORE-1", "gone-md"];
const ISSUE = ["issue-summary", "CORE-1"];

const LINKS = new Map<readonly string[], unknown>([
  [PLAN, { id: "document-plan" }],
  [NOTES, { id: "document-notes" }],
  [GONE, null],
  [ISSUE, { key: "CORE-1", title: "Core one" }],
  [["issue-document", "CORE-2", "plan-md"], { id: "document-other" }],
  [["issue-summary", "CORE-2"], { key: "CORE-2", title: "Core two" }],
]);

test.each([
  ["artifact.version", { artifact_id: "document-plan" }, [PLAN, GONE]],
  ["artifact.created", { artifact_id: "document-new" }, [PLAN, NOTES, GONE]],
  ["artifact.renamed", { artifact: { id: "document-plan" } }, [PLAN, NOTES, GONE]],
  ["artifact.removed", { artifact: { id: "document-plan" } }, [PLAN, NOTES, GONE]],
  ["artifact.restored", { artifact: { id: "document-gone" } }, [PLAN, NOTES, GONE]],
  ["document.retired", { artifact_id: "document-plan" }, [PLAN, NOTES, GONE]],
  ["issue.created", { key: "CORE-1" }, [PLAN, NOTES, GONE, ISSUE]],
  ["issue.updated", { changes: { title: ["Core one", "Core won"] }, key: "CORE-1" }, [ISSUE]],
] as const)("%s reads again the links it changes and no other", (type, payload, reached) => {
  const queryClient = new QueryClient();
  for (const [key, data] of LINKS) queryClient.setQueryData(key, data);

  refreshQueries(
    queryClient,
    eventRefreshTargets({ ...issueEvent("issue.updated", "CORE-1"), payload, type } as never)
  );

  const marked = [...LINKS.keys()].filter(
    (key) => queryClient.getQueryState(key)?.isInvalidated === true
  );
  expect(marked).toEqual([...reached]);
});
