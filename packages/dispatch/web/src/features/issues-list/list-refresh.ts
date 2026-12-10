import { hashKey, type Query, type QueryClient, type QueryKey } from "@tanstack/react-query";
import type { ListIssuesV2Page } from "../../api/client";
import type { RefreshTarget } from "../../api/query-refresh";
import type { DispatchEvent, UserState } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import { priorityLanes } from "../project/board-model";
import {
  controlSet,
  defaultListAddress,
  type ListAddress,
  type ListParameter,
  listParameterValues,
} from "./list-declaration";
import {
  compareListGroups,
  compareListIssues,
  compareListPriorities,
  type ListIssue,
  type ListPosition,
  listHierarchyMembership,
  listIssuePredicate,
  listLogin,
  listProjectFilter,
} from "./list-order";

// How many page reads the list has sent, the count at which each page it shows was read
// (`list-pages.ts`), and the count when the last event came, so that a refresh tells a page read
// after its event came from one read before it.
let sentReads = 0;
let eventMark = 0;
const readAt = new WeakMap<object, number>();

/** Counts a page read the list sends now, and answers its count (`markListPageRead`). */
export function countListRead(): number {
  sentReads += 1;
  return sentReads;
}

/** Records that the list shows `page` from the read `count` counted. */
export function markListPageRead(page: object, count: number): void {
  readAt.set(page, count);
}

/** The count of page reads sent when the last event came: a read counted above it was sent
 *  after every event so far, so it holds what each of them changed. */
export function listEventMark(): number {
  return eventMark;
}

interface PageKey {
  readonly identity: string;
  /** The page's place in the list's chain of pages (`issuesListQueryKey`). */
  readonly place: number;
  readonly address: ListAddress;
}

/** The key contains server parameters, not address words. Decode through the same declaration;
 *  Mine and Triage's effective filters already occupy their normal filter slots. */
function pageKey(key: QueryKey): PageKey | undefined {
  if (key[0] !== "issues-list" || !Array.isArray(key[1]) || typeof key[2] !== "number") {
    return undefined;
  }
  const parameters = key[1] as ListParameter[];
  const first = (name: string) => listParameterValues(parameters, name)[0];
  const address = { ...defaultListAddress };
  for (const filter of controlSet.filters) {
    const value = listParameterValues(parameters, filter.serverKey);
    if (filter.key === "assignee") address.assignee = value[0] ?? "";
    else address[filter.key] = value;
  }
  address.roots = first("roots") === "true" || undefined;
  address.parent = first("parent");
  address.ancestor = first("ancestor");
  address.view = first("pinned") === "true" ? "pinned" : "all";
  const sort = first("sort");
  address.sort =
    controlSet.sort.options.find(({ value }) => value === sort)?.value ?? defaultListAddress.sort;
  const group = first("group");
  address.group =
    controlSet.group.options.find(({ value }) => value === group)?.value ??
    defaultListAddress.group;
  return { address, identity: hashKey([key[1]]), place: key[2] };
}

interface HeldPage {
  readonly place: number;
  readonly answer: ListIssuesV2Page;
}

type CandidatePosition = Partial<ListPosition> &
  Pick<ListPosition, "key" | "status" | "resolved_priority">;

function isPage(data: unknown): data is ListIssuesV2Page {
  return (
    typeof data === "object" &&
    data !== null &&
    "items" in data &&
    "visible_projects" in data &&
    "total" in data &&
    "offset" in data
  );
}

/** One snapshot per event and canonical list, in chain order. Every predicate in the scheduler's
 *  flush sees the same boundaries, even if a read answers before another page's deferred
 *  predicate runs. */
function heldPages(
  client: QueryClient | undefined,
  query: Query,
  identity: string,
  data: unknown
): HeldPage[] {
  const queries = client?.getQueryCache().findAll({ queryKey: ["issues-list"] }) ?? [query];
  const pages: HeldPage[] = [];
  for (const held of queries) {
    const key = pageKey(held.queryKey);
    const answer = held === query ? data : held.state.data;
    if (key?.identity === identity && isPage(answer)) pages.push({ answer, place: key.place });
  }
  return pages.sort((a, b) => a.place - b.place);
}

