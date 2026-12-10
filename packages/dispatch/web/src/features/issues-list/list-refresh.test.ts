import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { focusManager, hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { APP_QUERY_DEFAULTS } from "../../api/query-client";
import { refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import {
  defaultListAddress,
  ISSUE_LIST_PAGE_SIZE,
  issuesListQueryKey,
  issuesListRankQueryKey,
  type ListAddress,
} from "./list-declaration";
import { compareListIssues, type ListIssue, type ListPosition, listPosition } from "./list-order";
import { type ListPage, type ListWave, useIssueListPages, watchListWaves } from "./list-pages";
import { type DeliveryRankAnswer, useIssueListRanks } from "./list-rank";
import { issuesListRefreshTargets } from "./list-refresh";
import { type ListRefreshCapture, readListCapture } from "./list-test-capture";

afterEach(() => {
  jest.restoreAllMocks();
  focusManager.setFocused(undefined);
});

/** Each case's selected pages, by place in the chain: the capture's own `expectedOffsets` over
 *  its 100-row pages, page 0 first. */
const CASES = {
  E1: [1],
  E2: [1],
  E3: [0, 1, 2],
  E4: [1, 2],
  E5: [],
  E6: [],
  E7: [],
  E8: [0],
  E9: [1, 2],
  E10: [0, 1, 2],
  E11: [0, 1, 2],
  "E12-rank": [1],
  "E12-priority": [0, 1],
  "E13-claimed": [1],
  "E13-released": [1],
  E14: [],
  E15: [],
  E16: [0, 1, 2],
  E17: [0, 1, 2],
  E18: [],
  E19: [0, 1, 2],
  E20: [0, 1, 2],
  E21: [],
  E22: [0, 1, 2],
  E23: [0],
  E24: [],
  E25: [0, 1],
  E29: [0, 1, 2],
  E30: [],
  E31: [0, 1],
  E32: [],
  "E33-bob": [0, 1, 2],
  "E33-carol": [],
  "E34-0": [0, 1, 2],
  "E34-null": [],
  "E35-pinned": [0, 1, 2],
  "E35-unpinned": [],
  "E36-0": [0, 1, 2],
  "E36-2": [],
  E37: [1, 2],
  E38: [0, 1],
  "E39-matching": [0, 1, 2],
  "E39-nonmatching": [],
  "E40-L": [0, 1, 2],
  "E40-Z": [],
  E41: [0, 1, 2],
  "E12-filter": [1],
  "E12-group": [0, 1],
  "E17-message": [0, 1, 2],
  "E17-ask": [0, 1, 2],
  "updated-claim": [0, 1, 2],
  "filter-assignee-enter": [1, 2],
  "filter-assignee-exit": [1, 2],
  "filter-label-exit": [1, 2],
  "priority-payload-entry": [1],
  "priority-payload-exit": [1],
  "priority-null-excluded": [],
  "priority-payload-nonmatching-label": [],
  "priority-payload-bounded-group": [1],
  "priority-null-bounded-group": [2],
  "retained-no-envelope": [],
} as const;

/** The captured page at `place` as the list holds it under position paging: its own rows, the
 *  row it overlaps (the last row of the page before it), and offset 0. */
function heldPage(pages: readonly ListIssuesV2Page[], place: number): ListPage {
  return {
    ...pages[place]!,
    offset: 0,
    overlap: place === 0 ? null : (pages[place - 1]!.items?.at(-1) ?? null),
  };
}

function cachedCase(fixture: ListRefreshCapture) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const place of fixture.pages.keys()) {
    client.setQueryData(issuesListQueryKey(fixture.address, place), heldPage(fixture.pages, place));
  }
  client.setQueryData(
    ["user-state"],
    Object.fromEntries(
      fixture.pins.map((key) => [key, { pinned: true, last_read_seq: 0, dismissed: [], seq: 1 }])
    )
  );
  return client;
}

