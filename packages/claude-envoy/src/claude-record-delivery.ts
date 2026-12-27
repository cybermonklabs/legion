import { randomUUID } from "node:crypto"
import { setTimeout as delay } from "node:timers/promises"
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts"
import { outage } from "@legion/contracts/http-status"
import {
  type ConsumerFrame,
  type ConsumerGapNotice,
  gapNoticeText,
} from "@legion/envoy-client/consumer-delivery"
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  inboundTimestamp,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
} from "@legion/envoy-client/delivery"
import { envoyNoticeText } from "@legion/envoy-client/delivery-ledger"
import {
  type DispatchClient,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import {
  attemptKey,
  decideDelivery,
  type HandledIdentity,
  identitiesMatch,
  identityKeys,
  PersonIdentitySchema,
  textVersion,
} from "@legion/envoy-client/host/identity"
import { createDeliveryCoordinator } from "@legion/envoy-client/host/record-delivery"
import {
  type Binding,
  type CommandPayload,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type DeliveryWork,
  type DispatchAnswer,
  type DurableEffect,
  type DurableReceipt,
  type HostRead,
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  type HostWrite,
  type ImportedOutcome,
  projectRecords,
  type RecordView,
  type RowReference,
} from "@legion/envoy-client/host/records"
import { readInboundCard } from "@legion/envoy-client/inbound-card"
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn"
import {
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
  slashCommandFrom,
} from "@legion/pi-shared/dispatch-user-turn"
import {
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  StopUnreadError,
} from "@legion/pi-shared/stop-told"
import { type ModEvent, WITHDRAWABLE_MESSAGE_LIMIT } from "../hooks/mod-protocol"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { awaitsRow } from "./claude-host-records"
import type {
  ChannelDeliveryPath,
  ChannelInboxEntry,
  ChannelNotification,
  ChannelNotifier,
} from "./envoy-channel-server"
import { hostRecordsProof } from "./host-records-proof"
import type { SessionIdentity } from "./session-identity"
import type { PreparedRecordedTurn, UserTurnRouter } from "./user-turn-router"

const STORE_RETRY_MS = 250
const ROW_POLL_FIRST_MS = 50
const ROW_POLL_MS = 1_000
const ANSWER_RETRY_MS = 1_000
const ANSWER_RETRY_MAX_MS = 30_000
const OUTAGE_LINE_MS = 60_000
const WITHDRAWAL_SAVE_MS = 1_500
const INBOX_LIMIT = 50
const ROW_TAGS_MAX = 1_000

/** The recipient's conversation closed, or another took its place, before the delivery finished. */
export class DeliveryVisitEndedError extends Error {
  override readonly name = "DeliveryVisitEndedError"

  constructor() {
    super("the conversation this delivery names is no longer open here")
  }
}

class UnpreparedDeliveryError extends Error {}

export type RecordedOutcome = ConfirmedOutcome | ImportedOutcome

/** What the delivery needs of a host's records. */
export interface DeliveryRecords extends ConfirmedHostRecords {
  /** The card with the mark that finds its row again. */
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  /** Only a host whose rows of a person's words have a UUID that it can learn has these three. */
  recordPersonAttempt?(identity: HandledIdentity, words: string): Promise<HostWrite>
  refusePersonAttempt?(identity: HandledIdentity): Promise<HostWrite>
  recordPersonAttribution?(
    identity: HandledIdentity,
    uuid: string,
    words?: string,
  ): Promise<HostWrite>
  /** The row saved for a person's message, where another hook gave it other words. */
  findChangedRow?(identity: HandledIdentity): Promise<HostRead<RowReference>>
}

export interface ClaudeRecordRuntimeOptions {
  readonly binding: Binding
  readonly records: DeliveryRecords
  readonly now?: () => number
  readonly storeRetryMs?: number
  readonly rowPollMs?: number
  readonly answerRetryMs?: number
  readonly log?: (line: string) => void
}

/** One conversation's records, and the waits every delivery into that conversation shares. */
export interface ClaudeRecordRuntime {
  readonly binding: Binding
  readonly now: () => number
  read(): Promise<RecordView>
  append(records: readonly HostRecord[]): Promise<DurableReceipt>
  record<Kind extends HostRecordKind>(
    kind: Kind,
    payload: HostRecordPayloads[Kind],
  ): HostRecord<Kind>
  complete(identity: HandledIdentity, outcome: ConfirmedOutcome): Promise<void>
  card(identity: HandledIdentity, content: string): Promise<string>
  /** Saves that a note of the person's words is about to be written, before its row has a UUID. */
  attempt(identity: HandledIdentity, words: string): Promise<void>
  /** Saves that Claude Code refused that note. */
  attemptRefused(identity: HandledIdentity): Promise<void>
  /** Saves which row carries the message, and the words that this row has to hold. */
  attribute(identity: HandledIdentity, uuid: string, words?: string): Promise<void>
  find(identity: HandledIdentity): Promise<DurableEffect | undefined>
  row(identity: HandledIdentity, check: () => void, signal?: AbortSignal): Promise<DurableEffect>
  rowsChanged(): void
  deliver(request: {
    readonly identity: HandledIdentity
    readonly effect: () => DeliveryWork<ConfirmedOutcome>
    readonly command?: PreparedRecordedTurn["command"]
    readonly recoverCommand?: (command: CommandPayload) => DeliveryWork<ConfirmedOutcome>
  }): DeliveryWork<RecordedOutcome>
  answer(
    delivery: DispatchDelivery,
    post: () => Promise<void>,
  ): Promise<DispatchAnswer | { readonly refused: string }>
  observe(event: ModEvent): void
  messageOf(row: string): string | undefined
  displaysConfirmed(): Promise<void>
  /** Resolves once no delivery or completion write of this conversation is unfinished. */
  idle(): Promise<void>
  /** Ends every wait of this conversation at once, and resolves once no store call still runs. */
  close(): Promise<void>
}

function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    !(error instanceof DispatchNoRouteError) &&
    error.status !== 401 &&
    !outage(error.status)
  )
}