function cachedPins(client: QueryClient | undefined): ReadonlySet<string> {
  const state = client?.getQueryData<UserState>(["user-state"]);
  const keys = new Set(
    Object.entries(state ?? {})
      .filter(([, row]) => row.pinned)
      .map(([key]) => key)
  );
  if (state !== undefined) return keys;
  for (const row of client?.getQueryData<ListIssue[]>(["issues", "pinned"]) ?? [])
    keys.add(row.key);
  return keys;
}

const NO_PINS: ReadonlySet<string> = new Set();

/** Only fields the selected order reads need be present. Secondary events have updated_at and
 *  membership on their envelope, not a pretend issue row in their payload. */
function positioned(row: Partial<ListPosition>, address: ListAddress): row is ListPosition {
  if (row.key === undefined) return false;
  if (address.group === "status" && row.status === undefined) return false;
  if (
    (address.group === "priority" || address.sort === "priority") &&
    row.resolved_priority === undefined
  )
    return false;
  switch (address.sort) {
    case "rank":
    case "priority":
      return row.rank !== undefined && row.created_at !== undefined;
    case "-created":
      return row.created_at !== undefined;
    case "-updated":
      return row.updated_at !== undefined;
  }
}

/** The place of the page the row at `index` of the held rows stands in, counting each page's own
 *  rows, or the last page's for an index past them. */
function pageAt(pages: readonly HeldPage[], index: number): number {
  let end = 0;
  for (const page of pages) {
    end += page.answer.items?.length ?? 0;
    if (index < end) return page.place;
  }
  return pages[pages.length - 1]!.place;
}

/** The insertion's page after the old copy leaves. If the secondary sort is unknown, use the
 *  earliest position its known group/priority prefix permits, not the start of every list.
 *  An insertion there can shift every later page. A full-list append changes continuation
 *  on the last loaded page even when the new issue starts an unobserved page. */
function arrivalPage(
  pages: readonly HeldPage[],
  row: CandidatePosition,
  address: ListAddress,
  oldIndex: number | undefined
): number | undefined {
  const complete = positioned(row, address);
  let start = 0;
  for (const page of pages) {
    for (const [index, current] of (page.answer.items ?? []).entries()) {
      if (current.key === row.key) continue;
      const order = complete
        ? compareListIssues(row, current, address)
        : compareListGroups(row, current, address.group) ||
          (address.sort === "priority"
            ? compareListPriorities(row.resolved_priority, current.resolved_priority)
            : 0);
      if (order <= 0) {
        const before = start + index;
        return pageAt(pages, before - Number(oldIndex !== undefined && oldIndex < before));
      }
    }
    start += page.answer.items?.length ?? 0;
  }
  const last = pages[pages.length - 1];
  if (last === undefined) return undefined;
  return start >= last.answer.total ? last.place : undefined;
}

const DISPLAY_FIELDS: Readonly<Record<string, true>> = {
  title: true,
  status: true,
  labels: true,
  assignee: true,
  priority: true,
  resolved_priority: true,
  priority_from: true,
  claim: true,
  created_at: true,
};

/** The places of the held pages `event` can change: the pages it can enter, leave, move
 *  across or redraw a row of. */
