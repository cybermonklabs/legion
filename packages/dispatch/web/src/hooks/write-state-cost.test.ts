import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  hashKey,
  type MutationCacheNotifyEvent,
  type MutationKey,
  type QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { signedInClient } from "../__tests__/reloaded-write";
import { ApiError, api } from "../api/client";
import { heldSends, useHeldSendsTo, useHeldSendsUnder } from "../features/conversation/held-sends";
import { useComposerSend } from "../features/conversation/useComposerSend";
import { useAsksTakenOut } from "../features/inbox/outstanding-answers";
import { useBoardMoves } from "../features/project/board-moves";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import { plainWrite, type Write, type Writes, writesOf } from "../features/writes/write-store";
import { useSending } from "./useSending";

// What holding writes and reading pending writes cost the mutation cache, and what one change of
// the app's write store (`features/writes/write-store.ts`) costs the store's readers. The holders
// are the app's own write hooks, each written as a surface writes it: options built inline, so each
// render hands the hook a new options object, new functions and a new `mutationKey` array of the
// same hash. The readers are the app's own: its reader of pending writes (`useSending`), the
// reader of held comment edits each thread card has (`useHeldSendsUnder`), and each session's
// reader of its held sends (`useHeldSendsTo`).
//
// The file imports only modules that a build whose readers search the whole cache
// (`MutationCache.findAll`) has too, so it measures such a build unchanged: the index those
// readers read through instead (`api/pending-writes.ts`) is loaded where the build has one
// (`loadPendingWrites`). So too a build whose store hands each of its readers every write it
// holds: its readers are counted through that list alone, where a store that hands each reader
// only the writes it picks is counted through its picks too, and through each write its lookup
// for a pick reads (`countStoreReads`).

const KEYED_HOLDERS = 500;
const BOARD_HOLDERS = 250;
const COMPOSER_HOLDERS = 250;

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
 * store holds one write however many holders are pressed, and the first two rows count the
 * mutation cache's work alone; what a change of the store costs its readers is the last two rows'.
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

function ComposerSendHolder({ index, rig }: { index: number; rig: HolderRig }): null {
  useComposerSend(holderKey(index), {
    landed: () => undefined,
    refused: () => undefined,
  });
  rig.drawn(index);
  return null;
}

function KeyedWriteHolders({ count, rig }: { count: number; rig: HolderRig }): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(KeyedWriteHolder, { index, key: index, rig })
  );
}

