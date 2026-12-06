// Applies a delivery or list view's `delta` frame from GET /ws/live (LEGION-690) to the body the
// page holds, and its revision changes to the revisions the page holds. Pure: no React, no cache.
// Dispatch sends only what moved, so every field, list item, map entry and count the delta does
// not name stays the very object it was, and a delta that names nothing returns the body itself,
// which re-renders nothing.
import type {
  AgentStateRow,
  CredentialPendingRow,
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveList,
  DeliveryLiveRevChanges,
  DeliveryLiveRevs,
  DeliveryPR,
  DeliveryRun,
  DeliverySessionGroup,
  InboxRow,
} from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";

/** The key Dispatch holds each live list's rows by (`deliveryLiveClasses.idField`), which a
 *  delta's removes and revisions name: a session's state row by its `session_id`, a credential
 *  request by its `record_id`, since it has no id, and every other row by its `id`, a number in
 *  decimal. */
export const KEYS = {
  prs: (pr: DeliveryPR) => pr.id,
  runs: (run: DeliveryRun) => String(run.id),
  session_groups: (group: DeliverySessionGroup) => group.id,
  agents: (row: AgentStateRow) => row.session_id,
  pending: (request: CredentialPendingRow) => request.record_id,
  asks: (ask: InboxRow) => ask.id,
} as const satisfies { readonly [L in DeliveryLiveList]: (row: never) => string };

/** The order Dispatch lists each live list in, ties broken by its key so a merge of upserts always
 *  lands in one order: pull requests by merge time (`ListPullRequestsInWindow`; a window pull
 *  request always has one, and null sorts last should one ever arrive), runs by their head
 *  commit's time, then id (`deliveryTimelineCompute`'s sort of `runs`), session groups by name,
 *  case aside (`ListSessionGroups`, `order by lower(g.name), g.id`); credential requests pending
 *  (or with no state, which a broker from before states sends) before expired, each newest first,
 *  then by record id; the agents states by session id, as the states read orders them
 *  (`listAgentStates`, `strings.Compare`, which a session id of ASCII orders as text does); and
 *  the Inbox's asks as `listInbox` orders them: by resolved priority with none last, a person's
 *  turn before an agent's (`waiting_on desc`), the newest of the last reply's moment, else the
 *  ask's own, first, then by id descending, an ask's id being a uuid, whose text order is its
 *  byte order. */
export const ORDERS = {
  prs: (a: DeliveryPR, b: DeliveryPR) =>
    nullsLast(a.merged_at, b.merged_at, compareTimestamps) || compareText(a.id, b.id),
  runs: (a: DeliveryRun, b: DeliveryRun) => compareTimestamps(a.head_at, b.head_at) || a.id - b.id,
  session_groups: (a: DeliverySessionGroup, b: DeliverySessionGroup) =>
    compareText(a.name.toLowerCase(), b.name.toLowerCase()) || compareText(a.id, b.id),
  pending: (a: CredentialPendingRow, b: CredentialPendingRow) =>
    Number(a.state === "expired") - Number(b.state === "expired") ||
    compareTimestamps(b.requested_at, a.requested_at) ||
    compareText(a.record_id, b.record_id),
  agents: (a: AgentStateRow, b: AgentStateRow) => compareText(a.session_id, b.session_id),
  asks: (a: InboxRow, b: InboxRow) =>
    nullsLast(a.resolved_priority, b.resolved_priority, (x, y) => x - y) ||
    compareText(b.waiting_on ?? "", a.waiting_on ?? "") ||
    compareTimestamps(
      b.last_reply?.created_at ?? b.created_at,
      a.last_reply?.created_at ?? a.created_at
    ) ||
    compareText(b.id, a.id),
} as const satisfies { readonly [L in DeliveryLiveList]: (a: never, b: never) => number };

