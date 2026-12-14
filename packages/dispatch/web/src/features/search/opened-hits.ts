import type { SearchOpenedHitInput } from "@legion/contracts";

import { ApiError, api } from "../../api/client";
import { definePeriod } from "../../lib/periods";
import { newSendKey } from "../../lib/send-key";

/** How long a hit refused as an unknown search waits before it is sent once more: well past the
 *  store of its search's record, which starts once the search has written its answer. */
export const OPENED_HIT_RETRY_MS = 1_000;
const openedHitRetry = definePeriod("openedHitRetry", OPENED_HIT_RETRY_MS);

/** One hit a person opened from the command bar: the hit as the answer the list showed named it
 *  (`kind`, `id`) and its `rank` in that answer - its 1-based place in the answer's `results` plus
 *  the answer's `offset`, not its place on screen - with the record id that answer carried and the
 *  login of the person who opened it. */
export interface OpenedHit extends SearchOpenedHitInput {
  /** The answer's `search_id`, which names the search's record. */
  readonly searchId: string;
  /** The signed-in person (`signedInLogin`), sent as every write's `Dispatch-Login`; undefined
   *  while no one is signed in. */
  readonly login: string | undefined;
}

/** The retries waiting out `OPENED_HIT_RETRY_MS`, one for each hit refused as an unknown search,
 *  kept here so that `resetOpenedHits` can stop them. */
const waiting = new Set<number>();

/** Which run of the page a sending belongs to. `resetOpenedHits` moves it on, so an answer that
 *  lands after a reset arms no retry in the run after it. */
let generation = 0;

/**
 * Reports a hit a person opened from the command bar (`POST /api/v1/search-records/{id}/opened-
 * hits`), so Dispatch's record of the search names the hit the person went on to read. It goes at
 * once, under a key of its own.
 *
 * The sender lives at module level, as long as the page, and not in the bar: opening a hit closes
 * the bar, whose dialog unmounts as it closes, and a send that belonged to the dialog - its retry
 * a second later above all - would go with it.
 *
 * A search stores its record once it has written its answer, on a context of its own, so a hit
 * opened at once can reach Dispatch before its search's record does, and Dispatch refuses it as an
 * unknown search (`404 SEARCH_RECORD_NOT_FOUND`). That refusal alone is sent once more,
 * `OPENED_HIT_RETRY_MS` later, under another new key: Dispatch keeps every answer under its key,
 * a refusal included, so the first key would only replay the refusal. Every other failure - a
 * refusal of any other code, a 404 from a build that serves no such route, a network failure, a
 * 5xx - and a second refusal are dropped with no retry: nothing on the page waits on the report,
 * and the person, who has gone on to the hit, is shown nothing of it.
 */
export function reportOpenedHit(hit: OpenedHit): void {
  void send(hit, generation, true);
}

/** One sending of `hit`, made in run `sentIn` of the page; the `first` arms the one retry. */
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
    }, openedHitRetry());
    waiting.add(retry);
  }
}

/** Stops every retry still waiting, and arms none for a sending still out: the unit-test preload,
 *  after each row, since a retry one row left would be sent in the next. */
export function resetOpenedHits(): void {
  generation += 1;
  for (const retry of waiting) window.clearTimeout(retry);
  waiting.clear();
}
