import { afterEach, expect, spyOn, test } from "bun:test";
import type { DispatchEvent, IssueSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import type { IssueFilters, IssuePageQuery } from "../../api/issue-pages";
import { issueListingQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { issuePageOf } from "./issue-page-fixture";
import {
  answeredWhole,
  type IssueListing,
  useIssueTableItems,
  useListingRead,
} from "./issues-table-data";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

test("only a listing of named open statuses is answered whole by its open read", () => {
  expect(
    answeredWhole({
      advances: "none",
      statuses: ["in_progress", "testing", "needs_review", "retro"],
    })
  ).toBe(true);
  expect(answeredWhole({ advances: "any", statuses: ["backlog", "icebox"], moved: true })).toBe(
    true
  );
  expect(answeredWhole({ advances: "any", statuses: ["done"] })).toBe(false);
  expect(answeredWhole({ advances: "any", statuses: ["backlog", "done"] })).toBe(false);
  expect(answeredWhole({ advances: "ship-it" })).toBe(false);
  expect(answeredWhole({ project: "CORE" })).toBe(false);
});

const row = (number: number, rank = number): IssueSummary => ({
  key: `CORE-${number}`,
  advances: [{ id: "ship-it", inherited: false }],
  advances_revision: 0,
  title: `Work ${number}`,
  status: "todo",
  priority: null,
  resolved_priority: null,
  priority_from: null,
  rank: String(rank).padStart(3, "0"),
  labels: [],
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  route: null,
  repo: null,
  resolved_repo: null,
  due_date: null,
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  last_seq: 1,
  open_asks: 0,
  progress: { tasks: null, children: null },
  primary_artifact_id: "spec",
  created_by: { kind: "user", id: "alice" },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
  closed_at: null,
});
const rows = Array.from({ length: 450 }, (_, index) => row(index + 1));
const keys = (issues: readonly IssueSummary[] | undefined) => issues?.map((issue) => issue.key);

type WholeRead = () => Promise<IssueSummary[]>;

const filters = { advances: ["ship-it"], open: true };
const firstPage = { ...filters, limit: 200, sort: "status" as const };

function answerReads(wholes: WholeRead[], firstRows = rows) {
  const unexpected: WholeRead = async () => {
    throw new Error("no more whole reads were expected");
  };
  const whole: IssueFilters[] = [];
  const first: IssuePageQuery[] = [];
  let latest: readonly IssueSummary[] = [];
  const readWhole = async (asked: IssueFilters) => {
    whole.push(asked);
    const answer = await (wholes.shift() ?? unexpected)();
    latest = answer;
    return [...answer];
  };
  const listing = spyOn(api, "listIssues").mockImplementation(readWhole);
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => {
    const { key, limit, sort, ...asked } = options;
    if (sort !== "created") {
      first.push(options);
      return issuePageOf(firstRows, options);
    }
    const items =
      key === undefined
        ? await readWhole(asked)
        : latest.filter((listed) => key.includes(listed.key));
    return { ...issuePageOf(items, options), items, next: null };
  });
  restores.push(() => {
    listing.mockRestore();
    pages.mockRestore();
  });
  return () => ({ first: [...first], whole: [...whole] });
}

const refused = () => Promise.reject(new Error("refused"));

function renderPages(
  client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  listing: IssueListing = { advances: "ship-it" }
) {
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const hook = renderHook(() => useListingRead(listing, true), { wrapper });
  restores.push(() => {
    hook.unmount();
    client.clear();
  });
  return { result: hook.result, client };
}

test("a paged read sends the first page and one whole read together, then swaps to the whole list", async () => {
  const whole = Promise.withResolvers<IssueSummary[]>();
  const asked = answerReads([() => whole.promise]);
  const { result } = renderPages();
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(keys(result.current.data)).toEqual(keys(rows.slice(0, 200)));
  expect(result.current.firstPageRows).toBe(200);
  expect(asked()).toEqual({ first: [firstPage], whole: [filters] });
  expect(result.current.allIn).toBe(false);
  expect(result.current.total).toBe(450);
  await act(async () => whole.resolve(rows));
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(keys(result.current.data)).toEqual(keys(rows));
  expect(result.current.total).toBe(450);
  expect(asked()).toEqual({ first: [firstPage], whole: [filters] });
});

test.each([
  {
    listing: {
      advances: "none",
      statuses: ["in_progress", "testing", "needs_review", "retro"],
    },
    advances: [],
    status: "in_progress",
  },
  {
    listing: {
      advances: "any",
      own: true,
      statuses: ["backlog", "icebox"],
      moved: true,
    },
    advances: [{ id: "ship-it", inherited: false }],
    status: "backlog",
  },
] satisfies {
  listing: IssueListing;
  advances: IssueSummary["advances"];
  status: IssueSummary["status"];
}[])(
  "a narrowed $listing.advances listing draws its first rows before its whole response",
  async ({ listing, advances, status }) => {
    const held = Promise.withResolvers<IssueSummary[]>();
    const matching = rows.map((row) => ({ ...row, advances, status }));
    const asked = answerReads([() => held.promise], matching);
    const { result } = renderPages(undefined, listing);
    await waitFor(() => expect(result.current.data?.length).toBe(200));
    expect(keys(result.current.data)).toEqual(keys(matching.slice(0, 200)));
    expect(result.current.allIn).toBe(false);
    expect(result.current.total).toBe(450);
    const query = {
      advances: [listing.advances],
      status: [...(listing.statuses ?? [])],
      ...("own" in listing && listing.own ? { own: true } : {}),
      ...("moved" in listing && listing.moved ? { moved: true } : {}),
      open: true,
    };
    expect(asked()).toEqual({
      first: [{ ...query, limit: 200, sort: "status" }],
      whole: [query],
    });
    await act(async () => held.resolve(matching));
    await waitFor(() => expect(result.current.allIn).toBe(true));
    expect(keys(result.current.data)).toEqual(keys(matching));
    expect(result.current.total).toBe(450);
  }
);

test("a whole read that fails is read no more often than the client retries it, says so over the first page, and Retry reads it again", async () => {
  const asked = answerReads([refused, async () => rows]);
  const { result } = renderPages();
  await waitFor(() => {
    expect(result.current.isError).toBe(true);
    expect(result.current.data?.length).toBe(200);
    expect(keys(result.current.data)).toEqual(keys(rows.slice(0, 200)));
  });
  expect(asked().whole).toEqual([filters]);
  expect(result.current.allIn).toBe(false);
  await act(async () => result.current.refetch());
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(result.current.isError).toBe(false);
  expect(asked().whole).toEqual([filters, filters]);
  expect(keys(result.current.data)).toEqual(keys(rows));
});

test("a refresh while the whole read is in flight reads it again after it lands, and never the first page once it is in", async () => {
  const first = Promise.withResolvers<IssueSummary[]>();
  const asked = answerReads([() => first.promise, async () => rows, async () => rows]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { result } = renderPages(client);
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(asked().whole).toEqual([filters]);
  const refreshed = client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] });
  expect(asked().whole).toEqual([filters]);
  expect(result.current.allIn).toBe(false);
  await act(async () => first.resolve(rows.slice(0, 449)));
  await act(async () => refreshed);
  await waitFor(() => expect(asked().whole).toEqual([filters, filters]));
  await waitFor(() => expect(result.current.data?.length).toBe(450));
  expect(keys(result.current.data)).toEqual(keys(rows));
  const firstPages = asked().first;
  await act(async () => client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] }));
  await waitFor(() => expect(asked().whole).toEqual([filters, filters, filters]));
  expect(asked().first).toEqual(firstPages);
});