/** Another hook gave the person's row other words, so the row is not the person's message. */
export class ChangedWordsError extends Error {
  constructor() {
    super(
      "Another Claude Code hook changed the words of this message, so the session did not get it as you wrote it. Send it again to try again.",
    )
  }
}

/** Ends the caller's wait at the abort, also where the store itself never answers. */
export function untilAborted<T>(work: Promise<T>, signal: AbortSignal): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>()
  const stop = (): void => reject(signal.reason)
  if (signal.aborted) stop()
  else signal.addEventListener("abort", stop, { once: true })
  void work.then(resolve, reject).finally(() => signal.removeEventListener("abort", stop))
  return promise
}

export function createClaudeRecordRuntime(
  options: ClaudeRecordRuntimeOptions,
): ClaudeRecordRuntime {
  const store = options.records
  const binding = { ...options.binding }
  const now = options.now ?? Date.now
  const lifetime = new AbortController()
  const { signal } = lifetime
  const projected = projectRecords(binding, [])
  if (projected.kind !== "found") throw new Error("the empty record projection is unavailable")
  const empty = projected.value

  const tags = new Map<string, string>()
  const during = <T>(works: Set<Promise<unknown>>, work: Promise<T>): Promise<T> => {
    works.add(work)
    const settle = (): void => {
      works.delete(work)
    }
    work.then(settle, settle)
    return work
  }
  const pending = new Set<Promise<unknown>>()
  const tracked = <T>(work: Promise<T>): Promise<T> => during(pending, work)
  const calls = new Set<Promise<unknown>>()
  // A store call runs on after its caller's wait ends, so `close` has to know each one.
  const records: DeliveryRecords = {
    capability: store.capability,
    read: (address) => during(calls, store.read(address)),
    append: (address, batch) => during(calls, store.append(address, batch)),
    findRow: (address, identity) => during(calls, store.findRow(address, identity)),
    confirmRow: (address, row) => during(calls, store.confirmRow(address, row)),
    prepareCard: (identity, content) => during(calls, store.prepareCard(identity, content)),
  }
  const undisplayed = new Map<string, HandledIdentity>()
  let confirming: Promise<void> | undefined
  let rowWake = Promise.withResolvers<void>()
  let outageLine: { readonly reason: string; readonly at: number } | undefined

  const outageWait = async (reason: string): Promise<void> => {
    if (outageLine?.reason !== reason || now() - outageLine.at >= OUTAGE_LINE_MS) {
      outageLine = { reason, at: now() }
      options.log?.(`durable delivery waits for this session's records — ${reason}`)
    }
    await delay(options.storeRetryMs ?? STORE_RETRY_MS, undefined, { signal })
  }

  const read = async (): Promise<RecordView> => {
    for (;;) {
      signal.throwIfAborted()
      const answer = await untilAborted(records.read(binding), signal)
      if (answer.kind === "found") return answer.value
      if (answer.kind === "absent") return empty
      await outageWait(answer.reason)
    }
  }

  const append = async (batch: readonly HostRecord[]): Promise<DurableReceipt> => {
    for (;;) {
      signal.throwIfAborted()
      const written = await untilAborted(records.append(binding, batch), signal)
      if (written.kind === "committed") return written.receipt
      await outageWait(written.reason)
    }
  }

  const record: ClaudeRecordRuntime["record"] = <Kind extends HostRecordKind>(
    kind: Kind,
    payload: HostRecordPayloads[Kind],
  ) =>
    ({
      format: 1,
      required: true,
      ...binding,
      id: randomUUID(),
      recordedAt: now(),
      kind,
      payload,
    }) as HostRecord<Kind>

  const savePerson = async (save: () => Promise<HostWrite> | undefined): Promise<void> => {
    for (;;) {
      signal.throwIfAborted()
      const saving = save()
      if (saving === undefined) {
        throw new Error("this host does not name a person's row by its UUID")
      }
      const written = await untilAborted(during(calls, saving), signal)
      if (written.kind === "committed") return
      await outageWait(written.reason)
    }
  }

  const tag = (uuid: string, person: HandledIdentity["person"]): void => {
    if (person?.resource === "message") rememberBoundedEntry(tags, uuid, person.id, ROW_TAGS_MAX)
  }

  const find = async (identity: HandledIdentity): Promise<DurableEffect | undefined> => {
    for (;;) {
      signal.throwIfAborted()
      const row = await untilAborted(records.findRow(binding, identity), signal)
      if (row.kind === "absent") return undefined
      if (row.kind === "found") {
        const effect = await untilAborted(records.confirmRow(binding, row.value), signal)
        if (effect.kind === "found") {
          const { person } = effect.value.row
          if (person !== undefined) tag(person.uuid, person)
          return effect.value
        }
        await outageWait(
          effect.kind === "unavailable" ? effect.reason : "the found row left the transcript",
        )
        continue
      }
      await outageWait(row.reason)
    }
  }

  const coordinator = createDeliveryCoordinator({ records, now, awaitRetry: outageWait })

  const confirmDisplays = async (): Promise<void> => {
    for (const [completionId, identity] of undisplayed) {
      const effect = await find(identity)
      if (effect === undefined) continue
      await append([record("display-confirmed", { completionId, effect })])
      undisplayed.delete(completionId)
    }
  }

  const noteUndisplayed = (view: RecordView): void => {
    for (const saved of view.completions) {
      if (saved.outcome.kind === "stop-not-known" && saved.displayEffect === undefined) {
        undisplayed.set(saved.id, saved.identity)
      }
    }
  }

  const runtime: ClaudeRecordRuntime = {
    binding,
    now,
    read,
    append,
    record,
    find,
    async complete(identity, outcome) {
      await tracked(
        append([record("completion", { identity, confirmation: "confirmed", outcome })]),
      )
    },
    async card(identity, content) {
      for (;;) {
        signal.throwIfAborted()
        const prepared = await untilAborted(records.prepareCard(identity, content), signal)
        if (prepared.kind === "found") return prepared.value
        await outageWait(
          prepared.kind === "unavailable" ? prepared.reason : "the record file has no metadata",
        )
      }
    },
    attempt: (identity, words) => savePerson(() => store.recordPersonAttempt?.(identity, words)),
    attemptRefused: (identity) => savePerson(() => store.refusePersonAttempt?.(identity)),
    async attribute(identity, uuid, words) {
      const key = attemptKey(identity)
      const recorded = key === undefined ? undefined : (await read()).personAttributions.get(key)
      if (recorded === undefined || awaitsRow(recorded)) {
        await savePerson(() => store.recordPersonAttribution?.(identity, uuid, words))
      } else if (recorded.uuid !== uuid) {
        throw new Error("this Dispatch attempt already names another conversation row")
      }
      tag(uuid, identity.person)
    },
    async row(identity, check, rowSignal) {
      const longest = options.rowPollMs ?? ROW_POLL_MS
      const ended = rowSignal === undefined ? signal : AbortSignal.any([signal, rowSignal])
      let wait = Math.min(ROW_POLL_FIRST_MS, longest)
      for (;;) {
        ended.throwIfAborted()
        check()
        const woken = rowWake.promise.then(() => true)
        const effect = await find(identity)
        if (effect !== undefined) return effect
        const changing =
          identity.person === undefined ? undefined : store.findChangedRow?.(identity)
        if (
          changing !== undefined &&
          (await untilAborted(during(calls, changing), signal)).kind === "found"
        ) {
          throw new ChangedWordsError()
        }
        const waited = new AbortController()
        try {
          const changed = await Promise.race([
            woken,
            delay(wait, false, { signal: AbortSignal.any([ended, waited.signal]) }),
          ])
          // The mod reports a row before Claude Code writes it, so the next looks come quickly.
          wait = Math.min(changed ? ROW_POLL_FIRST_MS : wait * 2, longest)
        } finally {
          waited.abort()
        }
      }
    },
    rowsChanged() {
      const woken = rowWake
      rowWake = Promise.withResolvers<void>()
      woken.resolve()
      if (undisplayed.size > 0) void runtime.displaysConfirmed().catch(() => undefined)
    },
    deliver({ identity, effect, command, recoverCommand }) {
      const work = coordinator.deliver({
        binding,
        identity,
        signal,
        effect,
        ...(command === undefined ? {} : { command }),
        ...(recoverCommand === undefined ? {} : { recoverCommand }),
      })
      void tracked(work.effect)
        .then(async (outcome) => {
          if (outcome.kind === "stop-not-known") noteUndisplayed(await read())
        })
        .catch(() => undefined)
      return work
    },
    async answer(delivery, post) {
      let wait = options.answerRetryMs ?? ANSWER_RETRY_MS
      for (;;) {
        signal.throwIfAborted()
        try {
          await post()
          break
        } catch (error) {
          if (error instanceof DispatchWriteLandedError) break
          if (refusedForGood(error)) return { refused: messageFor(error) }
          options.log?.(
            `Dispatch has not confirmed the answer to ${delivery.resource} ${delivery.id}; it is sent again — ${messageFor(error)}`,
          )
        }
        await delay(wait, undefined, { signal })
        wait = Math.min(wait * 2, ANSWER_RETRY_MAX_MS)
      }
      return {
        kind: "dispatch-answer",
        resource: delivery.resource,
        id: delivery.id,
        attempt: delivery.attempt,
        target: deliveryTarget(binding, delivery),
        mode: delivery.mode,
        confirmedAt: now(),
      }
    },
    observe(event) {
      if (event.kind !== "append" || event.message.type !== "user") return
      if (event.dispatchMessageId !== undefined) {
        rememberBoundedEntry(tags, event.uuid, event.dispatchMessageId, ROW_TAGS_MAX)
      }
      runtime.rowsChanged()
    },
    messageOf: (row) => tags.get(row),
    displaysConfirmed() {
      confirming ??= (async () => {
        const view = await read()
        for (const person of view.personAttributions.values()) tag(person.uuid, person)
        noteUndisplayed(view)
        await confirmDisplays()
      })().finally(() => {
        confirming = undefined
      })
      return confirming
    },
    async idle() {
      while (pending.size > 0) await Promise.allSettled(pending)
    },
    async close() {
      lifetime.abort()
      while (calls.size > 0) await Promise.allSettled(calls)
    },
  }
  return runtime
}

