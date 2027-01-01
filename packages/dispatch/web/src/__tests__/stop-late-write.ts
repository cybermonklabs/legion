import { expect } from "bun:test";
import type { MutationKey, QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { ApiError } from "../api/client";
import type { ReplyTarget } from "../features/conversation/composer-model";
import { heldSends } from "../features/conversation/held-sends";
import type { SentRequest } from "../features/conversation/send-request";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { writesOf } from "../features/writes/write-store";
import { onFakeClock, onRealTurns, tick } from "./fake-clock";

export async function stopTheLateWrite(queryClient: QueryClient): Promise<void> {
  await tick(SEND_DEADLINE_MS + 1_000);
  const [late] = writesOf(queryClient).rows();
  expect(late?.status).toBe("late");
  act(() => {
    writesOf(queryClient).stop(late?.id ?? 0);
  });
  await tick(60_000);
}

export async function untilAttempted(
  upload: { readonly mock: { readonly calls: readonly unknown[] } },
  calls: number
): Promise<void> {
  await onRealTurns(
    () => upload.mock.calls.length >= calls,
    `the press's file kept and its upload attempted ${calls} times`
  );
}

export const heldDraftWords = {
  refused: "Dispatch refused",
  stopped: "the reader stopped",
  typed: "never sent",
} as const;

export function sentRequest(
  body: string,
  replyTo: ReplyTarget | null,
  fields: Partial<Omit<SentRequest, "draft" | "replyTo">> = {}
): SentRequest {
  return {
    anchor: undefined,
    ask: { multiple: false, options: [], urgency: "med" },
    draft: { body, replacement: "" },
    edit: undefined,
    kind: "comment",
    owner: { issueKey: "CORE-1", kind: "issue" },
    plainDelivery: "steer",
    replyTo,
    sendKey: "stopped-send",
    ...fields,
  };
}

export interface MockedWrite {
  mockRejectedValue(value: unknown): unknown;
}

export async function stopSend(
  queryClient: QueryClient,
  mutationKey: MutationKey,
  request: SentRequest,
  writes: readonly MockedWrite[]
): Promise<void> {
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
  for (const write of writes) write.mockRejectedValue(down);
  await onFakeClock(async () => {
    act(() => {
      heldSends(queryClient).send(mutationKey, request);
    });
    await stopTheLateWrite(queryClient);
  });
}

export async function stopReplySend(
  queryClient: QueryClient,
  createComment: MockedWrite,
  mutationKey: MutationKey,
  body: string,
  replyTo: ReplyTarget
): Promise<void> {
  await stopSend(queryClient, mutationKey, sentRequest(body, replyTo), [createComment]);
}