function MixedHolders({ rig }: { rig: HolderRig }): ReactNode {
  return [
    ...Array.from({ length: KEYED_HOLDERS }, (_, index) =>
      createElement(KeyedWriteHolder, { index, key: `keyed-${index}`, rig })
    ),
    ...Array.from({ length: BOARD_HOLDERS }, (_, at) => {
      const index = KEYED_HOLDERS + at;
      return createElement(BoardMovesHolder, { index, key: `board-${index}`, rig });
    }),
    ...Array.from({ length: COMPOSER_HOLDERS }, (_, at) => {
      const index = KEYED_HOLDERS + BOARD_HOLDERS + at;
      return createElement(ComposerSendHolder, { index, key: `composer-${index}`, rig });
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

interface IncomingReading {
  readonly preparing: boolean;
  readonly sending: boolean;
  readonly takenOut: boolean;
}

function IncomingReaders({ readings }: { readings: IncomingReading[] }): null {
  const composer = useComposerSend(["write-state-cost", "incoming-composer"], {
    landed: () => undefined,
    refused: () => undefined,
  });
  const takenOut = useAsksTakenOut();
  readings[0] = {
    preparing: composer.preparingFocus !== undefined,
    sending: composer.sending,
    takenOut: takenOut("unrelated-ask", 0),
  };
  return null;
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

/** Builds the cached mutations without React holders, so the incoming consumers are the phase's
 *  only mutation readers and any read it counts is a scan of mutations they do not read. */
async function expectIncomingReadersSkipUnrelated(pendingWrites: PendingWrites): Promise<void> {
  const client = signedInClient();
  const cache = client.getMutationCache();
  const first = Promise.withResolvers<Renamed>();
  const unanswered = Promise.withResolvers<never>().promise;
  const requests = Array.from({ length: 1000 }, (_, index) =>
    cache
      .build(client, {
        mutationFn: () => (index === SETTLED ? first.promise : unanswered),
        mutationKey: holderKey(index),
        networkMode: "always",
      })
      .execute(undefined)
  );
  const readings: IncomingReading[] = [];
  const readers = render(createElement(IncomingReaders, { readings }), {
    wrapper: withClient(client),
  });
  try {
    expect(cache.getAll().map((mutation) => mutation.state.status)).toEqual(
      Array.from({ length: 1000 }, () => "pending")
    );
    expect(readings).toEqual([{ preparing: false, sending: false, takenOut: false }]);
    const counted = countReads(client, pendingWrites);
    try {
      await act(async () => {
        first.resolve({ name: "renamed" });
        await requests[SETTLED];
      });
    } finally {
      counted.stop();
    }
    console.log(
      "incoming empty-key phase: 0 pressed React write holders, 1 unpressed useComposerSend " +
        "holder, 1 useAsksTakenOut consumer, 3 mutation-cache readers " +
        "(composer useSending, composer preparation focus, asks taken out), " +
        `${cache.getAll().length} cached mutations`
    );
    for (const { event, reads } of counted.told) {
      console.log(`incoming empty-key phase: ${describeEvent(event)}: ${describeReads(reads)}`);
    }
    expect(cache.getAll().map((mutation) => mutation.state.status)).toEqual(
      Array.from({ length: 1000 }, (_, index) => (index === SETTLED ? "success" : "pending"))
    );
    expect(readings).toEqual([{ preparing: false, sending: false, takenOut: false }]);
    expect(counted.told.map(({ event }) => describeEvent(event))).toEqual([
      `updated (success) of ${hashKey(holderKey(SETTLED))}`,
    ]);
    for (const { reads } of counted.told) expect(total(reads)).toBe(0);
  } finally {
    readers.unmount();
    client.clear();
  }
}

test("re-rendering 1,000 write holders whose options mean the same notifies the mutation cache 0 times", () => {
  const client = signedInClient();
  const draws = Array.from({ length: KEYED_HOLDERS + BOARD_HOLDERS + COMPOSER_HOLDERS }, () => 0);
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
    `${KEYED_HOLDERS} useKeyedWrite, ${BOARD_HOLDERS} useBoardMoves and ` +
      `${COMPOSER_HOLDERS} useComposerSend holders drawn again: ` +
      `${events.length} mutation-cache events${types}`
  );
  expect(draws).toHaveLength(1000);
  expect(draws).toEqual(
    Array.from({ length: KEYED_HOLDERS + BOARD_HOLDERS + COMPOSER_HOLDERS }, () => 2)
  );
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
  await expectIncomingReadersSkipUnrelated(pendingWrites);
});

/** What the readers of a write store read while it told them of one change. */
interface StoreReads {
  /** The writes of each whole list a `rows()` call handed a reader: every write the store holds. */
  every: number;
  /** The writes each pick handed out (`Writes.picked`). */
  picked: number;
  /** The writes each pick's lookup read (`Writes.picked`): each write a field of which was read
   *  while the store found the pick's writes, once for each lookup. */
  lookedUp: number;
}

/** The store's read of the writes one pick picks (`Writes.picked`), or `undefined` in a build
 *  whose store has no picks and hands each of its readers every write it holds (`Writes.rows`). */
type PickedRead = Writes["picked"] | undefined;

/**
 * Counts the write records `writes`'s readers read from now on, until `stop`. A read is a write
 * record read for a reader, by its selection or by the store's lookup for it.
 *
 * A reader runs its selection over what the store hands it, so each hand-out counts whole, for
 * each call that makes it, even where the reader runs no selection over it, as one whose writes
 * did not change does with the array it read before: the whole list each `rows()` call hands
 * back, which a reader of every write reads, as each reader does in a build whose store has no
 * picks, and the writes each pick hands back (`Writes.picked`), where the build has picks.
 *
 * The lookup that finds a pick's writes may read writes it does not hand back, so it is counted
 * from outside the store, however it finds them, as
 * `features/writes/write-store-lookup-reads.test.ts` counts it. Before each lookup, each write the
 * store holds (`rows()`, not counted) that has no counting getter yet gets one on each of its
 * fields, and a record counts once for each lookup that reads any of its fields while `picked`
 * runs. So a lookup that runs the pick over every write costs every write for each reader it runs
 * for. That `rows()` call leaves the store's list of every write made, so a lookup of every write
 * reads nothing to make it; what it hands back counts whole. A `rows()` call inside a lookup hands
 * no reader anything: the getters count what the lookup reads of it. The store's own work on a
 * change, as it moves its queue on and tells its listeners, runs no lookup and is not counted.
 *
 * Each hand-out and each lookup counts for the call that makes it, so a record read once for
 * several readers counts once: a lookup whose array the store keeps reads nothing for the next
 * reader of the same pick. No two readers of these rows share a selection: each runs its own
 * (`useWriteSelection`) over what it is handed.
 */
function countStoreReads(writes: Writes) {
  const reads: StoreReads = { every: 0, lookedUp: 0, picked: 0 };
  /** The records read inside the lookup that runs now, or `undefined` outside every lookup. */
  let lookup: Set<Write> | undefined;
  /** Each record given counting getters, with what each of its fields held, for `stop`. */
  const instrumented = new Map<Write, Record<string, unknown>>();
  const instrument = (record: Write) => {
    if (instrumented.has(record)) return;
    const fields: Record<string, unknown> = { ...record };
    instrumented.set(record, fields);
    for (const [field, value] of Object.entries(fields)) {
      Object.defineProperty(record, field, {
        configurable: true,
        enumerable: true,
        get: () => {
          lookup?.add(record);
          return value;
        },
      });
    }
  };
  const rows = writes.rows;
  Object.defineProperty(writes, "rows", {
    configurable: true,
    value: () => {
      const every = rows();
      if (lookup === undefined) reads.every += every.length;
      return every;
    },
  });
  const picked = writes.picked as PickedRead;
  if (picked !== undefined) {
    writes.picked = (pick) => {
      if (lookup !== undefined) return picked.call(writes, pick);
      for (const record of rows()) instrument(record);
      const read = new Set<Write>();
      lookup = read;
      try {
        const some = picked.call(writes, pick);
        reads.picked += some.length;
        reads.lookedUp += read.size;
        return some;
      } finally {
        lookup = undefined;
      }
    };
  }
  return {
    reads,
    stop: () => {
      Object.defineProperty(writes, "rows", { configurable: true, value: rows });
      if (picked !== undefined) Reflect.deleteProperty(writes, "picked");
      for (const [record, fields] of instrumented) {
        for (const [field, value] of Object.entries(fields)) {
          Object.defineProperty(record, field, {
            configurable: true,
            enumerable: true,
            value,
            writable: true,
          });
        }
      }
    },
  };
}

const storeTotal = ({ every, lookedUp, picked }: StoreReads): number => every + picked + lookedUp;

/** What one change of the write store cost its readers, with `count` readers and `count` writes. */
interface ChangeCost {
  readonly count: number;
  readonly reads: StoreReads;
}

/** Prints what the change cost the readers, named `readers`, at each size and the ratio of the two
 *  costs, and holds the ratio to 2.5. */
function expectCostGrowsWithN(readers: string, small: ChangeCost, large: ChangeCost): void {
  for (const { count, reads } of [small, large]) {
    console.log(
      `N = ${count} ${readers}: write records read: ${reads.every} in whole lists (rows) + ` +
        `${reads.picked} through picks + ${reads.lookedUp} by the store's lookups for picks = ` +
        `${storeTotal(reads)}`
    );
  }
  const ratio = storeTotal(large.reads) / storeTotal(small.reads);
  console.log(
    `${readers}: read at N = 1,000 over read at N = 500: ${storeTotal(large.reads)} / ` +
      `${storeTotal(small.reads)} = ${ratio.toFixed(2)}`
  );
  expect(storeTotal(small.reads)).toBeGreaterThan(0);
  expect(ratio).toBeLessThanOrEqual(2.5);
}

/** The write of the store the change rows change: the first holder's subject's, the save under
 *  the prefix, and the first session's send. */
const CHANGED = 0;

/** Dispatch's verdict on a write, which it is not tried again after: it stays, refused. */
const verdict = new ApiError(400, { code: "INVALID_INPUT", error: "refused" });

/** The subject holder `index` is drawn for, of which the store keeps one write. */
const subjectOf = (index: number): string => `write-state-cost:subject-${index}`;

/** A surface drawn for a subject of its own (`drawnFor`), its keyed write written as a surface
 *  writes it; it puts in `readings` whether a write of its subject it did not press is out in the
 *  store (`keptPending`). */
function SubjectHolder({ index, readings }: { index: number; readings: boolean[] }): null {
  const write = useKeyedWrite({
    drawnFor: subjectOf(index),
    label: (name: string) => `Rename ${index} to ${name}`,
    method: "PATCH",
    mutationKey: holderKey(index),
    subject: () => subjectOf(index),
    write: () => Promise.reject(new Error("this row presses no write")),
  });
  readings[index] = write.keptPending;
  return null;
}

function SubjectHolders({ count, readings }: { count: number; readings: boolean[] }): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(SubjectHolder, { index, key: index, readings })
  );
}

/**
 * Keeps `count` writes out in a store, each of a subject of its own, its request held until the
 * row answers it, as a reload's take-up or another surface's press leaves a write of a subject
 * out. Then draws a holder drawn for each subject (`SubjectHolder`), which reads its subject's
 * write as out and not its own, and has Dispatch refuse the first subject's write: what the store
 * hands its readers from that change until React has drawn it is the cost.
 */
async function costOfSubjectChange(count: number): Promise<ChangeCost> {
  const client = signedInClient();
  const writes = writesOf(client);
  /** What refuses each write's request, held until the row answers it. */
  const refusers: ((refusal: Error) => void)[] = [];
  /** How each write's press ended: its refusal, or `undefined` for a landing. */
  const ended: Promise<unknown>[] = [];
  for (let index = 0; index < count; index += 1) {
    const answer = Promise.withResolvers<unknown>();
    refusers.push(answer.reject);
    const press = writes.run({
      detail: null,
      kind: plainWrite,
      label: `Rename ${index}`,
      method: "PATCH",
      presentation: "indicator",
      subject: subjectOf(index),
      write: () => answer.promise,
    });
    ended.push(
      press.then(
        () => undefined,
        (refusal: unknown) => refusal
      )
    );
  }
  const readings: boolean[] = [];
  const holders = render(createElement(SubjectHolders, { count, readings }), {
    wrapper: withClient(client),
  });
  try {
    expect(readings).toEqual(Array.from({ length: count }, () => true));
    let refusal: unknown;
    const counted = countStoreReads(writes);
    try {
      await act(async () => {
        refusers[CHANGED]?.(verdict);
        refusal = await ended[CHANGED];
      });
    } finally {
      counted.stop();
    }
    expect(refusal).toBeInstanceOf(ApiError);
    expect(readings).toEqual(Array.from({ length: count }, (_, index) => index !== CHANGED));
    return { count, reads: counted.reads };
  } finally {
    holders.unmount();
    writes.clear();
    client.clear();
  }
}

/** The name every comment edit's save sits beneath, followed by the comment's id: the prefix each
 *  thread card reads its comments' held edits under (`ThreadCard`'s `COMMENT_EDIT_SEND_KEY`). */
const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

/** A thread card's reader of its comments' held edits (`useHeldSendsUnder`); it puts in
 *  `readings` how the first of them stands. */
function HeldEditsReader({
  index,
  readings,
}: {
  index: number;
  readings: (string | undefined)[];
}): null {
  readings[index] = useHeldSendsUnder(COMMENT_EDIT_SEND_KEY)[0]?.status;
  return null;
}

function HeldEditsReaders({
  count,
  readings,
}: {
  count: number;
  readings: (string | undefined)[];
}): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(HeldEditsReader, { index, key: index, readings })
  );
}