function compareText(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

/** `compare` with null after every value, as Postgres's `nulls last`. */
function nullsLast<T>(a: T | null, b: T | null, compare: (a: T, b: T) => number): number {
  if (a === null || b === null) return a === b ? 0 : a === null ? 1 : -1;
  return compare(a, b);
}

/** `items` with `upsert` merged in and `remove` dropped, each row by `key`, re-sorted by `order`. */
function mergeList<T>(
  items: readonly T[],
  upsert: readonly T[],
  remove: readonly string[],
  key: (item: T) => string,
  order: (a: T, b: T) => number
): T[] {
  const byKey = new Map(items.map((item) => [key(item), item]));
  for (const id of remove) byKey.delete(id);
  for (const item of upsert) byKey.set(key(item), item);
  return [...byKey.values()].sort(order);
}

/** `entries` with each key set to its change's value, or deleted when the change is null. */
function mergeEntries<V>(
  entries: Readonly<Record<string, V>>,
  changes: Readonly<Record<string, V | null>>
): Record<string, V> {
  const next = { ...entries };
  for (const [key, value] of Object.entries(changes)) {
    if (value === null) delete next[key];
    else next[key] = value;
  }
  return next;
}

/** A two-level map with each first-level entry merged by `mergeEntries`. */
function mergeNestedEntries<V>(
  entries: Readonly<Record<string, Readonly<Record<string, V>>>>,
  changes: Readonly<Record<string, Readonly<Record<string, V | null>>>>
): Record<string, Readonly<Record<string, V>>> {
  const next = { ...entries };
  for (const [key, values] of Object.entries(changes)) {
    next[key] = mergeEntries(entries[key] ?? {}, values);
  }
  return next;
}

/** `body` with `delta` applied: its lists' upserts merged in and removes dropped, by each list's
 *  key, each list in Dispatch's order; its maps' and counts' entries set, or deleted where null;
 *  and its `set` fields replaced whole. A list the body holds as null (a credential_requests
 *  view's `pending` with no broker) takes its upserts as a list. An empty delta returns `body`
 *  itself. */
export function applyDelta<B extends DeliveryLiveBody>(body: B, delta: DeliveryLiveDelta): B {
  const lists = Object.entries(delta.items);
  const maps = Object.entries(delta.maps);
  const counts = Object.entries(delta.counts);
  const set = Object.entries(delta.set);
  if (lists.length + maps.length + counts.length + set.length === 0) return body;

  // DeliveryLiveBody is a union of response bodies with no shared field shape. The delta names
  // fields by the server's field classes, so this generic merge reads and writes the body by name.
  const held = body as unknown as Record<string, unknown>;
  const next: Record<string, unknown> = { ...held };
  for (const [list, changes] of lists) {
    if (changes === undefined) continue;
    const key = Object.hasOwn(KEYS, list)
      ? (KEYS[list as DeliveryLiveList] as (row: object) => string)
      : undefined;
    if (key === undefined) throw new Error(`Delivery live list ${list} has no client key`);
    const order = Object.hasOwn(ORDERS, list)
      ? (ORDERS[list as DeliveryLiveList] as (a: object, b: object) => number)
      : undefined;
    if (order === undefined) throw new Error(`Delivery live list ${list} has no client order`);
    next[list] = mergeList(
      (held[list] as readonly object[] | null) ?? [],
      changes.upsert as readonly object[],
      changes.remove,
      key,
      order
    );
  }
  for (const [map, changes] of maps) {
    if (changes === undefined) continue;
    next[map] = mergeEntries(held[map] as Readonly<Record<string, unknown>>, changes);
  }
  for (const [name, changes] of counts) {
    if (changes === undefined) continue;
    next[name] = mergeNestedEntries(
      held[name] as Readonly<Record<string, Readonly<Record<string, number>>>>,
      changes
    );
  }
  for (const [field, value] of set) next[field] = value;
  // Every field the delta could name has been replaced with the same JSON shape the server sent.
  return next as unknown as B;
}

/** `revs` with a delta's revision changes applied, section by section: each key set to its new
 *  revision, or deleted where it is null. */
export function applyRevs(
  revs: DeliveryLiveRevs,
  changes: DeliveryLiveRevChanges
): DeliveryLiveRevs {
  const counts: Record<string, Readonly<Record<string, Readonly<Record<string, string>>>>> = {
    ...revs.counts,
  };
  for (const [name, facets] of Object.entries(changes.counts ?? {})) {
    if (facets === undefined) continue;
    counts[name] = mergeNestedEntries(counts[name] ?? {}, facets);
  }
  return {
    items: mergeNestedEntries(revs.items, changes.items ?? {}),
    maps: mergeNestedEntries(revs.maps, changes.maps ?? {}),
    counts,
    fields: { ...revs.fields, ...changes.fields },
  };
}