for (const [id, expectedPlaces] of Object.entries(CASES)) {
  test(`${id}: only the affected captured pages are selected, by place`, async () => {
    const capture = await readListCapture();
    const fixture = capture.refresh.find((row) => row.id === id);
    expect(fixture, `missing real refresh capture ${id}`).toBeDefined();
    if (fixture === undefined) throw new Error(`missing real refresh capture ${id}`);
    expect(
      fixture.expectedOffsets.map((offset) => offset / ISSUE_LIST_PAGE_SIZE),
      `${id}: capture must implement the declared state row`
    ).toEqual([...expectedPlaces]);
    const client = cachedCase(fixture);
    try {
      // E25 derives the older-server reading from a real issue update, never from an invented
      // event. The original captured envelope remains unchanged on disk.
      const event =
        id === "E25" && fixture.event.type === "issue.updated"
          ? { ...fixture.event, payload: { ...fixture.event.payload, changed: undefined } }
          : fixture.event;
      const targets = eventRefreshTargets(event, fixture.login).filter(
        (target) => target.queryKey[0] === "issues-list"
      );
      const selected = client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"] })
        .filter((query) =>
          targets.some(
            (target) => target.when === undefined || target.when(query.state.data, query, client)
          )
        )
        .map((query) => query.queryKey[2])
        .sort((a, b) => Number(a) - Number(b));
      expect<readonly unknown[]>(selected, fixture.command).toEqual(expectedPlaces);
      // The list's own refresh reaches its pages and no other feature's reads.
      const own = issuesListRefreshTargets(event, fixture.login);
      expect(own.filter((target) => target.queryKey[0] !== "issues-list")).toEqual([]);
      if (fixture.retained) {
        expect(event).toEqual(capture.retained.event);
        expect(Object.hasOwn(event, "issue_list")).toBe(false);
        expect(capture.retained.command).toContain("--capture-retained");
      } else if (event.issue_key !== null && event.type !== "user_state.updated") {
        expect(
          event.issue_list,
          `${id}: the real server's additive membership envelope`
        ).toBeDefined();
        expect(Object.hasOwn(event.issue_list!, "pinned")).toBe(false);
      }
      const missingEnvelopePriority =
        id.startsWith("E12") ||
        id.startsWith("priority-payload") ||
        id.startsWith("E36") ||
        id === "E37" ||
        id === "E38";
      if (missingEnvelopePriority) {
        expect(
          Object.hasOwn(event.issue_list!, "resolved_priority"),
          `${id}: the stored snapshot omits pending priority`
        ).toBe(false);
        expect(["issue.updated", "issue.created", "issue.closed"]).toContain(event.type);
        if (
          event.type === "issue.updated" ||
          event.type === "issue.created" ||
          event.type === "issue.closed"
        ) {
          expect(
            Object.hasOwn(event.payload, "resolved_priority"),
            `${id}: the full issue payload gives exact priority and placement`
          ).toBe(true);
        }
      } else if (id.startsWith("priority-null") || id === "E34-null") {
        expect(Object.hasOwn(event.issue_list!, "resolved_priority")).toBe(true);
        expect(event.issue_list!.resolved_priority).toBeNull();
      }
      if (fixture.sourceWrite !== undefined) {
        expect(id.startsWith("E39") || id.startsWith("E40") || id === "E41").toBe(true);
        const { parentBefore, childBefore, labelL, labelZ } = fixture.sourceWrite;
        expect(fixture.sourceWrite.method).toBe("POST");
        expect(fixture.sourceWrite.path).toBe(`/api/v1/issues/${parentBefore.key}/status-change`);
        expect(fixture.sourceWrite.input).toEqual({ status: "done", unlink_children: true });
        expect(parentBefore.priority).toBe(0);
        expect(parentBefore.resolved_priority).toBe(0);
        expect(parentBefore.parent).toBeNull();
        expect(childBefore.parent).toBe(parentBefore.key);
        expect(childBefore.priority).toBeNull();
        expect(childBefore.resolved_priority).toBe(0);
        expect(childBefore.labels).toContain(labelL);
        expect(childBefore.labels ?? []).not.toContain(labelZ);
        expect(labelL).not.toBe(labelZ);
        expect<DispatchEvent | undefined>(event).toEqual(
          fixture.sourceWrite.events.find((raw) => raw.id === event.id)
        );
        expect(Object.hasOwn(event.issue_list!, "resolved_priority")).toBe(false);
        if (id === "E41") {
          expect(event.type).toBe("child.removed");
          expect(event.issue_key).toBe(parentBefore.key);
          expect(event.payload).toEqual({ child_key: childBefore.key });
          expect(event.issue_list?.status).toBe(parentBefore.status);
          expect(event.issue_list?.labels).toEqual(parentBefore.labels ?? []);
          expect(event.issue_list?.assignee).toBe(parentBefore.assignee);
          expect(
            fixture.sourceWrite.events.some(
              (raw) =>
                raw.issue_key === parentBefore.key &&
                raw.id <= event.id &&
                (raw.type === "issue.created" ||
                  raw.type === "issue.updated" ||
                  raw.type === "issue.closed")
            )
          ).toBe(false);
          expect(
            fixture.pages
              .flatMap((page) => page.items ?? [])
              .some((row) => row.key === parentBefore.key)
          ).toBe(false);
          expect(fixture.after[0]?.items?.[0]?.key).toBe(parentBefore.key);
          // Closing the parent is a later status-change step; the removal snapshot still
          // holds its unchanged pre-close fields from the marked child-unlink transaction.
          const closed = fixture.sourceWrite.events.find(
            (raw) => raw.type === "issue.closed" && raw.issue_key === parentBefore.key
          );
          expect(closed).toBeDefined();
          if (closed?.type === "issue.closed") {
            expect(closed.id).toBeGreaterThan(event.id);
            expect(closed.payload.status).toBe("done");
            expect<number | null>(closed.payload.priority).toBe(parentBefore.priority);
            expect(closed.payload.parent).toBe(parentBefore.parent);
          }
        } else {
          expect(event.type).toBe("comment.created");
          expect(event.issue_key).toBe(childBefore.key);
          if (event.type === "comment.created") {
            expect(event.payload.body).toContain("Dispatch removed this issue from ");
            expect(Object.hasOwn(event.payload, "resolved_priority")).toBe(false);
          }
          const issueWrite = fixture.sourceWrite.events.find(
            (raw) => raw.type === "issue.updated" && raw.issue_key === childBefore.key
          );
          expect(issueWrite).toBeDefined();
          if (issueWrite?.type === "issue.updated") {
            expect(issueWrite.payload.parent).toBeNull();
            expect(issueWrite.payload.priority).toBeNull();
            expect(issueWrite.payload.resolved_priority).toBeNull();
            expect(Object.hasOwn(issueWrite.issue_list!, "resolved_priority")).toBe(false);
          }
        }
      } else if (
        !fixture.retained &&
        (event.type === "comment.created" ||
          event.type === "message.created" ||
          event.type === "ask.opened")
      ) {
        expect(
          Object.hasOwn(event.issue_list!, "resolved_priority"),
          `${id}: an ordinary post carries its stored priority, including a known null`
        ).toBe(true);
      }
      if (id === "E29" || id === "E30") {
        expect(event.type).toBe("comment.created");
        expect(event.issue_list?.status).toBe(id === "E29" ? "triage" : "todo");
      }
      if (id === "E31" || id === "E32" || id.startsWith("E40")) {
        const label = fixture.address.label[0]!;
        expect(event.issue_list?.labels.includes(label)).toBe(id === "E31" || id === "E40-L");
      }
      if (id.startsWith("E40")) {
        expect(fixture.address.priority).toEqual([]);
        expect(fixture.address.group).toBe("none");
        expect(fixture.address.sort).toBe("-updated");
        expect(fixture.address.label).toEqual([
          id === "E40-L" ? fixture.sourceWrite!.labelL : fixture.sourceWrite!.labelZ,
        ]);
        if (id === "E40-L") {
          expect(fixture.after[0]?.items?.[0]?.key).toBe(fixture.sourceWrite!.childBefore.key);
        }
      }
      if (id.startsWith("E33")) {
        expect(event.issue_list?.assignee).toBe(id === "E33-bob" ? fixture.login : "carol");
      }
      if (id === "E34-0") expect(event.issue_list?.resolved_priority).toBe(0);
      if (id.startsWith("E35")) {
        expect(fixture.pins.includes(event.issue_key!)).toBe(id === "E35-pinned");
      }
      if (id === "E37") {
        expect(event.notify).toBe(false);
        const held = fixture.pages[1]?.items?.find((row) => row.key === event.issue_key);
        expect(held?.resolved_priority).toBe(0);
        expect(
          fixture.after
            .flatMap((page) => page.items ?? [])
            .some((row) => row.key === event.issue_key)
        ).toBe(false);
      }
      if ((id === "E36-0" || id === "E36-2" || id === "E37") && event.type === "issue.updated") {
        expect(event.payload.resolved_priority).toBe(id === "E36-0" ? 0 : 2);
      }
      if (id === "E36-2") expect(selected).toEqual([]);
      if (id === "E38") {
        expect(fixture.address.priority).toEqual([]);
        if (event.type === "issue.updated") expect(event.payload.resolved_priority).toBe(0);
        expect(selected).toEqual([0, 1]);
        expect(fixture.pages[1]?.items?.some((row) => row.key === event.issue_key)).toBe(true);
        expect(fixture.after[0]?.items?.some((row) => row.key === event.issue_key)).toBe(true);
        expect(fixture.pages[2]?.items?.map((row) => row.key)).toEqual(
          fixture.after[2]?.items?.map((row) => row.key)
        );
      }
      if (id.startsWith("E12") && event.type === "issue.updated") {
        expect(event.notify).toBe(false);
        expect([...(event.payload.changed ?? [])].sort()).toEqual([
          "priority_from",
          "resolved_priority",
        ]);
      }
      if (event.type === "issue.claimed" || event.type === "issue.released") {
        expect(Object.hasOwn(event.payload, "changed")).toBe(false);
      }
      // Replacing only the selected pages must reconstruct BOTH loaded pages in v14 step 6,
      // including their boundaries. A first-page-only implementation fails this comparison.
      const reconstructed = fixture.pages.map((page, place) =>
        selected.includes(place)
          ? fixture.after.find((after) => after.offset === page.offset)!
          : page
      );
      expect(reconstructed.map((page) => (page.items ?? []).map((row) => row.key))).toEqual(
        fixture.after.map((page) => (page.items ?? []).map((row) => row.key))
      );
      expect(
        reconstructed.map((page) =>
          (page.items ?? []).map((row) => ({
            key: row.key,
            title: row.title,
            status: row.status,
            labels: row.labels,
            assignee: row.assignee,
            priority: row.resolved_priority,
            claim: row.claim,
          }))
        )
      ).toEqual(
        fixture.after.map((page) =>
          (page.items ?? []).map((row) => ({
            key: row.key,
            title: row.title,
            status: row.status,
            labels: row.labels,
            assignee: row.assignee,
            priority: row.resolved_priority,
            claim: row.claim,
          }))
        )
      );
      if (id === "E31") {
        expect(fixture.expectedOffsets).toEqual([0, 100]);
        expect<string | null | undefined>(fixture.after[0]?.items?.[0]?.key).toBe(event.issue_key);
        expect(fixture.pages[1]?.items?.map((row) => row.key)).not.toEqual(
          fixture.after[1]?.items?.map((row) => row.key)
        );
      }
    } finally {
      client.clear();
    }
  });
}

