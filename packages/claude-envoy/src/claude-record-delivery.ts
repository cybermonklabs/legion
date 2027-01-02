import { randomUUID } from "node:crypto"
import { setTimeout as delay } from "node:timers/promises"
import type { DeliveryReplyArgs, DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClientOptions } from "@legion/envoy-client/dispatch-http"
import { envoyNoticeText } from "@legion/envoy-client/envoy-notice"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AnswerNotice,
  dispatchAnswer,
  sendDispatchAnswer,
} from "@legion/envoy-client/host/dispatch-answer"
import type { HeldMessages } from "@legion/envoy-client/host/held-messages"
import {
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  joins,
  mayRepeat,
  wordsKey,
} from "@legion/envoy-client/host/identity"
import {
  createDeliveryCoordinator,
  createStoreHold,
  retryPauseMs,
  type StoreHold,
  type StoreHoldOptions,
} from "@legion/envoy-client/host/record-delivery"
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type DeliveryWork,
  type DispatchAnswer,
  type DurableEffect,
  type DurableReceipt,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  type HostWrite,
  hostRecord,
  type ImportedOutcome,
  type MayWrite,
  projectRecords,
  type RecordView,
  type RowReference,
  type Unavailable,
} from "@legion/envoy-client/host/records"
import { movedDebt } from "@legion/envoy-client/host/records-native"
import type { RecordsOutage } from "@legion/envoy-client/host/records-outage"
import { readInboundCard } from "@legion/envoy-client/inbound-card"
import { settledWithin } from "@legion/envoy-client/settled-within"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import type { ModEvent } from "../hooks/mod-protocol"
import { rememberBoundedEntry } from "./bounded-set"
import { awaitsRow } from "./claude-host-records"
import { passedOver } from "./held-elsewhere"
import { type HostFileSteps, hostFileSteps } from "./host-file-records"
import type { MessageEnd } from "./mod-session"
import { StartupDeferral } from "./startup-deferral"
import type { TakenLines } from "./taken-lines"

const ROW_POLL_FIRST_MS = 50
const ROW_POLL_MS = 1_000
const OUTAGE_LINE_MS = 60_000
export const WITHDRAWAL_SAVE_MS = 1_500
const RECORDS_CLOSE_MS = 50
const CARRIED_MAX = 256
const ROW_TAGS_MAX = 1_000

export class DeliveryVisitEndedError extends Error {
  override readonly name = "DeliveryVisitEndedError"

  constructor() {
    super("the conversation this delivery names is no longer open here")
  }
}

export interface DeliveryRecords extends ConfirmedHostRecords {
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  takenLines?(): Promise<HostRead<TakenLines>>
  recordPersonAttempt?(identity: HandledIdentity, words: string, runId?: string): Promise<HostWrite>
  refusePersonAttempt?(identity: HandledIdentity): Promise<HostWrite>
  recordPersonAttribution?(
    identity: HandledIdentity,
    uuid: string,
    words?: string,
  ): Promise<HostWrite>
  findChangedRow?(identity: HandledIdentity): Promise<HostRead<RowReference>>
  findHeldRow?(identity: HandledIdentity): Promise<HostRead<RowReference>>
  isUnread?(line: RowReference): Promise<HostRead<boolean>>
  isFirstStart?(): Promise<HostRead<boolean>>
  carried?(identity: HandledIdentity): void
}

export interface ClaudeRecordRuntimeOptions extends Omit<StoreHoldOptions, "awaitRetry"> {
  readonly binding: Binding
  readonly records: DeliveryRecords
  readonly now?: () => number
  readonly storeRetryMs?: number
  readonly rowPollMs?: number
  readonly tell?: (card: string, identity: HandledIdentity) => Promise<void>
  readonly log?: (line: string) => void
  readonly opened?: RecordView
  readonly knowsTakes?: boolean
  readonly held?: HeldMessages
  readonly waits?: RecordsOutage["waits"]
}

