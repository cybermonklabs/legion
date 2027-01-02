import { renderInbound } from "../delivery";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import { type HandledIdentity, isSameMessage } from "./identity";
import { bound, createDeliveryCoordinator, type StoreHold, savesOnce } from "./record-delivery";
import { type DurableEffect, hostRecord, type RecordView } from "./records";
import { type Notice, PATH_LOSS } from "./records-native";
import { inConversation, refusedFor, type SavedCard, savedCardOf } from "./saved-card";
import {
  effectOf,
  lineIdentityIn,
  NeverShownError,
  type OpenRecord,
  type Placed,
  type SessionMailHarness,
} from "./session-mail-host";
import { daemonLines, HANDLED_ELSEWHERE } from "./session-mail-words";

const AGAIN_MS = 5_000;

export interface SavedLinesSetup {
  readonly mail: () => Promise<OpenRecord & { readonly hold: StoreHold }>;
  readonly harness: Pick<SessionMailHarness, "note">;
  readonly clock: NativeClock;
  readonly view: () => Promise<RecordView>;
  readonly log: (line: string) => void;
}

export interface SavedCardsSetup extends SavedLinesSetup {
  readonly harness: SessionMailHarness;
  readonly isWaiting: (identity: HandledIdentity) => boolean;
}

export interface SavedLines {
  readonly show: () => void;
  readonly showLosses: () => void;
  readonly close: () => Promise<void>;
}

export interface SavedCards extends SavedLines {
  untilEnded(identity: HandledIdentity): Promise<void> | undefined;
}

function savedLines(setup: SavedLinesSetup) {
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
  const inLine = (placed: Placed<DurableEffect>) => {
    waiting.add(placed);
    const effect = placed.effect.then(inConversation).catch((error: unknown) => {
      if (error instanceof NeverShownError) return refusedFor(error.message);
      throw error;
    });
    return { admitted: placed.admitted, effect: effect.finally(() => waiting.delete(placed)) };
  };
  const mayShow = Promise.withResolvers<void>();
  const showLoss = async ({ id, text }: Notice): Promise<void> => {
    const { binding, hold, records } = await setup.mail();
    const identity = lineIdentityIn(binding.sessionId)(id);
    const { effect } = createDeliveryCoordinator({ records, now, hold }).deliver({
      binding,
      identity,
      signal,
      effect: () => inLine(harness.note({ identity, text })),
    });
    const shown = { noticeId: id, effect: effectOf(await bound(effect, signal)) };
    const saved = [hostRecord(binding, "notice-shown", shown, now(), crypto.randomUUID())];
    await hold.ask(savesOnce(records, binding, saved), (work) => bound(work, signal));
  };
  const losses = new Set<string>();
  const listLosses = async (): Promise<void> => {
    for (const notice of (await setup.view()).native.notices.values()) {
      if (!notice.id.startsWith(PATH_LOSS) || losses.has(notice.id)) continue;
      losses.add(notice.id);
      bound(mayShow.promise, signal)
        .then(() => untilDone(() => showLoss(notice)))
        .catch(failed);
    }
  };
  return {
    now,
    signal,
    failed,
    untilDone,
    inLine,
    shown: mayShow.promise,
    show: () => mayShow.resolve(),
    showLosses: () => void untilDone(listLosses).catch(failed),
    async close() {
      closing.abort(new DOMException("the session left the relay", "AbortError"));
      await Promise.allSettled([...waiting].map((placed) => placed.takeBack()));
    },
  };
}

export const openSavedLines = (setup: SavedLinesSetup): SavedLines => savedLines(setup);

export function openSavedCards(setup: SavedCardsSetup): SavedCards {
  const { harness } = setup;
  const lines = savedLines(setup);
  const { now, signal, failed, untilDone, inLine } = lines;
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
    return inLine(placed);
  };
  const showCard = async (card: SavedCard): Promise<void> => {
    if (setup.isWaiting(card.identity)) return;
    const { binding, hold, records } = await setup.mail();
    const { effect } = createDeliveryCoordinator({ records, now, hold }).deliver({
      binding,
      identity: card.identity,
      signal,
      effect: () => place(card, binding.sessionId),
    });
    await bound(effect, signal);
  };
  const ends = new Map<HandledIdentity, Promise<void>>();
  const list = async (): Promise<void> => {
    for (const saved of (await setup.view()).owed) {
      const showSaved = async (): Promise<void> => {
        const card = savedCardOf(saved);
        if (card === undefined) return;
        await bound(lines.shown, signal);
        await untilDone(() => showCard(card));
      };
      const shown = showSaved()
        .catch(failed)
        .finally(() => ends.delete(saved.identity));
      ends.set(saved.identity, shown);
    }
  };
  let isListed = false;
  const listed = untilDone(list)
    .catch(failed)
    .finally(() => {
      isListed = true;
    });
  const endOf = (identity: HandledIdentity): Promise<void> | undefined =>
    [...ends].find(([saved]) => isSameMessage(saved, identity))?.[1];

  return {
    show: lines.show,
    showLosses: lines.showLosses,
    close: lines.close,
    untilEnded: (identity) => (isListed ? endOf(identity) : listed.then(() => endOf(identity))),
  };
}