test("E19 under a project filter: a pin outside the filtered project reads no page, one inside it every page", async () => {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E19")!;
  expect(fixture.event.type).toBe("user_state.updated");
  const pinnedProject = fixture.event.project!;
  const other = fixture.pages[0]!.visible_projects!.find((project) => project !== pinnedProject);
  expect(other, "a visible project other than the pin's").toBeDefined();
  const selected = (project: string) => {
    const client = cachedCase({ ...fixture, address: { ...fixture.address, project: [project] } });
    try {
      const targets = issuesListRefreshTargets(fixture.event, fixture.login);
      return client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"] })
        .filter((query) =>
          targets.some(
            (target) => target.when === undefined || target.when(query.state.data, query, client)
          )
        )
        .map((query) => query.queryKey[2])
        .sort((a, b) => Number(a) - Number(b));
    } finally {
      client.clear();
    }
  };
  expect(selected(other!)).toEqual([]);
  expect(selected(pinnedProject)).toEqual([0, 1, 2]);
});

test("inactive cached views are marked stale, not fetched; a project access change reaches every cached page", async () => {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E22")!;
  const client = cachedCase(fixture);
  let reads = 0;
  try {
    for (const place of fixture.pages.keys())
      client.setQueryDefaults(issuesListQueryKey(fixture.address, place), {
        queryFn: async () => {
          reads += 1;
          return heldPage(fixture.pages, place);
        },
      });
    refreshQueries(client, issuesListRefreshTargets(fixture.event, fixture.login));
    expect(reads).toBe(0);
    expect(
      client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"] })
        .every((query) => query.state.isInvalidated)
    ).toBe(true);
  } finally {
    client.clear();
  }
});

test("an issue event's routing keeps its original page boundaries as selected reads answer", async () => {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E3")!;
  const client = cachedCase(fixture);
  try {
    const target = issuesListRefreshTargets(fixture.event, fixture.login)[0]!;
    for (const place of fixture.pages.keys()) {
      const query = client
        .getQueryCache()
        .find({ queryKey: issuesListQueryKey(fixture.address, place), exact: true })!;
      expect(target.when?.(query.state.data, query, client)).toBe(true);
      client.setQueryData(query.queryKey, heldPage(fixture.after, place));
    }
  } finally {
    client.clear();
  }
});

test("E22/E26: an in-flight page uses the visibility of its arriving answer", async () => {
  const capture = await readListCapture();
  const access = capture.refresh.find((row) => row.id === "E22")!;
  const title = capture.refresh.find((row) => row.id === "E1")!;
  // Reverse the real access snapshots to model a grant in this unit transition; no event or
  // stored API fixture is rewritten. An earlier page saw only A, while this answer sees B too.
  const client = cachedCase({ ...access, pages: access.after });
  try {
    const target = issuesListRefreshTargets(title.event, title.login)[0]!;
    const first = client.getQueryCache().find({
      queryKey: issuesListQueryKey(access.address, 0),
      exact: true,
    })!;
    expect(target.when?.(first.state.data, first, client)).toBe(false);
    const answer = heldPage(access.pages, 1);
    expect(answer.items?.some((row) => row.key === title.event.issue_key)).toBe(true);
    const key = issuesListQueryKey(access.address, 1);
    client.setQueryData(key, answer);
    const arrived = client.getQueryCache().find({ queryKey: key, exact: true })!;
    expect(target.when?.(answer, arrived, client)).toBe(true);
  } finally {
    client.clear();
  }
});

