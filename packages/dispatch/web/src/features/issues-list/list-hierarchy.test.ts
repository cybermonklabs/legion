import { expect, jest, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryObserver } from "@tanstack/react-query";
import { act } from "@testing-library/react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { renderAddress } from "../../__tests__/render-address";
import { api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import { refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import { copyAddress } from "../../lib/page-address";
import { listAddressGrammar, useListAddress } from "./list-address";
import { defaultListAddress, issuesListQueryKey, type ListAddress } from "./list-declaration";
import { compareListIssues, listPosition } from "./list-order";
import { issueListPageQuery } from "./list-pages";
import { issuesListRefreshTargets } from "./list-refresh";
import { readListCapture } from "./list-test-capture";

const P = "ALPHA-900000";
const X = "ALPHA-900001";
const EVENT_KEY = "ALPHA-900002";
const FILTERS = [
  { roots: true },
  { parent: P },
  { ancestor: P },
] as const satisfies readonly Partial<ListAddress>[];

for (const filter of FILTERS) {
  const [name, value] = Object.entries(filter)[0]!;
  test(`${name}: the hierarchy address round-trips in canonical order and has its own page key`, () => {
    const address = listAddressGrammar.read(
      copyAddress(`${name}=${value}&label=ready&group=project`)
    );
    expect(address).toMatchObject(filter);
    expect(listAddressGrammar.write(copyAddress(), address).toString()).toBe(
      `label=ready&${name}=${value}&group=project`
    );
    expect(listAddressGrammar.read(listAddressGrammar.write(copyAddress(), address))).toEqual(
      address
    );
    expect(issuesListQueryKey(address, 1)).not.toEqual(
      issuesListQueryKey({ ...defaultListAddress, label: ["ready"], group: "project" }, 1)
    );
  });

  test(`${name}: setting the hierarchy clears both alternatives and back and forward restore them`, () => {
    const hook = renderAddress(useListAddress, ["/issues?ancestor=BRAVO-1&label=ready"]);
    try {
      for (const before of FILTERS) {
        act(() => hook.result.current.value[1](before));
        const previous = hook.result.current.location.search;
        act(() => hook.result.current.value[1](filter));
        const current = hook.result.current.value[0];
        expect(current).toMatchObject(filter);
        for (const alternative of ["roots", "parent", "ancestor"] as const) {
          if (alternative !== name) expect(current[alternative]).toBeUndefined();
        }
        const written = hook.result.current.location.search;
        expect(written).toBe(`?label=ready&${name}=${value}`);
        act(() => hook.result.current.back(-1));
        expect(hook.result.current.location.search).toBe(previous);
        act(() => hook.result.current.back(1));
        expect(hook.result.current.location.search).toBe(written);
      }
    } finally {
      hook.unmount();
    }
  });

  test(`${name}: each typed page request sends the hierarchy beside the other filters`, async () => {
    const capture = await readListCapture();
    const address = {
      ...defaultListAddress,
      ...filter,
      nolabel: ["L"],
      sort: "-updated" as const,
    };
    // The captured rows in this address's order, as the list checks a page's order.
    const rows = [...(capture.orders[0]!.answer.items ?? [])].sort((left, right) =>
      compareListIssues(left, right, address)
    );
    const answer: ListIssuesV2Page = { ...capture.orders[0]!.answer, items: rows };
    // The second page's answer starts with the first page's last row, and holds no other.
    const read = spyOn(api, "listIssuesV2").mockImplementation(async (sent) =>
      (sent as ListIssuesV2Query).after === undefined
        ? answer
        : { ...answer, items: rows.slice(-1), limit: 101 }
    );
    const client = new QueryClient();
    try {
      for (const place of [0, 1]) {
        await client.fetchQuery(issueListPageQuery(address, place));
        const sent = read.mock.calls.at(-1)![0] as ListIssuesV2Query;
        expect(sent).toMatchObject({
          ...filter,
          without_label: ["L"],
          sort: "-updated",
          limit: place === 0 ? 100 : 101,
        });
        expect(sent).not.toHaveProperty("offset");
        if (place === 0) expect(sent).not.toHaveProperty("after");
        else expect(sent.after).toBe(listPosition(rows.at(-2)!, address));
        for (const alternative of ["roots", "parent", "ancestor"]) {
          if (alternative !== name) expect(sent).not.toHaveProperty(alternative);
        }
      }
      expect(read).toHaveBeenCalledTimes(2);
    } finally {
      client.clear();
      read.mockRestore();
    }
  });
}

test("an address naming competing hierarchies is normalized to one, and roots=false narrows nothing", () => {
  const parsed = listAddressGrammar.read(copyAddress(`roots=true&parent=${P}&ancestor=${X}`));
  expect(listAddressGrammar.write(copyAddress(), parsed).toString()).toBe("roots=true");
  expect(listAddressGrammar.read(copyAddress("roots=false"))).toEqual(defaultListAddress);
});

/** Synthetic hierarchy transitions over captured page rows: no captured event or fixture on
 * disk is changed, and these rows claim refresh routing, not server ancestry correctness. */
async function hierarchyRig(
  filter: Partial<ListAddress>,
  loaded = false,
  sort: ListAddress["sort"] = "-updated"
) {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E16")!;
  const comment = capture.refresh.find((row) => row.id === "E31")!.event;
  if (comment.type !== "comment.created") throw new Error("E31 must be a comment");
  const address: ListAddress = { ...defaultListAddress, ...filter, sort };
  const client = new QueryClient();
  const pages = fixture.pages.slice(0, 2).map((page, place) => ({
    ...page,
    items: (page.items ?? []).map((row, index) => ({
      ...row,
      key: loaded && place === 1 && index === 10 ? EVENT_KEY : row.key,
      parent: filter.roots ? null : P,
      ancestors: filter.roots ? [] : [P],
    })),
  }));
  for (const [place, page] of pages.entries()) {
    client.setQueryData(issuesListQueryKey(address, place), page);
  }
  const event: DispatchEvent = {
    ...comment,
    issue_key: EVENT_KEY,
    project: "ALPHA",
    created_at: "2099-01-01T00:00:00Z",
    issue_list: { status: "todo", labels: [], assignee: null, resolved_priority: null },
  };
  const selected = (next: DispatchEvent) => {
    const targets = issuesListRefreshTargets(next, "bob");
    return client
      .getQueryCache()
      .findAll({ queryKey: ["issues-list"] })
      .filter((query) =>
        targets.some((target) => target.when?.(query.state.data, query, client) ?? true)
      )
      .map((query) => query.queryKey[2]);
  };
  return { address, client, event, pages, selected };
}

/** The hierarchy an event's `issue_list` envelope carries. */
type EventHierarchy = Pick<NonNullable<DispatchEvent["issue_list"]>, "ancestors" | "parent">;

/** A filter, with an event hierarchy inside it and one outside it. */
type HierarchyCase = readonly [string, Partial<ListAddress>, EventHierarchy, EventHierarchy];

const HIERARCHY_CASES: readonly HierarchyCase[] = [
  ["Roots only", { roots: true }, { parent: null }, { parent: P }],
  ["Direct children", { parent: P }, { parent: P }, { parent: X }],
  ["Whole subtree", { ancestor: P }, { ancestors: [X, P] }, { ancestors: [X] }],
];

for (const [name, filter, belongs, outside] of HIERARCHY_CASES) {
  test(`${name}: known event membership admits matching comments and spares unrelated comments`, async () => {
    const r = await hierarchyRig(filter);
    try {
      expect(
        r.selected({ ...r.event, issue_list: { ...r.event.issue_list!, ...belongs } })
      ).toEqual([0, 1]);
      expect(
        r.selected({ ...r.event, issue_list: { ...r.event.issue_list!, ...outside } })
      ).toEqual([]);
    } finally {
      r.client.clear();
    }
  });

  test(`${name}: unknown membership marks possible pages without reusing a loaded row's old hierarchy`, async () => {
    const r = await hierarchyRig(filter, true, "rank");
    try {
      expect(r.selected(r.event)).toEqual([1]);
      const narrowed = { ...r.address, label: ["required"] };
      for (const [place, page] of r.pages.entries()) {
        r.client.setQueryData(issuesListQueryKey(narrowed, place), { ...page, items: [] });
      }
      expect(r.selected(r.event)).toEqual([1]);
      const unloaded = { ...r.event, issue_key: X };
      expect(r.selected(unloaded)).toEqual([0, 1]);
    } finally {
      r.client.clear();
    }
  });

  test(`${name}: a parent change removes a loaded member and admits a newly matching issue`, async () => {
    const r = await hierarchyRig(filter, true, "rank");
    try {
      const capture = await readListCapture();
      const update = capture.refresh.find((row) => row.id === "E1")!.event;
      if (update.type !== "issue.updated") throw new Error("E1 must be an issue update");
      const event: DispatchEvent = {
        ...update,
        issue_key: EVENT_KEY,
        project: "ALPHA",
        payload: { ...update.payload, changed: ["parent"], rank: "000" },
        issue_list: { ...r.event.issue_list!, ...outside },
      };
      expect(r.selected(event)).toEqual([1]);
      expect(
        r.selected({
          ...event,
          issue_key: X,
          issue_list: { ...r.event.issue_list!, ...belongs },
        })
      ).toEqual([0, 1]);
    } finally {
      r.client.clear();
    }
  });
}

test("Whole subtree: moving an unloaded ancestor marks its loaded descendants even when its new chain excludes the root", async () => {
  const r = await hierarchyRig({ ancestor: P }, false, "rank");
  try {
    const second = r.pages[1]!;
    r.client.setQueryData(issuesListQueryKey(r.address, 1), {
      ...second,
      items: second.items.map((row) => ({ ...row, ancestors: [EVENT_KEY, P] })),
    });
    const capture = await readListCapture();
    const update = capture.refresh.find((row) => row.id === "E1")!.event;
    if (update.type !== "issue.updated") throw new Error("E1 must be an issue update");
    const event: DispatchEvent = {
      ...update,
      issue_key: EVENT_KEY,
      project: "ALPHA",
      payload: { ...update.payload, changed: ["parent"], parent: X, ancestors: [X] },
      issue_list: { ...r.event.issue_list!, parent: X, ancestors: [X] },
    };
    expect(r.selected(event)).toEqual([1]);
    expect(r.selected({ ...event, payload: { ...event.payload, changed: ["title"] } })).toEqual([]);
    r.client.setQueryData(issuesListQueryKey(r.address, 1), {
      ...second,
      items: second.items.map((row) => ({ ...row, ancestors: undefined })),
    });
    expect(r.selected(event)).toEqual([1]);
  } finally {
    r.client.clear();
  }
});

test("Whole subtree: a moved branch entering the root marks descendants even when its own place is beyond the loaded pages", async () => {
  const r = await hierarchyRig({ ancestor: P }, false, "rank");
  try {
    const capture = await readListCapture();
    const update = capture.refresh.find((row) => row.id === "E1")!.event;
    if (update.type !== "issue.updated") throw new Error("E1 must be an issue update");
    expect(
      r.selected({
        ...update,
        issue_key: EVENT_KEY,
        project: "ALPHA",
        payload: {
          ...update.payload,
          changed: ["parent"],
          parent: P,
          rank: "zzzz",
          ancestors: [P],
        },
        issue_list: { ...r.event.issue_list!, parent: P, ancestors: [P] },
      })
    ).toEqual([0, 1]);
  } finally {
    r.client.clear();
  }
});

test("Whole subtree: the named root itself cannot enter even when its event ancestry is unknown", async () => {
  const r = await hierarchyRig({ ancestor: P });
  try {
    expect(r.selected({ ...r.event, issue_key: P })).toEqual([]);
  } finally {
    r.client.clear();
  }
});

test("hierarchy refresh stays timer-free and coalesces hidden events into one read per owed page", async () => {
  const r = await hierarchyRig({ ancestor: P });
  jest.useFakeTimers();
  focusManager.setFocused(true);
  trackQueryFetches(r.client);
  const fetched: number[] = [];
  const subscriptions = r.pages.map((page, place) =>
    new QueryObserver(r.client, {
      queryKey: issuesListQueryKey(r.address, place),
      queryFn: async () => {
        fetched.push(place);
        return page;
      },
      staleTime: Infinity,
    }).subscribe(() => {})
  );
  try {
    await tick(300_000, 10_000);
    expect(fetched).toEqual([]);
    refreshQueries(
      r.client,
      issuesListRefreshTargets({
        ...r.event,
        issue_list: { ...r.event.issue_list!, ancestors: [] },
      })
    );
    await tick(1_100);
    expect(fetched).toEqual([]);
    focusManager.setFocused(false);
    const event = { ...r.event, issue_list: { ...r.event.issue_list!, ancestors: [P] } };
    refreshQueries(r.client, issuesListRefreshTargets(event));
    refreshQueries(r.client, issuesListRefreshTargets(event));
    await tick(5_000);
    expect(fetched).toEqual([]);
    focusManager.setFocused(true);
    await tick(1_100);
    expect(fetched.sort((a, b) => a - b)).toEqual([0, 1]);
  } finally {
    for (const unsubscribe of subscriptions) unsubscribe();
    r.client.clear();
    focusManager.setFocused(undefined);
    realClock();
  }
});
