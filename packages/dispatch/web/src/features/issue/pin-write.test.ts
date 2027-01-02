import { expect, spyOn, test } from "bun:test";
import type { MarkUpdatesV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { settle } from "../../__tests__/fake-clock";
import { ApiError, api, NetworkError } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { PinnedItemV2, UserIssueState, UserState } from "../../api/types";
import { writesOf } from "../writes/useWrites";
import { applyPinStateOperation, writePin } from "./pin-write";
import { isPinned, pinnedConversations, pinnedItemOf } from "./pins";

function ask(id: string): PinnedItemV2 {
  return { id, kind: "ask" };
}

function signedIn(login: string): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

const fresh: UserIssueState = { pinned_items: [], last_read_seq: 0, pinned: false, seq: 0 };

async function nextPinAfter(end: (client: QueryClient) => void) {
  const client = signedIn("alice");
  const getIssueState = spyOn(api, "getIssueState").mockResolvedValue(fresh);
  const put = spyOn(api, "putIssueState")
    .mockResolvedValueOnce({ updated: 1 })
    .mockRejectedValueOnce(new NetworkError("/api/v2/me/marks", new TypeError()));
  try {
    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    writePin(client, "CORE-1", { id: "ask:b", op: "pin" });
    await settle();
    expect(put).toHaveBeenCalledTimes(2);
    end(client);
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "bob" });
    put.mockResolvedValue({ updated: 1 });
    writePin(client, "CORE-1", { id: "ask:c", op: "pin" });
    await settle();
    return put.mock.calls.at(-1)?.[1];
  } finally {
    writesOf(client).clear();
    getIssueState.mockRestore();
    put.mockRestore();
  }
}

// If this test fails because it is brittle, delete it.
test("a message's pin is its comment's: it reads as pinned, is listed once and is taken out", () => {
  const message = pinnedItemOf("message:post");
  expect(isPinned([message], "comment:post")).toBe(true);
  expect(pinnedConversations([message, ask("a")])).toEqual([
    { id: "post", kind: "comment" },
    { id: "a", kind: "ask" },
  ]);
  expect(applyPinStateOperation([message], { id: "comment:post", op: "pin" })).toEqual([message]);
  expect(applyPinStateOperation([message, ask("a")], { id: "message:post", op: "unpin" })).toEqual([
    ask("a"),
  ]);
});

// If this test fails because it is brittle, delete it.
test("another sign-in lets go of the last pin's answer", async () => {
  let rolledBack = false;
  const sent = await nextPinAfter((client) => {
    const invalidate = spyOn(client, "invalidateQueries");
    writesOf(client).signedIn("bob");
    rolledBack = invalidate.mock.calls.some(
      ([filters]) => JSON.stringify(filters?.queryKey) === '["user-state"]'
    );
    invalidate.mockRestore();
  });
  expect(rolledBack).toBe(true);
  expect(sent).toEqual({ pinned_items: [ask("c")], seq: 1 });
});

test("a sign-out lets go of the last pin's answer", async () => {
  const sent = await nextPinAfter((client) => writesOf(client).clear());
  expect(sent).toEqual({ pinned_items: [ask("c")], seq: 1 });
});

function heldStateReads() {
  const asked: ReturnType<typeof Promise.withResolvers<UserState>>[] = [];
  const getMyState = spyOn(api, "getMyState").mockImplementation(() => {
    const read = Promise.withResolvers<UserState>();
    asked.push(read);
    return read.promise;
  });
  const getIssueState = spyOn(api, "getIssueState").mockResolvedValue(fresh);
  return {
    asked,
    getMyState,
    restore: () => {
      getMyState.mockRestore();
      getIssueState.mockRestore();
    },
  };
}

function readStates(client: QueryClient): () => void {
  return new QueryObserver(client, userStateQuery()).subscribe(() => {});
}

function readStatesAgain(client: QueryClient): void {
  void client.invalidateQueries({ queryKey: userStateQuery().queryKey });
}

function shown(client: QueryClient): UserIssueState | undefined {
  return client.getQueryData<UserState>(userStateQuery().queryKey)?.["CORE-1"];
}

const pinAnswer: UserIssueState = { ...fresh, pinned_items: [ask("a")], seq: 1 };

test("a read asked before a pin's answer does not unpin the item when it answers", async () => {
  const client = signedIn("alice");
  const reads = heldStateReads();
  const write = Promise.withResolvers<MarkUpdatesV2>();
  const put = spyOn(api, "putIssueState").mockReturnValue(write.promise);
  const stopReading = readStates(client);
  try {
    await settle();
    reads.asked[0]?.resolve({ "CORE-1": fresh });
    await settle();

    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    await settle();
    expect(put).toHaveBeenCalledTimes(1);

    readStatesAgain(client);
    await settle();
    expect(reads.asked).toHaveLength(2);

    write.resolve({ updated: 1 });
    await settle();
    expect(shown(client)).toEqual(pinAnswer);
    reads.asked[1]?.resolve({ "CORE-1": fresh });
    await settle();
    expect(shown(client)).toEqual(pinAnswer);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.restore();
    put.mockRestore();
  }
});