test("E39–E41 share one real unlink response without editing captured events", async () => {
  const capture = await readListCapture();
  const cases = capture.refresh.filter((fixture) => fixture.sourceWrite !== undefined);
  expect(cases.map((fixture) => fixture.id).sort()).toEqual([
    "E39-matching",
    "E39-nonmatching",
    "E40-L",
    "E40-Z",
    "E41",
  ]);
  const comments = cases.filter((fixture) => fixture.event.type === "comment.created");
  expect(comments).toHaveLength(4);
  for (const fixture of cases) {
    expect(fixture.sourceWrite).toEqual(cases[0]!.sourceWrite);
    expect(fixture.command).toContain(`POST ${fixture.sourceWrite!.path}`);
    expect(fixture.command).toContain('"unlink_children":true');
    expect(fixture.command).toContain("GET /api/v2/events?after=");
    expect(fixture.command).toContain(`P=${fixture.sourceWrite!.parentBefore.key}`);
    expect(fixture.command).toContain(`CHILD=${fixture.sourceWrite!.childBefore.key}`);
    expect<DispatchEvent | undefined>(fixture.event).toEqual(
      fixture.sourceWrite!.events.find((raw) => raw.id === fixture.event.id)
    );
  }
  for (const fixture of comments) expect(fixture.event).toEqual(comments[0]!.event);
});

// The refresh's properties, P1 to P4, over the whole of it: the list's
// own pages (`useIssueListPages`) and their rank reads (`useIssueListRanks`), the app's event
// targets (`eventRefreshTargets`), the app's query defaults (`APP_QUERY_DEFAULTS`, its retries
// among them) and the shared scheduler (`refreshQueries`), driven against an in-memory server of
// the list's order. P1 names the failed-read state too: while the list shows its error state,
// which offers Retry, it keeps the pages it held when the read failed, and a Retry or an event
// whose reads answer brings back pages equal to a fresh read. P4 ends with the list shown or in
// that state.

const PAGE = ISSUE_LIST_PAGE_SIZE;
/** The pages the model's list holds. */
const HELD_PAGES = 3;
/** P4's bound: once the last event has come and every held answer is delivered, the list's waves
 *  end within this many - the wave already out, one for each held page a failed wave finds stale,
 *  the wave that shows, and one for the checks that waited on answers out when the event came. */
const P4_WAVES = HELD_PAGES + 3;
/** The seeds of the model's pseudo-random sequences, each the same draws on every run. */
const MODEL_SEEDS = [11, 23, 37, 41, 59, 67] as const;
const MODEL_STEPS = 8;
const MODEL_ADDRESS: ListAddress = { ...defaultListAddress, status: ["todo"] };
const MODEL_LOGIN = "bob";

type ModelChange = "enter" | "enterByStatus" | "exit" | "moveInside" | "moveAcross" | "retitle";
const MODEL_CHANGES: readonly ModelChange[] = [
  "enter",
  "enterByStatus",
  "exit",
  "moveInside",
  "moveAcross",
  "retitle",
];