export interface ClaudeRecordRuntime {
  readonly binding: Binding
  readonly records: ConfirmedHostRecords
  readonly now: () => number
  readonly hold: StoreHold
  readonly held: HeldMessages | undefined
  readonly waits: RecordsOutage["waits"] | undefined
  read(): Promise<RecordView>
  append(records: readonly HostRecord[]): Promise<DurableReceipt>
  appendIf(records: readonly HostRecord[], may: MayWrite): Promise<boolean>
  record<Kind extends HostRecordKind>(
    kind: Kind,
    payload: HostRecordPayloads[Kind],
    recordedAt?: number,
  ): HostRecord<Kind>
  complete(identity: HandledIdentity, outcome: ConfirmedOutcome): Promise<void>
  card(identity: HandledIdentity, content: string): Promise<string>
  attempt(identity: HandledIdentity, words: string): Promise<void>
  attemptRefused(identity: HandledIdentity): Promise<void>
  attribute(identity: HandledIdentity, uuid: string, words?: string): Promise<void>
  find(identity: HandledIdentity): Promise<DurableEffect | undefined>
  takenLines(): Promise<TakenLines | undefined>
  isUnread(line: DurableEffect): Promise<boolean>
  isFirstStart(): Promise<boolean>
  row(
    identity: HandledIdentity,
    check: () => void,
    signal?: AbortSignal,
    isHeld?: boolean,
  ): Promise<DurableEffect>
  isHeld(identity: HandledIdentity): Promise<boolean>
  carried(identity: HandledIdentity): void
  wasCarried(identity: HandledIdentity): boolean
  mayBeRepeat(identity: HandledIdentity): boolean
  mayHaveShown(identity: HandledIdentity): void
  handOver(identity: HandledIdentity): Promise<void>
  carriedEnd(
    identity: HandledIdentity,
    end: Promise<MessageEnd>,
    check: () => void,
    signal?: AbortSignal,
  ): Promise<MessageEnd>
  rowsChanged(): void
  endRowWaits(): void
  deliver(request: {
    readonly identity: HandledIdentity
    readonly effect: () => DeliveryWork<ConfirmedOutcome>
  }): DeliveryWork<ConfirmedOutcome | ImportedOutcome>
  answer(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    post: (client: DispatchClientOptions) => Promise<void>,
  ): Promise<DispatchAnswer | { readonly refused: string }>
  answersPosted(): Promise<void>
  isClosed(): boolean
  observe(event: ModEvent): void
  messageOf(row: string): string | undefined
  displaysConfirmed(): Promise<void>
  idle(): Promise<void>
  savesSettled(): Promise<void>
  close(): Promise<void>
}

export class ChangedWordsError extends Error {
  constructor() {
    super(
      "Another Claude Code hook changed the words of this message, so the session did not get it as you wrote it. Send it again to try again.",
    )
  }
}

export function answerNotice(text: string): string {
  return `${envoyNoticeText({ notice: "answer not confirmed" })}\n${text}`
}

export function untilAborted<T>(work: Promise<T>, signal: AbortSignal): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>()
  const stop = (): void => reject(signal.reason)
  if (signal.aborted) stop()
  else signal.addEventListener("abort", stop, { once: true })
  void work.then(resolve, reject).finally(() => signal.removeEventListener("abort", stop))
  return promise
}

const noticeIdentity = (
  { sessionId }: Binding,
  eventId: string,
  words: string,
): HandledIdentity => ({
  sessionId,
  source: "envoy",
  sessionMail: true,
  sender: "envoy",
  wordsDigest: digestOfWords(words),
  eventId,
})

function openHandOvers(
  view: RecordView,
  knowsTakes: boolean,
  now: number,
): readonly HandledIdentity[] {
  const written = knowsTakes
    ? []
    : view.records.flatMap(({ record }) => {
        if (record?.kind !== "person-row") return []
        const { identity } = record.payload
        const words = wordsKey(identity)
        const row = words === undefined ? undefined : view.personAttributions.get(words)
        return row === undefined || row.queueOutcome === "refused" ? [] : [identity]
      })
  return [...view.handOvers, ...written].filter(
    (identity) => decideDelivery(view, identity, undefined, now).kind === "unseen",
  )
}