test("a read asked before a pin press does not unpin the item when it answers", async () => {
  const client = signedIn("alice");
  const reads = heldStateReads();
  const write = Promise.withResolvers<MarkUpdatesV2>();
  const put = spyOn(api, "putIssueState").mockReturnValue(write.promise);
  const stopReading = readStates(client);
  try {
    await settle();
    reads.asked[0]?.resolve({ "CORE-1": fresh });
    await settle();
    readStatesAgain(client);
    await settle();
    expect(reads.asked).toHaveLength(2);

    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    expect(shown(client)?.pinned_items).toEqual([ask("a")]);
    await settle();
    expect(put).toHaveBeenCalledTimes(1);

    reads.asked[1]?.resolve({ "CORE-1": fresh });
    await settle();
    expect(shown(client)?.pinned_items).toEqual([ask("a")]);

    write.resolve({ updated: 1 });
    await settle();
    expect(shown(client)).toEqual(pinAnswer);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.restore();
    put.mockRestore();
  }
});

test("a read asked while a pin is out waits until the pin is decided", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const reads = heldStateReads();
  const write = Promise.withResolvers<MarkUpdatesV2>();
  const put = spyOn(api, "putIssueState").mockReturnValue(write.promise);
  const stopReading = readStates(client);
  try {
    await settle();
    reads.asked[0]?.resolve({ "CORE-1": fresh });
    await settle();

    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    await settle();
    expect(put).toHaveBeenCalledTimes(1);

    readStatesAgain(client);
    await settle();
    expect(reads.getMyState).toHaveBeenCalledTimes(1);
    expect(shown(client)?.pinned_items).toEqual([ask("a")]);

    write.resolve({ updated: 1 });
    await settle();
    expect(shown(client)).toEqual(pinAnswer);

    expect(reads.getMyState).toHaveBeenCalledTimes(2);
    const after: UserState = { "CORE-1": pinAnswer, "CORE-2": { ...fresh, last_read_seq: 4 } };
    reads.asked[1]?.resolve(after);
    await settle();
    expect(client.getQueryData<UserState>(userStateQuery().queryKey)).toEqual(after);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.restore();
    put.mockRestore();
  }
});

test("of two quick presses on one pin the later stands, also when the first one's event comes between", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const reads = heldStateReads();
  const writes = [
    Promise.withResolvers<MarkUpdatesV2>(),
    Promise.withResolvers<MarkUpdatesV2>(),
  ] as const;
  const put = spyOn(api, "putIssueState")
    .mockReturnValueOnce(writes[0].promise)
    .mockReturnValueOnce(writes[1].promise);
  const stopReading = readStates(client);
  try {
    await settle();
    reads.asked[0]?.resolve({ "CORE-1": fresh });
    await settle();

    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    writePin(client, "CORE-1", { id: "ask:a", op: "unpin" });
    await settle();
    writes[0].resolve({ updated: 1 });
    readStatesAgain(client);
    await settle();
    for (const read of reads.asked.slice(1)) read.resolve({ "CORE-1": pinAnswer });
    await settle();
    expect(shown(client)?.pinned_items).toEqual([]);

    writes[1].resolve({ updated: 1 });
    await settle();
    expect(put.mock.calls.map(([, input]) => input)).toEqual([
      { pinned_items: [ask("a")], seq: 1 },
      { pinned_items: [], seq: 2 },
    ]);
    const after = { "CORE-1": { ...fresh, seq: 2 } };
    for (const read of reads.asked) read.resolve(after);
    await settle();
    expect(shown(client)).toEqual(after["CORE-1"]);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.restore();
    put.mockRestore();
  }
});

test("a pin refused because the mark changed is sent again on the stored mark, once", async () => {
  const client = signedIn("alice");
  const reads = heldStateReads();
  const stored = { id: "CORE-1", kind: "issue" as const, pinned_items: [ask("b")], seq: 4 };
  const refusal = new ApiError(409, {
    code: "PRECONDITION_FAILED",
    error: "the mark changed",
    state: stored,
  });
  const put = spyOn(api, "putIssueState").mockRejectedValueOnce(refusal).mockRejectedValue(refusal);
  try {
    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    await settle();
    expect(put.mock.calls.map(([, input]) => input)).toEqual([
      { pinned_items: [ask("a")], seq: 1 },
      { pinned_items: [ask("b"), ask("a")], seq: 5 },
    ]);
    const keys = put.mock.calls.map(([, , bounds]) => bounds.key);
    expect(new Set(keys).size).toBe(2);
    expect(
      writesOf(client)
        .rows()
        .map(({ status }) => status)
    ).toEqual(["refused"]);
  } finally {
    writesOf(client).clear();
    reads.restore();
    put.mockRestore();
  }
});