/** mulberry32: a seeded generator of draws in [0, 1). */
function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = state;
    mixed = Math.imul(mixed ^ (mixed >>> 15), mixed | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

/** A rank of one width, so that the text order of two ranks is their numeric order. */
function rankText(value: number): string {
  return String(value).padStart(12, "0");
}

/** One issue of the model's project `M`, created in the order of its number. */
function modelRow(number: number, rank: number, status: ListIssue["status"]): ListIssue {
  const created = `2026-09-10T00:00:00.${String(number).padStart(6, "0")}Z`;
  return {
    key: `M-${number}`,
    advances: [],
    advances_revision: 0,
    title: `Model issue ${number}`,
    status,
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: rankText(rank),
    labels: [],
    parent: null,
    blocked_by: [],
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
    created_at: created,
    updated_at: created,
    last_event_id: null,
    closed_at: null,
  };
}

/** The model: a server of `HELD_PAGES` pages of todo issues and 40 in the backlog, the list's own
 *  pages over it and their rank reads, every wave the list runs (`watchListWaves`), the reads the
 *  test holds, and the page and rank reads it fails. */
async function modelRig() {
  const capture = await readListCapture();
  const template = capture.refresh.find((row) => row.id === "E1")!.event;
  if (template.type !== "issue.updated") throw new Error("E1 must be a captured issue update");
  jest.useFakeTimers();
  focusManager.setFocused(true);
  // The page's own defaults, so that a read the list sent again on its own, a retry among them,
  // is counted.
  const client = new QueryClient({
    defaultOptions: { queries: { ...APP_QUERY_DEFAULTS, gcTime: Number.POSITIVE_INFINITY } },
  });
  trackQueryFetches(client);
  const held = HELD_PAGES * PAGE;
  const rows = new Map<string, ListIssue>();
  for (let number = 1; number <= held + 40; number += 1) {
    rows.set(`M-${number}`, modelRow(number, number * 1_000, number <= held ? "todo" : "backlog"));
  }
  let numbers = held + 40;
  let clock = 0;
  let events = 0;
  const members = () =>
    [...rows.values()]
      .filter((row) => row.status === "todo")
      .sort((left, right) => compareListIssues(left, right, MODEL_ADDRESS));
  /** `GET /api/v2/issues` over the model: the rows after `after`, at most `limit`, offset 0. */
  const answer = (query: ListIssuesV2Query): ListIssuesV2Page => {
    const ordered = members();
    let from = 0;
    if (query.after !== undefined) {
      const [rank, created, key] = query.after.split(",") as [string, string, string];
      const position: ListPosition = {
        key,
        rank,
        created_at: created,
        last_event_id: null,
        status: "todo",
        resolved_priority: null,
      };
      from = ordered.findIndex((row) => compareListIssues(row, position, MODEL_ADDRESS) > 0);
      if (from === -1) from = ordered.length;
    }
    const limit = query.limit ?? PAGE;
    return {
      items: ordered.slice(from, from + limit),
      limit,
      offset: 0,
      total: ordered.length,
      visible_projects: ["M"],
    };
  };
  // A held read composes its answer when it is sent, or, `late`, when the test delivers it. A
  // failed read answers a 500 before it is held.
  const holds: (() => void)[] = [];
  let holding = 0;
  let late = false;
  let failing = 0;
  spyOn(api, "listIssuesV2").mockImplementation(async (sent) => {
    const query = sent as ListIssuesV2Query;
    if (failing > 0) {
      failing -= 1;
      throw new ApiError(500, { error: "the model's page read failed" });
    }
    if (holding === 0) return answer(query);
    holding -= 1;
    const delivered = Promise.withResolvers<ListIssuesV2Page>();
    const early = late ? undefined : answer(query);
    holds.push(() => delivered.resolve(early ?? answer(query)));
    return delivered.promise;
  });
  // Every rank read, in the order sent, by the page keys it names. Each answer is the rows' own
  // ranks, none inherited.
  const rankReads: { readonly issues: readonly string[] }[] = [];
  let rankFailing = false;
  spyOn(api, "readDeliveryRank").mockImplementation(async (issues): Promise<DeliveryRankAnswer> => {
    rankReads.push({ issues: [...issues] });
    if (rankFailing) throw new ApiError(500, { error: "the model's rank read failed" });
    return {
      order: issues.map((issue) => ({
        issue,
        inherits: false,
        rank_chain: [],
        rank_inputs: [],
        done_boundary: [],
      })),
      stack_lending: [],
      read_at: "2026-09-10T00:00:00Z",
    };
  });
  const waves: ListWave[] = [];
  const unwatch = watchListWaves(client, (wave) => waves.push(wave));
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const hook = renderHook(
    () => {
      const pages = useIssueListPages(MODEL_ADDRESS);
      const ranks = useIssueListRanks(pages.pages);
      // Each drawn row reads its rank read's failure (`RankMark`), and TanStack renders a
      // query's reader again only when a field one of its renders read changes. A failed rank
      // read leaves its data empty, so without this read `ranks` would keep the read as sent.
      for (const { read } of ranks.values()) void read.isError;
      return { ...pages, ranks };
    },
    { wrapper }
  );
  /** The pages the list holds now, page 0 first. */
  const heldData = () =>
    Array.from({ length: HELD_PAGES }, (_, place) =>
      client.getQueryData<ListPage>(issuesListQueryKey(MODEL_ADDRESS, place))
    );
  /** The keys of the pages the list holds now, page 0 first: each page's own rows. */
  const heldKeys = () => heldData().map((page) => (page?.items ?? []).map((row) => row.key));
  // The pages the list held when a read failed, while its error state shows (P1), and the places
  // a failed wave left marked, which the next wave reads beside the event's own (P3).
  let failedHeld: (ListPage | undefined)[] | undefined;
  let owed = new Set<number>();

  /** P2: the list shown holds no key twice, and each row sorts after the row before it. */
  const expectShownInOrder = () => {
    const shown = hook.result.current.items;
    expect(new Set(shown.map((row) => row.key)).size, "P2: a key shown twice").toBe(shown.length);
    const inverted = shown.findIndex(
      (row, at) => at > 0 && compareListIssues(shown[at - 1]!, row, MODEL_ADDRESS) >= 0
    );
    expect(inverted, "P2: a row shown before one it sorts after").toBe(-1);
  };
  /** Moves the clock on a second at a time until no wave has run and no read is out for two
   *  seconds, checking P2 after each. */
  const settle = async () => {
    let calm = 0;
    for (let turn = 0; turn < 40 && calm < 2; turn += 1) {
      const before = waves.length;
      await tick(1_100);
      expectShownInOrder();
      calm = waves.length === before && client.isFetching() === 0 ? calm + 1 : 0;
    }
    expect(calm, "the list's waves end").toBe(2);
  };
  /** P1: the held pages equal a fresh read of the same pages: their rows and overlap rows. */
  const expectFresh = () => {
    let before: ListIssue[] = [];
    for (let place = 0; place < HELD_PAGES; place += 1) {
      const next = before.at(-2);
      const fresh = answer({
        limit: place === 0 ? PAGE : PAGE + 1,
        ...(place > 0 && next !== undefined ? { after: listPosition(next, MODEL_ADDRESS) } : {}),
      });
      const items = fresh.items ?? [];
      const own = place === 0 ? items : items.slice(1);
      const page = client.getQueryData<ListPage>(issuesListQueryKey(MODEL_ADDRESS, place));
      expect(page?.items, `P1: page ${place}'s rows`).toEqual(own);
      expect(page?.overlap ?? null, `P1: page ${place}'s overlap row`).toEqual(
        place === 0 ? null : (items[0] ?? null)
      );
      before = [...before, ...own];
    }
  };
  /** P4's end, and P1 in either state it ends in: once the waves end, the list is shown, and its
   *  held pages equal a fresh read, or it shows its error state, whose Retry the table draws, and
   *  keeps the pages it held when the read failed. */
  const expectEnded = () => {
    const { state } = hook.result.current;
    expect(["ready", "error"], "P4: the list ends shown or in its error state").toContain(state);
    if (state === "error") {
      expect(heldData(), "P1: the failed-read state keeps the list's last pages").toEqual<
        typeof failedHeld
      >(failedHeld);
      return;
    }
    failedHeld = undefined;
    owed = new Set();
    expectFresh();
  };
  /** The pages the refresh table selects for `event` now: the pages an event can change. */
  const marks = (event: DispatchEvent): ReadonlySet<number> => {
    const places = new Set<number>();
    for (const target of issuesListRefreshTargets(event, MODEL_LOGIN)) {
      for (const query of client.getQueryCache().findAll({ queryKey: target.queryKey })) {
        if (target.when === undefined || target.when(query.state.data, query, client)) {
          places.add(query.queryKey[2] as number);
        }
      }
    }
    return places;
  };
  const deliver = (event: DispatchEvent) => {
    act(() => refreshQueries(client, eventRefreshTargets(event, MODEL_LOGIN)));
  };
  /** Delivers `event` with no read held and the server quiet, and checks P3 on its reads: each
   *  wave shows what it read, no page is read twice, and only pages the event can change are
   *  read. Answers the pages read. */
  const immediately = async (event: DispatchEvent): Promise<number[]> => {
    const marked = marks(event);
    const since = waves.length;
    deliver(event);
    await settle();
    const window = waves.slice(since);
    expect(
      window.map(({ ended }) => ended),
      "a wave over a quiet server shows what it read"
    ).toEqual(window.map(() => "shown"));
    const reads = window.flatMap((wave) => wave.read);
    expect(new Set(reads).size, "P3: a page read twice for one event").toBe(reads.length);
    expect(
      reads.filter((place) => !marked.has(place) && !owed.has(place)),
      "P3: a read of a page the event cannot change, nor one a failed read left marked"
    ).toEqual([]);
    return reads;
  };
  /** Delivers `event` with no read held and the server quiet, and fails the first page read it
   *  starts. That read ends its wave with nothing shown, every read waiting on the failed page
   *  ends with it, and no read follows on its own: no retry, and no wave reading a marked page
   *  again (P3). The list keeps its pages under its error state (P1). */
  const failedRead = async (event: DispatchEvent) => {
    const marked = marks(event);
    const before = heldData();
    const since = waves.length;
    failing = 1;
    deliver(event);
    await settle();
    const sent = failing === 0;
    failing = 0;
    const window = waves.slice(since);
    const reads = window.flatMap((wave) => wave.read);
    expect(reads.length, "P3: a failed read is the step's one read").toBe(sent ? 1 : 0);
    if (!sent) return;
    expect(
      window.map(({ ended }) => ended),
      "the wave whose read failed shows nothing"
    ).toEqual(["failed"]);
    expect(
      reads.filter((place) => !marked.has(place) && !owed.has(place)),
      "P3: a read of a page the event cannot change, nor one a failed read left marked"
    ).toEqual([]);
    expect(hook.result.current.state, "P1: a failed read shows the error state").toBe("error");
    failedHeld ??= before;
    for (const place of reads) owed.add(place);
    for (let place = 0; place < HELD_PAGES; place += 1) {
      const query = issuesListQueryKey(MODEL_ADDRESS, place);
      if (client.getQueryState(query)?.status === "error") owed.add(place);
    }
  };
  /** Delivers `event` with no read held and the server quiet, and fails every rank read it
   *  starts: each is one request, never asked again on its own, and leaves its read failed, which
   *  its rows draw with Retry. The page reads hold P3 (`immediately`). */
  const failedRanks = async (event: DispatchEvent) => {
    const since = rankReads.length;
    rankFailing = true;
    try {
      await immediately(event);
    } finally {
      rankFailing = false;
    }
    const sent = rankReads.slice(since).map(({ issues }) => issues);
    expect(
      new Set(sent.map((issues) => JSON.stringify(issues))).size,
      "a failed rank read is one request"
    ).toBe(sent.length);
    for (const issues of sent) {
      expect(client.getQueryState(issuesListRankQueryKey(issues))?.status).toBe("error");
    }
  };
  /** Presses the list's Retry, then the Retry of each held page whose rank read failed, with no
   *  read held and the server quiet. The page Retry resumes the marked wave: it reads each page
   *  at most once, in chain order, and each page whose keys it changed reads its rank once,
   *  unless the cache holds an answer for those keys. A rank Retry is one rank request. */
  const retry = async () => {
    const keysBefore = heldKeys();
    const answered = new Set(
      client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list-rank"] })
        .filter((query) => query.state.status === "success")
        .map((query) => query.queryHash)
    );
    const sinceWaves = waves.length;
    const sinceRanks = rankReads.length;
    act(() => void hook.result.current.refetch());
    await settle();
    const reads = waves.slice(sinceWaves).flatMap((wave) => wave.read);
    expect(reads, "a page Retry reads each page at most once, in chain order").toEqual(
      [...new Set(reads)].sort((left, right) => left - right)
    );
    const needed = heldKeys().filter(
      (keys, place) =>
        keys.length > 0 &&
        JSON.stringify(keys) !== JSON.stringify(keysBefore[place]) &&
        !answered.has(hashKey(issuesListRankQueryKey(keys)))
    );
    expect(
      rankReads
        .slice(sinceRanks)
        .map(({ issues }) => JSON.stringify(issues))
        .sort(),
      "a page Retry reads the rank its pages need, once"
    ).toEqual(needed.map((keys) => JSON.stringify(keys)).sort());
    const notRead = heldKeys().filter(
      (keys) =>
        keys.length > 0 && client.getQueryState(issuesListRankQueryKey(keys))?.status === "error"
    );
    const sinceRankRetry = rankReads.length;
    act(() => {
      for (const keys of notRead) {
        void hook.result.current.ranks.get(keys[0]!)?.read.refetch({ cancelRefetch: false });
      }
    });
    await settle();
    expect(
      rankReads
        .slice(sinceRankRetry)
        .map(({ issues }) => JSON.stringify(issues))
        .sort(),
      "each rank Retry is one rank request"
    ).toEqual(notRead.map((keys) => JSON.stringify(keys)).sort());
  };
  const stamp = () => {
    clock += 1;
    return `2026-09-11T00:00:00.${String(clock).padStart(6, "0")}Z`;
  };
  /** The server's write of `row`, and the event Dispatch sends for it. */
  const write = (
    type: "issue.created" | "issue.updated",
    row: ListIssue,
    changed?: readonly string[]
  ): DispatchEvent => {
    rows.set(row.key, row);
    events += 1;
    return {
      ...template,
      id: events,
      seq: events,
      type,
      issue_key: row.key,
      project: "M",
      notify: true,
      created_at: row.updated_at,
      payload: {
        ...template.payload,
        key: row.key,
        number: Number(row.key.slice(2)),
        project: "M",
        title: row.title,
        status: row.status,
        rank: row.rank,
        labels: row.labels ?? [],
        assignee: row.assignee,
        priority: row.priority,
        resolved_priority: row.resolved_priority,
        priority_from: row.priority_from,
        parent: row.parent,
        ancestors: [],
        claim: row.claim,
        created_at: row.created_at,
        updated_at: row.updated_at,
        closed_at: row.closed_at,
        changed: changed === undefined ? undefined : [...changed],
      },
      issue_list: {
        status: row.status,
        labels: row.labels ?? [],
        assignee: row.assignee,
        resolved_priority: row.resolved_priority,
        parent: row.parent,
        ancestors: [],
      },
    } as DispatchEvent;
  };
  const changed = (row: ListIssue, fields: Partial<ListIssue>): ListIssue => ({
    ...row,
    ...fields,
    updated_at: stamp(),
    last_seq: row.last_seq + 1,
  });
  /** The rank that places a row at `index` of `others`, the list without that row. */
  const rankAt = (others: readonly ListIssue[], index: number) => {
    const before = index > 0 ? Number(others[index - 1]!.rank) : 0;
    const after = index < others.length ? Number(others[index]!.rank) : before + 2_000;
    return rankText(Math.floor((before + after) / 2));
  };
  const nextNumber = () => {
    numbers += 1;
    return numbers;
  };
  const pick = (draw: () => number, count: number) => Math.floor(draw() * count);
  /** One write of `kind` the seeded draws choose, and its event. */
  const change = (kind: ModelChange, draw: () => number): DispatchEvent => {
    const list = members();
    const reach = Math.min(list.length, held);
    switch (kind) {
      case "enter": {
        const row = modelRow(nextNumber(), 0, "todo");
        return write("issue.created", { ...row, rank: rankAt(list, pick(draw, list.length + 1)) });
      }
      case "enterByStatus": {
        const waiting = [...rows.values()].filter((row) => row.status === "backlog");
        if (waiting.length === 0) return change("enter", draw);
        const row = waiting[pick(draw, waiting.length)]!;
        return write("issue.updated", changed(row, { status: "todo" }), ["status"]);
      }
      case "exit": {
        const row = list[pick(draw, reach)]!;
        return write("issue.updated", changed(row, { status: "done" }), ["status"]);
      }
      case "moveInside":
      case "moveAcross": {
        const from = pick(draw, reach);
        const page = Math.floor(from / PAGE);
        const others = list.filter((_row, at) => at !== from);
        const target =
          kind === "moveInside" ? page : (page + 1 + pick(draw, HELD_PAGES - 1)) % HELD_PAGES;
        const low = target * PAGE;
        const to = low + pick(draw, Math.max(1, Math.min(others.length, low + PAGE) - low));
        return write("issue.updated", changed(list[from]!, { rank: rankAt(others, to) }), ["rank"]);
      }
      case "retitle": {
        const row = list[pick(draw, reach)]!;
        return write("issue.updated", changed(row, { title: `${row.title}'` }), ["title"]);
      }
    }
  };
  const hold = (count: number, composedLate: boolean) => {
    holding = count;
    late = composedLate;
  };
  /** Delivers every held answer, oldest first, checking P2 after each. */
  const releaseAll = async () => {
    holding = 0;
    while (holds.length > 0) {
      holds.shift()!();
      await tick(0);
      expectShownInOrder();
    }
  };
  const finish = () => {
    unwatch();
    act(cleanup);
    client.clear();
    realClock();
  };
  try {
    await tick(0);
    for (let place = 1; place < HELD_PAGES; place += 1) {
      await settle();
      act(() => hook.result.current.loadNext());
    }
    await settle();
    expect(hook.result.current.pages).toHaveLength(HELD_PAGES);
    expectFresh();
  } catch (error) {
    finish();
    throw error;
  }
  return {
    change,
    changed,
    deliver,
    expectEnded,
    expectFresh,
    expectShownInOrder,
    failedRanks,
    failedRead,
    finish,
    hold,
    holdsOut: () => holds.length,
    hook,
    immediately,
    members,
    nextNumber,
    rankAt,
    releaseAll,
    retry,
    settle,
    waves,
    write,
  };
}

for (const seed of MODEL_SEEDS) {
  test(`P1-P4 hold over seed ${seed}'s entries, exits, moves and new titles, answered before and after their events, failed page and rank reads, and Retry`, async () => {
    const rig = await modelRig();
    try {
      const draw = seeded(seed);
      const kind = () => MODEL_CHANGES[Math.floor(draw() * MODEL_CHANGES.length)]!;
      for (let step = 0; step < MODEL_STEPS; step += 1) {
        const choice = draw();
        if (choice < 0.3) {
          // One write with nothing held: P3 on its reads.
          await rig.immediately(rig.change(kind(), draw));
        } else if (choice < 0.6) {
          // A write whose reads the test holds, then a second write while they are out, its
          // event delivered before or after the held answers, each composed before the second
          // write or after it.
          const first = rig.change(kind(), draw);
          rig.hold(1 + Math.floor(draw() * 2), draw() < 0.5);
          rig.deliver(first);
          await tick(0);
          rig.expectShownInOrder();
          const second = rig.change(kind(), draw);
          let since: number;
          if (draw() < 0.5) {
            since = rig.waves.length;
            rig.deliver(second);
            await tick(0);
            rig.expectShownInOrder();
            await rig.releaseAll();
          } else {
            await rig.releaseAll();
            since = rig.waves.length;
            rig.deliver(second);
          }
          await rig.settle();
          expect(
            rig.waves.length - since,
            `P4: waves after seed ${seed}'s last event of step ${step}`
          ).toBeLessThanOrEqual(P4_WAVES);
        } else if (choice < 0.75) {
          // A write whose first page read fails: no read follows on its own, and the list keeps
          // its pages under its error state.
          await rig.failedRead(rig.change(kind(), draw));
        } else if (choice < 0.9) {
          // A write whose rank reads fail: each is one request, and its rows offer Retry.
          await rig.failedRanks(rig.change(kind(), draw));
        } else {
          // The reader presses the list's Retry, then each failed rank read's.
          await rig.retry();
        }
        rig.expectEnded();
      }
      // Include a failed rank read and its successful Retry even when the seeded choices above
      // picked no rank-changing write. The new key makes the first page's rank uncached.
      await rig.retry();
      rig.expectEnded();
      const entered = {
        ...modelRow(rig.nextNumber(), 0, "todo"),
        rank: rig.rankAt(rig.members(), 0),
      };
      await rig.failedRanks(rig.write("issue.created", entered));
      expect(rig.hook.result.current.ranks.get(entered.key)?.read.isError).toBe(true);
      rig.expectEnded();
      await rig.retry();
      expect(rig.hook.result.current.ranks.get(entered.key)?.read.isSuccess).toBe(true);
      rig.expectEnded();
      // Each sequence ends with a new title on a held row whose page read fails, and the reader's
      // Retry, which brings the list back: shown, and fresh.
      const list = rig.members();
      const last = list[Math.floor(draw() * Math.min(list.length, HELD_PAGES * PAGE))]!;
      await rig.failedRead(
        rig.write("issue.updated", rig.changed(last, { title: `${last.title}'` }), ["title"])
      );
      rig.expectEnded();
      expect(rig.hook.result.current.state, `seed ${seed}'s list after its failed read`).toBe(
        "error"
      );
      await rig.retry();
      expect(rig.hook.result.current.state, `seed ${seed}'s list after its Retry`).toBe("ready");
      rig.expectEnded();
    } finally {
      rig.finish();
    }
  });
}

test("an issue entering before the first row of three held pages reads each of them once", async () => {
  const rig = await modelRig();
  try {
    const row = { ...modelRow(rig.nextNumber(), 0, "todo"), rank: rig.rankAt(rig.members(), 0) };
    const reads = await rig.immediately(rig.write("issue.created", row));
    expect([...reads].sort((a, b) => a - b)).toEqual([0, 1, 2]);
    rig.expectFresh();
    expect(rig.hook.result.current.items[0]?.key).toBe(row.key);
  } finally {
    rig.finish();
  }
});

test("c moving before b across the pages [a,b] [c,d] reads those two pages once each", async () => {
  const rig = await modelRig();
  try {
    const list = rig.members();
    const [a, b, c, d] = [list[PAGE - 2]!, list[PAGE - 1]!, list[PAGE]!, list[PAGE + 1]!];
    const others = list.filter((row) => row.key !== c.key);
    const reads = await rig.immediately(
      rig.write("issue.updated", rig.changed(c, { rank: rig.rankAt(others, PAGE - 1) }), ["rank"])
    );
    expect([...reads].sort((x, y) => x - y)).toEqual([0, 1]);
    rig.expectFresh();
    const shown = rig.hook.result.current.items.map((row) => row.key);
    expect(shown.slice(PAGE - 2, PAGE + 2)).toEqual([a.key, c.key, b.key, d.key]);
    expect(rig.hook.result.current.pages[1]?.overlap?.key).toBe(c.key);
  } finally {
    rig.finish();
  }
});

/** The two moves of page 0's boundary rows while a read of page 1 is out: the row each moves,
 *  and the place among the other rows it moves to. */
const BOUNDARY_MOVES = [
  ["the last row of page 0 moves inside page 0", PAGE - 1, 10],
  ["the next-to-last row of page 0 moves past its last row", PAGE - 2, PAGE - 1],
] as const;

for (const [name, moved, to] of BOUNDARY_MOVES) {
  for (const answered of ["before", "after"] as const) {
    for (const composed of ["before", "after"] as const) {
      test(`a held read of page 1 while ${name}: answered ${answered} the move's event, composed ${composed} the move`, async () => {
        const rig = await modelRig();
        try {
          const list = rig.members();
          // A new title on page 1 reads page 1 alone, and the test holds that read.
          const retitled = list[PAGE + 50]!;
          rig.hold(1, composed === "after");
          rig.deliver(
            rig.write("issue.updated", rig.changed(retitled, { title: "page 1's new title" }), [
              "title",
            ])
          );
          await tick(0);
          expect(rig.holdsOut(), "page 1's read is out").toBe(1);
          const row = list[moved]!;
          const others = list.filter((other) => other.key !== row.key);
          const move = rig.write(
            "issue.updated",
            rig.changed(row, { rank: rig.rankAt(others, to) }),
            ["rank"]
          );
          let since: number;
          if (answered === "before") {
            await rig.releaseAll();
            since = rig.waves.length;
            rig.deliver(move);
          } else {
            since = rig.waves.length;
            rig.deliver(move);
            await tick(0);
            rig.expectShownInOrder();
            await rig.releaseAll();
          }
          await rig.settle();
          expect(rig.waves.length - since, "P4").toBeLessThanOrEqual(P4_WAVES);
          if (composed === "after") {
            // The answer read after the move starts past page 0's new boundary: the wave that
            // read it shows nothing, and the next reads page 0 again.
            expect(rig.waves.some(({ ended }) => ended === "moved")).toBe(true);
          }
          rig.expectFresh();
        } finally {
          rig.finish();
        }
      });
    }
  }
}

test("E1: with no read out, a new title of a held page's last row reads only that page", async () => {
  const rig = await modelRig();
  try {
    const last = rig.members()[2 * PAGE - 1]!;
    const reads = await rig.immediately(
      rig.write("issue.updated", rig.changed(last, { title: "E1: a new title" }), ["title"])
    );
    expect(reads).toEqual([1]);
    rig.expectFresh();
    // The page after it was kept, its overlap row the retitled row.
    expect(rig.hook.result.current.pages[2]?.overlap?.title).toBe("E1: a new title");
  } finally {
    rig.finish();
  }
});

test("E2: with no read out, a move inside its own page of a held page's last row reads only that page", async () => {
  const rig = await modelRig();
  try {
    const list = rig.members();
    const last = list[2 * PAGE - 1]!;
    const others = list.filter((row) => row.key !== last.key);
    const reads = await rig.immediately(
      rig.write("issue.updated", rig.changed(last, { rank: rig.rankAt(others, PAGE + 50) }), [
        "rank",
      ])
    );
    expect(reads).toEqual([1]);
    rig.expectFresh();
    // The page after it was kept, its overlap row page 1's new last row.
    expect(rig.hook.result.current.pages[2]?.overlap?.key).toBe(list[2 * PAGE - 2]!.key);
  } finally {
    rig.finish();
  }
});
