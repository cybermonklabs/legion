import { expect, spyOn, test } from "bun:test";
import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";

import { api } from "../../api/client";
import {
  accessChangeReads,
  eventRefreshTargets,
  lostConnectionReads,
} from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import { fewAtOnce, priorityIssuesKey, priorityIssuesQuery } from "./priority-issues-read";

const issue = (key: string) => ({ key }) as IssueListItemV2;
const keys = (count: number, from = 1) =>
  Array.from({ length: count }, (_, at) => issue(`CORE-${from + at}`));

test("the list is one read of 200 in rank order, with the count of all", async () => {
  const get = spyOn(api, "get").mockResolvedValue({ items: keys(200), total: 250 } as never);
  try {
    const read = await new QueryClient().fetchQuery(priorityIssuesQuery());
    expect(get).toHaveBeenCalledTimes(1);
    expect(get.mock.calls[0]?.[2]).toMatchObject({ limit: 200, offset: 0, sort: "rank" });
    expect(read.issues).toHaveLength(200);
    expect(read.total).toBe(250);
  } finally {
    get.mockRestore();
  }
});

test("at most four reads run at once, and each one after them starts as one ends", async () => {
  const inTurn = fewAtOnce(4);
  let running = 0;
  let most = 0;
  let finished = 0;
  const ends: (() => void)[] = [];
  const started = Array.from({ length: 10 }, () =>
    inTurn(async () => {
      running += 1;
      most = Math.max(most, running);
      await new Promise<void>((end) => ends.push(end));
      running -= 1;
      finished += 1;
    })
  );
  for (let turn = 0; turn < 50 && finished < 10; turn += 1) {
    await new Promise((go) => setTimeout(go, 0));
    for (const end of ends.splice(0)) end();
  }
  await Promise.all(started);
  expect(most).toBe(4);
});

function issueEvent(
  type: "issue.created" | "issue.updated" | "issue.claimed",
  key: string,
  changed: string[],
  labels?: string[]
) {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2027-01-02T00:00:00Z",
    id: 1,
    issue_key: key,
    notify: true,
    payload: { ancestors: [], changed, key, project: "CORE", ...(labels ? { labels } : {}) },
    project: "CORE",
    seq: 1,
    type,
  } as never;
}

function invalidated(client: QueryClient, queryKey: readonly unknown[]): boolean {
  return client.getQueryState(queryKey)?.isInvalidated === true;
}

test("a rank change refetches a cut list once when the event names the label priority, and an uncut list not for an issue without it", async () => {
  const rankRefetches = async (listed: number, total: number, key: string, labels: string[]) => {
    const get = spyOn(api, "get").mockResolvedValue({ items: keys(listed), total } as never);
    const client = new QueryClient();
    const observer = new QueryObserver(client, priorityIssuesQuery());
    const stop = observer.subscribe(() => undefined);
    try {
      await waitFor(() => expect(observer.getCurrentResult().isSuccess).toBe(true));
      const before = get.mock.calls.length;
      refreshQueries(
        client,
        eventRefreshTargets(issueEvent("issue.updated", key, ["rank"], labels))
      );
      await new Promise((settle) => setTimeout(settle, 50));
      await waitFor(() => expect(observer.getCurrentResult().isFetching).toBe(false));
      return get.mock.calls.length - before;
    } finally {
      stop();
      client.clear();
      get.mockRestore();
    }
  };
  expect(await rankRefetches(200, 201, "CORE-201", ["priority"])).toBe(1);
  expect(await rankRefetches(200, 200, "CORE-900", ["bug"])).toBe(0);
  expect(await rankRefetches(200, 201, "CORE-900", ["bug"])).toBe(0);
  expect(await rankRefetches(200, 200, "CORE-7", ["priority"])).toBe(1);
});

test("another person's change of rank, of the label priority or of a claim reaches the open list; an access change or a gap in the event stream drops it", () => {
  const client = new QueryClient();
  const list = { issues: [issue("CORE-1")], total: 1 };
  const members = ["priority-issues", "members", ["CORE-7"]];
  const seed = () => {
    client.setQueryData(priorityIssuesKey, list);
    client.setQueryData(members, new Map([["CORE-7", issue("CORE-7")]]));
  };
  seed();
  refreshQueries(client, eventRefreshTargets(issueEvent("issue.updated", "CORE-9", ["rank"])));
  expect(invalidated(client, priorityIssuesKey)).toBe(false);
  refreshQueries(client, eventRefreshTargets(issueEvent("issue.updated", "CORE-1", ["rank"])));
  expect(invalidated(client, priorityIssuesKey)).toBe(true);
  client.clear();
  seed();
  const labelled = (key: string, labels: string[], type: "issue.created" | "issue.updated") => {
    client.clear();
    seed();
    refreshQueries(client, eventRefreshTargets(issueEvent(type, key, ["labels"], labels)));
    return invalidated(client, priorityIssuesKey);
  };
  expect(labelled("CORE-9", ["bug"], "issue.updated")).toBe(false);
  expect(labelled("CORE-9", ["bug", "priority"], "issue.updated")).toBe(true);
  expect(labelled("CORE-1", ["bug"], "issue.updated")).toBe(true);
  expect(labelled("CORE-9", ["bug"], "issue.created")).toBe(false);
  expect(labelled("CORE-9", ["priority"], "issue.created")).toBe(true);
  client.clear();
  seed();
  refreshQueries(client, eventRefreshTargets(issueEvent("issue.updated", "CORE-9", ["labels"])));
  expect(invalidated(client, priorityIssuesKey)).toBe(true);
  refreshQueries(client, eventRefreshTargets(issueEvent("issue.claimed", "CORE-7", [])));
  expect(invalidated(client, members)).toBe(true);
  for (const reads of [accessChangeReads, lostConnectionReads]) {
    seed();
    refreshQueries(client, reads);
    expect(client.getQueryData(priorityIssuesKey)).toBeUndefined();
    expect(client.getQueryData(members)).toBeUndefined();
  }
  client.clear();
});
