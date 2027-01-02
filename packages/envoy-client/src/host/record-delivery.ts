import type { z } from "zod";
import type { HandledIdentity, LiveDelivery } from "./identity";
import { decideDelivery, HandledIdentitySchema, joins } from "./identity";
import { decideCommand, hasStarted, starterOf, wasTakenBack } from "./legacy-takeover";
import type {
  Binding,
  CommandPayload,
  CommandProcess,
  CompletionPayload,
  ConfirmedHostRecords,
  ConfirmedOutcome,
  DeliveryWork,
  HostRecord,
  HostRecords,
  ImportedOutcome,
  MayWrite,
  RowReference,
  Unavailable,
  UnconfirmedHostRecords,
  UnconfirmedOutcome,
} from "./records";
import {
  ConfirmedOutcomeSchema,
  hostRecord,
  InvalidRecordError,
  projectRecords,
  receiptCoversRow,
  sameBinding,
  sameRow,
  UnconfirmedOutcomeSchema,
} from "./records";

export const COMMAND_START_LIMIT_MS = 60_000;
export const COMMAND_LATE_REPLY =
  "The command was not run: this session could not start it within 60 seconds. Send it as a new message to run it.";

export type BeginCommand = (text: string) => Promise<void>;

export class StartRefusedError extends Error {
  override readonly name = "StartRefusedError";
  readonly isTakenBack: boolean;

  constructor(isTakenBack: boolean) {
    super(isTakenBack ? "a Stop took this command back" : "a copy of this command has started");
    this.isTakenBack = isTakenBack;
  }
}

export type CompletionFacts = Pick<
  CompletionPayload,
  "messageId" | "logStoredAt" | "oldestOpenStoredAt" | "listConfirmedAt"
>;
export interface CommandStarters {
  own(): Promise<CommandProcess | undefined>;
  refuseAtWork(starter: CommandProcess): Promise<void>;
}

export type DeliveryRequest<Outcome> = {
  readonly binding: Binding;
  readonly identity: HandledIdentity;
  readonly signal?: AbortSignal;
  readonly effect: (begin: BeginCommand) => DeliveryWork<Outcome>;
  readonly command?: {
    readonly text: string;
    readonly authoritativeCreatedAt: number | undefined;
    readonly withStart?: (
      reserve: () => Promise<void>,
      start: () => DeliveryWork<Outcome>
    ) => Promise<DeliveryWork<Outcome>>;
  };
  readonly recoverCommand?: (command: CommandPayload) => DeliveryWork<Outcome>;
  readonly tellHidden?: () => Promise<unknown>;
  readonly tellFound?: () => Promise<unknown>;
  readonly facts?: () => CompletionFacts;
  readonly waitsForRecords?: (asks: "records" | "rows") => () => void;
};
export type DeliveryCoordinator<Outcome> = {
  deliver(request: DeliveryRequest<Outcome>): DeliveryWork<Outcome | ImportedOutcome>;
  takeBack(work: DeliveryWork<unknown>): boolean;
};
export interface StoreHoldOptions {
  readonly awaitRetry: (reason: string) => Promise<void>;
  readonly refused?: ((answer: Unavailable, silentFrom: number) => void) | undefined;
  readonly answered?: (() => void) | undefined;
  readonly now?: (() => number) | undefined;
}
export interface StoreHold {
  waiting(): boolean;
  silentMs(since: number): number;
  ask<Answer extends { readonly kind: string }>(
    question: () => Promise<Answer | Unavailable>,
    until: <T>(work: Promise<T>) => Promise<T>
  ): Promise<Answer>;
}
export interface StoreSilence {
  refused(askedAt: number): number;
  answered(): void;
  msSince(since: number): number;
}
export type DeliveryCoordinatorOptions<Records extends HostRecords> = {
  readonly records: Records;
  readonly now?: () => number;
  readonly recordId?: () => string;
  readonly awaitRetry?: (reason: string, tries?: number) => Promise<void>;
  readonly hold?: StoreHold;
  readonly starters?: CommandStarters | undefined;
  readonly completed?:
    | ((
        identity: HandledIdentity,
        outcome: ConfirmedOutcome | UnconfirmedOutcome | ImportedOutcome
      ) => void)
    | undefined;
};

function isUnavailable(answer: { readonly kind: string }): answer is Unavailable {
  return answer.kind === "unavailable";
}

export interface StartWait {
  readonly since: number;
  readonly waitedMs: number;
}

export const isStartLate = (hold: StoreHold, { since, waitedMs }: StartWait): boolean =>
  waitedMs + hold.silentMs(since) >= COMMAND_START_LIMIT_MS;

