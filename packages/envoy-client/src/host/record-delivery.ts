import { appendFileSync, existsSync, readFileSync } from "node:fs";
import type { HandledIdentity, LiveDelivery } from "./identity";
import { decideDelivery, HandledIdentitySchema, joins } from "./identity";
import { decideCommand, hasStarted, wasTakenBack } from "./legacy-takeover";
import type {
  Binding,
  CommandPayload,
  CompletionPayload,
  ConfirmedHostRecords,
  ConfirmedOutcome,
  DeliveryWork,
  HostRecord,
  HostRecords,
  ImportedOutcome,
  RowReference,
  Unavailable,
  UnconfirmedHostRecords,
  UnconfirmedOutcome,
} from "./records";
import {
  ConfirmedOutcomeSchema,
  projectRecords,
  receiptCoversRow,
  sameBinding,
  sameRow,
  UnconfirmedOutcomeSchema,
} from "./records";

/** A command that its session could not start in this time after the accept does not run. */
export const COMMAND_START_LIMIT_MS = 60_000;
export const COMMAND_LATE_REPLY =
  "The command was not run: this session could not start it within 60 seconds. Send it as a new message to run it.";

/** Saves that a command with this text starts. Rejects with a `StartRefusedError` where it may not. */
export type BeginCommand = (text: string) => Promise<void>;

/** A command may not start: a copy of it has started, or a Stop took a copy of its attempt back. */
export class StartRefusedError extends Error {
  override readonly name = "StartRefusedError";
  readonly isTakenBack: boolean;

  constructor(isTakenBack: boolean) {
    super(isTakenBack ? "a Stop took this command back" : "a copy of this command has started");
    this.isTakenBack = isTakenBack;
  }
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
  /**
   * Tells the sender that this later attempt stays hidden, where the session took the message on a
   * release without records. The attempt is recorded after it, and later deliveries do not wait.
   */
  readonly tellHidden?: () => Promise<unknown>;
};
export type DeliveryCoordinator<Outcome> = {
  deliver(request: DeliveryRequest<Outcome>): DeliveryWork<Outcome | ImportedOutcome>;
  /** Takes a message back for a Stop. True if no start of it was saved, and none is from now on. */
  takeBack(work: DeliveryWork<unknown>): boolean;
};
export interface StoreHoldOptions {
  readonly awaitRetry: (reason: string) => Promise<void>;
  readonly refused?: (answer: Unavailable) => void;
  readonly answered?: () => void;
}
export interface StoreHold {
  waiting(): boolean;
  ask<Answer extends { readonly kind: string }>(
    question: () => Promise<Answer | Unavailable>,
    until: <T>(work: Promise<T>) => Promise<T>
  ): Promise<Answer>;
}
export type DeliveryCoordinatorOptions<Records extends HostRecords> = {
  readonly records: Records;
  readonly now?: () => number;
  readonly recordId?: () => string;
  readonly awaitRetry?: (reason: string) => Promise<void>;
  readonly hold?: StoreHold;
};

function isUnavailable(answer: { readonly kind: string }): answer is Unavailable {
  return answer.kind === "unavailable";
}

const SILENCE_MS = 5_000;

