import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { settle } from "../../__tests__/fake-clock";
import { api, NetworkError } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { UserIssueState, UserState } from "../../api/types";
import { writesOf } from "../writes/write-store";
import { applyPinStateOperation, writePin } from "./pin-write";
import { isPinnedConversation, pinnedConversations, pinnedItemMarker } from "./pins";

function signedIn(login: string): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

const fresh: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

async function nextPinAfter(end: (client: QueryClient) => void) {
  const client = signedIn("alice");
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": fresh });
  const alicesAnswer: UserIssueState = { ...fresh, dismissed: [pinnedItemMarker("ask:a")], seq: 1 };
  const put = spyOn(api, "putIssueState")
    .mockResolvedValueOnce(alicesAnswer)
    .mockRejectedValueOnce(new NetworkError("/api/v1/me/issues/CORE-1/state", new TypeError()));
  try {
    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    writePin(client, "CORE-1", { id: "ask:b", op: "pin" });
    await settle();
    expect(put).toHaveBeenCalledTimes(2);
    end(client);
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "bob" });
    put.mockResolvedValue({ ...fresh, seq: 1 });
    writePin(client, "CORE-1", { id: "ask:c", op: "pin" });
    await settle();
    return put.mock.calls.at(-1)?.[1];
  } finally {
    writesOf(client).clear();
    getMyState.mockRestore();
    put.mockRestore();
  }
}

// If this test fails because it is brittle, delete it.
test("a message's pin is its comment's: it reads as pinned, is listed once and is taken out", () => {
  const message = pinnedItemMarker("message:post");
  const comment = pinnedItemMarker("comment:post");
  const ask = pinnedItemMarker("ask:a");
  expect(isPinnedConversation([message], "comment:post")).toBe(true);
  expect(pinnedConversations([message, ask, comment])).toEqual([
    { id: "post", kind: "comment" },
    { id: "a", kind: "ask" },
  ]);
  expect(applyPinStateOperation([message], { id: "comment:post", op: "pin" })).toEqual([message]);
  expect(
    applyPinStateOperation([message, ask, comment], { id: "comment:post", op: "unpin" })
  ).toEqual([ask]);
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
  expect(sent).toEqual({ dismissed: [pinnedItemMarker("ask:c")], seq: 1 });
});

test("a sign-out lets go of the last pin's answer", async () => {
  const sent = await nextPinAfter((client) => writesOf(client).clear());
  expect(sent).toEqual({ dismissed: [pinnedItemMarker("ask:c")], seq: 1 });
});

function heldStateReads() {
  const asked: ReturnType<typeof Promise.withResolvers<UserState>>[] = [];
  const getMyState = spyOn(api, "getMyState").mockImplementation(() => {
    const read = Promise.withResolvers<UserState>();
    asked.push(read);
    return read.promise;
  });
  return { asked, getMyState };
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

const pinAnswer: UserIssueState = { ...fresh, dismissed: [pinnedItemMarker("ask:a")], seq: 1 };

test("a read asked before a pin's answer does not unpin the item when it answers", async () => {
  const client = signedIn("alice");
  const reads = heldStateReads();
  const write = Promise.withResolvers<UserIssueState>();
  const put = spyOn(api, "putIssueState").mockReturnValue(write.promise);
  const stopReading = readStates(client);
  try {
    await settle();
    reads.asked[0]?.resolve({ "CORE-1": fresh });
    await settle();

    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    await settle();
    reads.asked[1]?.resolve({ "CORE-1": fresh });
    await settle();
    expect(put).toHaveBeenCalledTimes(1);

    readStatesAgain(client);
    await settle();
    expect(reads.asked).toHaveLength(3);

    write.resolve(pinAnswer);
    await settle();
    expect(shown(client)).toEqual(pinAnswer);
    reads.asked[2]?.resolve({ "CORE-1": fresh });
    await settle();
    expect(shown(client)).toEqual(pinAnswer);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.getMyState.mockRestore();
    put.mockRestore();
  }
});

test("a read asked before a pin press does not unpin the item when it answers", async () => {
  const client = signedIn("alice");
  const reads = heldStateReads();
  const write = Promise.withResolvers<UserIssueState>();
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
    expect(shown(client)?.dismissed).toEqual([pinnedItemMarker("ask:a")]);
    await settle();
    reads.asked.at(-1)?.resolve({ "CORE-1": fresh });
    await settle();
    expect(put).toHaveBeenCalledTimes(1);

    reads.asked[1]?.resolve({ "CORE-1": fresh });
    await settle();
    expect(shown(client)?.dismissed).toEqual([pinnedItemMarker("ask:a")]);

    write.resolve(pinAnswer);
    await settle();
    expect(shown(client)).toEqual(pinAnswer);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.getMyState.mockRestore();
    put.mockRestore();
  }
});

test("a read asked while a pin is out waits until the pin is decided", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const reads = heldStateReads();
  const write = Promise.withResolvers<UserIssueState>();
  const put = spyOn(api, "putIssueState").mockReturnValue(write.promise);
  const stopReading = readStates(client);
  try {
    await settle();
    reads.asked[0]?.resolve({ "CORE-1": fresh });
    await settle();

    writePin(client, "CORE-1", { id: "ask:a", op: "pin" });
    await settle();
    reads.asked[1]?.resolve({ "CORE-1": fresh });
    await settle();
    expect(put).toHaveBeenCalledTimes(1);

    readStatesAgain(client);
    await settle();
    expect(reads.getMyState).toHaveBeenCalledTimes(2);
    expect(shown(client)?.dismissed).toEqual([pinnedItemMarker("ask:a")]);

    write.resolve(pinAnswer);
    await settle();
    expect(shown(client)).toEqual(pinAnswer);

    expect(reads.getMyState).toHaveBeenCalledTimes(3);
    const after: UserState = { "CORE-1": pinAnswer, "CORE-2": { ...fresh, last_read_seq: 4 } };
    reads.asked[2]?.resolve(after);
    await settle();
    expect(client.getQueryData<UserState>(userStateQuery().queryKey)).toEqual(after);
  } finally {
    stopReading();
    writesOf(client).clear();
    reads.getMyState.mockRestore();
    put.mockRestore();
  }
});