function affectedPlaces(
  event: DispatchEvent,
  key: PageKey,
  pages: readonly HeldPage[],
  client: QueryClient | undefined,
  login: string | undefined,
  visibleProjects?: ListIssuesV2Page["visible_projects"]
): ReadonlySet<number> {
  const places = new Set<number>();
  const first = pages[0];
  if (first === undefined) return places;
  const project =
    event.project ?? (event.issue_key === null ? undefined : issueProject(event.issue_key));
  const visible = visibleProjects === undefined ? first.answer.visible_projects : visibleProjects;
  if (visible !== null && project !== undefined && !visible.includes(project)) return places;
  const tail = (from: number, to = Number.POSITIVE_INFINITY) => {
    for (const page of pages) {
      if (page.place >= from && page.place <= to) places.add(page.place);
    }
  };
  const address = key.address;
  if (event.type === "user_state.updated") {
    // A pin is its project's event, not its issue's: the server writes it with a null issue_key
    // (`projectOwner` in the server's api/state.go), so the issue it pins or unpins can enter or
    // leave at any loaded page (E19, E20), unless the view's project filter leaves its project out.
    if (
      address.view === "pinned" &&
      login !== undefined &&
      (project === undefined || listProjectFilter(address.project)(project)) &&
      listLogin(event.payload.login) === listLogin(login) &&
      (event.payload.changed === undefined || event.payload.changed.includes("pinned"))
    ) {
      tail(0);
    }
    return places;
  }
  if (event.issue_key === null) return places;
  let old: ListIssue | undefined;
  let oldPlace: number | undefined;
  let oldIndex: number | undefined;
  let start = 0;
  for (const page of pages) {
    const index = (page.answer.items ?? []).findIndex((row) => row.key === event.issue_key);
    if (index >= 0) {
      old = page.answer.items![index];
      oldPlace = page.place;
      oldIndex = start + index;
      break;
    }
    start += page.answer.items?.length ?? 0;
  }
  const write =
    event.type === "issue.created" ||
    event.type === "issue.updated" ||
    event.type === "issue.closed";
  const payload = write ? event.payload : undefined;
  const next = { ...old, ...payload, ...event.issue_list, key: event.issue_key };
  // No cached hierarchy can resolve an unknown event: the stored chain may be pre-commit.
  next.parent = event.issue_list?.parent;
  next.ancestors = event.issue_list?.ancestors;
  // A missing envelope priority is not null. A full issue write payload still carries the
  // transaction-resolved value, so it supplies exact membership and placement (E36–E38).
  // Only an event without that value remains uncertain; never reuse an older cached priority.
  const priority =
    event.issue_list?.resolved_priority !== undefined
      ? event.issue_list.resolved_priority
      : payload?.resolved_priority;
  const unknownPriority = priority === undefined;
  const changed = write ? event.payload.changed : undefined;
  const moves = (field: string) => changed === undefined || changed.includes(field);
  const hierarchy = listHierarchyMembership(address, next);
  const hierarchyMoved = write && (moves("parent") || moves("parent_key") || moves("ancestors"));
  if (address.ancestor && hierarchyMoved) {
    // A branch's own position says nothing about its descendants' positions. On entry they
    // can precede every loaded row; on exit the first held descendant bounds the shifted tail.
    if (hierarchy !== false) tail(0);
    for (const page of pages) {
      if (
        page.answer.items?.some(
          (row) => row.ancestors === undefined || row.ancestors.includes(event.issue_key!)
        )
      ) {
        tail(page.place);
        break;
      }
    }
  }
  if (hierarchy === undefined && oldPlace !== undefined) tail(oldPlace);
  const priorityMoved =
    unknownPriority || (write && (moves("resolved_priority") || moves("priority")));
  const ordered =
    address.sort === "-updated" ||
    ((address.sort === "priority" || address.group === "priority") && priorityMoved) ||
    (write &&
      (((address.sort === "rank" || address.sort === "priority") &&
        (moves("rank") || moves("created_at"))) ||
        (address.sort === "-created" && moves("created_at")) ||
        (address.group === "status" && moves("status"))));
  const membershipMoved =
    hierarchy === undefined ||
    (old !== undefined && hierarchy === false) ||
    ((address.roots || address.parent || address.ancestor) && hierarchyMoved) ||
    (address.priority.length !== 0 && priorityMoved) ||
    (write &&
      ((address.status.length !== 0 && moves("status")) ||
        ((address.label.length !== 0 || address.nolabel.length !== 0) && moves("labels")) ||
        (address.assignee !== "" && moves("assignee"))));
  const displayed = write
    ? changed === undefined || changed.some((field) => DISPLAY_FIELDS[field] === true)
    : event.type === "issue.claimed" || event.type === "issue.released";
  if (old === undefined && !ordered && !membershipMoved && event.type !== "issue.created")
    return places;
  if (old !== undefined && !ordered && !membershipMoved) {
    if (displayed) places.add(oldPlace!);
    return places;
  }
  const updated = next.updated_at;
  next.updated_at =
    updated === undefined || compareTimestamps(updated, event.created_at) < 0
      ? event.created_at
      : updated;
  if (next.status === undefined || next.labels === undefined || next.assignee === undefined) {
    // An unloaded retained event has no membership snapshot. It may enter any loaded page;
    // a loaded row supplies those fields without another request.
    tail(oldPlace ?? 0);
    return places;
  }
  const matches = listIssuePredicate(address, {
    pinnedKeys: address.view === "pinned" ? cachedPins(client) : NO_PINS,
    signedInLogin: login,
    visibleProjects: visible,
  });
  // Five explicit possibilities, not a fabricated known-null value. Their union reaches only
  // pages the issue could enter or leave; known status, labels, assignee and visibility still
  // rule out nonmembers before any page is selected.
  for (const resolvedPriority of priority === undefined ? priorityLanes : [priority]) {
    const candidate = {
      ...next,
      status: next.status,
      labels: next.labels,
      assignee: next.assignee,
      resolved_priority: resolvedPriority,
    };
    if (!matches(candidate)) {
      if (oldPlace !== undefined) tail(oldPlace);
      continue;
    }
    const arrival = arrivalPage(pages, candidate, address, oldIndex);
    if (oldPlace === undefined) {
      if (arrival !== undefined) tail(arrival);
    } else if (arrival === undefined) {
      tail(oldPlace);
    } else if (!positioned(candidate, address)) {
      tail(Math.min(oldPlace, arrival));
    } else if (displayed || compareListIssues(old!, candidate, address) !== 0) {
      tail(Math.min(oldPlace, arrival), Math.max(oldPlace, arrival));
    }
  }
  return places;
}