test("several events while a whole read is out lead to one more whole read, and the previous complete rows stay until its answer is in", async () => {
  const before = Promise.withResolvers<void>();
  const after = Promise.withResolvers<void>();
  const changed = [row(451, 0), ...rows.filter(({ key }) => key !== "CORE-7")];
  const asked = answerReads([
    async () => {
      await before.promise;
      return rows;
    },
    async () => {
      await after.promise;
      return changed;
    },
  ]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  await onFakeClock(async () => {
    const { result } = renderPages(client);
    await onRealTurns(() => asked().whole.length === 1, "the whole read");
    for (let event = 0; event < 3; event += 1) {
      act(() => refreshQueries(client, [{ queryKey: ["issues", "advances"] }]));
      await tick(400);
    }
    expect(asked().whole).toEqual([filters]);
    expect(keys(result.current.data)).toEqual(keys(rows.slice(0, 200)));
    expect(result.current.allIn).toBe(false);

    await act(async () => before.resolve());
    await onRealTurns(() => result.current.allIn, "every row of the whole read");
    await tick(1_000);
    await onRealTurns(() => asked().whole.length === 2, "the next whole read");
    expect(asked().whole).toEqual([filters, filters]);
    expect(keys(result.current.data)).toEqual(keys(rows));
    expect(result.current.allIn).toBe(true);
    expect(result.current.total).toBe(450);

    await act(async () => after.resolve());
    await onRealTurns(
      () => result.current.data?.[0]?.key === "CORE-451",
      "the rows of the next whole read"
    );
    expect(keys(result.current.data)).toEqual(keys(changed));
    await tick(5_000);
    expect(asked().whole).toEqual([filters, filters]);
  });
});

function renderTable(client: QueryClient, wantsDone: boolean) {
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const hook = renderHook(
    (props: { wantsDone: boolean }) =>
      useIssueTableItems({ project: "CORE" }, { openRead: undefined, readsNames: false, ...props }),
    { initialProps: { wantsDone }, wrapper }
  );
  restores.push(() => {
    hook.unmount();
    client.clear();
  });
  return hook;
}

test("the open rows follow their events while the closed issues load, and are not read whole again", async () => {
  const open = [...rows];
  const every = Promise.withResolvers<IssueSummary[]>();
  const asked = answerReads([async () => open, () => every.promise]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  await onFakeClock(async () => {
    const { rerender, result } = renderTable(client, false);
    await onRealTurns(() => result.current.issues.allIn, "every open row");
    rerender({ wantsDone: true });
    await onRealTurns(() => asked().whole.length === 2, "the read of every issue");
    open[6] = { ...row(7), last_seq: 2, title: "Renamed" };
    const event = {
      actor: { id: "bob", kind: "user" },
      issue_key: "CORE-7",
      payload: { ancestors: [], changed: ["title"], key: "CORE-7" },
      project: "CORE",
      type: "issue.updated",
    } as unknown as DispatchEvent;
    act(() => refreshQueries(client, [], eventRefreshTargets(event, "alice")));
    await tick(1_000);
    await onRealTurns(() => result.current.issues.data?.[6]?.title === "Renamed", "the new title");
    expect(result.current.doneLoaded).toBe(false);
    expect(asked().whole).toEqual([{ open: true, project: ["CORE"] }, { project: ["CORE"] }]);
  });
});

test.each([
  { name: "while its closed issues load", takesDoneAway: false },
  { name: "when Done is taken away before its closed issues are in", takesDoneAway: true },
])(
  "a table that opens with Done chosen brings the open rows it holds from before up to date $name",
  async ({ takesDoneAway }) => {
    const open = [{ ...row(1), last_seq: 2, title: "Renamed" }, ...rows.slice(1)];
    const every = Promise.withResolvers<IssueSummary[]>();
    const asked = answerReads([() => every.promise, async () => open]);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    await onFakeClock(async () => {
      client.setQueryData(issueListingQuery({ project: "CORE" }, true).queryKey, rows, {
        updatedAt: Date.now() - 60_000,
      });
      const { rerender, result } = renderTable(client, true);
      if (takesDoneAway) rerender({ wantsDone: false });
      await tick(1_000);
      await onRealTurns(() => result.current.issues.data?.[0]?.title === "Renamed", "the title");
      expect(result.current.doneLoaded).toBe(false);
      expect(asked().whole).toEqual([{ project: ["CORE"] }, { open: true, project: ["CORE"] }]);
    });
  }
);
