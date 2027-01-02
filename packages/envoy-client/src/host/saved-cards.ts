import type { CanonicalScope } from "@legion/contracts/envoy-native";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  isPersonsTurn,
  type RenderInboundResult,
  renderInbound,
} from "../delivery";
import { messageFor } from "../errors";
import type { NativeClock } from "../native/clock";
import { hasLost } from "../project-record";
import { type AnswerDebt, isAnswerOwed, type OwedAnswer } from "./dispatch-answer";
import { type HandledIdentity, isSameMessage } from "./identity";
import { answerKindOf, createOwedAnswers, NOT_RUN_NOW } from "./owed-answers";
import {
  bound,
  createDeliveryCoordinator,
  type DeliveryRequest,
  type StoreHold,
  savesOnce,
} from "./record-delivery";
import {
  type ConfirmedOutcome,
  type DeliveryWork,
  type DurableEffect,
  hostRecord,
  type OwedPayload,
  type RecordView,
} from "./records";
import { type Notice, PATH_LOSS } from "./records-native";
import { inConversation, refusedFor, type SavedCard, savedCardOf } from "./saved-card";
import {
  effectOf,
  lineIdentityIn,
  NeverShownError,
  type OpenRecord,
  type Placed,
  type SessionMailHarness,
  STOP_SAVES_WITHIN_MS,
  type StoppedMessage,
  type UnsavedNote,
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
  readonly sessionId: string;
  readonly harness: SessionMailHarness;
  readonly note: UnsavedNote;
  readonly isWaiting: (identity: HandledIdentity) => boolean;
  readonly unfinished: () => Promise<void> | undefined;
}

export interface SavedLines {
  readonly show: () => void;
  readonly showLosses: () => void;
  readonly close: () => Promise<void>;
}

export interface SavedCards extends Pick<SavedLines, "showLosses" | "close"> {
  show(rights: CanonicalScope | undefined): void;
  untilEnded(identity: HandledIdentity): Promise<void> | undefined;
  stop(): Promise<readonly StoppedMessage[]>;
}

interface OpenCard {
  readonly card: SavedCard;
  readonly rendered: RenderInboundResult;
  readonly person: DispatchDelivery | undefined;
  readonly stopped: ReturnType<typeof Promise.withResolvers<ConfirmedOutcome>>;
  isStopped: boolean;
  placed?: Placed<DurableEffect>;
  ended: Promise<void>;
}

type SavedDelivery = Pick<
  DeliveryRequest<ConfirmedOutcome>,
  "effect" | "recoverCommand" | "tellFound"
>;

const atOnce = (effect: Promise<ConfirmedOutcome>): DeliveryWork<ConfirmedOutcome> => ({
  admitted: Promise.resolve(),
  effect,
});

