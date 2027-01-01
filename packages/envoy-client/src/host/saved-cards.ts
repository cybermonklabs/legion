import { renderInbound } from "../delivery";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import type { HandledIdentity } from "./identity";
import { bound, createDeliveryCoordinator, type StoreHold } from "./record-delivery";
import type { DurableEffect, RecordView } from "./records";
import { inConversation, refusedFor, type SavedCard, savedCardOf } from "./saved-card";
import {
  NeverShownError,
  type OpenRecord,
  type Placed,
  type SessionMailHarness,
} from "./session-mail-host";
import { HANDLED_ELSEWHERE } from "./session-mail-words";

const AGAIN_MS = 5_000;

export interface SavedCardsSetup extends OpenRecord {
  readonly hold: StoreHold;
  readonly harness: SessionMailHarness;
  readonly clock: NativeClock;
  readonly view: () => Promise<RecordView>;
  readonly isWaiting: (identity: HandledIdentity) => boolean;
  readonly log: (line: string) => void;
}

/** Shows on the relay the saved cards that no native path of this process still shows. */
export function showSavedCards(setup: SavedCardsSetup): { close(): Promise<void> } {
  const { binding, clock, harness, hold, log, records } = setup;
  const now = (): number => Math.floor(clock.now());
  const closing = new AbortController();
  const { signal } = closing;
  const coordinator = createDeliveryCoordinator({ records, now, hold });
  const waiting = new Set<Placed<DurableEffect>>();

  const failed = (error: unknown): void => {
    if (!signal.aborted) log(`envoy: a saved card was not shown: ${messageFor(error)}`);
  };
  const place = ({ envelope, from, identity, subject }: SavedCard) => {
    const rendered = renderInbound(
      JSON.stringify(envelope),
      from ?? binding.sessionId,
      subject,
      undefined,
      { skipNothing: harness.showsEveryEvent?.() === true, namesRoleProject: true }
    );
    const placed = harness.show(
      {
        identity,
        rendered,
        subject,
        role: undefined,
        isDaemonInstruction: false,
        lines: [HANDLED_ELSEWHERE],
        startsTurn: false,
      },
      async () => undefined
    );
    waiting.add(placed);
    const effect = placed.effect.then(inConversation).catch((error: unknown) => {
      if (error instanceof NeverShownError) return refusedFor(error.message);
      throw error;
    });
    return { admitted: placed.admitted, effect: effect.finally(() => waiting.delete(placed)) };
  };
  const show = async (card: SavedCard): Promise<void> => {
    const { id: messageId, identity, storedAt: logStoredAt } = card;
    while (!signal.aborted) {
      try {
        const work = coordinator.deliver({
          binding,
          identity,
          signal,
          effect: () => place(card),
          facts: () => ({ messageId, logStoredAt }),
        });
        return void (await bound(work.effect, signal));
      } catch (error) {
        failed(error);
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      const cancel = clock.setTimer(AGAIN_MS, resolve);
      await bound(promise, signal).finally(cancel);
    }
  };
  const showAll = async (): Promise<void> => {
    for (const saved of (await setup.view()).owed) {
      const card = savedCardOf(saved);
      if (card !== undefined && !setup.isWaiting(card.identity)) show(card).catch(failed);
    }
  };
  showAll().catch(failed);

  return {
    async close() {
      closing.abort(new DOMException("the session left the relay", "AbortError"));
      await Promise.allSettled([...waiting].map((placed) => placed.takeBack()));
    },
  };
}