/**
 * Makes `count` writes in a store as thread cards make them: first the save of one comment's edit
 * under the prefix (`HeldSends.send`), its host's save held until the row answers it, then a read
 * mark of each other thread, a quiet write on its thread's line as `useSendMarkOnce` makes one,
 * its request held unanswered. Then draws `count` readers of the prefix (`HeldEditsReader`), each
 * reading the save as out, and has Dispatch refuse the save: what the store hands its readers from
 * that change until React has drawn it is the cost.
 */
async function costOfPrefixChange(count: number): Promise<ChangeCost> {
  const client = signedInClient();
  const writes = writesOf(client);
  const save = Promise.withResolvers<unknown>();
  heldSends(client).send([...COMMENT_EDIT_SEND_KEY, `comment-${CHANGED}`], {
    anchor: undefined,
    ask: { multiple: false, options: [], urgency: "med" },
    draft: { body: "Edited", replacement: "" },
    edit: {
      base: "Written",
      blocks: undefined,
      id: `comment-${CHANGED}`,
      ifMatch: '"1"',
      save: () => save.promise,
    },
    kind: "comment",
    owner: { issueKey: "CORE-1", kind: "issue" },
    plainDelivery: "steer",
    replyTo: null,
    sendKey: "send-edit",
  });
  /** The answer to each read mark's request, which never comes. */
  const unanswered = Promise.withResolvers<never>().promise;
  for (let index = CHANGED + 1; index < count; index += 1) {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Read mark",
        presentation: "quiet",
        request: {
          body: { read_through: "2026-12-10T00:00:00Z" },
          method: "PUT",
          path: `/api/v1/me/threads/thread-${index}/read`,
        },
        target: `thread-read:thread-${index}`,
        write: () => unanswered,
      })
      .catch(() => {});
  }
  const refused = Promise.withResolvers<void>();
  const stopHearing = writes.onOutcome((outcome) => {
    if (outcome.kind === "refused") refused.resolve();
  });
  const readings: (string | undefined)[] = [];
  const readers = render(createElement(HeldEditsReaders, { count, readings }), {
    wrapper: withClient(client),
  });
  try {
    expect(readings).toEqual(Array.from({ length: count }, () => "sending"));
    const counted = countStoreReads(writes);
    try {
      await act(async () => {
        save.reject(verdict);
        await refused.promise;
      });
    } finally {
      counted.stop();
    }
    expect(readings).toEqual(Array.from({ length: count }, () => "refused"));
    return { count, reads: counted.reads };
  } finally {
    stopHearing();
    readers.unmount();
    writes.clear();
    client.clear();
  }
}