function savedLines(setup: SavedLinesSetup) {
  const { clock, harness, log } = setup;
  const now = (): number => Math.floor(clock.now());
  const closing = new AbortController();
  const { signal } = closing;

  const failed = (error: unknown): void => {
    if (!signal.aborted) log(`envoy: a saved message was not settled: ${messageFor(error)}`);
  };
  const pause = async (ms: number, until: AbortSignal): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const cancel = clock.setTimer(ms, resolve);
    await bound(promise, until).finally(cancel);
  };
  const untilDone = async (attempt: () => Promise<unknown>): Promise<void> => {
    while (!signal.aborted) {
      try {
        await attempt();
        return;
      } catch (error) {
        failed(error);
      }
      await pause(AGAIN_MS, signal);
    }
  };
  const deliver = async (identity: HandledIdentity, request: SavedDelivery) => {
    const { binding, hold, records } = await setup.mail();
    const { effect } = createDeliveryCoordinator({ records, now, hold }).deliver({
      binding,
      identity,
      signal,
      ...request,
    });
    return bound(effect, signal);
  };

  const lines = new Set<Placed<DurableEffect>>();
  const noteOf = (identity: HandledIdentity, text: string): DeliveryWork<ConfirmedOutcome> => {
    const placed = harness.note({ identity, text });
    lines.add(placed);
    const effect = placed.effect.then(inConversation, (error: unknown) => {
      if (error instanceof NeverShownError) return refusedFor(error.message);
      throw error;
    });
    return { admitted: placed.admitted, effect: effect.finally(() => lines.delete(placed)) };
  };
  const mayShow = Promise.withResolvers<void>();
  const showLoss = async ({ id, text }: Notice): Promise<void> => {
    const { binding, hold, records } = await setup.mail();
    const identity = lineIdentityIn(binding.sessionId)(id);
    const outcome = await deliver(identity, { effect: () => noteOf(identity, text) });
    const shown = { noticeId: id, effect: effectOf(outcome) };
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
    pause,
    untilDone,
    deliver,
    shown: mayShow.promise,
    show: () => mayShow.resolve(),
    showLosses: () => void untilDone(listLosses).catch(failed),
    async close() {
      closing.abort(new DOMException("the session left the relay", "AbortError"));
      await Promise.allSettled([...lines].map((placed) => placed.takeBack()));
    },
  };
}

export const openSavedLines = (setup: SavedLinesSetup): SavedLines => savedLines(setup);

