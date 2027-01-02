import type { SearchOpenedHitInput } from "@legion/contracts/dispatch-api-internal";

import { ApiError, api } from "../../api/client";
import { newSendKey } from "../../lib/send-key";

export const OPENED_HIT_RETRY_MS = 1_000;

export interface OpenedHit extends SearchOpenedHitInput {
  readonly searchId: string;
  readonly login: string | undefined;
}

const waiting = new Set<number>();

let generation = 0;

export function reportOpenedHit(hit: OpenedHit): void {
  void send(hit, generation, true);
}

async function send(hit: OpenedHit, sentIn: number, first: boolean): Promise<void> {
  const { id, kind, login, rank, searchId } = hit;
  try {
    await api.reportOpenedHit(searchId, { id, kind, rank }, { key: newSendKey(), login });
  } catch (error) {
    const unknownSearch =
      error instanceof ApiError && error.status === 404 && error.code === "SEARCH_RECORD_NOT_FOUND";
    if (!first || !unknownSearch || sentIn !== generation) return;
    const retry = window.setTimeout(() => {
      waiting.delete(retry);
      void send(hit, sentIn, false);
    }, OPENED_HIT_RETRY_MS);
    waiting.add(retry);
  }
}

export function resetOpenedHits(): void {
  generation += 1;
  for (const retry of waiting) window.clearTimeout(retry);
  waiting.clear();
}
