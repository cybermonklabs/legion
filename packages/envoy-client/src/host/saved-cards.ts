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
import { daemonLines, HANDLED_ELSEWHERE } from "./session-mail-words";

const AGAIN_MS = 5_000;

export interface SavedCardsSetup {
  readonly mail: () => Promise<OpenRecord & { readonly hold: StoreHold }>;
  readonly harness: SessionMailHarness;
  readonly clock: NativeClock;
  readonly view: () => Promise<RecordView>;
  readonly isWaiting: (identity: HandledIdentity) => boolean;
  readonly log: (line: string) => void;
}

export function showSavedCards(setup: SavedCardsSetup): { close(): Promise<void> } {
  const { clock, harness, log } = setup;
  const now = (): number => Math.floor(clock.now());
  const closing = new AbortController();
  const { signal } = closing;
  const waiting = new Set<Placed<DurableEffect>>();

  const failed = (error: unknown): void => {
    if (!signal.aborted) log(`envoy: a saved card was not shown: ${messageFor(error)}`);
  };
  const untilDone = async (attempt: () => Promise<unknown>): Promise<void> => {
    while (!signal.aborted) {
      try {
        await attempt();
        return;
      } catch (error) {
        failed(error);
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      const cancel = clock.setTimer(AGAIN_MS, resolve);
      await bound(promise, signal).finally(cancel);
    }
  };
  const place = ({ envelope, from, identity, subject }: SavedCard, sessionId: string) => {
    const rendered = renderInbound(
      JSON.stringify(envelope),
      from ?? sessionId,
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
        lines: [...daemonLines(subject), HANDLED_ELSEWHERE],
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
  const showAll = async (): Promise<void> => {
    const { binding, hold, records } = await setup.mail();
    const { owed } = await setup.view();
    const coordinator = createDeliveryCoordinator({ records, now, hold });
    for (const card of owed.flatMap((saved) => savedCardOf(saved) ?? [])) {
      const { id: messageId, identity, storedAt: logStoredAt } = card;
      if (setup.isWaiting(identity)) continue;
      const show = () =>
        coordinator.deliver({
          binding,
          identity,
          signal,
          effect: () => place(card, binding.sessionId),
          facts: () => ({ messageId, logStoredAt }),
        });
      untilDone(() => bound(show().effect, signal)).catch(failed);
    }
  };
  untilDone(showAll).catch(failed);

  return {
    async close() {
      closing.abort(new DOMException("the session left the relay", "AbortError"));
      await Promise.allSettled([...waiting].map((placed) => placed.takeBack()));
    },
  };
}