export function openSavedCards(setup: SavedCardsSetup): SavedCards {
  const { harness, log, sessionId } = setup;
  const lines = savedLines(setup);
  const { now, signal, failed, pause, untilDone, deliver } = lines;
  const open = new Set<OpenCard>();
  const answers = createOwedAnswers({
    sessionId,
    harness,
    signal,
    now,
    pause,
    log,
    tell: async ({ id, text }) => void (await setup.note(text, { id, signal })),
  });

  const owe = async (payload: OwedPayload): Promise<void> => {
    const { binding, hold, records } = await setup.mail();
    const saved = hostRecord(binding, "owed", payload, now(), crypto.randomUUID());
    await hold.ask(savesOnce(records, binding, [saved]), (work) => bound(work, signal));
  };
  const answer = async (
    { card: { id, identity } }: OpenCard,
    delivery: DispatchDelivery,
    reply: DeliveryReplyArgs
  ): Promise<ConfirmedOutcome> => {
    const debt: AnswerDebt = { kind: "answer", key: crypto.randomUUID(), reply, delivery };
    await owe({ identity, debt, messageId: id });
    return answers.pay(identity, delivery, debt, "answered-command", false);
  };
  const place = (
    entry: OpenCard,
    tellNotRun: (() => Promise<unknown>) | undefined
  ): DeliveryWork<ConfirmedOutcome> => {
    const { card, rendered, stopped } = entry;
    if (entry.isStopped) return atOnce(stopped.promise);
    const { identity, subject } = card;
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
    entry.placed = placed;
    const shown = placed.effect.then(
      async (effect) => {
        await tellNotRun?.();
        return inConversation(effect);
      },
      (error: unknown) => {
        if (error instanceof NeverShownError) return refusedFor(error.message);
        throw error;
      }
    );
    return {
      admitted: Promise.race([placed.admitted, stopped.promise.then(() => undefined)]),
      effect: Promise.race([shown, stopped.promise]),
    };
  };

  let rights: CanonicalScope | undefined;
  const showCard = async (entry: OpenCard): Promise<void> => {
    const { card, person, stopped } = entry;
    const { identity, project, wasNamed } = card;
    await bound(Promise.race([lines.shown, stopped.promise]), signal);
    if (setup.isWaiting(identity)) return;
    const { projectRecord } = (await setup.view()).native;
    if (!entry.isStopped && hasLost(projectRecord, rights, project, wasNamed))
      return owe({ identity, debt: { kind: "none" } });
    const isCommand =
      person !== undefined && person.mode !== "btw" && harness.isCommand(person.body);
    const tellNotRun = isCommand ? () => answer(entry, person, NOT_RUN_NOW) : undefined;
    await deliver(identity, {
      effect: () => place(entry, tellNotRun),
      ...(tellNotRun === undefined ? {} : { tellFound: tellNotRun }),
    });
  };
  const openCard = (card: SavedCard): OpenCard => {
    const { envelope, from, subject } = card;
    const options = {
      skipNothing: harness.showsEveryEvent?.() === true,
      namesRoleProject: true,
    };
    const body = JSON.stringify(envelope);
    const rendered = renderInbound(body, from ?? sessionId, subject, undefined, options);
    const entry: OpenCard = {
      card,
      rendered,
      person: isPersonsTurn(rendered) ? rendered.delivery : undefined,
      stopped: Promise.withResolvers(),
      isStopped: false,
      ended: Promise.resolve(),
    };
    entry.stopped.promise.catch(() => undefined);
    open.add(entry);
    return entry;
  };

  const payAgain = async (
    { debt, identity }: OwedAnswer,
    delivery: DispatchDelivery
  ): Promise<void> => {
    await bound(setup.unfinished() ?? Promise.resolve(), signal);
    const { owed } = await setup.view();
    if (!owed.filter(isAnswerOwed).some((other) => other.debt.key === debt.key)) return;
    const pay = () => answers.pay(identity, delivery, debt, answerKindOf(delivery), true);
    await deliver(identity, {
      effect: () => atOnce(pay()),
      recoverCommand: () => atOnce(pay()),
      tellFound: pay,
    });
  };

  const settle = async (saved: OwedPayload): Promise<void> => {
    if (isAnswerOwed(saved)) {
      const { delivery } = saved.debt;
      if (saved.messageId === undefined || delivery === undefined) return;
      return untilDone(() => payAgain(saved, delivery));
    }
    const card = savedCardOf(saved);
    if (card === undefined) return;
    const entry = openCard(card);
    entry.ended = untilDone(() => showCard(entry)).finally(() => open.delete(entry));
    return entry.ended;
  };
  const ends = new Map<HandledIdentity, Promise<void>>();
  const list = async (): Promise<void> => {
    for (const saved of (await setup.view()).owed) {
      const settled = settle(saved)
        .catch(failed)
        .finally(() => ends.delete(saved.identity));
      ends.set(saved.identity, settled);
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

  const withdraw = async (
    entry: OpenCard,
    delivery: DispatchDelivery
  ): Promise<readonly StoppedMessage[]> => {
    const end = "not-known";
    const isOfReplaced = entry.card.from !== undefined;
    if (!entry.isStopped && (await entry.placed?.takeBack(true)) !== "seen") {
      entry.isStopped = true;
      entry.stopped.resolve(
        isOfReplaced
          ? answer(entry, delivery, { error: harness.stopWords[end] })
          : answers.stoppedAs(end, delivery)
      );
      const late = pause(STOP_SAVES_WITHIN_MS, signal);
      await Promise.race([entry.ended, late]).catch(() => undefined);
    }
    return isOfReplaced ? [] : [{ delivery, end }];
  };

  return {
    show(given) {
      rights = given;
      lines.show();
    },
    showLosses: lines.showLosses,
    untilEnded: (identity) => (isListed ? endOf(identity) : listed.then(() => endOf(identity))),
    async stop() {
      if (!isListed) await listed;
      const ended = [...open].map((entry) => {
        const { card, person, rendered } = entry;
        const isDirect = person !== undefined && rendered.dispatchActor?.kind === "user";
        return isDirect && !setup.isWaiting(card.identity) ? withdraw(entry, person) : [];
      });
      return (await Promise.all(ended)).flat();
    },
    async close() {
      await Promise.allSettled([
        lines.close(),
        ...[...open].map(({ placed }) => placed?.takeBack()),
      ]);
    },
  };
}