export function createClaudeRecordRuntime(
  options: ClaudeRecordRuntimeOptions,
): ClaudeRecordRuntime {
  const store = options.records
  const binding = { ...options.binding }
  const now = options.now ?? Date.now
  const lifetime = new AbortController()
  const { signal } = lifetime
  const rowWaits = new AbortController()
  const projected = projectRecords(binding, [])
  if (projected.kind !== "found") throw new Error("the empty record projection is unavailable")
  const empty = projected.value

  const { opened, knowsTakes = false } = options
  const handedOverBefore = opened === undefined ? [] : openHandOvers(opened, knowsTakes, now())
  const unsure: HandledIdentity[] = []
  const tags = new Map<string, string>()
  const carried: HandledIdentity[] = []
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
  const records: DeliveryRecords = {
    capability: store.capability,
    read: (address) => during(calls, store.read(address)),
    append: (address, batch) => during(calls, store.append(address, batch)),
    appendIf: (address, batch, may) => during(calls, store.appendIf(address, batch, may)),
    findRow: (address, identity) => during(calls, store.findRow(address, identity)),
    findRepeat: (address, identity, at) => during(calls, store.findRepeat(address, identity, at)),
    confirmRow: (address, row) => during(calls, store.confirmRow(address, row)),
    prepareCard: (identity, content) => during(calls, store.prepareCard(identity, content)),
  }
  const undisplayed = new Map<string, HandledIdentity>()
  let confirming: Promise<void> | undefined
  let rowWake = Promise.withResolvers<void>()
  let outageLine: { readonly reason: string; readonly at: number } | undefined

  const outageWait = async (reason: string, tries = 0): Promise<void> => {
    if (outageLine?.reason !== reason || now() - outageLine.at >= OUTAGE_LINE_MS) {
      outageLine = { reason, at: now() }
      options.log?.(`durable delivery waits for this session's records — ${reason}`)
    }
    await delay(retryPauseMs(tries, options.storeRetryMs), undefined, { signal })
  }

  const hold = createStoreHold({
    now,
    awaitRetry: outageWait,
    refused: options.refused,
    answered: options.answered,
  })
  const ask = async <Answer extends { readonly kind: string }>(
    question: () => Promise<Answer | Unavailable>,
    retrying: AbortSignal = signal,
  ): Promise<Answer> => {
    retrying.throwIfAborted()
    let asked: Promise<unknown> | undefined
    return hold.ask(
      () => {
        const asking = question()
        asked = asking
        return asking
      },
      (work) => untilAborted(work, work === asked ? signal : retrying),
    )
  }

  const read = async (): Promise<RecordView> => {
    const answer = await ask(() => records.read(binding))
    return answer.kind === "found" ? answer.value : empty
  }

  const append = async (batch: readonly HostRecord[]): Promise<DurableReceipt> =>
    (await ask(() => records.append(binding, batch))).receipt
  const appendIf = async (batch: readonly HostRecord[], may: MayWrite): Promise<boolean> =>
    (await ask(() => records.appendIf(binding, batch, may))).kind === "committed"

  const record: ClaudeRecordRuntime["record"] = (kind, payload, recordedAt = now()) =>
    hostRecord(binding, kind, payload, recordedAt)

  const savePerson = async (save: () => Promise<HostWrite> | undefined): Promise<void> => {
    await ask(() => {
      const saving = save()
      if (saving === undefined) {
        throw new Error("this host does not name a person's row by its UUID")
      }
      return during(calls, saving)
    })
  }

  const tag = (uuid: string, person: HandledIdentity["person"]): void => {
    if (isTargetedPost(person)) rememberBoundedEntry(tags, uuid, person.id, ROW_TAGS_MAX)
  }

  const taggedRow = async (
    question: () => Promise<FoundRow>,
    retrying?: AbortSignal,
  ): Promise<RowReference | undefined> => {
    const found = await ask(question, retrying)
    if (found.kind === "absent") return undefined
    const { person } = found.value
    if (person !== undefined) tag(person.uuid, person)
    return found.value
  }

  const find = async (
    identity: HandledIdentity,
    retrying: AbortSignal = signal,
    isHeld = false,
  ): Promise<DurableEffect | undefined> => {
    for (let tries = 0; ; tries += 1) {
      const row = await taggedRow(
        () =>
          isHeld
            ? records.findRepeat(binding, identity, now())
            : records.findRow(binding, identity),
        retrying,
      )
      if (row === undefined) return undefined
      const effect = await ask(() => records.confirmRow(binding, row))
      if (effect.kind === "found") return effect.value
      await untilAborted(outageWait("the found row left the transcript", tries), retrying)
    }
  }

  const coordinator = createDeliveryCoordinator({
    records,
    now,
    awaitRetry: outageWait,
    hold,
  })
  const delivering = new Set<Promise<unknown>>()
  const answering = new Set<Promise<unknown>>()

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

  const tellAnswer = async ({ id, text, beforeRecord }: AnswerNotice): Promise<void> => {
    if (options.tell === undefined) return
    const identity = noticeIdentity(binding, id, id)
    if ((await find(identity)) !== undefined) return
    await options.tell(await runtime.card(identity, answerNotice(text)), identity)
    runtime.rowsChanged()
    if (beforeRecord) await runtime.row(identity, () => undefined)
  }

  const runtime: ClaudeRecordRuntime = {
    binding,
    records,
    now,
    hold,
    held: options.held,
    waits: options.waits,
    read,
    append,
    appendIf,
    record,
    async takenLines() {
      const { takenLines } = store
      if (takenLines === undefined) return undefined
      const lines = await ask(() => during(calls, takenLines()))
      return lines.kind === "found" ? lines.value : undefined
    },
    async isUnread({ row }) {
      const { isUnread } = store
      if (isUnread === undefined) return false
      const line = await ask(() => during(calls, isUnread(row)))
      return line.kind === "found" && line.value
    },
    async isFirstStart() {
      const { isFirstStart } = store
      if (isFirstStart === undefined) return false
      const answer = await ask(() => during(calls, isFirstStart()))
      return answer.kind === "found" && answer.value
    },
    find,
    async complete(identity, outcome) {
      await tracked(
        append([record("completion", { identity, confirmation: "confirmed", outcome })]),
      )
    },
    async card(identity, content) {
      for (;;) {
        const prepared = await ask(() => records.prepareCard(identity, content))
        if (prepared.kind === "found") return prepared.value
        await outageWait("the record file has no metadata")
      }
    },
    async attempt(identity, words) {
      const runId = randomUUID()
      await savePerson(() => store.recordPersonAttempt?.(identity, words, runId))
    },
    attemptRefused: (identity) => savePerson(() => store.refusePersonAttempt?.(identity)),
    async attribute(identity, uuid, words) {
      const key = wordsKey(identity)
      const recorded = key === undefined ? undefined : (await read()).personAttributions.get(key)
      if (recorded === undefined || awaitsRow(recorded)) {
        await savePerson(() => store.recordPersonAttribution?.(identity, uuid, words))
      } else if (recorded.uuid !== uuid) {
        throw new Error("this Dispatch attempt already names another conversation row")
      }
      tag(uuid, identity.person)
    },
    async isHeld(identity) {
      const { findHeldRow } = store
      return (
        findHeldRow !== undefined &&
        (await ask(() => during(calls, findHeldRow(identity)))).kind === "found"
      )
    },
    wasCarried: (identity) => carried.some((earlier) => joins(earlier, identity)),
    carried(identity) {
      carried.push(identity)
      if (carried.length > CARRIED_MAX) carried.shift()
      store.carried?.(identity)
      runtime.rowsChanged()
    },
    mayBeRepeat: (identity) =>
      [...handedOverBefore, ...unsure].some((earlier) => mayRepeat(earlier, identity)),
    mayHaveShown(identity) {
      unsure.push(identity)
    },
    async handOver(identity) {
      await tracked(append([record("hand-over", { identity })]))
    },
    async carriedEnd(identity, end, check, waitSignal) {
      const stopped = AbortSignal.any([
        signal,
        rowWaits.signal,
        ...(waitSignal === undefined ? [] : [waitSignal]),
      ])
      for (;;) {
        stopped.throwIfAborted()
        check()
        const round = new AbortController()
        const pause = delay(options.rowPollMs ?? ROW_POLL_MS, undefined, {
          signal: AbortSignal.any([stopped, round.signal]),
        })
        try {
          const ended = await Promise.race([end, pause])
          if (ended === undefined) continue
          if (ended === "taken") runtime.carried(identity)
          return ended
        } finally {
          round.abort()
          pause.catch(() => undefined)
        }
      }
    },
    async row(identity, check, rowSignal, isHeld = false) {
      const longest = options.rowPollMs ?? ROW_POLL_MS
      const stopped = AbortSignal.any([signal, rowWaits.signal])
      const ended = rowSignal === undefined ? stopped : AbortSignal.any([stopped, rowSignal])
      let wait = Math.min(ROW_POLL_FIRST_MS, longest)
      for (;;) {
        ended.throwIfAborted()
        check()
        const woken = rowWake.promise.then(() => true)
        const effect = await find(identity, stopped, isHeld)
        if (effect !== undefined) return effect
        if (isHeld && !(await runtime.isHeld(identity))) {
          const carriedSince = await find(identity, stopped, isHeld)
          if (carriedSince !== undefined) return carriedSince
          throw new StartupDeferral("a request left out the line that Claude Code kept back")
        }
        const { findChangedRow } = store
        if (
          identity.person !== undefined &&
          findChangedRow !== undefined &&
          (await ask(() => during(calls, findChangedRow(identity)), stopped)).kind === "found"
        ) {
          throw new ChangedWordsError()
        }
        const waited = new AbortController()
        try {
          const rowReported = await Promise.race([
            woken,
            delay(wait, false, { signal: AbortSignal.any([ended, waited.signal]) }),
          ])
          wait = Math.min(rowReported ? ROW_POLL_FIRST_MS : wait * 2, longest)
        } catch (error) {
          ended.throwIfAborted()
          throw error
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
    endRowWaits: () => rowWaits.abort(),
    deliver({ identity, effect }) {
      const work = coordinator.deliver({
        binding,
        identity,
        signal,
        effect: () => passedOver(effect()),
      })
      during(delivering, tracked(work.effect)).catch(() => undefined)
      return work
    },
    async answer(delivery, result, post) {
      signal.throwIfAborted()
      const sending = sendDispatchAnswer({
        delivery,
        result,
        post,
        signal,
        tell: tellAnswer,
        log: options.log,
      })
      void during(answering, sending).catch(() => undefined)
      const end = await sending
      return end.kind === "refused"
        ? { refused: messageFor(end.error) }
        : dispatchAnswer(binding.sessionId, delivery, now())
    },
    async answersPosted() {
      while (answering.size > 0) await Promise.allSettled(answering)
    },
    isClosed: () => signal.aborted,
    observe(event) {
      if (event.kind !== "append") return
      if (event.message.type !== "user" && event.message.role !== "user") return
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
    async savesSettled() {
      const saves = (): readonly Promise<unknown>[] => [
        ...calls,
        ...[...pending].filter((work) => !delivering.has(work)),
      ]
      while (saves().length > 0) await Promise.allSettled(saves())
    },
    async close() {
      lifetime.abort()
      const ended = options.held?.end()
      while (calls.size > 0) await Promise.allSettled(calls)
      await ended
    },
  }
  return runtime
}

export function markableCard(content: string): string {
  return readInboundCard(content) === undefined
    ? envoyNoticeText({ notice: "Dispatch", detail: content })
    : content
}

export async function moveOwedCards(
  from: ClaudeRecordRuntime,
  to: ClaudeRecordRuntime,
): Promise<void> {
  const { sessionId } = to.binding
  const left = from.binding.sessionId
  if (sessionId === left) return
  const { native, owed } = await from.read()
  const cards = owed.filter(
    ({ identity, debt }) => debt.kind === "card" && !from.wasCarried(identity),
  )
  if (cards.length === 0) return
  await to.append(
    cards.map(({ identity, debt }) =>
      to.record("owed", {
        identity: { ...identity, sessionId },
        debt: movedDebt(debt, left, native),
      }),
    ),
  )
  await from.append(
    cards.map(({ identity }) =>
      from.record("owed", { identity, debt: { kind: "none", movedTo: sessionId } }),
    ),
  )
}

export interface ClaudeRecordLifetime {
  readonly recordRuntimes: Set<ClaudeRecordRuntime>
  readonly recordSteps: HostFileSteps
  readonly retireRecords: (active: ClaudeRecordRuntime | undefined) => void
  readonly recordsEnd: AbortController
  readonly closeRecords: () => Promise<unknown>
  readonly endRecords: (
    works: { readonly saves: readonly unknown[] },
    limits: { readonly settleBy: number; readonly savedBy: number; readonly answersBy: number },
  ) => Promise<void>
}

export function claudeRecordLifetime(): ClaudeRecordLifetime {
  const recordRuntimes = new Set<ClaudeRecordRuntime>()
  const recordSteps = hostFileSteps()
  const retireRecords = (active: ClaudeRecordRuntime | undefined): void => {
    if (active === undefined) return
    void active
      .idle()
      .then(() => active.close())
      .finally(() => recordRuntimes.delete(active))
      .catch(() => undefined)
  }
  const recordsEnd = new AbortController()
  const closeRecords = (): Promise<unknown> => {
    recordsEnd.abort()
    return Promise.all([
      ...Array.from(recordRuntimes, (active) => active.close()),
      recordSteps.end(),
    ])
  }
  const endRecords: ClaudeRecordLifetime["endRecords"] = async (
    { saves },
    { settleBy, savedBy, answersBy },
  ) => {
    recordsEnd.abort()
    for (const active of recordRuntimes) active.endRowWaits()
    const closing = Math.min(RECORDS_CLOSE_MS, (savedBy - Date.now()) / 2)
    await settledWithin(
      Promise.allSettled(Array.from(recordRuntimes, (active) => active.idle())),
      Math.max(0, settleBy - closing - Date.now()),
    )
    await settledWithin(
      Promise.allSettled([
        ...saves,
        ...Array.from(recordRuntimes, (active) => active.savesSettled()),
      ]),
      Math.max(0, savedBy - closing - Date.now()),
    )
    await settledWithin(
      Promise.all(Array.from(recordRuntimes, (active) => active.answersPosted())),
      Math.max(0, answersBy - Date.now()),
    )
    await settledWithin(closeRecords(), Math.max(closing, savedBy - Date.now()))
  }
  return {
    recordRuntimes,
    recordSteps,
    retireRecords,
    recordsEnd,
    closeRecords,
    endRecords,
  }
}
