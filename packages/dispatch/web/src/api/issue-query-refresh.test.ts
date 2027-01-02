import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { issueSummary } from "../__tests__/issue-picks";
import { eventRefreshTargets } from "./event-refresh";
import { documentIssueQuery } from "./issue-query";
import { dismissedThreadsQuery, myAnswersQuery } from "./queries";
import { refreshQueries } from "./query-refresh";

const labelQuery = documentIssueQuery({
  projects: [],
  labels: ["verified"],
  statuses: [],
  priorities: [],
});
const otherQuery = documentIssueQuery({
  projects: ["OTHER"],
  labels: [],
  statuses: [],
  priorities: [],
});
const generalIssueTable = ["issues", "project", "CORE"];
const eventsOnly = {
  actor: { id: "editor", kind: "user" as const },
  id: 1,
  issue_key: null,
  notify: false,
  seq: 1,
};

for (const event of [
  {
    ...eventsOnly,
    type: "project.access_changed",
    project: "CORE",
    payload: { change: "person_removed", project: "CORE" },
  },
  { ...eventsOnly, type: "access_group.changed", payload: { change: "updated", name: "crew" } },
] as unknown as DispatchEvent[]) {
  test(`${event.type} discards both cached and in-flight document query rows`, async () => {
    const client = new QueryClient();
    const stale = [{ ...issueSummary, title: "A former private answer" }];
    const held = Promise.withResolvers<typeof stale>();
    let requestSignal: AbortSignal | undefined;
    client.setQueryData(labelQuery.queryKey, stale);
    const general = [{ ...issueSummary, key: "CORE-2" }];
    client.setQueryData(generalIssueTable, general);
    const inFlight = client
      .fetchQuery({
        queryKey: labelQuery.queryKey,
        queryFn: ({ signal }) => {
          requestSignal = signal;
          return held.promise;
        },
      })
      .catch((error: unknown) => error);
    try {
      expect(client.getQueryData<typeof stale>(labelQuery.queryKey) ?? []).toEqual(stale);
      expect(requestSignal?.aborted).toBe(false);
      refreshQueries(client, eventRefreshTargets(event, "reader"));
      expect(client.getQueryData(labelQuery.queryKey)).toBeUndefined();
      expect(requestSignal?.aborted).toBe(true);
      held.resolve(stale);
      await inFlight;
      expect(client.getQueryData(labelQuery.queryKey)).toBeUndefined();
      expect(client.getQueryData<typeof general>(generalIssueTable) ?? []).toEqual(general);
    } finally {
      held.resolve(stale);
      client.clear();
    }
  });
}

for (const [changed, otherStale] of [
  ["title", false],
  ["labels", true],
  ["parent", true],
] as const) {
  test(`a change to ${changed} reaches every document query it can affect`, () => {
    const client = new QueryClient();
    const first = [issueSummary];
    client.setQueryData(labelQuery.queryKey, first);
    client.setQueryData(otherQuery.queryKey, [{ ...issueSummary, key: "OTHER-1" }]);
    const event = {
      ...eventsOnly,
      issue_key: "CORE-1",
      project: "CORE",
      payload: { key: "CORE-1", changed: [changed], ancestors: [] },
      type: "issue.updated",
    } as unknown as DispatchEvent;
    try {
      expect(client.getQueryState(labelQuery.queryKey)?.isInvalidated).toBe(false);
      expect(client.getQueryState(otherQuery.queryKey)?.isInvalidated).toBe(false);
      refreshQueries(client, eventRefreshTargets(event));
      expect(client.getQueryState(labelQuery.queryKey)?.isInvalidated).toBe(true);
      expect(client.getQueryState(otherQuery.queryKey)?.isInvalidated).toBe(otherStale);
      expect(client.getQueryData<typeof first>(labelQuery.queryKey) ?? []).toEqual(first);
    } finally {
      client.clear();
    }
  });
}

test("a change to labels refreshes both of Done's reads, under a label and not, whatever rows they hold, and a change to the title refreshes neither", () => {
  const done: QueryKey[] = [
    myAnswersQuery().queryKey,
    myAnswersQuery(["ops"]).queryKey,
    dismissedThreadsQuery().queryKey,
    dismissedThreadsQuery(["ops"]).queryKey,
  ];
  for (const [changed, stale] of [
    ["title", false],
    ["labels", true],
  ] as const) {
    const client = new QueryClient();
    for (const key of done) client.setQueryData(key, { pageParams: [], pages: [] });
    const event = {
      ...eventsOnly,
      issue_key: "CORE-1",
      project: "CORE",
      payload: { key: "CORE-1", changed: [changed], ancestors: [] },
      type: "issue.updated",
    } as unknown as DispatchEvent;
    try {
      refreshQueries(client, eventRefreshTargets(event));
      expect(
        done.map((key) => client.getQueryState(key)?.isInvalidated),
        `a change to ${changed}`
      ).toEqual(done.map(() => stale));
    } finally {
      client.clear();
    }
  }
});
