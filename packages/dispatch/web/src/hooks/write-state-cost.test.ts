import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  hashKey,
  type MutationCacheNotifyEvent,
  type QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { signedInClient } from "../__tests__/reloaded-write";
import { useBoardMoves } from "../features/project/board-moves";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import { useSending } from "./useSending";

// What holding writes and reading pending writes cost the mutation cache. The holders are the
// app's own write hooks, each written as a surface writes it: options built inline, so each
// render hands the hook a new options object, new functions and a new `mutationKey` array of the
// same hash. The readers are the app's own reader of pending writes (`useSending`).
//
// The file imports only modules that a build whose readers search the whole cache
// (`MutationCache.findAll`) has too, so it measures such a build unchanged: the index those
// readers read through instead (`api/pending-writes.ts`) is loaded where the build has one
// (`loadPendingWrites`).

/** The `useKeyedWrite` holders and the `useBoardMoves` holders the first row draws again. */
const KEYED_HOLDERS = 500;
const BOARD_HOLDERS = 500;

/** The holder whose write the second row settles: the first one pressed, whose request goes out
 *  while every later press waits its turn behind it (`KeyedWriteHolder`). */
const SETTLED = 0;

/** The key of holder `index`'s writes: a new array at each call, of the same hash. */
const holderKey = (index: number): readonly unknown[] => ["write-state-cost", `holder-${index}`];

/** What a holder's write answers once it lands. */
interface Renamed {
  readonly name: string;
}

/** What a holder hands the row: that it drew, with its press where it has one, and the request
 *  its write makes. */
interface HolderRig {
  readonly drawn: (index: number, press?: (name: string) => void) => void;
  readonly request: (index: number) => Promise<Renamed>;
}

/**
 * A surface's keyed write, its options written inline. Its writes go in one scope with every other
 * holder's, as a board's moves go in the board's (`useBoardMoves`): the first press's request goes
 * out, and each later press is a pending mutation that waits its turn behind it. So the write
 * store holds one write however many holders are pressed. With every press's request out at once
 * it would hold N, and each change of the store makes each holder read every write it holds
 * (`useWriteSelection`): a cost of the store, not of the mutation cache, that grows with the cube
 * of N and took this file 33 s at the second row's sizes, where it takes 1 s in a scope.
 */
function KeyedWriteHolder({ index, rig }: { index: number; rig: HolderRig }): null {
  const write = useKeyedWrite({
    inline: true,
    label: (name: string) => `Rename ${index} to ${name}`,
    method: "PATCH",
    mutationKey: holderKey(index),
    onError: () => undefined,
    scope: { id: "write-state-cost" },
    write: () => rig.request(index),
  });
  rig.drawn(index, write.mutate);
  return null;
}

/** A board's moves (`useBoardMoves`), whose writes the hook builds inline at each render. */
function BoardMovesHolder({ index, rig }: { index: number; rig: HolderRig }): null {
  useBoardMoves(`P${index}`);
  rig.drawn(index);
  return null;
}

function KeyedWriteHolders({ count, rig }: { count: number; rig: HolderRig }): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(KeyedWriteHolder, { index, key: index, rig })
  );
}

/** The first row's holders: the `useKeyedWrite` holders, then the `useBoardMoves` holders. */
function MixedHolders({ rig }: { rig: HolderRig }): ReactNode {
  return [
    ...Array.from({ length: KEYED_HOLDERS }, (_, index) =>
      createElement(KeyedWriteHolder, { index, key: `keyed-${index}`, rig })
    ),
    ...Array.from({ length: BOARD_HOLDERS }, (_, at) => {
      const index = KEYED_HOLDERS + at;
      return createElement(BoardMovesHolder, { index, key: `board-${index}`, rig });
    }),
  ];
}

/** A reader of holder `index`'s pending writes, its key written inline as a surface writes it;
 *  it puts what it reads in `readings`. */
function PendingReader({ index, readings }: { index: number; readings: boolean[] }): null {
  readings[index] = useSending(holderKey(index)).sending;
  return null;
}

function PendingReaders({ count, readings }: { count: number; readings: boolean[] }): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(PendingReader, { index, key: index, readings })
  );
}

function withClient(client: QueryClient) {
  return ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
}

/** The module of the index of the mutation cache by key that the readers of pending writes read
 *  through, or `undefined` in a build that has none, whose readers search the whole cache. Named
 *  by an inline type import, so that each module the file imports at its top is one such a build
 *  has too. */
type PendingWrites = typeof import("../api/pending-writes") | undefined;

/** Loads `PendingWrites`. The import is dynamic because a build without the module must still
 *  run this file, and a static import would fail it as it loads. Any other failure to load the
 *  module fails the row. */
