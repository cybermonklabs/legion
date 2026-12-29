import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveRevChanges,
  DeliveryLiveRevs,
  DeliveryPR,
  DeliveryRun,
  DeliverySessionGroup,
} from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";

type Item = { readonly id: string | number };

const ORDERS = {
  prs: (a: DeliveryPR, b: DeliveryPR) =>
    compareNullableTimestamps(a.merged_at, b.merged_at) || compareText(a.id, b.id),
  runs: (a: DeliveryRun, b: DeliveryRun) => compareTimestamps(a.head_at, b.head_at) || a.id - b.id,
  session_groups: (a: DeliverySessionGroup, b: DeliverySessionGroup) =>
    compareText(a.name.toLowerCase(), b.name.toLowerCase()) || compareText(a.id, b.id),
} as const;

function compareText(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function compareNullableTimestamps(a: string | null, b: string | null): number {
  if (a === null || b === null) return a === b ? 0 : a === null ? 1 : -1;
  return compareTimestamps(a, b);
}

function mergeList<T extends Item>(
  items: readonly T[],
  upsert: readonly T[],
  remove: readonly string[],
  order: (a: T, b: T) => number
): T[] {
  const byId = new Map(items.map((item) => [String(item.id), item]));
  for (const id of remove) byId.delete(id);
  for (const item of upsert) byId.set(String(item.id), item);
  return [...byId.values()].sort(order);
}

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

export function applyDelta<B extends DeliveryLiveBody>(body: B, delta: DeliveryLiveDelta): B {
  const lists = Object.entries(delta.items);
  const maps = Object.entries(delta.maps);
  const counts = Object.entries(delta.counts);
  const set = Object.entries(delta.set);
  if (lists.length + maps.length + counts.length + set.length === 0) return body;

  const held = body as unknown as Record<string, unknown>;
  const next: Record<string, unknown> = { ...held };
  for (const [list, changes] of lists) {
    if (changes === undefined) continue;
    const order = Object.hasOwn(ORDERS, list)
      ? (ORDERS[list as keyof typeof ORDERS] as (a: Item, b: Item) => number)
      : undefined;
    if (order === undefined) throw new Error(`Delivery live list ${list} has no client order`);
    next[list] = mergeList(
      held[list] as readonly Item[],
      changes.upsert as readonly Item[],
      changes.remove,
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
  return next as unknown as B;
}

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
