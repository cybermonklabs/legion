import { expect, type Mock } from "bun:test";
import { type MutationKey, QueryClient } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";

import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { keptWriteOf, signedInClient } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds } from "../../api/client";
import { Writes, writesOf } from "../writes/write-store";
import { HeldSends, heldSends } from "./held-sends";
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

type AskRoute = (
  owner: string,
  body: { readonly question: string },
  bounds: WriteBounds
) => Promise<unknown>;

interface EarlierAsk {
  readonly after: Mock<AskRoute>;
  readonly before: Mock<AskRoute>;
  readonly key: string;
  readonly kept: Record<string, unknown>;
}

export async function askKeptByTheEarlierPage(
  mutationKey: MutationKey,
  owner: SentRequest["owner"],
  body: string
): Promise<EarlierAsk> {
  const lists = owner.kind === "issue" ? "issues/*/asks" : "artifacts/*/asks";
  answerRoute<AskRoute>("POST", `/api/*/${lists}`).mockImplementation(
    () => new Promise<never>(() => {})
  );
  const client = signedInClient();
  const writes = writesOf(client);
  const ask: SentRequest = { ...request, draft: { body, replacement: "" }, kind: "ask", owner };
  heldSends(client).send(mutationKey, ask);
  await waitFor(() => expect(writes.rows()[0]?.sent).toBe(true));
  const kept = keptWriteOf(ask.sendKey);
  writes.clear();
  const sent = kept.request as { readonly path: string };
  return {
    after: answerRoute<AskRoute>("POST", `/api/v2/${lists}`),
    before: answerRoute<AskRoute>("POST", `/api/v1/${lists}`),
    key: ask.sendKey,
    kept: { ...kept, request: { ...sent, path: sent.path.replace("/api/v2/", "/api/v1/") } },
  };
}