async function loadPendingWrites(): Promise<PendingWrites> {
  try {
    return await import("../api/pending-writes");
  } catch (error) {
    const absent =
      typeof error === "object" &&
      error !== null &&
      "code" in error &&
      error.code === "ERR_MODULE_NOT_FOUND";
    if (absent) return undefined;
    throw error;
  }
}

/** The mutation records the readers read while the cache tells its listeners of one event. */
interface Reads {
  /** The mutations of the cache each `findAll` read: all of them, at each call. */
  findAll: number;
  /** The mutations the index gave each reader that read through it. */
  index: number;
}

/** One event the cache told of, and what its listeners read while it told them. */
interface Told {
  readonly event: MutationCacheNotifyEvent;
  readonly reads: Reads;
}

/** `event` as the rows print it: its type, its action's for an update, and its mutation's key. */
function describeEvent(event: MutationCacheNotifyEvent): string {
  const key = event.mutation?.options.mutationKey;
  const of = key === undefined ? "" : ` of ${hashKey(key)}`;
  return event.type === "updated" ? `updated (${event.action.type})${of}` : `${event.type}${of}`;
}

/** Whether `event` is the settling of holder `index`'s write: its mutation's update to success. */
function isSettleOf(event: MutationCacheNotifyEvent, index: number): boolean {
  const key = event.mutation?.options.mutationKey;
  return (
    event.type === "updated" &&
    event.action.type === "success" &&
    key !== undefined &&
    hashKey(key) === hashKey(holderKey(index))
  );
}

/**
 * Counts what the readers of `client`'s pending writes read during each event its mutation cache
 * tells of from now on, until `stop`. A subscriber of the cache records each event. The count of
 * an event is what is read while the cache tells its listeners of it (`notify`), which they do in
 * that call: each mutation of the cache that a `findAll` reads, and each mutation that the index
 * by key (`pendingWrites`, where the build has one) gives a reader.
 */
function countReads(client: QueryClient, pendingWrites: PendingWrites) {
  const cache = client.getMutationCache();
  const told: Told[] = [];
  /** The count of the event the cache is telling of now. */
  let open: Reads | undefined;

  const notify = cache.notify;
  cache.notify = (event) => {
    const outer = open;
    open = { findAll: 0, index: 0 };
    try {
      notify.call(cache, event);
    } finally {
      open = outer;
    }
  };
  const findAll = cache.findAll;
  cache.findAll = (filters) => {
    if (open !== undefined) open.findAll += cache.getAll().length;
    return findAll.call(cache, filters);
  };
  const index = pendingWrites?.mutationsByKeyOf(client);
  const read = index?.read;
  if (index !== undefined && read !== undefined) {
    index.read = (keyHash, exact) => {
      const entries = read.call(index, keyHash, exact);
      if (open !== undefined) open.index += entries.size;
      return entries;
    };
  }
  const stopListening = cache.subscribe((event) => {
    if (open === undefined) throw new Error("the cache told of an event outside its notify");
    // The count itself, not a copy: a listener the cache tells after this one adds to it.
    told.push({ event, reads: open });
  });

  return {
    stop: () => {
      stopListening();
      cache.notify = notify;
      cache.findAll = findAll;
      if (index !== undefined && read !== undefined) index.read = read;
    },
    told,
  };
}

/** What one answer to a write's request cost the readers, with `holders` holders, readers and
 *  pending mutations. */
interface SettleCost {
  readonly holders: number;
  /** Every event the answer made, in order, with what was read during each. */
  readonly told: readonly Told[];
  /** What was read during the event in which the answered write settled. */
  readonly reads: Reads;
}

/**
 * Draws `holders` keyed-write holders, each of a key of its own, and presses each once: the first
 * press's request stays out and every later press waits its turn behind it, so the cache holds
 * `holders` pending mutations, each of its own key. Then draws a reader of each holder's key
 * (`useSending`), answers the request of the first press, and counts what the readers read during
 * each event the cache tells of until the press that waited behind it is out in its place.
 */
