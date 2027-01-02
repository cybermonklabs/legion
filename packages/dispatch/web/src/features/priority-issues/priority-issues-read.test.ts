import { expect, test } from "bun:test";
import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient } from "@tanstack/react-query";

import { accessChangeReads, eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import { fewAtOnce, type ListPage, priorityIssuesKey, readAllPages } from "./priority-issues-read";

const issue = (key: string) => ({ key }) as IssueListItemV2;
const keys = (count: number, from = 1) =>
  Array.from({ length: count }, (_, at) => issue(`CORE-${from + at}`));

test("a move between two page reads repeats the read, so no issue comes twice and none is lost", async () => {
  const before = keys(201);
  const after = [before[200] as IssueListItemV2, ...before.slice(0, 200)];
  let reads = 0;
  const read = await readAllPages(async (offset) => {
    reads += 1;
    const rows = reads <= 1 ? before : after;
    return { items: rows.slice(offset, offset + 200), total: rows.length };
  });
  expect(new Set(read.issues.map((row) => row.key)).size).toBe(201);
  expect(read.issues).toHaveLength(201);
  expect(read.issues[0]?.key).toBe("CORE-201");
  expect(reads).toBe(4);
});

test("a read that stops before the end says how many there are", async () => {
  const rows = keys(450);
  const read = await readAllPages(
    async (offset): Promise<ListPage> => ({ items: rows.slice(offset, offset + 200), total: 450 }),
    400
  );
  expect(read.issues).toHaveLength(400);
  expect(read.total).toBe(450);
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

function issueEvent(type: "issue.updated" | "issue.claimed", key: string, changed: string[]) {
  return {
    actor: { id: "bob", kind: "user" },
    created_at: "2027-01-02T00:00:00Z",
    id: 1,
    issue_key: key,
    notify: true,
    payload: { ancestors: [], changed, key, project: "CORE" },
    project: "CORE",
    seq: 1,
    type,
  } as never;
}

function invalidated(client: QueryClient, queryKey: readonly unknown[]): boolean {
  return client.getQueryState(queryKey)?.isInvalidated === true;
}

test("another person's change of rank, label or claim reaches the open list, and an access change drops it", () => {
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
  refreshQueries(client, eventRefreshTargets(issueEvent("issue.updated", "CORE-9", ["labels"])));
  expect(invalidated(client, priorityIssuesKey)).toBe(true);
  refreshQueries(client, eventRefreshTargets(issueEvent("issue.claimed", "CORE-7", [])));
  expect(invalidated(client, members)).toBe(true);
  refreshQueries(client, accessChangeReads);
  expect(client.getQueryData(priorityIssuesKey)).toBeUndefined();
  expect(client.getQueryData(members)).toBeUndefined();
  client.clear();
});