test("one write-store change with N write holders, each drawn for a subject of its own and keeping one write of that subject, makes the store's readers read at most 2.5 times as many write records at N = 1,000 as at N = 500", async () => {
  const small = await costOfSubjectChange(500);
  const large = await costOfSubjectChange(1000);
  expectCostGrowsWithN("holders each drawn for a subject", small, large);
});

test("one write-store change with N readers of one key prefix and N writes, one of them under that prefix, makes the store's readers read at most 2.5 times as many write records at N = 1,000 as at N = 500", async () => {
  const small = await costOfPrefixChange(500);
  const large = await costOfPrefixChange(1000);
  expectCostGrowsWithN("readers of the comment-edit prefix", small, large);
});

const sessionOf = (index: number): string => `write-state-cost-session-${index}`;

/** Each session reads its own held sends, through the same hook as `useSessionSends`. */
function SessionReader({
  index,
  readings,
}: {
  index: number;
  readings: (readonly string[])[];
}): null {
  readings[index] = useHeldSendsTo(sessionOf(index)).map((send) => send.status);
  return null;
}

function SessionReaders({
  count,
  readings,
}: {
  count: number;
  readings: (readonly string[])[];
}): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(SessionReader, { index, key: index, readings })
  );
}

/** Sends one message to each session, draws a reader of each session's sends, then has Dispatch
 *  refuse the first message. Counts what the readers read through the resulting React commit. */
