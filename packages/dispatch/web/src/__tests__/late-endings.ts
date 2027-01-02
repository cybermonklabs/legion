import type { QueryClient } from "@tanstack/react-query";

import { NetworkError, type SentRequest, type WriteBounds, type WriteMethod } from "../api/client";
import { leftOpenBy, SendStoppedError } from "../features/writes/keyed-write";
import { writesOf } from "../features/writes/write-store";
import { tick } from "./fake-clock";
import { refusedBeforeKey } from "./refused-before-key";
import { stopTheLateWrite } from "./stop-late-write";

export interface EndedWrite {
  mockImplementation(answer: (...sent: unknown[]) => Promise<never>): unknown;
}

function boundsOf(sent: readonly unknown[]): WriteBounds | undefined {
  return sent.find(
    (each): each is WriteBounds => typeof each === "object" && each !== null && "sent" in each
  );
}

export function lostThenRefused(
  path: string,
  method: WriteMethod = "POST"
): (...sent: unknown[]) => Promise<never> {
  let lost = false;
  return (...sent) => {
    if (lost) return Promise.reject(refusedBeforeKey());
    lost = true;
    boundsOf(sent)?.sent?.({ method, path });
    return Promise.reject(new NetworkError(path, new TypeError("Failed to fetch")));
  };
}

export async function refuseBeforeKey(queryClient: QueryClient, write: EndedWrite): Promise<void> {
  await tick(0);
  const writes = writesOf(queryClient);
  const out = writes.rows().find(({ status }) => status !== "refused");
  const unnamed: SentRequest =
    out?.keyed === false ? { method: "PUT", path: "/" } : { method: "POST", path: "/" };
  const { method, path } = (out === undefined ? undefined : writes.requestOf(out.id)) ?? unnamed;
  write.mockImplementation((...sent) => {
    boundsOf(sent)?.sent?.({ method, path });
    return Promise.reject(new NetworkError(path, new TypeError("Failed to fetch")));
  });
  await tick(2_000);
  write.mockImplementation(() => Promise.reject(refusedBeforeKey()));
  await tick(10_000);
}

export interface LateEnding {
  readonly end: (queryClient: QueryClient, write: EndedWrite) => Promise<void>;
  readonly stopped: Error;
}

export const lateEndings: [string, LateEnding][] = [
  ["the reader stopped", { end: stopTheLateWrite, stopped: new SendStoppedError() }],
  [
    "Dispatch refused before it read the key",
    { end: refuseBeforeKey, stopped: leftOpenBy(refusedBeforeKey(), "under-key") },
  ],
];