function deliveryTarget(binding: Binding, delivery: DispatchDelivery): string {
  return delivery.replyFields["target"] ?? `session:${binding.sessionId}`
}

function editedAt(payload: string | undefined): string | undefined {
  if (payload === undefined) return undefined
  let value: unknown
  try {
    value = JSON.parse(payload)
  } catch {
    return undefined
  }
  const field = (holder: unknown, key: string): unknown =>
    typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined
  const edited = field(field(field(value, "event") ?? value, "payload"), "edited_at")
  const parsed = PersonIdentitySchema.shape.edited_at.safeParse(edited)
  return parsed.success ? parsed.data : undefined
}

const named = (value: string | undefined): string | undefined => (value === "" ? undefined : value)

/** The identity a frame carries, its source taken from the envelope and never from its words. */
export function claudeHandledIdentity(
  binding: Binding,
  rendered: RenderInboundResult,
  frame?: Pick<ConsumerFrame, "streamID" | "streamSeq">,
): HandledIdentity {
  const { envelope, delivery } = rendered
  const eventId = named(envelope?.event_id)
  const sourceEventId = named(envelope?.source_event_id)
  const dedupeKey = named(envelope?.dedupe_key)
  const source = named(envelope?.source) ?? "envoy"
  const edited = delivery === undefined ? undefined : editedAt(envelope?.payload)
  const person =
    delivery === undefined || source !== "dispatch"
      ? undefined
      : PersonIdentitySchema.safeParse({
          resource: delivery.resource,
          id: delivery.id,
          target: deliveryTarget(binding, delivery),
          attempt: delivery.attempt,
          mode: delivery.mode,
          ...(edited === undefined ? {} : { edited_at: edited }),
        }).data
  return {
    sessionId: binding.sessionId,
    source,
    ...(source === "agent" || source === "envoy"
      ? {
          sessionMail: true,
          sender: envelope?.source_session ?? source,
          words:
            readInboundCard(rendered.content)?.words?.text ??
            envelope?.payload ??
            envelope?.payload_summary ??
            rendered.content,
        }
      : {}),
    eventId:
      eventId ??
      (frame === undefined
        ? `delivery:${randomUUID()}`
        : `relay:${frame.streamID}:${frame.streamSeq}`),
    ...(sourceEventId === undefined ? {} : { sourceEventId }),
    ...(dedupeKey === undefined ? {} : { dedupeKey }),
    ...(person === undefined ? {} : { person }),
  }
}

