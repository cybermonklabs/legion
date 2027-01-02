import { afterEach, expect, spyOn, test } from "bun:test";
import type {
  NodeChangedBody,
  NodeOperationsWritten,
  RequirementHasChecksBody,
  NodeOperation as WireOperation,
  WordsChangedBody,
} from "@legion/contracts/dispatch-api-v2";

import { ApiError, api } from "../../api/client";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  type CreateOperation,
  hasChecksOf,
  type NodeOperation,
  type NodeOperationsAnswer,
  nodeChangedOf,
  nodeOperationsRequest,
  readConversationPage,
  sendNodeOperations,
} from "./conversation-wire";
import { samplePage } from "./tree-fixtures";

type Same<Ours, Theirs> = [Ours] extends [Theirs]
  ? [Theirs] extends [Ours]
    ? true
    : false
  : false;

const ANSWER_IS_THE_CONTRACTS: Same<NodeOperationsAnswer, NodeOperationsWritten> = true;
const OPS_ARE_THE_CONTRACTS: Same<(NodeOperation | CreateOperation)["op"], WireOperation["op"]> =
  true;

let restore: (() => void) | undefined;

afterEach(() => {
  restore?.();
  restore = undefined;
});

test("each issue's tree has a cache key of its own", () => {
  expect(conversationTreeKey("CORE-1")).toEqual(["conversation-tree", "CORE-1"]);
  expect(conversationTreeKey("CORE-2")).not.toEqual(conversationTreeKey("CORE-1"));
});

test("a page is read from the issue's tree route in the conversation view, with the cursor when there is one", async () => {
  const calls: unknown[][] = [];
  const get = spyOn(api, "get").mockImplementation((async (...args: unknown[]) => {
    calls.push(args.slice(0, 3));
    return samplePage();
  }) as never);
  restore = () => get.mockRestore();
  const signal = new AbortController().signal;
  await readConversationPage("CORE-1", null, signal);
  await readConversationPage("CORE-1", "after-first", signal);
  expect(calls).toEqual([
    ["/api/v2/issues/{key}/tree", { key: "CORE-1" }, { view: "conversation" }],
    [
      "/api/v2/issues/{key}/tree",
      { key: "CORE-1" },
      { cursor: "after-first", view: "conversation" },
    ],
  ]);
});

test("node operations are one POST to the issue's node-operations route, with the key escaped", () => {
  const ops = [{ node: "dispatch://requirement/r1", op: "settle" }] as const;
  expect(nodeOperationsRequest("CORE 1/x", ops)).toEqual({
    body: { ops },
    method: "POST",
    path: "/api/v2/issues/CORE%201%2Fx/node-operations",
  });
});

test("node operations go out under the press's idempotency key, as a plain keyed write with no invocation headers, and answer the contract's written nodes", async () => {
  expect([ANSWER_IS_THE_CONTRACTS, OPS_ARE_THE_CONTRACTS]).toEqual([true, true]);
  const written: NodeOperationsWritten = {
    nodes: [{ address: "dispatch://requirement/r1", revision: "8", state: "settled" }],
  };
  const sent: { body: unknown; headers: Headers; method?: string; path: string }[] = [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
    input: string | URL | Request,
    init?: RequestInit
  ) => {
    sent.push({
      body: JSON.parse(String(init?.body)),
      headers: new Headers(init?.headers),
      method: init?.method,
      path: new URL(String(input), "http://dispatch.test").pathname,
    });
    return Response.json(written);
  }) as typeof fetch);
  restore = () => fetched.mockRestore();
  const ops: NodeOperation[] = [
    { node: "dispatch://requirement/r1", op: "settle", revision: "7" },
    { node: "dispatch://requirement/r1", op: "set", serves: [] },
  ];
  await expect(sendNodeOperations("CORE-1", ops, { key: "press-1" })).resolves.toEqual(written);
  expect(
    sent.map(({ body, headers, method, path }) => ({
      body,
      digest: headers.get("Dispatch-Invocation-Digest"),
      invocation: headers.get("Dispatch-Invocation-Id"),
      key: headers.get("Idempotency-Key"),
      method,
      path,
    }))
  ).toEqual([
    {
      body: { ops },
      digest: null,
      invocation: null,
      key: "press-1",
      method: "POST",
      path: "/api/v2/issues/CORE-1/node-operations",
    },
  ]);
});

test("a refusal of a node or of a post's or question's words that changed, in either form, or a REQUIREMENT_HAS_CHECKS refusal, is read by the contract's body, and a member of the wrong shape is left out", () => {
  const changed: NodeChangedBody = {
    code: "NODE_CHANGED",
    current_revision: "52",
    error: "The node changed.",
    node: "dispatch://requirement/r1",
  };
  const checked: RequirementHasChecksBody = {
    checks: ["dispatch://check/c1"],
    code: "REQUIREMENT_HAS_CHECKS",
    error: "The requirement has checks.",
  };
  const words: WordsChangedBody = {
    code: "NODE_CHANGED",
    current_words_revision: "7",
    error: "The words changed.",
    node: "dispatch://comment/c1",
  };
  expect(nodeChangedOf(new ApiError(409, changed))).toEqual({
    current_revision: "52",
    node: "dispatch://requirement/r1",
  });
  expect(nodeChangedOf(new ApiError(409, words))).toEqual({
    current_revision: "7",
    node: "dispatch://comment/c1",
  });
  expect(
    nodeChangedOf(new ApiError(409, { ...words, current_words_revision: 7 } as never))
  ).toEqual({ node: "dispatch://comment/c1" });
  expect(
    nodeChangedOf(new ApiError(409, { ...changed, current_revision: 52, node: null } as never))
  ).toEqual({});
  const since = { code: "PRECONDITION_FAILED", error: "The words changed." };
  expect(
    nodeChangedOf(new ApiError(409, { ...since, current: { words_revision: "7" } } as never))
  ).toEqual({ current_revision: "7" });
  for (const current of [undefined, null, "7", { words_revision: 7 }, { document: "a token" }]) {
    expect(nodeChangedOf(new ApiError(409, { ...since, current } as never))).toEqual({});
  }
  expect(nodeChangedOf(new ApiError(409, checked))).toBeUndefined();
  expect(nodeChangedOf(new Error("Failed to fetch"))).toBeUndefined();
  expect(hasChecksOf(new ApiError(409, checked))).toEqual({ checks: ["dispatch://check/c1"] });
  expect(hasChecksOf(new ApiError(409, { ...checked, checks: [3] } as never))).toEqual({});
  expect(hasChecksOf(new ApiError(409, changed))).toBeUndefined();
});
