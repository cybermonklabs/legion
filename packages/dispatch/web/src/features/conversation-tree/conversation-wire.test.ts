import { afterEach, expect, spyOn, test } from "bun:test";

import { api } from "../../api/client";
import {
  conversationTreeKey,
  nodeOperationsRequest,
  readConversationPage,
} from "./conversation-wire";
import { samplePage } from "./tree-fixtures";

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