function markableCard(content: string): string {
  return readInboundCard(content) === undefined
    ? envoyNoticeText({ notice: "Dispatch", detail: content })
    : content
}

type Prepared =
  | { readonly kind: "handled" | "card" }
  | { readonly kind: "turn"; readonly turn: PreparedRecordedTurn }

interface Active {
  readonly identity: HandledIdentity
  readonly keys: ReadonlySet<string>
  readonly settled: Promise<void>
}

interface PersonEntry {
  readonly id: string
  readonly recipient: string
  readonly open: () => boolean
  readonly holds: Set<Promise<void>>
  readonly stopped: PromiseWithResolvers<"withdrawn" | "not-known">
  /** False when the records or the transcript already show the message, so it was not withdrawn. */
  readonly withdraw: () => Promise<boolean>
  state: "waiting" | "handed" | "withdrawn"
  inEffect: boolean
  /** Tells the person that the outcome is not known, since the Stop's answer goes without this message. */
  readonly leftOut: () => void
  saved?: Promise<boolean>
}

function joins(live: HandledIdentity, next: HandledIdentity): boolean {
  const attempt = attemptKey(next)
  if (attempt !== undefined) {
    return attempt === attemptKey(live) && textVersion(next) === textVersion(live)
  }
  return live.person === undefined && identitiesMatch(live, next)
}

export interface ClaudeRecordDeliveryOptions {
  readonly identity: SessionIdentity
  readonly runtime: () => ClaudeRecordRuntime | undefined
  readonly notifier: ChannelNotifier
  readonly router: () => UserTurnRouter | undefined
  readonly reply: (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    recipient: string,
  ) => Promise<void>
  readonly dispatch?: ((ms: number) => Promise<DispatchClient | undefined>) | undefined
  readonly deliveryWritten?: ((deliveryKey: string | undefined) => void) | undefined
  readonly unreadPersonMessages?: (() => Promise<readonly string[]>) | undefined
  readonly stderr: (line: string) => void
  readonly stopping?: () => boolean
}

