import { type MutationKey, QueryClient } from "@tanstack/react-query";

import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { ApiError } from "../../api/client";
import { Writes } from "../writes/write-store";
import { HeldSends } from "./held-sends";
import type { SentRequest } from "./send-request";

export const request: SentRequest = {
  anchor: undefined,
  ask: { multiple: false, options: [], urgency: "med" },
  draft: { body: "Held", replacement: "" },
  edit: undefined,
  kind: "comment",
  owner: { issueKey: "CORE-1", kind: "issue" },
  plainDelivery: "steer",
  replyTo: null,
  sendKey: "send-0",
};

export const agentSend: SentRequest = {
  ...request,
  draft: { body: "Status please", replacement: "" },
  owner: { kind: "session", sessionId: "planner-session" },
  sendKey: "send-1",
};

export const agentKey: MutationKey = ["agent-composer", "planner-session"];

export const verdict = new ApiError(400, { code: "COMMENT_INPUT", error: "the body is empty" });

export function signedIn(login = "alice"): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

export function heldOf(tab = keptTab(), client = signedIn(), unload?: EventTarget) {
  const writes = new Writes(client, tab.page(unload), memoryFiles());
  return { held: new HeldSends(writes), writes };
}