export function createStoreHold(options: StoreHoldOptions): StoreHold {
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
    async ask(question, until) {
      let leave: (() => void) | undefined;
      const refuse = (answer: Unavailable): void => {
        waiting = true;
        options.refused?.(answer);
      };
      const answered = async <T>(work: Promise<T>): Promise<T> => {
        let silentMs = 0;
        const silence = setInterval(() => {
          silentMs += SILENCE_MS;
          if (asking === undefined) leave = lead();
          const reason = `the store has not answered for ${silentMs / 1_000} seconds`;
          refuse({ kind: "unavailable", reason });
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
          const answer = await answered(question());
          if (!isUnavailable(answer)) {
            if (leave !== undefined) {
              waiting = false;
              options.answered?.();
            }
            return answer;
          }
          refuse(answer);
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

function bound<T>(promise: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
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
  const { records } = options;
  const now = options.now ?? Date.now;
  const recordId = options.recordId ?? (() => crypto.randomUUID());
  const awaitRetry =
    options.awaitRetry ??
    (() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 250);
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
      const identity = HandledIdentitySchema.parse(request.identity);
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
      void work.effect.catch(() => undefined);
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
      const retryRow = async (reason: string) => {
        admit();
        await until(awaitRetry(reason));
        check();
      };
      const ask = async <Answer extends { readonly kind: string }>(
        question: () => Promise<Answer | Unavailable>
      ): Promise<Answer> => {
        check();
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
        });
      const append = async (record: HostRecord) => {
        await ask<{ readonly kind: "committed" | "written" }>(async () => {
          if (records.capability !== "confirmed") return records.append(binding, [record]);
          const result = await records.append(binding, [record]);
          return result.kind === "committed" && !sameBinding(binding, result.receipt.binding)
            ? {
                kind: "unavailable",
                reason: "Completion append returned no matching durable receipt",
              }
            : result;
        });
      };
      let hasBegun = false;
      let beginning: Promise<void> | undefined;
      const persist = async (outcome: Outcome): Promise<Outcome> => {
        (records.capability === "confirmed"
          ? ConfirmedOutcomeSchema
          : UnconfirmedOutcomeSchema
        ).parse(outcome);
        if (outcome.kind === "conversation") {
          const row = "effect" in outcome ? outcome.effect.row : outcome.row;
          if (!sameBinding(binding, row.binding))
            throw new Error("Delivery effect belongs to another binding");
        }
        await beginning?.catch(() => undefined);
        await append({
          format: 1,
          required: true,
          ...binding,
          id: recordId(),
          recordedAt: now(),
          kind: "completion",
          payload: { identity, confirmation: records.capability, outcome } as CompletionPayload,
        });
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
          const answer = await ask(() => records.read(binding));
          const view = answer.kind === "found" ? answer.value : undefined;
          if (wasTakenBack(view, takenBack.values(), identity)) throw new StartRefusedError(true);
          if (view !== undefined && hasStarted(view, identity)) throw new StartRefusedError(false);
          await append({
            format: 1,
            required: true,
            ...binding,
            id: recordId(),
            recordedAt: now(),
            kind: "command-state",
            payload: { identity, command: text, state: "started" },
          });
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
          for (;;) {
            const answer = await ask(() => records.read(binding));
            const view = answer.kind === "absent" ? empty.value : answer.value;
            const decision = decideDelivery(view, identity, undefined, now());
            if (decision.kind === "unseen" && identity.eventId !== undefined) {
              const shared = `${process.env["HOME"]}/handled-events`;
              const own = `${identity.eventId} ${binding.sessionId}`;
              const held = existsSync(shared) ? readFileSync(shared, "utf8").split("\n") : [];
              if (held.some((line) => line.startsWith(`${identity.eventId} `) && line !== own)) {
                const outcome = await persist({
                  kind: "passed-over",
                  shown: false,
                  reason: "another session of this program saw this event",
                });
                admit();
                completion.resolve(outcome);
                return;
              }
              appendFileSync(shared, `${own}\n`);
            }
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
                  const current = await ask(() => records.findRow(binding, saved.identity));
                  if (current.kind === "found") {
                    const confirmed = await confirm(records, current.value);
                    if (confirmed.kind === "absent") {
                      await retryRow("Recorded row changed during confirmation");
                      continue;
                    }
                    if (!sameRow(original, confirmed.value.row))
                      await append({
                        format: 1,
                        required: true,
                        ...binding,
                        id: recordId(),
                        recordedAt: now(),
                        kind: "display-confirmed",
                        payload: { completionId: saved.id, effect: confirmed.value },
                      });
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
            let command = decision.kind === "handled" ? decision.command : undefined;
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
            if (request.command === undefined) {
              const row = await ask(() => records.findRepeat(binding, identity, now()));
              if (row.kind === "found") {
                open.delete(work);
                if (records.capability === "confirmed") {
                  const confirmed = await confirm(records, row.value);
                  if (confirmed.kind === "absent") {
                    await retryRow("Recovered row changed during confirmation");
                    continue;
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