export interface ClaudeRecordDelivery extends ChannelDeliveryPath {
  /**
   * The ids of `withdrawn` whose withdrawal the records hold, so that no restart runs them. A message whose withdrawal
   * is not saved in the time that a Stop has is left out, and its person is told that its outcome is not known.
   */
  savedWithdrawals(withdrawn: readonly string[]): Promise<readonly string[]>
}

const COMMAND_RESULT_NOT_KNOWN =
  "its result is not known. The session stopped before it recorded one, or the command was sent before this session kept that record, so it does not run again. Send it as a new message to run it."

export function createClaudeRecordDelivery(
  input: ClaudeRecordDeliveryOptions,
): ClaudeRecordDelivery {
  const inbox: ChannelInboxEntry[] = []
  const active = new Set<Active>()
  const people = new Set<PersonEntry>()
  const stops = new Set<Promise<void>>()
  const namedByStops = new Set<string>()
  let preparing: Promise<unknown> = Promise.resolve()
  let admitting: Promise<unknown> = Promise.resolve()

  const list = (rendered: RenderInboundResult): void => {
    const { envelope } = rendered
    if (envelope === undefined) return
    const eventId = envelope.event_id
    if (eventId !== undefined && inbox.some((entry) => entry.event_id === eventId)) return
    if (rendered.payloadShownAsText !== undefined) {
      input.stderr(
        `envoy-channel: message ${eventId ?? "unknown"}'s payload is shown as its text; the card could not lay it out (${rendered.payloadShownAsText})\n`,
      )
    }
    inbox.unshift({
      event_id: eventId ?? "unknown",
      at: inboundTimestamp(envelope.issued_at),
      from: envelope.source_session ?? envelope.source,
      summary: envelope.payload_summary ?? "unknown",
    })
    if (inbox.length > INBOX_LIMIT) inbox.pop()
  }

  return {
    enqueue({ subject, raw, frame, late, deliveryKey }, lifetime) {
      const runtime = input.runtime()
      if (runtime === undefined) {
        return Promise.reject(new Error("this session's delivery records are not open"))
      }
      const recipient = input.identity.id
      const rendered = renderInbound(raw, recipient, subject)
      const identity = claudeHandledIdentity(runtime.binding, rendered, frame)
      const target = rendered.delivery
      const candidate = isUserTurnCandidate(rendered) ? rendered.delivery : undefined
      const passedOver = late === true && target?.mode === "btw"
      const check = (): void => {
        if (!lifetime.isOpen() || recipient !== input.identity.id) {
          throw new DeliveryVisitEndedError()
        }
      }

      const withdrawnByStop: ConfirmedOutcome = {
        kind: "withdrawn",
        shown: false,
        reason: "a Stop withdrew the message before Claude Code got it",
      }
      const placed = async (): Promise<boolean> =>
        decideDelivery(await runtime.read(), identity, undefined, runtime.now()).kind ===
          "handled" || (await runtime.find(identity)) !== undefined
      let notKnown: Promise<DispatchAnswer | { readonly refused: string }> | undefined
      const entry: PersonEntry | undefined =
        candidate === undefined
          ? undefined
          : {
              id: candidate.id,
              recipient,
              open: lifetime.isOpen,
              holds: new Set(),
              stopped: Promise.withResolvers(),
              withdraw: async () => {
                if ((await placed()) || notKnown !== undefined) return false
                lifetime.started()
                await runtime.complete(identity, withdrawnByStop)
                return true
              },
              leftOut: () => {
                const isCommand = candidate.body.startsWith("/")
                notKnown = tell(candidate, {
                  error: isCommand ? STOP_NOT_SAVED_COMMAND : STOP_NOT_SAVED,
                })
                notKnown.catch(() => undefined)
              },
              state: "waiting",
              inEffect: false,
            }
      const start = (): void => {
        check()
        if (entry !== undefined) entry.state = "handed"
        lifetime.started()
        const { binding } = runtime
        void hostRecordsProof("hand-over", { binding, identity }).catch(() => undefined)
      }
      const holding = (): readonly Promise<void>[] =>
        entry?.state === "waiting"
          ? [...entry.holds, ...(input.unreadPersonMessages === undefined ? [] : stops)]
          : []
      const clearOfStops = async (): Promise<void> => {
        for (let held = holding(); held.length > 0; held = holding()) await Promise.race(held)
      }
      const withdrawn = (): boolean => entry?.state === "withdrawn"
      const guard = async <T>(write: () => Promise<T>): Promise<T | "withdrawn"> => {
        await clearOfStops()
        if (withdrawn()) return "withdrawn"
        check()
        return await write()
      }

      const tell = (
        delivery: DispatchDelivery,
        result: DeliveryReplyArgs,
      ): Promise<DispatchAnswer | { readonly refused: string }> =>
        runtime.answer(delivery, () => input.reply(delivery, result, recipient))

      /** Saves what the person was told, over a withdrawal that was saved too late for the Stop's answer. */
      const saveNotKnown = async (): Promise<ConfirmedOutcome> => {
        const answer = await notKnown
        if (answer === undefined) throw new Error("the Stop's answer named this message")
        lifetime.started()
        const outcome: ConfirmedOutcome =
          "refused" in answer
            ? { kind: "failed", shown: false, reason: answer.refused }
            : { kind: "stop-not-known", shown: false, answer }
        await runtime.complete(identity, outcome)
        return outcome
      }

      const refuse = async (
        delivery: DispatchDelivery,
        reason: string,
      ): Promise<ConfirmedOutcome> => {
        await tell(delivery, { error: reason })
        return { kind: "refused", shown: false, reason }
      }

      const queueFull = async (): Promise<boolean> => {
        if (full) return true
        if (entry === undefined || input.unreadPersonMessages === undefined) return false
        const held = new Set(await input.unreadPersonMessages())
        for (const other of people) {
          if (other !== entry && other.recipient === recipient && other.open()) held.add(other.id)
        }
        return held.size >= WITHDRAWABLE_MESSAGE_LIMIT && !held.has(entry.id)
      }

      const prepare = async (): Promise<Prepared> => {
        check()
        const view = await runtime.read()
        check()
        if (decideDelivery(view, identity, undefined, runtime.now()).kind === "handled") {
          return { kind: "handled" }
        }
        if (target === undefined || passedOver || rendered.rejectedDelivery !== undefined) {
          return { kind: "card" }
        }
        if (target.mode !== "btw" && (await runtime.find(identity)) !== undefined) {
          return { kind: "handled" }
        }
        check()
        if (withdrawn()) return { kind: "card" }
        if (await queueFull()) {
          const reason = `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`
          return {
            kind: "turn",
            turn: { kind: "refused", work: () => settledWork(refuse(target, reason)) },
          }
        }
        let turn: PreparedRecordedTurn | undefined
        try {
          turn = await input.router()?.prepareRecorded?.({
            rendered,
            identity,
            view,
            check,
            start,
            guard,
            stopped: entry?.stopped.promise ?? new Promise(() => undefined),
            ...(frame === undefined ? {} : { frame }),
          })
        } catch (error) {
          if (!(error instanceof StopUnreadError)) throw error
          // A Stop can withdraw the message while Dispatch is asked, and then no answer is needed.
          await clearOfStops()
          if (!withdrawn()) throw error
        }
        return turn === undefined ? { kind: "card" } : { kind: "turn", turn }
      }

      const writeCard = async (admit: () => void): Promise<ConfirmedOutcome> => {
        const whole =
          input.dispatch === undefined
            ? rendered
            : await renderWithWholeBody(rendered, recipient, input.dispatch, (body) =>
                renderInbound(raw, recipient, subject, body),
              )
        const content = await runtime.card(identity, markableCard(whole.content))
        const eventId = whole.envelope?.event_id
        const notification: ChannelNotification = {
          content,
          ...(eventId === undefined ? {} : { eventId }),
          ...(target?.resource === "message" && whole.payloadShownAsText === undefined
            ? { dispatchMessageId: target.id }
            : {}),
        }
        const written = await guard(async () => {
          start()
          input.deliveryWritten?.(deliveryKey)
          if (input.notifier.card === undefined) {
            return await input.notifier.notification(notification, deliveryKey)
          }
          const queued = input.notifier.card(notification)
          admit()
          return await queued
        })
        admit()
        if (written === "withdrawn") {
          return withdrawnByStop
        }
        if (typeof written === "object" && written.outcome === "withdrawn") {
          throw new Error(
            `the Legion inbox withdrew ${eventId ?? "a line"}, which carries no person's message: ${written.reason}`,
          )
        }
        runtime.rowsChanged()
        return {
          kind: "conversation",
          shown: true,
          effect: await runtime.row(identity, check),
        }
      }

      const takeTurn = async (
        turn: PreparedRecordedTurn,
        admit: () => void,
      ): Promise<ConfirmedOutcome> => {
        const work = turn.work()
        void work.effect.catch(() => undefined)
        await work.admitted
        admit()
        const outcome = await work.effect
        if (outcome.kind !== "withdrawn" || turn.kind === "stopped") return outcome
        if (entry === undefined || candidate === undefined) return outcome
        if (entry.state === "withdrawn") return outcome
        await Promise.all(stops)
        if (namedByStops.delete(entry.id)) return outcome
        const by = input.unreadPersonMessages === undefined ? "the Legion bridge" : "a Stop"
        return await refuse(
          candidate,
          `Claude Code did not run this message: ${by} withdrew it (${outcome.reason}). Send it again to run it.`,
        )
      }

      const handOver = (prepared: Prepared | undefined): DeliveryWork<ConfirmedOutcome> => {
        const admitted = Promise.withResolvers<void>()
        const effect = (async (): Promise<ConfirmedOutcome> => {
          if (prepared === undefined || prepared.kind === "handled") {
            throw new UnpreparedDeliveryError()
          }
          check()
          if (entry !== undefined) entry.inEffect = true
          if (rendered.rejectedDelivery !== undefined) {
            input.stderr(
              `envoy-channel: rejecting malformed Dispatch targeted delivery ${rendered.rejectedDelivery.id}\n`,
            )
            lifetime.started()
            admitted.resolve()
            return await refuse(
              rendered.rejectedDelivery,
              "Invalid Dispatch targeted delivery frame",
            )
          }
          if (rendered.malformedDelivery === true) {
            input.stderr(
              "envoy-channel: dropping malformed Dispatch targeted delivery without a reply address\n",
            )
            return { kind: "passed-over", shown: false, reason: "the frame names no reply address" }
          }
          if (rendered.skip) {
            return { kind: "passed-over", shown: false, reason: "the event shows to nobody here" }
          }
          if (passedOver) {
            input.stderr(
              `envoy-channel: passing over late BTW ${rendered.envelope?.event_id ?? "unknown"}: it was asked while this session was not taking messages\n`,
            )
            return {
              kind: "passed-over",
              shown: false,
              reason: "asked while this session was not taking messages",
            }
          }
          return prepared.kind === "turn"
            ? await takeTurn(prepared.turn, admitted.resolve)
            : await writeCard(admitted.resolve)
        })()
        effect.then(() => admitted.resolve(), admitted.reject)
        return { admitted: admitted.promise, effect }
      }

      const recoverCommand = (command: CommandPayload): DeliveryWork<ConfirmedOutcome> =>
        settledWork(
          (async (): Promise<ConfirmedOutcome> => {
            if (target === undefined) throw new Error("a recorded command names no Dispatch item")
            const stopped = await input.router()?.stopOutcome?.(identity, await runtime.read())
            check()
            if (stopped !== undefined) return stopped
            lifetime.started()
            const body = `${slashCommandFrom(target.body) ?? command.command}: ${COMMAND_RESULT_NOT_KNOWN}`
            const answer = await tell(target, { body, followUp: true })
            return "refused" in answer
              ? { kind: "failed", shown: false, reason: answer.refused }
              : {
                  kind: "answered-command",
                  shown: false,
                  answer: { ...answer, body, commandOutcome: "not-known" },
                }
          })(),
        )

      const keys = new Set(identityKeys(identity))
      const earlier = [...active].filter((other) => [...keys].some((key) => other.keys.has(key)))
      const joined = earlier.some((other) => joins(other.identity, identity))
      const full =
        entry !== undefined &&
        [...people].filter((other) => other.recipient === recipient && other.open()).length >=
          WITHDRAWABLE_MESSAGE_LIMIT
      if (entry !== undefined && !joined) people.add(entry)
      const ahead = earlier.length === 0 ? preparing.then(prepare) : undefined
      if (ahead !== undefined) preparing = ahead.catch(() => undefined)

      if (target !== undefined && !passedOver && input.router() !== undefined) {
        const movedReply = async (result: DeliveryReplyArgs): Promise<boolean> => {
          try {
            await input.reply(target, result, recipient)
            return true
          } catch (error) {
            input.stderr(
              `envoy-channel: could not tell Dispatch that ${target.resource} ${target.id} did not reach the closed session — ${messageFor(error)}\n`,
            )
            return error instanceof DispatchWriteLandedError
          }
        }
        lifetime.replyOnClose(async () => {
          if (withdrawn()) return "done"
          const prepared = await ahead?.catch(() => undefined)
          if (withdrawn()) return "done"
          const kind = target.mode === "btw" ? "side-question" : preparedTurnKind(prepared)
          if (kind === "plain") {
            await movedReply({ body: MOVED_ACCEPTED_SEND_REPLY })
            return "nak"
          }
          if (kind !== "side-question" && kind !== "command") return "nak"
          const moved: DeliveryReplyArgs =
            kind === "command"
              ? { body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" }
              : { error: MOVED_BTW_REFUSAL }
          if (!(await movedReply(moved))) return "nak"
          await runtime.complete(identity, {
            kind: "refused",
            shown: false,
            reason: "the session closed before it started",
          })
          return "done"
        })
      }

      const admitted = Promise.withResolvers<void>()
      const run = admitting.then(async (): Promise<RecordedOutcome> => {
        if (!joined) await Promise.all(earlier.map((other) => other.settled))
        let prepared = joined ? undefined : await (ahead ?? prepare())
        for (;;) {
          await clearOfStops()
          if (entry?.state === "withdrawn") {
            const saved = await entry.saved
            if (notKnown !== undefined && (saved === true || !(await placed()))) {
              return await saveNotKnown()
            }
            if (saved === true) return withdrawnByStop
            entry.state = "handed"
          }
          check()
          const command = prepared?.kind === "turn" ? prepared.turn.command : undefined
          const taking = prepared
          const work = runtime.deliver({
            identity,
            effect: () => handOver(taking),
            ...(command === undefined
              ? {}
              : {
                  command: {
                    ...command,
                    // `begin` launches the command before it returns, so no Stop can fit between
                    // the last check of the recipient and the launch.
                    async withStart(reserve, begin) {
                      if (entry !== undefined) entry.inEffect = true
                      const started = await guard(async () => {
                        await reserve()
                        return await guard(() => Promise.resolve(begin()))
                      })
                      return started === "withdrawn"
                        ? settledWork(Promise.resolve(withdrawnByStop))
                        : started
                    },
                  },
                }),
            ...(target === undefined ? {} : { recoverCommand }),
          })
          try {
            await work.admitted
          } catch (error) {
            if (!(error instanceof UnpreparedDeliveryError)) throw error
            if (entry !== undefined) people.add(entry)
            prepared = await prepare()
            continue
          }
          admitted.resolve()
          const outcome = await work.effect
          if (outcome.kind === "conversation") list(rendered)
          if (outcome.kind === "withdrawn" && notKnown !== undefined) return await saveNotKnown()
          return outcome
        }
      })
      admitting = Promise.race([admitted.promise, run.catch(() => undefined)])

      const settled = run.then(
        () => undefined,
        () => undefined,
      )
      const self: Active = { identity, keys, settled }
      active.add(self)
      if (entry !== undefined) {
        entry.saved = run.then(
          (outcome) => outcome.kind === "withdrawn",
          () => false,
        )
      }
      void settled.then(() => {
        active.delete(self)
        if (entry !== undefined) people.delete(entry)
      })
      return run.then(() => true)
    },

    markWaitingPersonMessages() {
      const hold = Promise.withResolvers<void>()
      const captured = [...people].filter(
        (entry) => entry.recipient === input.identity.id && entry.open(),
      )
      const waiting = captured.filter((entry) => entry.state === "waiting")
      const handed = captured.filter((entry) => entry.state === "handed")
      for (const entry of waiting) entry.holds.add(hold.promise)
      stops.add(hold.promise)
      return {
        async ids() {
          return waiting
            .filter((entry) => entry.state === "waiting" && entry.open())
            .map((entry) => entry.id)
        },
        finish(stopped) {
          const withdrawn: string[] = []
          for (const entry of waiting) {
            entry.holds.delete(hold.promise)
            if (stopped === undefined || entry.state !== "waiting" || !entry.open()) continue
            entry.state = "withdrawn"
            if (!entry.inEffect) entry.saved = entry.withdraw()
            entry.saved?.catch(() => undefined)
            withdrawn.push(entry.id)
          }
          if (stopped !== undefined) {
            for (const entry of handed) {
              entry.stopped.resolve(stopped.includes(entry.id) ? "withdrawn" : "not-known")
            }
            for (const id of stopped) {
              rememberBounded(namedByStops, id, WITHDRAWABLE_MESSAGE_LIMIT)
            }
          }
          stops.delete(hold.promise)
          hold.resolve()
          return withdrawn
        },
      }
    },

    async savedWithdrawals(withdrawn) {
      const named = new Set(withdrawn)
      const saving = new Set<string>()
      const saved = new Set<string>()
      const pending = new Set<PersonEntry>()
      const saves = [...people].flatMap((entry) => {
        if (!named.has(entry.id) || entry.saved === undefined) return []
        saving.add(entry.id)
        pending.add(entry)
        return entry.saved.then(
          (held) => {
            pending.delete(entry)
            if (held) saved.add(entry.id)
          },
          () => pending.delete(entry),
        )
      })
      const bound = new AbortController()
      await Promise.race([
        Promise.all(saves),
        delay(WITHDRAWAL_SAVE_MS, undefined, { signal: bound.signal }).catch(() => undefined),
      ])
      bound.abort()
      for (const entry of pending) entry.leftOut()
      return withdrawn.filter((id) => saved.has(id) || !saving.has(id))
    },

    async notice(content, addressed) {
      if (input.stopping?.() === true) return
      if (addressed !== undefined && addressed !== input.identity.id) {
        throw new Error(
          `the notice names session ${addressed}, and this process serves ${input.identity.id}`,
        )
      }
      if (input.notifier.card === undefined) await input.notifier.notification({ content })
      else await input.notifier.card({ content })
    },

    inbox: () => [...inbox],
  }
}

function preparedTurnKind(
  prepared: Prepared | undefined,
): PreparedRecordedTurn["kind"] | undefined {
  return prepared?.kind === "turn" ? prepared.turn.kind : undefined
}

/** Work that the next delivery need not wait for: its place in the conversation is not a row. */
export function settledWork<Outcome>(effect: Promise<Outcome>): DeliveryWork<Outcome> {
  return { admitted: Promise.resolve(), effect }
}

/** Shows a keyed gap once: the row and its gap record are durable before this resolves. */
export async function recordClaudeGap(
  runtime: ClaudeRecordRuntime,
  notifier: ChannelNotifier,
  notice: ConsumerGapNotice,
  gapId: string,
): Promise<void> {
  if ((await runtime.read()).gaps.has(gapId)) return
  const text = gapNoticeText(notice)
  const identity: HandledIdentity = {
    sessionId: runtime.binding.sessionId,
    source: "envoy",
    sessionMail: true,
    sender: "envoy",
    words: notice.message,
    eventId: `gap:${gapId}`,
  }
  const outcome = await runtime.deliver({
    identity,
    effect: () => {
      const admitted = Promise.withResolvers<void>()
      const effect = (async (): Promise<ConfirmedOutcome> => {
        const content = await runtime.card(identity, text)
        if (notifier.card === undefined) await notifier.notification({ content })
        else {
          const queued = notifier.card({ content })
          admitted.resolve()
          await queued
        }
        admitted.resolve()
        runtime.rowsChanged()
        return {
          kind: "conversation",
          shown: true,
          effect: await runtime.row(identity, () => undefined),
        }
      })()
      effect.catch(admitted.reject)
      return { admitted: admitted.promise, effect }
    },
  }).effect
  if (outcome.kind !== "conversation") throw new Error("the gap's notice has no conversation row")
  await runtime.append([
    runtime.record("gap", { gapId, effect: outcome.effect, detail: notice.message }),
  ])
}