async function costOfSessionChange(count: number): Promise<ChangeCost> {
  const client = signedInClient();
  const writes = writesOf(client);
  const held = heldSends(client);
  const first = Promise.withResolvers<never>();
  const unanswered = Promise.withResolvers<never>().promise;
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation((sessionId) =>
    sessionId === sessionOf(CHANGED) ? first.promise : unanswered
  );
  const refused = Promise.withResolvers<void>();
  const stopHearing = writes.onOutcome((outcome) => {
    if (outcome.kind === "refused") refused.resolve();
  });
  const readings: (readonly string[])[] = [];
  let readers: { readonly unmount: () => void } | undefined;
  try {
    for (let index = 0; index < count; index += 1) {
      expect(
        held.send(["agent-composer", sessionOf(index)], {
          anchor: undefined,
          ask: { multiple: false, options: [], urgency: "med" },
          draft: { body: `Message ${index}`, replacement: "" },
          edit: undefined,
          kind: "comment",
          owner: { kind: "session", sessionId: sessionOf(index) },
          plainDelivery: "steer",
          replyTo: null,
          sendKey: `send-session-${index}`,
        })
      ).toBe(true);
    }
    const allOut = () => createAgentMessage.mock.calls.length === count;
    await until("every session's message is out", allOut);
    readers = render(createElement(SessionReaders, { count, readings }), {
      wrapper: withClient(client),
    });
    expect(readings).toEqual(Array.from({ length: count }, () => ["sending"]));
    const counted = countStoreReads(writes);
    try {
      await act(async () => {
        first.reject(verdict);
        await refused.promise;
      });
    } finally {
      counted.stop();
    }
    expect(readings).toEqual(
      Array.from({ length: count }, (_, index) => [index === CHANGED ? "refused" : "sending"])
    );
    return { count, reads: counted.reads };
  } finally {
    stopHearing();
    readers?.unmount();
    writes.clear();
    client.clear();
    createAgentMessage.mockRestore();
  }
}

test("one composer-send change with N readers of N sessions and N composer sends, one to each session, makes the readers read at most 2.5 times as many write records at N = 1,000 as at N = 500", async () => {
  const small = await costOfSessionChange(500);
  const large = await costOfSessionChange(1000);
  expectCostGrowsWithN("readers of their own session's sends", small, large);
});
