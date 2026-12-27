import type { HandledIdentity, LiveDelivery } from "./identity";
import {
  attemptKey,
  decideDelivery,
  HandledIdentitySchema,
  identitiesMatch,
  identityKeys,
  textVersion,
} from "./identity";
import { decideCommand } from "./legacy-takeover";
import type {
  Binding,
  CommandPayload,
  CompletionPayload,
  ConfirmedHostRecords,
  ConfirmedOutcome,
  DeliveryWork,
  HostRead,
  HostRecord,
  HostRecords,
  ImportedOutcome,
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

export type DeliveryRequest<Outcome> = {
  readonly binding: Binding;
  readonly identity: HandledIdentity;
  readonly signal?: AbortSignal;
  readonly effect: () => DeliveryWork<Outcome>;
  readonly command?: {
    readonly text: string;
    readonly authoritativeCreatedAt: number | undefined;
    readonly withStart?: (
      reserve: () => Promise<void>,
      start: () => DeliveryWork<Outcome>
    ) => Promise<DeliveryWork<Outcome>>;
  };
  readonly recoverCommand?: (command: CommandPayload) => DeliveryWork<Outcome>;
};
export type DeliveryCoordinator<Outcome> = {
  deliver(request: DeliveryRequest<Outcome>): DeliveryWork<Outcome | ImportedOutcome>;
};
export type DeliveryCoordinatorOptions<Records extends HostRecords> = {
  readonly records: Records;
  readonly now?: () => number;
  readonly recordId?: () => string;
  readonly awaitRetry?: (reason: string) => Promise<void>;
};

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
  const liveBindings = new Map<string, Map<string, LiveDelivery<Result>>>();
  const lanes = new Map<string, Promise<void>>();

  return {
    deliver(request: DeliveryRequest<Outcome>) {
      const binding = { ...request.binding };
      const identity = HandledIdentitySchema.parse(request.identity);
      if (binding.sessionId !== identity.sessionId)
        throw new Error("Delivery recipient differs from its binding");
      const laneKey = JSON.stringify([binding.sessionId, binding.journalId]);
      const live = liveBindings.get(laneKey) ?? new Map<string, LiveDelivery<Result>>();
      liveBindings.set(laneKey, live);
      const empty = projectRecords(binding, []);
      if (empty.kind !== "found") throw new Error("Cannot create empty record projection");
      const pending = decideDelivery(empty.value, identity, live, now());
      const pendingWork = pending.kind === "pending" ? pending.completion : undefined;
      const keys = identityKeys(identity);
      for (const key of keys) {
        const previous = live.get(key);
        if (previous === undefined || previous.work !== pendingWork) continue;
        const attempt = attemptKey(identity);
        if (
          (attempt !== undefined &&
            attempt === attemptKey(previous.identity) &&
            textVersion(identity) === textVersion(previous.identity)) ||
          (identity.person === undefined &&
            previous.identity.person === undefined &&
            identitiesMatch(previous.identity, identity))
        ) {
          return previous.work;
        }
      }
      const admission = Promise.withResolvers<void>();
      const completion = Promise.withResolvers<Result>();
      const work: DeliveryWork<Result> = {
        admitted: admission.promise,
        effect: completion.promise,
      };
      void work.admitted.catch(() => undefined);
      void work.effect.catch(() => undefined);
      for (const key of keys) live.set(key, { identity, work });
      const predecessor = lanes.get(laneKey) ?? Promise.resolve();
      const released = Promise.withResolvers<void>();
      const lane = predecessor.then(() => released.promise);
      lanes.set(laneKey, lane);
      const check = () => {
        if (request.signal?.aborted === true) throw aborted(request.signal);
      };
      const retry = async (reason: string) => {
        check();
        await bound(awaitRetry(reason), request.signal);
        check();
      };
      const read = async <T>(
        operation: () => Promise<HostRead<T>>
      ): Promise<Exclude<HostRead<T>, { kind: "unavailable" }>> => {
        for (;;) {
          check();
          let result: HostRead<T>;
          try {
            result = await bound(operation(), request.signal);
          } catch (error) {
            check();
            await retry(error instanceof Error ? error.message : String(error));
            continue;
          }
          check();
          if (result.kind !== "unavailable") return result;
          await retry(result.reason);
        }
      };
      const append = async (record: HostRecord) => {
        for (;;) {
          check();
          let reason: string;
          try {
            if (records.capability === "confirmed") {
              const result = await bound(records.append(binding, [record]), request.signal);
              check();
              if (result.kind === "committed" && sameBinding(binding, result.receipt.binding))
                return;
              reason =
                result.kind === "unavailable"
                  ? result.reason
                  : "Completion append returned no matching durable receipt";
            } else {
              const result = await bound(records.append(binding, [record]), request.signal);
              check();
              if (result.kind === "written") return;
              reason = result.reason;
            }
          } catch (error) {
            check();
            reason = error instanceof Error ? error.message : String(error);
          }
          await retry(reason);
        }
      };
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
        await append({
          format: 1,
          required: true,
          ...binding,
          id: recordId(),
          recordedAt: now(),
          kind: "completion",
          payload: { identity, confirmation: records.capability, outcome } as CompletionPayload,
        });
        return outcome;
      };
      const admit = () => {
        admission.resolve();
        released.resolve();
      };
      const run = async (delivery: DeliveryWork<Outcome>) => {
        void delivery.effect.catch(() => undefined);
        await bound(delivery.admitted, request.signal);
        check();
        admit();
        completion.resolve(await persist(await bound(delivery.effect, request.signal)));
      };
      void (async () => {
        try {
          await bound(predecessor, request.signal);
          if (pendingWork !== undefined)
            await bound(
              pendingWork.effect.catch(() => undefined),
              request.signal
            );
          for (;;) {
            const answer = await read(() => records.read(binding));
            const view = answer.kind === "absent" ? empty.value : answer.value;
            const decision = decideDelivery(view, identity, undefined, now());
            if (decision.kind === "handled" && decision.completion !== undefined) {
              const saved = decision.completion;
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
                  const current = await read(() => records.findRow(binding, saved.identity));
                  if (current.kind === "found") {
                    const confirmedRecords = records;
                    const confirmed = await read(async () => {
                      const result = await confirmedRecords.confirmRow(binding, current.value);
                      if (
                        result.kind === "found" &&
                        (!sameRow(current.value, result.value.row) ||
                          !receiptCoversRow(result.value.receipt, current.value))
                      )
                        return {
                          kind: "unavailable" as const,
                          reason: "Save confirmation names a different row",
                        };
                      return result;
                    });
                    if (confirmed.kind === "absent") continue;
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
                    admit();
                    completion.resolve(
                      saved.outcome.kind === "conversation" ||
                        saved.outcome.kind === "legacy-unknown"
                        ? { kind: "conversation", shown: true, effect: confirmed.value }
                        : saved.outcome
                    );
                    return;
                  }
                  if (saved.confirmation === "unconfirmed-host") {
                    check();
                    await run(request.effect());
                    return;
                  }
                }
              }
              admit();
              completion.resolve(saved.outcome);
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
                const reservation: HostRecord<"command-state"> = {
                  format: 1,
                  required: true,
                  ...binding,
                  id: recordId(),
                  recordedAt: now(),
                  kind: "command-state",
                  payload: { identity, command: request.command.text, state: "started" },
                };
                let reserved = false;
                let reservationWrite: Promise<void> | undefined;
                let started: DeliveryWork<Outcome> | undefined;
                const reserve = (): Promise<void> => {
                  if (reservationWrite === undefined) {
                    reservationWrite = append(reservation).then(() => {
                      reserved = true;
                    });
                  }
                  return reservationWrite;
                };
                if (request.command.withStart !== undefined) {
                  const delivery = await bound(
                    request.command.withStart(reserve, () => {
                      check();
                      if (!reserved)
                        throw new Error("Command start requires a confirmed reservation");
                      if (started === undefined) started = request.effect();
                      return started;
                    }),
                    request.signal
                  );
                  await run(delivery);
                  return;
                }
                await reserve();
              }
            }
            if (command !== undefined) {
              if (command.state === "answered") {
                admit();
                completion.resolve(
                  await persist({ kind: "answered-command", shown: false, answer: command.answer })
                );
              } else {
                if (request.recoverCommand === undefined)
                  throw new Error("Handled command requires Dispatch answer recovery");
                await run(request.recoverCommand(command));
              }
              return;
            }
            if (request.command === undefined) {
              const row = await read(() => records.findRow(binding, identity));
              if (row.kind === "found") {
                if (records.capability === "confirmed") {
                  const confirmedRecords = records;
                  const confirmed = await read(async () => {
                    const result = await confirmedRecords.confirmRow(binding, row.value);
                    if (
                      result.kind === "found" &&
                      (!sameRow(row.value, result.value.row) ||
                        !receiptCoversRow(result.value.receipt, row.value))
                    ) {
                      return {
                        kind: "unavailable" as const,
                        reason: "Save confirmation names a different row",
                      };
                    }
                    return result;
                  });
                  if (confirmed.kind === "absent") {
                    await retry("Recovered row changed during confirmation");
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
                      writtenAt: now(),
                    })
                  );
                }
                admit();
                return;
              }
            }
            check();
            await run(request.effect());
            return;
          }
        } catch (error) {
          admission.reject(error);
          completion.reject(error);
        } finally {
          released.resolve();
          for (const key of keys) if (live.get(key)?.work === work) live.delete(key);
          if (live.size === 0) liveBindings.delete(laneKey);
          if (lanes.get(laneKey) === lane) lanes.delete(laneKey);
        }
      })();
      return work;
    },
  };
}
