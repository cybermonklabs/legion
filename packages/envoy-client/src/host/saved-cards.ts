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
import { pullRequestMemoryOf } from "../pull-request-view";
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
  type PullRequestClose,
  type RecordView,
} from "./records";
import type { NativeSessionPayload } from "./records-native";
import {
  inConversation,
  pullRequestCloseShown,
  pullRequestReopenSeen,
  refusedFor,
  restorePullRequestChecks,
  retryPullRequestCloses,
  type SavedCard,
  savedCardOf,
} from "./saved-card";
import {
  lineIdentityIn,
  NeverShownError,
  type OpenRecord,
  type Placed,
  type SessionMailHarness,
  SkippedChecksCard,
  STOP_SAVES_WITHIN_MS,
  type StoppedMessage,
  type UnsavedNote,
} from "./session-mail-host";
import { daemonLines, HANDLED_ELSEWHERE } from "./session-mail-words";

const AGAIN_MS = 5_000;

export interface SavedCardsSetup {
  readonly sessionId: string;
  readonly mail: () => Promise<OpenRecord & { readonly hold: StoreHold }>;
  readonly harness: SessionMailHarness;
  readonly clock: NativeClock;
  readonly view: () => Promise<RecordView>;
  readonly note: UnsavedNote;
  readonly isWaiting: (identity: HandledIdentity) => boolean;
  readonly unfinished: () => Promise<void> | undefined;
  readonly log: (line: string) => void;
}

export interface SavedCards {
  show(rights: CanonicalScope | undefined): void;
  untilEnded(identity: HandledIdentity): Promise<void> | undefined;
  stop(): Promise<readonly StoppedMessage[]>;
  close(): Promise<void>;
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
  "effect" | "facts" | "recoverCommand" | "tellFound"
>;

const atOnce = (effect: Promise<ConfirmedOutcome>): DeliveryWork<ConfirmedOutcome> => ({
  admitted: Promise.resolve(),
  effect,
});

export function openSavedCards(setup: SavedCardsSetup): SavedCards {
  const { clock, harness, log, sessionId } = setup;
  const now = (): number => Math.floor(clock.now());
  const closing = new AbortController();
  const { signal } = closing;
  const pullRequests = pullRequestMemoryOf(sessionId);
  const lineIdentity = lineIdentityIn(sessionId);
  const open = new Set<OpenCard>();
  const saveNews = async (payload: NativeSessionPayload): Promise<void> => {
    const { binding, records, hold } = await setup.mail();
    const record = hostRecord(binding, "native-session", payload, now(), crypto.randomUUID());
    await hold.ask(savesOnce(records, binding, [record]), (work) => bound(work, signal));
  };
  const retryCloses = retryPullRequestCloses(
    harness.endFollows,
    clock,
    signal,
    (id) => saveNews({ pullRequestCloseDone: id }),
    setup.view,
    log,
    harness.restoreFollows === undefined
      ? undefined
      : {
          restore: harness.restoreFollows,
          save: (id) => saveNews({ pullRequestRestored: id }),
        }
  );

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
  const deliver = async (identity: HandledIdentity, request: SavedDelivery): Promise<void> => {
    const { binding, hold, records } = await setup.mail();
    const { effect } = createDeliveryCoordinator({ records, now, hold }).deliver({
      binding,
      identity,
      signal,
      ...request,
    });
    await bound(effect, signal);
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
    if (rendered.skip)
      return atOnce(
        Promise.resolve({
          kind: "passed-over",
          shown: false,
          reason: "the saved event shows to nobody in this session",
        })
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
    entry.placed = placed;
    const shown = placed.effect.then(
      async (effect) => {
        await tellNotRun?.();
        return inConversation(effect);
      },
      (error: unknown): ConfirmedOutcome => {
        if (error instanceof SkippedChecksCard)
          return { kind: "passed-over", shown: false, reason: error.message };
        if (error instanceof NeverShownError) return refusedFor(error.message);
        throw error;
      }
    );
    return {
      admitted: Promise.race([placed.admitted, stopped.promise.then(() => undefined)]),
      effect: Promise.race([shown, stopped.promise]),
    };
  };

  const mayShow = Promise.withResolvers<void>();
  let rights: CanonicalScope | undefined;
  const showCard = async (entry: OpenCard): Promise<void> => {
    const { card, person, stopped } = entry;
    const { identity, project, wasNamed } = card;
    await bound(Promise.race([mayShow.promise, stopped.promise]), signal);
    if (setup.isWaiting(identity)) return;
    const { projectRecord } = (await setup.view()).native;
    if (!entry.isStopped && hasLost(projectRecord, rights, project, wasNamed))
      return owe({ identity, debt: { kind: "none" } });
    const isCommand =
      person !== undefined && person.mode !== "btw" && harness.isCommand(person.body);
    const tellNotRun = isCommand ? () => answer(entry, person, NOT_RUN_NOW) : undefined;
    const { rendered } = entry;
    const reopened = pullRequestReopenSeen(rendered);
    if (reopened !== undefined) {
      await saveNews({ pullRequestReopened: reopened });
      retryCloses(await setup.view());
    }
    let close: PullRequestClose | undefined;
    await deliver(identity, {
      effect: () => place(entry, tellNotRun),
      facts: (outcome) => {
        if (outcome.kind === "conversation") close = pullRequestCloseShown(rendered, harness);
        return {
          pullRequestClose: close,
          pullRequestChecks: rendered.pullRequestChecksEvidence?.(),
        };
      },
      ...(tellNotRun === undefined ? {} : { tellFound: tellNotRun }),
    });
    if (close !== undefined) retryCloses(await setup.view());
  };
  const openCard = (card: SavedCard): OpenCard => {
    const { envelope, from, subject } = card;
    const options = {
      skipNothing: harness.showsEveryEvent?.() === true,
      namesRoleProject: true,
      follows: harness.follows?.(),
      currentFollows: harness.follows,
      pullRequests,
      reofferChecks: () => {
        void Promise.resolve()
          .then(() => entry.ended)
          .then(() => {
            if (signal.aborted) return;
            const id = `reinstated-check:${crypto.randomUUID()}`;
            return offerCard({ ...card, id, identity: lineIdentity(id) });
          })
          .catch(failed);
      },
      askedFollows: harness.askedFollows?.(),
      followedAfter: harness.followedAfter,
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

  const offerCard = (card: SavedCard): Promise<void> => {
    const entry = openCard(card);
    entry.ended = untilDone(async () => {
      try {
        await showCard(entry);
      } catch (error) {
        entry.rendered.releasePullRequestCard?.();
        throw error;
      }
    }).finally(() => {
      entry.rendered.discardPullRequestCard?.();
      open.delete(entry);
    });
    return entry.ended;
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
    if (card.envelope.source === "github") await bound(mayShow.promise, signal);
    return offerCard(card);
  };
  const ends = new Map<HandledIdentity, Promise<void>>();
  const list = async (): Promise<void> => {
    const current = await setup.view();
    restorePullRequestChecks(pullRequests, current);
    void bound(mayShow.promise, signal).then(
      () => retryCloses(current),
      () => undefined
    );
    for (const saved of current.owed) {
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
      mayShow.resolve();
    },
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
      closing.abort(new DOMException("the session left the relay", "AbortError"));
      await Promise.allSettled([...open].map(({ placed }) => placed?.takeBack()));
    },
  };
}