export const STORE_RETRY_MS = 250;
const RETRY_PAUSE_MAX_MS = 30_000;

export function retryPauseMs(tries: number, firstMs = STORE_RETRY_MS): number {
  return Math.min(firstMs * 2 ** tries, RETRY_PAUSE_MAX_MS);
}

const SILENCE_MS = 5_000;

export function createStoreSilence(now: () => number = Date.now): StoreSilence {
  const ended: { readonly from: number; readonly until: number }[] = [];
  let from: number | undefined;
  return {
    refused(askedAt) {
      let start = Math.min(from ?? askedAt, askedAt);
      for (
        let previous = ended.at(-1);
        previous !== undefined && previous.until >= start;
        previous = ended.at(-1)
      ) {
        start = Math.min(start, previous.from);
        ended.pop();
      }
      from = start;
      return start;
    },
    answered() {
      if (from !== undefined) ended.push({ from, until: now() });
      from = undefined;
    },
    msSince: (since) =>
      ended.reduce(
        (total, period) => total + Math.max(0, period.until - Math.max(since, period.from)),
        0
      ) + (from === undefined ? 0 : Math.max(0, now() - Math.max(since, from))),
  };
}

export function createStoreHold(options: StoreHoldOptions): StoreHold {
  const { now = Date.now } = options;
  const silence = createStoreSilence(now);
  let waiting = false;
  let asking: Promise<void> | undefined;
  const lead = (): (() => void) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    asking = promise;
    return () => {
      asking = undefined;
      resolve();
    };
  };
  return {
    waiting: () => waiting,
    silentMs: silence.msSince,
    async ask(question, until) {
      let leave: (() => void) | undefined;
      const refuse = (answer: Unavailable, askedAt: number): void => {
        waiting = true;
        const silentFrom = silence.refused(askedAt);
        options.refused?.(answer, silentFrom);
      };
      const answered = async <T>(work: Promise<T>, askedAt: number): Promise<T> => {
        let silentMs = 0;
        const silence = setInterval(() => {
          silentMs += SILENCE_MS;
          if (asking === undefined) leave = lead();
          const reason = `the store has not answered for ${silentMs / 1_000} seconds`;
          refuse({ kind: "unavailable", reason }, askedAt);
        }, SILENCE_MS);
        try {
          return await until(work);
        } finally {
          clearInterval(silence);
        }
      };
      try {
        for (;;) {
          if (leave === undefined) {
            while (asking !== undefined) await until(asking);
            if (waiting) leave = lead();
          }
          const askedAt = now();
          const answer = await answered(question(), askedAt);
          if (!isUnavailable(answer)) {
            if (leave !== undefined) {
              waiting = false;
              silence.answered();
              options.answered?.();
            }
            return answer;
          }
          refuse(answer, askedAt);
          if (leave === undefined) {
            if (asking !== undefined) continue;
            leave = lead();
          }
          await until(options.awaitRetry(answer.reason));
        }
      } finally {
        leave?.();
      }
    },
  };
}

function aborted(signal: AbortSignal): Error {
  const error = new Error("Original delivery binding was invalidated", { cause: signal.reason });
  error.name = "AbortError";
  return error;
}

export function bound<T>(promise: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return promise;
  if (signal.aborted) {
    void promise.catch(() => undefined);
    return Promise.reject(aborted(signal));
  }
  const { promise: waiting, resolve, reject } = Promise.withResolvers<T>();
  const stop = () => reject(aborted(signal));
  signal.addEventListener("abort", stop, { once: true });
  void promise.then(
    (value) => {
      signal.removeEventListener("abort", stop);
      resolve(value);
    },
    (error: unknown) => {
      signal.removeEventListener("abort", stop);
      reject(error);
    }
  );
  return waiting;
}

function fitting<Schema extends z.ZodType>(schema: Schema, value: unknown): z.infer<Schema> {
  const parsed = schema.safeParse(value);
  if (!parsed.success) throw new InvalidRecordError(parsed.error.message);
  return parsed.data;
}

type Saving = { readonly kind: "committed" | "written" | "refused" };

export function savesOnce(
  store: HostRecords,
  binding: Binding,
  records: readonly HostRecord[],
  may?: MayWrite
) {
  let unsaved = records;
  let mayBeSaved = false;
  return async (): Promise<Saving | Unavailable> => {
    if (mayBeSaved) {
      const held = await store.read(binding);
      if (held.kind === "unavailable") return held;
      if (held.kind === "found") {
        const saved = new Set(held.value.records.map(({ record }) => record?.id));
        unsaved = unsaved.filter(({ id }) => !saved.has(id));
      }
      if (unsaved.length === 0) return { kind: "written" };
    }
    mayBeSaved = true;
    const result =
      may === undefined
        ? await store.append(binding, unsaved)
        : await store.appendIf(binding, unsaved, may);
    return result.kind === "committed" && !sameBinding(binding, result.receipt.binding)
      ? { kind: "unavailable", reason: "The append returned no matching durable receipt" }
      : result;
  };
}