async function costOfSettle(holders: number, pendingWrites: PendingWrites): Promise<SettleCost> {
  const client = signedInClient();
  const wrapper = withClient(client);
  const presses: ((name: string) => void)[] = [];
  /** The request of each holder whose press went out, held until the row answers it. */
  const requests = new Map<number, ReturnType<typeof Promise.withResolvers<Renamed>>>();
  const rig: HolderRig = {
    drawn: (index, press) => {
      if (press !== undefined) presses[index] = press;
    },
    request: (index) => {
      const request = Promise.withResolvers<Renamed>();
      requests.set(index, request);
      return request.promise;
    },
  };
  const writers = render(createElement(KeyedWriteHolders, { count: holders, rig }), { wrapper });
  const readings: boolean[] = [];
  /** The readers' view, of which the row uses only its unmount. */
  let readers: { readonly unmount: () => void } | undefined;
  try {
    await act(async () => {
      for (const press of presses) press("renamed");
      await until("the request of the first press is out", () => requests.has(SETTLED));
    });
    const cached = client.getMutationCache().getAll();
    expect(cached.map((mutation) => mutation.state.status)).toEqual(
      Array.from({ length: holders }, () => "pending")
    );
    expect([...requests.keys()]).toEqual([SETTLED]);
    readers = render(createElement(PendingReaders, { count: holders, readings }), { wrapper });
    expect(readings).toEqual(Array.from({ length: holders }, () => true));

    const counted = countReads(client, pendingWrites);
    try {
      await act(async () => {
        requests.get(SETTLED)?.resolve({ name: "renamed" });
        await until("the request of the press behind it is out", () => requests.has(SETTLED + 1));
      });
    } finally {
      counted.stop();
    }
    expect(readings).toEqual(Array.from({ length: holders }, (_, index) => index !== SETTLED));
    const settle = counted.told.find(({ event }) => isSettleOf(event, SETTLED));
    if (settle === undefined) throw new Error("the cache told of no settling of the write");
    return { holders, reads: settle.reads, told: counted.told };
  } finally {
    readers?.unmount();
    writers.unmount();
    // Drops the presses still waiting their turn, so none goes out once the preload stops the
    // write that is out (`Writes.clear`).
    client.clear();
  }
}

const total = ({ findAll, index }: Reads): number => findAll + index;

/** `reads` as the rows print them: each part, then their sum. */
function describeReads(reads: Reads): string {
  return `${reads.findAll} by findAll + ${reads.index} through the index = ${total(reads)}`;
}

test("re-rendering 1,000 write holders whose options mean the same notifies the mutation cache 0 times", () => {
  const client = signedInClient();
  const draws = Array.from({ length: KEYED_HOLDERS + BOARD_HOLDERS }, () => 0);
  const rig: HolderRig = {
    drawn: (index) => {
      draws[index] = (draws[index] ?? 0) + 1;
    },
    request: () => Promise.reject(new Error("this row presses no write")),
  };
  const view = render(createElement(MixedHolders, { rig }), { wrapper: withClient(client) });
  const events: MutationCacheNotifyEvent[] = [];
  const stopListening = client.getMutationCache().subscribe((event) => {
    events.push(event);
  });
  try {
    // A new element of the same props: every holder draws again and builds its options anew.
    view.rerender(createElement(MixedHolders, { rig }));
  } finally {
    stopListening();
    view.unmount();
  }
  const byType = new Map<string, number>();
  for (const { type } of events) byType.set(type, (byType.get(type) ?? 0) + 1);
  const types = [...byType].map(([type, count]) => `, ${count} ${type}`).join("");
  console.log(
    `${KEYED_HOLDERS} useKeyedWrite and ${BOARD_HOLDERS} useBoardMoves holders drawn again: ` +
      `${events.length} mutation-cache events${types}`
  );
  expect(draws).toEqual(Array.from({ length: KEYED_HOLDERS + BOARD_HOLDERS }, () => 2));
  expect(events).toHaveLength(0);
});

test("one mutation-cache event with N write holders, N readers of pending writes and N cached mutations makes the readers read at most 2.5 times as many mutations at N = 1,000 as at N = 500", async () => {
  const pendingWrites = await loadPendingWrites();
  console.log(
    pendingWrites === undefined
      ? "readers read the cache through findAll: this build has no index of pending writes"
      : "readers read through the index of pending writes (api/pending-writes.ts)"
  );
  const small = await costOfSettle(500, pendingWrites);
  const large = await costOfSettle(1000, pendingWrites);
  for (const { holders, reads, told } of [small, large]) {
    const each = told.map((one) => `${describeEvent(one.event)}: ${describeReads(one.reads)}`);
    console.log(
      `N = ${holders}: answering one write made ${told.length} mutation-cache events, with ` +
        `mutations read during each: ${each.join("; ")}`
    );
    console.log(`N = ${holders}: read during the event of the settling: ${describeReads(reads)}`);
  }
  const ratio = total(large.reads) / total(small.reads);
  console.log(
    `read at N = 1,000 over read at N = 500: ${total(large.reads)} / ${total(small.reads)} = ` +
      `${ratio.toFixed(2)}`
  );
  expect(total(small.reads)).toBeGreaterThan(0);
  expect(ratio).toBeLessThanOrEqual(2.5);
  // The answer makes two events of the cache: the settling, then the press that waited behind it
  // going on in its turn. Drawing the two holders again after them tells the cache nothing.
  const answered = [
    `updated (success) of ${hashKey(holderKey(SETTLED))}`,
    `updated (continue) of ${hashKey(holderKey(SETTLED + 1))}`,
  ];
  for (const { told } of [small, large]) {
    expect(told.map(({ event }) => describeEvent(event))).toEqual(answered);
  }
});