/** Feature-only targets: the shared scheduler owns timing, visibility, in-flight debt and stale
 *  inactive queries, and the list's waves own the order of its reads (`list-pages.ts`). No event
 *  listener, membership request or second timer lives in this feature. */
export function issuesListRefreshTargets(
  event: DispatchEvent,
  signedInLogin?: string
): RefreshTarget[] {
  eventMark = sentReads;
  if (event.type === "project.updated") return [];
  if (event.type === "project.access_changed") return [{ queryKey: ["issues-list"] }];
  if (event.type === "project.created") {
    return [
      { queryKey: ["issues-list"], when: (_data, query) => pageKey(query.queryKey)?.place === 0 },
    ];
  }
  if (event.issue_key === null && event.type !== "user_state.updated") return [];
  const mark = eventMark;
  const snapshots = new Map<
    string,
    { pages: HeldPage[]; places: ReadonlySet<number>; flushing: boolean }
  >();
  return [
    {
      queryKey: ["issues-list"],
      when: (data, query, client) => {
        const key = pageKey(query.queryKey);
        if (key === undefined) return false;
        // A page the list showed from a read sent after the event came holds its change already:
        // Dispatch sends an event once its write has committed.
        if (isPage(data) && (readAt.get(data) ?? 0) > mark) return false;
        let snapshot = snapshots.get(key.identity);
        if (snapshot === undefined) {
          const pages = heldPages(client, query, key.identity, data);
          const places = affectedPlaces(event, key, pages, client, signedInLogin);
          const made = { pages, places, flushing: true };
          // The scheduler judges every page that holds an answer in the flush that asks.
          queueMicrotask(() => {
            made.flushing = false;
          });
          snapshot = made;
          snapshots.set(key.identity, snapshot);
        }
        if (!isPage(data)) return snapshot.places.has(key.place);
        // A fetch that was out when the event came is judged on the answer that lands, against
        // the pages held then: its wave may have shown other pages with it, its continuation's
        // first answer may not have been held, and a visibility refresh may have landed after an
        // earlier page rejected this event against the old access set. Its answer's visibility
        // decides its check.
        const judged = snapshot.pages.find((page) => page.place === key.place);
        if (
          snapshot.flushing &&
          judged?.answer === data &&
          hashKey([data.visible_projects]) === hashKey([snapshot.pages[0]?.answer.visible_projects])
        ) {
          return snapshot.places.has(key.place);
        }
        const pages = heldPages(client, query, key.identity, data);
        return affectedPlaces(event, key, pages, client, signedInLogin, data.visible_projects).has(
          key.place
        );
      },
    },
  ];
}