export function createDeliveryCoordinator(
  options: DeliveryCoordinatorOptions<ConfirmedHostRecords>
): DeliveryCoordinator<ConfirmedOutcome>;
export function createDeliveryCoordinator(
  options: DeliveryCoordinatorOptions<UnconfirmedHostRecords>
): DeliveryCoordinator<UnconfirmedOutcome>;
export function createDeliveryCoordinator(
  options: DeliveryCoordinatorOptions<HostRecords>
): DeliveryCoordinator<ConfirmedOutcome | UnconfirmedOutcome>;
export function createDeliveryCoordinator(
  options: DeliveryCoordinatorOptions<HostRecords>
):
  | DeliveryCoordinator<ConfirmedOutcome>
  | DeliveryCoordinator<UnconfirmedOutcome>
  | DeliveryCoordinator<ConfirmedOutcome | UnconfirmedOutcome> {
  type Outcome = ConfirmedOutcome | UnconfirmedOutcome;
  type Result = Outcome | ImportedOutcome;
  const { records, starters } = options;
  const now = options.now ?? Date.now;
  const recordId = options.recordId ?? (() => crypto.randomUUID());
  const awaitRetry =
    options.awaitRetry ??
    ((_reason: string, tries = 0) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, retryPauseMs(tries));
      return promise;
    });
  const hold = options.hold ?? createStoreHold({ awaitRetry });
  const liveBindings = new Map<string, LiveDelivery<Result>[]>();
  const lanes = new Map<string, Promise<void>>();
  const open = new Map<DeliveryWork<unknown>, HandledIdentity>();
  const takenBack = new Map<DeliveryWork<unknown>, HandledIdentity>();
  let starting: Promise<unknown> = Promise.resolve();

  return {
    takeBack(work) {
      const identity = open.get(work);
      if (identity === undefined) return false;
      open.delete(work);
      takenBack.set(work, identity);
      return true;
    },
    deliver(request: DeliveryRequest<Outcome>) {
      const binding = { ...request.binding };
      const identity = fitting(HandledIdentitySchema, request.identity);
      if (binding.sessionId !== identity.sessionId)
        throw new Error("Delivery recipient differs from its binding");
      const laneKey = JSON.stringify([binding.sessionId, binding.journalId]);
      const live = liveBindings.get(laneKey) ?? [];
      liveBindings.set(laneKey, live);
      const empty = projectRecords(binding, []);
      if (empty.kind !== "found") throw new Error("Cannot create empty record projection");
      const pending = decideDelivery(empty.value, identity, live, now());
      const earlier = pending.kind === "pending" ? pending.delivery : undefined;
      if (earlier !== undefined && joins(earlier.identity, identity)) return earlier.work;
      const admission = Promise.withResolvers<void>();
      const completion = Promise.withResolvers<Result>();
      const work: DeliveryWork<Result> = {
        admitted: admission.promise,
        effect: completion.promise,
      };
      void work.admitted.catch(() => undefined);
      void work.effect.then(
        (outcome) => options.completed?.(identity, outcome),
        () => undefined
      );
      live.push({ identity, work });
      open.set(work, identity);
      const predecessor = lanes.get(laneKey) ?? Promise.resolve();
      const released = Promise.withResolvers<void>();
      const lane = predecessor.then(() => released.promise);
      lanes.set(laneKey, lane);
      void lane.then(() => {
        if (lanes.get(laneKey) === lane) lanes.delete(laneKey);
      });
      const check = () => {
        if (request.signal?.aborted === true) throw aborted(request.signal);
      };
      const until = <T>(work: Promise<T>): Promise<T> => bound(work, request.signal);
      const admit = () => {
        admission.resolve();
        released.resolve();
      };
      let rowTries = 0;
      const retryRow = async (reason: string) => {
        admit();
        await until(awaitRetry(reason, rowTries));
        rowTries += 1;
        check();
      };
      const ask = async <Answer extends { readonly kind: string }>(
        question: () => Promise<Answer | Unavailable>,
        asks: "records" | "rows" = "records"
      ): Promise<Answer> => {
        check();
        const unheld = request.waitsForRecords?.(asks);
        try {
          const answer = await hold.ask<Answer>(async () => {
            try {
              return await question();
            } catch (error) {
              return {
                kind: "unavailable",
                reason: error instanceof Error ? error.message : String(error),
              };
            }
          }, until);
          check();
          return answer;
        } finally {
          unheld?.();
        }
      };
      const storeAnswers = async () => {
        while (hold.waiting()) await ask(() => records.read(binding));
        check();
      };
      const confirm = (store: ConfirmedHostRecords, row: RowReference) =>
        ask(async () => {
          const result = await store.confirmRow(binding, row);
          return result.kind === "found" &&
            (!sameRow(row, result.value.row) || !receiptCoversRow(result.value.receipt, row))
            ? { kind: "absent" as const }
            : result;
        }, "rows");
      const append = (record: HostRecord, may?: MayWrite) =>
        ask(savesOnce(records, binding, [record], may));
      let hasBegun = false;
      let beginning: Promise<void> | undefined;
      const persist = async (outcome: Outcome): Promise<Outcome> => {
        const isConfirmed = records.capability === "confirmed";
        fitting(isConfirmed ? ConfirmedOutcomeSchema : UnconfirmedOutcomeSchema, outcome);
        if (outcome.kind === "conversation") {
          const row = "effect" in outcome ? outcome.effect.row : outcome.row;
          if (!sameBinding(binding, row.binding))
            throw new InvalidRecordError("Delivery effect belongs to another binding");
        }
        await beginning?.catch(() => undefined);
        await append(
          hostRecord(
            binding,
            "completion",
            {
              identity,
              confirmation: records.capability,
              outcome,
              ...request.facts?.(),
            } as CompletionPayload,
            now(),
            recordId()
          )
        );
        await storeAnswers();
        return outcome;
      };
      const run = async (delivery: DeliveryWork<Outcome>) => {
        void delivery.effect.catch(() => undefined);
        await until(delivery.admitted);
        check();
        admit();
        completion.resolve(await persist(await until(delivery.effect)));
      };
      const begin: BeginCommand = (text) => {
        if (beginning !== undefined) return beginning;
        beginning = starting.then(async () => {
          const own = starters === undefined ? undefined : await starters.own();
          const start = hostRecord(
            binding,
            "command-state",
            {
              identity,
              command: text,
              state: "started",
              ...(own === undefined ? {} : { process: own }),
            },
            now(),
            recordId()
          );
          let isTakenBack = false;
          const saved = await append(start, (view) => {
            if (view.records.some(({ record }) => record?.id === start.id)) return true;
            isTakenBack = wasTakenBack(view, takenBack.values(), identity);
            return !isTakenBack && !hasStarted(view, identity);
          });
          if (saved.kind === "refused") throw new StartRefusedError(isTakenBack);
          if (wasTakenBack(undefined, takenBack.values(), identity))
            throw new StartRefusedError(true);
          open.delete(work);
          hasBegun = true;
        });
        starting = beginning.catch(() => undefined);
        return beginning;
      };
      const start = async (effect: () => DeliveryWork<Outcome>) => {
        await storeAnswers();
        await run(effect());
      };
      const startEffect = () => start(() => request.effect(begin));
      void (async () => {
        try {
          await until(predecessor);
          if (earlier !== undefined) {
            admit();
            await until(earlier.work.effect.catch(() => undefined));
          }
          let isStarterGone = false;
          let isReadAgain = false;
          for (;;) {
            const answer = await ask(() => records.read(binding));
            const view = answer.kind === "absent" ? empty.value : answer.value;
            const decision = decideDelivery(view, identity, undefined, now());
            if (decision.kind === "handled" && decision.completion !== undefined) {
              const { completion: saved, forNow } = decision;
              const settle = async (outcome: Result) => {
                open.delete(work);
                if (forNow === true) {
                  if (saved.outcome.kind === "legacy-unknown" && request.tellHidden !== undefined) {
                    admit();
                    await until(request.tellHidden());
                  }
                  await persist({
                    kind: "passed-over",
                    shown: false,
                    reason: "the agent saw an earlier copy of this message",
                  });
                }
                admit();
                completion.resolve(outcome);
              };
              if (records.capability === "confirmed") {
                const original =
                  saved.displayEffect?.row ??
                  (saved.outcome.kind === "conversation"
                    ? "effect" in saved.outcome
                      ? saved.outcome.effect.row
                      : saved.outcome.row
                    : saved.outcome.kind === "legacy-unknown" &&
                        saved.outcome.evidence.kind === "conversation"
                      ? saved.outcome.evidence.effect.row
                      : undefined);
                if (original !== undefined) {
                  const current = await ask(() => records.findRow(binding, saved.identity), "rows");
                  if (current.kind === "found") {
                    const confirmed = await confirm(records, current.value);
                    if (confirmed.kind === "absent") {
                      await retryRow("Recorded row changed during confirmation");
                      continue;
                    }
                    if (!sameRow(original, confirmed.value.row))
                      await append(
                        hostRecord(
                          binding,
                          "display-confirmed",
                          { completionId: saved.id, effect: confirmed.value },
                          now(),
                          recordId()
                        )
                      );
                    await settle(
                      saved.outcome.kind === "conversation" ||
                        saved.outcome.kind === "legacy-unknown"
                        ? { kind: "conversation", shown: true, effect: confirmed.value }
                        : saved.outcome
                    );
                    return;
                  }
                  if (saved.confirmation === "unconfirmed-host") {
                    await startEffect();
                    return;
                  }
                }
              }
              await settle(saved.outcome);
              return;
            }
            const row =
              decision.kind === "handled" && decision.command !== undefined
                ? { kind: "absent" as const }
                : await ask(() => records.findRepeat(binding, identity, now()), "rows");
            if (row.kind === "found") {
              open.delete(work);
              if (records.capability === "confirmed") {
                const confirmed = await confirm(records, row.value);
                if (confirmed.kind === "absent") {
                  await retryRow("Recovered row changed during confirmation");
                  continue;
                }
                if (request.tellFound !== undefined) {
                  admit();
                  await until(request.tellFound());
                }
                completion.resolve(
                  await persist({ kind: "conversation", shown: true, effect: confirmed.value })
                );
              } else {
                completion.resolve(
                  await persist({
                    kind: "conversation",
                    shown: true,
                    row: row.value,
                    writtenAt: row.seenAt ?? now(),
                  })
                );
              }
              admit();
              return;
            }
            let command = decision.kind === "handled" ? decision.command : undefined;
            const starter = starterOf(view, identity);
            if (request.command !== undefined && command === undefined) {
              const launch = decideCommand(view, identity, request.command.authoritativeCreatedAt);
              if (launch.kind !== "launch")
                command = launch.command ?? {
                  identity,
                  command: request.command.text,
                  state: "result-not-known",
                };
              else {
                const { text } = request.command;
                let started: DeliveryWork<Outcome> | undefined;
                let guarded: DeliveryWork<Outcome> | undefined;
                try {
                  if (request.command.withStart === undefined) await begin(text);
                  else
                    guarded = await until(
                      request.command.withStart(
                        () => begin(text),
                        () => {
                          check();
                          if (!hasBegun)
                            throw new Error("Command start requires a confirmed reservation");
                          started ??= request.effect(begin);
                          return started;
                        }
                      )
                    );
                } catch (error) {
                  if (!(error instanceof StartRefusedError)) throw error;
                  if (error.isTakenBack) {
                    if (!open.has(work)) throw error;
                    admit();
                    completion.resolve(
                      await persist({ kind: "withdrawn", shown: false, reason: error.message })
                    );
                    return;
                  }
                  if (!isReadAgain) {
                    open.delete(work);
                    isReadAgain = true;
                    continue;
                  }
                  command = { identity, command: text, state: "result-not-known" };
                }
                if (guarded !== undefined) {
                  await run(guarded);
                  return;
                }
              }
            }
            if (command !== undefined) {
              open.delete(work);
              if (starters !== undefined && starter !== undefined && !isStarterGone) {
                await until(starters.refuseAtWork(starter));
                isStarterGone = true;
                continue;
              }
              if (command.state === "answered") {
                admit();
                completion.resolve(
                  await persist({ kind: "answered-command", shown: false, answer: command.answer })
                );
              } else if (identity.person === undefined) {
                admit();
                completion.resolve(
                  await persist({
                    kind: "passed-over",
                    shown: false,
                    reason: "this session took the message as a command",
                  })
                );
              } else {
                if (request.recoverCommand === undefined)
                  throw new Error("Handled command requires Dispatch answer recovery");
                const { recoverCommand } = request;
                const recovered = command;
                await start(() => recoverCommand(recovered));
              }
              return;
            }
            await startEffect();
            return;
          }
        } catch (error) {
          admission.reject(error);
          completion.reject(error);
        } finally {
          released.resolve();
          open.delete(work);
          takenBack.delete(work);
          live.splice(
            live.findIndex((open) => open.work === work),
            1
          );
          if (live.length === 0) liveBindings.delete(laneKey);
        }
      })();
      return work;
    },
  };
}
