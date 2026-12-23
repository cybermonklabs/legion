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
import { mutationsByKeyOf } from "../api/pending-writes";
import { heldSends, useHeldSendsTo, useHeldSendsUnder } from "../features/conversation/held-sends";
import { useComposerSend } from "../features/conversation/useComposerSend";
import { useAsksTakenOut } from "../features/inbox/outstanding-answers";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import { plainWrite, type Write, type Writes, writesOf } from "../features/writes/write-store";
import { useSending } from "./useSending";

const SETTLED = 0;

const holderKey = (index: number): readonly unknown[] => ["write-state-cost", `holder-${index}`];

interface Renamed {
  readonly name: string;
}

interface HolderRig {
  readonly drawn: (index: number, press?: (name: string) => void) => void;
  readonly request: (index: number) => Promise<Renamed>;
}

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

function KeyedWriteHolders({ count, rig }: { count: number; rig: HolderRig }): ReactNode {
  return Array.from({ length: count }, (_, index) =>
    createElement(KeyedWriteHolder, { index, key: index, rig })
  );
}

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

interface Reads {
  findAll: number;
  index: number;
}

interface Told {
  readonly event: MutationCacheNotifyEvent;
  readonly reads: Reads;
}

function describeEvent(event: MutationCacheNotifyEvent): string {
  const key = event.mutation?.options.mutationKey;
  const of = key === undefined ? "" : ` of ${hashKey(key)}`;
  return event.type === "updated" ? `updated (${event.action.type})${of}` : `${event.type}${of}`;
}

function isSettleOf(event: MutationCacheNotifyEvent, index: number): boolean {
  const key = event.mutation?.options.mutationKey;
  return (
    event.type === "updated" &&
    event.action.type === "success" &&
    key !== undefined &&
    hashKey(key) === hashKey(holderKey(index))
  );
}

function countReads(client: QueryClient) {
  const cache = client.getMutationCache();
  const told: Told[] = [];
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
  const index = mutationsByKeyOf(client);
  const read = index.read;
  index.read = (place) => {
    const entries = read.call(index, place);
    if (open !== undefined) open.index += entries.size;
    return entries;
  };
  const stopListening = cache.subscribe((event) => {
    if (open === undefined) throw new Error("the cache told of an event outside its notify");
    told.push({ event, reads: open });
  });

  return {
    stop: () => {
      stopListening();
      cache.notify = notify;
      cache.findAll = findAll;
      index.read = read;
    },
    told,
  };
}

interface SettleCost {
  readonly holders: number;
  readonly told: readonly Told[];
  readonly reads: Reads;
}

async function costOfSettle(holders: number): Promise<SettleCost> {
  const client = signedInClient();
  const wrapper = withClient(client);
  const presses: ((name: string) => void)[] = [];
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

    const counted = countReads(client);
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
    client.clear();
  }
}

const total = ({ findAll, index }: Reads): number => findAll + index;

function describeReads(reads: Reads): string {
  return `${reads.findAll} by findAll + ${reads.index} through the index = ${total(reads)}`;
}

async function expectIncomingReadersSkipUnrelated(): Promise<void> {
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
    const counted = countReads(client);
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

test("one mutation-cache event with N write holders, N readers of pending writes and N cached mutations makes the readers read at most 2.5 times as many mutations at N = 1,000 as at N = 500", async () => {
  const small = await costOfSettle(500);
  const large = await costOfSettle(1000);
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
  const changed = [
    `updated (success) of ${hashKey(holderKey(SETTLED))}`,
    `updated (continue) of ${hashKey(holderKey(SETTLED + 1))}`,
  ];
  const optionsOf = [
    `observerOptionsUpdated of ${hashKey(holderKey(SETTLED))}`,
    `observerOptionsUpdated of ${hashKey(holderKey(SETTLED + 1))}`,
  ];
  for (const { told } of [small, large]) {
    const events = told.map(({ event }) => describeEvent(event));
    const options = events.filter((event) => event.startsWith("observerOptionsUpdated "));
    expect(events.filter((event) => !options.includes(event))).toEqual(changed);
    expect([...options].sort()).toEqual(optionsOf);
  }
  await expectIncomingReadersSkipUnrelated();
});

interface StoreReads {
  every: number;
  picked: number;
  lookedUp: number;
}

function countStoreReads(writes: Writes) {
  const reads: StoreReads = { every: 0, lookedUp: 0, picked: 0 };
  let lookup: Set<Write> | undefined;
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
  const picked: Writes["picked"] = writes.picked;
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
  return {
    reads,
    stop: () => {
      Object.defineProperty(writes, "rows", { configurable: true, value: rows });
      Reflect.deleteProperty(writes, "picked");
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

interface ChangeCost {
  readonly count: number;
  readonly reads: StoreReads;
}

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

const CHANGED = 0;

const verdict = new ApiError(400, { code: "INVALID_INPUT", error: "refused" });

const subjectOf = (index: number): string => `write-state-cost:subject-${index}`;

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

async function costOfSubjectChange(count: number): Promise<ChangeCost> {
  const client = signedInClient();
  const writes = writesOf(client);
  const refusers: ((refusal: Error) => void)[] = [];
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

const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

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
