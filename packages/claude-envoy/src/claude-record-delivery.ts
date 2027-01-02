import { randomUUID } from "node:crypto"
import { setTimeout as delay } from "node:timers/promises"
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts"
import { type ConsumerGapNotice, gapNoticeText } from "@legion/envoy-client/consumer-delivery"
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
  senderLabel,
  type WholeBody,
} from "@legion/envoy-client/delivery"
import { envoyNoticeText } from "@legion/envoy-client/delivery-ledger"
import type { DispatchClient, DispatchClientOptions } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { personInputUuid } from "@legion/envoy-client/host/card-correlation"
import {
  type AnswerDebt,
  type AnswerNotice,
  answerEnd,
  dispatchAnswer,
  type OwedAnswer,
  owedAnswer,
  sendDispatchAnswer,
} from "@legion/envoy-client/host/dispatch-answer"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import type { HeldMessages } from "@legion/envoy-client/host/held-messages"
import {
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  heldAs,
  isHeldElsewhere,
  isSameAttempt,
  isSameMessage,
  joins,
  mayRepeat,
  type PersonIdentity,
  repeats,
  STILL_HELD,
  sayingRepeat,
  wordsKey,
} from "@legion/envoy-client/host/identity"
import { MessageStopped } from "@legion/envoy-client/host/placed"
import {
  type CommandStarters,
  type CompletionFacts,
  createDeliveryCoordinator,
  createStoreHold,
  retryPauseMs,
  type StoreHold,
  type StoreHoldOptions,
} from "@legion/envoy-client/host/record-delivery"
import {
  type Binding,
  type CommandPayload,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type Debt,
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
import {
  type EndPullRequestFollows,
  pullRequestCloseShown,
  pullRequestReopenSeen,
  type RestorePullRequestFollows,
  restorePullRequestChecks,
  retryPullRequestCloses,
} from "@legion/envoy-client/host/saved-card"
import { createSessionInbox } from "@legion/envoy-client/host/session-inbox"
import { SkippedChecksCard } from "@legion/envoy-client/host/session-mail-host"
import { readInboundCard } from "@legion/envoy-client/inbound-card"
import { systemClock } from "@legion/envoy-client/native/clock"
import { pullRequestMemoryOf } from "@legion/envoy-client/pull-request-view"
import { settledWithin } from "@legion/envoy-client/registration-lane"
import { isCommandBody } from "@legion/envoy-client/shell-host"
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn"
import {
  handledAttemptKey,
  isTargetedPost,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
  SHOWN_BEFORE_UPDATE_REFUSAL,
  slashCommandFrom,
} from "@legion/pi-shared/dispatch-user-turn"
import {
  CLAUDE_STOP_NOT_KNOWN,
  isBeforeStop,
  readAttempt,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  StopUnreadError,
  tellUnmarkedWithdrawn,
} from "@legion/pi-shared/stop-told"
import { type ModEvent, WITHDRAWABLE_MESSAGE_LIMIT } from "../hooks/mod-protocol"
import { rememberBoundedEntry } from "./bounded-set"
import { cameBy } from "./came-by-move"
import { payloadShownAsTextLine } from "./channel-inbox"
import { awaitsRow } from "./claude-host-records"
import type {
  ChannelDeliveryPath,
  ChannelNotification,
  ChannelNotifier,
} from "./envoy-channel-server"
import { passedOver } from "./held-elsewhere"
import { type HostFileSteps, hostFileSteps } from "./host-file-records"
import { ModRequestUnansweredError } from "./mod-link"
import { type MessageEnd, SHOW_TIMEOUT_MS } from "./mod-session"
import { createOpenCards } from "./open-cards"
import type { SessionIdentity } from "./session-identity"
import { StartupDeferral } from "./startup-deferral"
import { mayHoldTaken, openTake, type TakenLines } from "./taken-lines"
import type { PreparedRecordedTurn, UserTurnRouter } from "./user-turn-router"
import type { UserTurnState } from "./user-turn-state"

const ROW_POLL_FIRST_MS = 50
const ROW_POLL_MS = 1_000
const OUTAGE_LINE_MS = 60_000
export const WITHDRAWAL_SAVE_MS = 1_500
const RECORDS_CLOSE_MS = 50
const LATE_ANSWER_MS = 6 * 60_000
const ANSWER_SAVE_MS = 5_000
const SAVE_AT_STOP_MS = 1_000
const CARRIED_MAX = 256
const OWED_RETRY_FIRST_MS = 1_000
const OWED_RETRY_MAX_MS = 30_000
const ROW_TAGS_MAX = 1_000

export class DeliveryVisitEndedError extends Error {
  override readonly name = "DeliveryVisitEndedError"

  constructor() {
    super("the conversation this delivery names is no longer open here")
  }
}

class UnpreparedDeliveryError extends Error {}

export type RecordedOutcome = ConfirmedOutcome | ImportedOutcome

type PostAnswer = (result: DeliveryReplyArgs, client: DispatchClientOptions) => Promise<void>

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
  findNamedRow?(identity: HandledIdentity, uuid: string): Promise<HostRead<RowReference>>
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
  readonly answerSaveMs?: number
  readonly tell?: (card: string, identity: HandledIdentity) => Promise<void>
  readonly log?: (line: string) => void
  readonly clockOffset?: () => number | undefined
  readonly isLost?: (identity: HandledIdentity, signal: AbortSignal) => Promise<boolean>
  readonly opened?: RecordView
  readonly knowsTakes?: boolean
  readonly starters?: CommandStarters
  readonly held?: HeldMessages
  readonly endPullRequestFollows?: EndPullRequestFollows
  readonly restorePullRequestFollows?: RestorePullRequestFollows
}

export interface ClaudeRecordRuntime {
  readonly binding: Binding
  readonly records: ConfirmedHostRecords
  readonly now: () => number
  readonly hold: StoreHold
  readonly held: HeldMessages | undefined
  read(forMessage?: HandledIdentity): Promise<RecordView>
  retryClosedFollows(): Promise<void>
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
  attributed(identity: HandledIdentity): Promise<void>
  counts(identity: HandledIdentity): { readonly leaves: () => void; readonly ends: () => void }
  names(identity: HandledIdentity, uuid: string): Promise<boolean>
  findRepeat(identity: HandledIdentity): Promise<RowReference | undefined>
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
  stopBegins(): void
  stoppedAt(): number | undefined
  carried(identity: HandledIdentity): void
  wasCarried(identity: HandledIdentity): boolean
  stopped(identity: HandledIdentity, saved: Promise<unknown>): void
  wasStopped(identity: HandledIdentity): boolean
  owe(identity: HandledIdentity, debt: Debt): Promise<void>
  readonly knowsTakes: boolean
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
  endWaitOfLost(later: HandledIdentity): void
  deliver(request: {
    readonly identity: HandledIdentity
    readonly effect: () => DeliveryWork<ConfirmedOutcome>
    readonly command?: PreparedRecordedTurn["command"]
    readonly recoverCommand?: (command: CommandPayload) => DeliveryWork<ConfirmedOutcome>
    readonly tellHidden?: () => Promise<unknown>
    readonly facts?: (outcome: ConfirmedOutcome) => CompletionFacts
  }): DeliveryWork<RecordedOutcome>
  stillHandling(identity: HandledIdentity): Promise<ConfirmedOutcome> | undefined
  answer(
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    post: (client: DispatchClientOptions) => Promise<void>,
    mayBeStored?: boolean,
  ): Promise<DispatchAnswer | { readonly refused: string }>
  answered(delivery: DispatchDelivery): DispatchAnswer
  oweAnswer(
    identity: HandledIdentity,
    delivery: DispatchDelivery,
    reply: DeliveryReplyArgs,
  ): Promise<AnswerDebt>
  answerOnce(
    identity: HandledIdentity,
    delivery: DispatchDelivery,
    reply: DeliveryReplyArgs,
    post: PostAnswer,
  ): Promise<ConfirmedOutcome>
  answerAgain(
    delivery: DispatchDelivery,
    owed: OwedAnswer,
    post: PostAnswer,
  ): Promise<ConfirmedOutcome>
  answersPosted(): Promise<void>
  answerIsDue(answer: Promise<unknown>): void
  answersDue(): readonly Promise<unknown>[]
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

function requireNotWithdrawn(
  outcome: Awaited<ReturnType<ChannelNotifier["notification"]>> | undefined,
): void {
  if (typeof outcome !== "object" || !("outcome" in outcome)) return
  if (outcome.outcome === "withdrawn") {
    throw new Error(`the session gave this notice back: ${outcome.reason}`)
  }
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
  const stopping = Promise.withResolvers<void>()
  const projected = projectRecords(binding, [])
  if (projected.kind !== "found") throw new Error("the empty record projection is unavailable")
  const empty = projected.value

  const { opened, knowsTakes = false } = options
  if (opened !== undefined) restorePullRequestChecks(pullRequestMemoryOf(binding.sessionId), opened)
  const handedOverBefore = opened === undefined ? [] : openHandOvers(opened, knowsTakes, now())
  const unsure: HandledIdentity[] = []
  const tags = new Map<string, string>()
  const carried: HandledIdentity[] = []
  const stoppedCards: HandledIdentity[] = []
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

  const counted = new Map<string, { readonly token: object; copies: number }>()
  const holds = (identities: readonly HandledIdentity[]): (() => void) => {
    const released = identities.flatMap(({ person }) => {
      const token = person && counted.get(handledAttemptKey(person.id, person.attempt))?.token
      return token === undefined || options.held === undefined ? [] : [options.held.holds(token)]
    })
    return () => {
      for (const release of released) release()
    }
  }
  const heldFor = async <T>(
    identities: readonly HandledIdentity[],
    work: () => Promise<T>,
  ): Promise<T> => {
    const released = holds(identities)
    try {
      return await work()
    } finally {
      released()
    }
  }
  const named = (batch: readonly HostRecord[]): HandledIdentity[] =>
    batch.flatMap(({ payload }) => ("identity" in payload ? [payload.identity] : []))

  const read = async (forMessage?: HandledIdentity): Promise<RecordView> => {
    const answer = await heldFor(forMessage === undefined ? [] : [forMessage], () =>
      ask(() => records.read(binding)),
    )
    return answer.kind === "found" ? answer.value : empty
  }

  const append = async (batch: readonly HostRecord[]): Promise<DurableReceipt> =>
    (await heldFor(named(batch), () => ask(() => records.append(binding, batch)))).receipt
  const appendIf = async (batch: readonly HostRecord[], may: MayWrite): Promise<boolean> =>
    (await heldFor(named(batch), () => ask(() => records.appendIf(binding, batch, may)))).kind ===
    "committed"

  const record: ClaudeRecordRuntime["record"] = (kind, payload, recordedAt = now()) =>
    hostRecord(binding, kind, payload, recordedAt)

  const savePerson = async (
    identity: HandledIdentity,
    save: () => Promise<HostWrite> | undefined,
  ): Promise<void> => {
    await heldFor([identity], () =>
      ask(() => {
        const saving = save()
        if (saving === undefined) {
          throw new Error("this host does not name a person's row by its UUID")
        }
        return during(calls, saving)
      }),
    )
  }

  const attributing = new Map<HandledIdentity, Promise<void>>()
  const saveAttribution = async (
    identity: HandledIdentity,
    uuid: string,
    words: string | undefined,
  ): Promise<void> => {
    const key = wordsKey(identity)
    const recorded =
      key === undefined ? undefined : (await read(identity)).personAttributions.get(key)
    if (recorded === undefined || awaitsRow(recorded)) {
      await savePerson(identity, () => store.recordPersonAttribution?.(identity, uuid, words))
    } else if (recorded.uuid !== uuid) {
      throw new Error("this Dispatch attempt already names another conversation row")
    }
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
    starters: options.starters,
  })
  const inWork = new Map<HandledIdentity, AbortController>()
  const recording = new Map<HandledIdentity, Promise<RecordedOutcome>>()
  const answersInWork = new Map<HandledIdentity, Promise<ConfirmedOutcome>>()
  const answering = new Set<Promise<unknown>>()
  let stoppedAt: number | undefined
  const due = new Set<Promise<unknown>>()

  const answersUntilRecorded = (delivery: DispatchDelivery, step: Promise<unknown>): void => {
    const recorded = [...recording].find(
      ([{ person }]) => person?.id === delivery.id && person.attempt === delivery.attempt,
    )?.[1]
    const answered = Promise.allSettled([step, recorded])
    answering.add(answered)
    void answered.then(() => answering.delete(answered))
  }

  const sendOwed = async (
    delivery: DispatchDelivery,
    { identity, debt }: OwedAnswer,
    post: PostAnswer,
    mayBeStored: boolean,
  ): Promise<ConfirmedOutcome> => {
    const { key, reply } = debt
    const mode = identity.person?.mode
    const result = { ...reply, key }
    const answer = await runtime.answer(
      { ...delivery, mode: mode ?? delivery.mode },
      result,
      (client) => post(result, client),
      mayBeStored,
    )
    return answerEnd(mode === "btw" ? "answered-side-question" : "answered-command", reply, answer)
  }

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

  const retryCloses = retryPullRequestCloses(
    options.endPullRequestFollows,
    systemClock,
    signal,
    async (id) => {
      await append([record("native-session", { pullRequestCloseDone: id })])
    },
    read,
    options.log ?? (() => undefined),
    options.restorePullRequestFollows === undefined
      ? undefined
      : {
          restore: options.restorePullRequestFollows,
          save: async (id) => {
            await append([record("native-session", { pullRequestRestored: id })])
          },
        },
  )
  const runtime: ClaudeRecordRuntime = {
    binding,
    records,
    now,
    hold,
    held: options.held,
    read,
    async retryClosedFollows() {
      if (rowWaits.signal.aborted) return
      const saved = await untilAborted(records.read(binding), rowWaits.signal)
      if (saved.kind === "found") retryCloses(saved.value)
    },
    append,
    appendIf,
    record,
    findRepeat: (identity) => taggedRow(() => records.findRepeat(binding, identity, now())),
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
    card: (identity, content) =>
      heldFor([identity], async () => {
        for (;;) {
          const prepared = await ask(() => records.prepareCard(identity, content))
          if (prepared.kind === "found") return prepared.value
          await outageWait("the record file has no metadata")
        }
      }),
    async attempt(identity, words) {
      const runId = randomUUID()
      await savePerson(identity, () => store.recordPersonAttempt?.(identity, words, runId))
    },
    attemptRefused: (identity) => savePerson(identity, () => store.refusePersonAttempt?.(identity)),
    async attribute(identity, uuid, words) {
      const saving = saveAttribution(identity, uuid, words)
      attributing.set(identity, saving)
      try {
        await saving
      } finally {
        if (attributing.get(identity) === saving) attributing.delete(identity)
      }
      tag(uuid, identity.person)
    },
    async attributed(identity) {
      await attributing.get(identity)?.catch(() => undefined)
    },
    counts({ person }) {
      const { held } = options
      if (person === undefined || held === undefined) {
        return { leaves: () => undefined, ends: () => undefined }
      }
      const key = handledAttemptKey(person.id, person.attempt)
      const copy = counted.get(key) ?? { token: {}, copies: 0 }
      copy.copies += 1
      counted.set(key, copy)
      const leaves = held.queued(copy.token)
      return {
        leaves,
        ends: () => {
          leaves()
          copy.copies -= 1
          if (copy.copies === 0 && counted.get(key) === copy) counted.delete(key)
        },
      }
    },
    async names(identity, uuid) {
      const { findNamedRow } = store
      return (
        findNamedRow !== undefined &&
        (await ask(() => during(calls, findNamedRow(identity, uuid)))).kind === "found"
      )
    },
    stopBegins() {
      stoppedAt = now() - (options.clockOffset?.() ?? 0)
    },
    stoppedAt: () => stoppedAt,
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
    wasStopped: (identity) => stoppedCards.some((earlier) => joins(earlier, identity)),
    stopped(identity, saved) {
      stoppedCards.push(identity)
      tracked(saved).catch(() => undefined)
    },
    knowsTakes,
    mayBeRepeat: (identity) =>
      [...handedOverBefore, ...unsure].some((earlier) => mayRepeat(earlier, identity)),
    mayHaveShown(identity) {
      unsure.push(identity)
    },
    async handOver(identity) {
      await tracked(append([record("hand-over", { identity })]))
    },
    async owe(identity, debt) {
      await tracked(append([record("owed", { identity, debt })]))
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
      const own = inWork.get(identity)?.signal
      const stopped = AbortSignal.any([
        signal,
        rowWaits.signal,
        ...(own === undefined ? [] : [own]),
      ])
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
    endRowWaits: () => {
      rowWaits.abort()
      stopping.resolve()
    },
    endWaitOfLost(later) {
      const { isLost } = options
      if (isLost === undefined) return
      for (const [earlier, wait] of inWork) {
        if (joins(earlier, later) || !repeats(heldAs(earlier, STILL_HELD), later, now())) continue
        void isLost(earlier, AbortSignal.any([signal, wait.signal])).then(
          (lost) => {
            if (lost) wait.abort(new StartupDeferral("the harness no longer has this message"))
          },
          () => undefined,
        )
      }
    },
    deliver({ identity, effect, command, recoverCommand, tellHidden, facts }) {
      const wait = new AbortController()
      inWork.set(identity, wait)
      const work = coordinator.deliver({
        binding,
        identity,
        signal,
        effect: () => passedOver(effect()),
        waitsForRecords: (asks) => (asks === "records" ? holds([identity]) : () => undefined),
        ...(command === undefined ? {} : { command }),
        ...(recoverCommand === undefined ? {} : { recoverCommand }),
        ...(tellHidden === undefined ? {} : { tellHidden }),
        ...(facts === undefined ? {} : { facts }),
      })
      recording.set(identity, work.effect)
      if (command !== undefined || identity.person?.mode === "btw") {
        runtime.answerIsDue(work.effect)
        const answered = work.effect.then((outcome) => {
          if (outcome.kind === "legacy-unknown") {
            throw new Error("the record has this message's end")
          }
          return outcome
        })
        answered.catch(() => undefined)
        answersInWork.set(identity, answered)
      }
      void tracked(work.effect)
        .finally(() => {
          recording.delete(identity)
          answersInWork.delete(identity)
          inWork.delete(identity)
          wait.abort()
        })
        .then(async (outcome) => {
          if (outcome.kind === "stop-not-known") noteUndisplayed(await read())
        })
        .catch(() => undefined)
      return work
    },
    stillHandling: (identity) =>
      [...answersInWork].find(([earlier]) => isSameAttempt(earlier, identity))?.[1],
    async answer(delivery, result, post, mayBeStored) {
      signal.throwIfAborted()
      const sending = sendDispatchAnswer({
        delivery,
        result,
        post,
        signal,
        tell: tellAnswer,
        log: options.log,
        mayBeStored,
      })
      answersUntilRecorded(delivery, sending)
      const end = await sending
      return end.kind === "refused"
        ? { refused: messageFor(end.error) }
        : runtime.answered(delivery)
    },
    answered: (delivery) => dispatchAnswer(binding.sessionId, delivery, now()),
    async oweAnswer(identity, delivery, reply) {
      const debt: AnswerDebt = { kind: "answer", key: randomUUID(), reply, delivery }
      const saving = append([record("owed", { identity, debt })])
      answersUntilRecorded(delivery, saving)
      const saveMs = options.answerSaveMs ?? ANSWER_SAVE_MS
      await Promise.race([
        saving,
        delay(saveMs, undefined, { ref: false, signal }),
        stopping.promise.then(() => settledWithin(saving, SAVE_AT_STOP_MS)),
      ])
      return debt
    },
    async answerOnce(identity, delivery, reply, post) {
      const debt = await runtime.oweAnswer(identity, delivery, reply)
      return await sendOwed(delivery, { identity, debt }, post, false)
    },
    answerAgain: (delivery, owed, post) => sendOwed(delivery, owed, post, true),
    async answersPosted() {
      while (answering.size > 0) await Promise.all(answering)
    },
    answerIsDue(answer) {
      due.add(answer)
      const settled = (): void => {
        due.delete(answer)
      }
      answer.then(settled, settled)
    },
    answersDue: () => [...due, ...answering],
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
        retryCloses(view)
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
      const saves = (): readonly Promise<unknown>[] => {
        const deliveries = new Set<Promise<unknown>>(recording.values())
        return [...calls, ...[...pending].filter((work) => !deliveries.has(work))]
      }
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

type Prepared =
  | { readonly kind: "handled" | "card" }
  | { readonly kind: "turn"; readonly turn: PreparedRecordedTurn }

export interface ActiveDelivery {
  readonly identity: HandledIdentity
  readonly settled: Promise<void>
}

interface PersonEntry {
  readonly id: string
  readonly attempt: number
  readonly delivery: DispatchDelivery
  readonly recipient: string
  readonly open: () => boolean
  readonly isOnNative: () => boolean
  readonly holds: Set<Promise<void>>
  readonly stopped: PromiseWithResolvers<"withdrawn" | "not-known">
  readonly withdrawnInputs: PromiseWithResolvers<readonly string[]>
  readonly withdraw: () => Promise<boolean>
  state: "waiting" | "handed" | "withdrawn"
  inEffect: boolean
  isNamedByStop: boolean
  isHandedCard: boolean
  readonly mayHaveIt: () => void
  readonly noteRefused: () => Promise<void>
  readonly leftOut: () => void
  saved?: Promise<boolean>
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
    client?: DispatchClientOptions,
  ) => Promise<void>
  readonly dispatch?: ((ms: number) => Promise<DispatchClient | undefined>) | undefined
  readonly deliveryWritten?: ((deliveryKey: string | undefined) => void) | undefined
  readonly bridgeQueue?: boolean | undefined
  readonly unreadPersonMessages?: ((timeoutMs: number) => Promise<readonly string[]>) | undefined
  readonly stderr: (line: string) => void
  readonly stopping?: () => boolean
  readonly waits?: (handled: Promise<unknown>) => void
  readonly markStarted?: (attemptKey: string) => Promise<void>
  readonly runningTurns?: Set<ActiveDelivery>
  readonly endsOnNative?: (identity: HandledIdentity) => Promise<void> | undefined
  readonly follows?: () => readonly string[]
  readonly askedFollows?: () => readonly string[]
  readonly followAskedAt?: (topic: string) => number | undefined
  readonly followedAfter?: ((topic: string, at: number) => boolean) | undefined
}

type DeliveryMessage = Parameters<ChannelDeliveryPath["enqueue"]>[0]
type DeliveryLifetime = Parameters<ChannelDeliveryPath["enqueue"]>[1]

export interface ClaudeRecordDelivery extends ChannelDeliveryPath {
  enqueue(
    message: DeliveryMessage & { readonly owed?: HandledIdentity },
    lifetime: DeliveryLifetime,
  ): Promise<boolean>
  showOwed(): Promise<void>
  savedWithdrawals(withdrawn: readonly string[]): Promise<readonly string[]>
  newestOf(withdrawn: readonly DispatchDelivery[]): Promise<readonly string[]>
  listed(rendered: RenderInboundResult, identity: HandledIdentity, now: number): void
}

const COMMAND_RESULT_NOT_KNOWN =
  "its result is not known. The session stopped before it recorded one, or the command was sent before this session kept that record, so it does not run again. Send it as a new message to run it."

export function createClaudeRecordDelivery(
  input: ClaudeRecordDeliveryOptions,
): ClaudeRecordDelivery {
  const inbox = createSessionInbox()
  const active = new Set<ActiveDelivery>()
  const runningTurns = input.runningTurns ?? new Set<ActiveDelivery>()
  const people = new Set<PersonEntry>()
  const stops = new Set<Promise<void>>()
  let preparing: Promise<unknown> = Promise.resolve()
  let admitting: Promise<unknown> = Promise.resolve()
  const openCards = createOpenCards(input.stderr)

  const list = (rendered: RenderInboundResult, identity: HandledIdentity, now: number): void => {
    const { envelope } = rendered
    if (envelope === undefined) return
    const isNew = inbox.note(envelope, senderLabel(envelope), { identity, now })
    if (isNew && rendered.payloadShownAsText !== undefined) {
      const eventId = envelope.event_id ?? "unknown"
      input.stderr(payloadShownAsTextLine(eventId, rendered.payloadShownAsText))
    }
  }

  const show = async (notification: ChannelNotification): Promise<void> => {
    const outcome = await (input.notifier.card === undefined
      ? input.notifier.notification(notification)
      : input.notifier.card(notification))
    requireNotWithdrawn(outcome)
  }

  const madeSinceStop = new Set<string>()
  const isSinceStop = (person: Pick<PersonIdentity, "id" | "attempt">): boolean =>
    madeSinceStop.has(handledAttemptKey(person.id, person.attempt))
  const isNewest = (view: RecordView, id: string, withdrawn: number): boolean => {
    const ends = view.completions.filter(({ identity: { person } }) => {
      return person?.id === id && !isSinceStop(person)
    })
    const isTakenBack = (attempt: number): boolean =>
      ends.some(({ identity, outcome }) => {
        return identity.person?.attempt === attempt && outcome.kind === "withdrawn"
      })
    const begun = [
      ...Array.from(view.attempts.values(), ({ payload }) => payload.identity),
      ...Array.from(active, ({ identity }) => identity),
    ]
    return (
      ends.every(({ identity, outcome }) => {
        return outcome.kind === "withdrawn" || (identity.person?.attempt ?? 0) < withdrawn
      }) &&
      begun.every(({ person }) => {
        return (
          person?.id !== id ||
          person.attempt <= withdrawn ||
          isSinceStop(person) ||
          isTakenBack(person.attempt)
        )
      })
    )
  }

  const delivery: ClaudeRecordDelivery = {
    enqueue({ subject, raw, frame, late, deliveryKey, owed, reoffered }, lifetime) {
      const runtime = input.runtime()
      if (runtime === undefined) {
        return Promise.reject(new Error("this session's delivery records are not open"))
      }
      const recipient = runtime.binding.sessionId
      const follows = input.follows?.()
      const render = (body?: WholeBody): RenderInboundResult =>
        renderInbound(raw, recipient, subject, body, {
          late: late === true,
          follows,
          currentFollows: input.follows,
          reofferChecks: (again) => {
            if (!lifetime.isOpen() || input.runtime() !== runtime || input.stopping?.()) return
            void delivery
              .enqueue(
                { subject, raw: again, reoffered: `reinstated-check:${crypto.randomUUID()}` },
                {
                  isOpen: lifetime.isOpen,
                  started: () => undefined,
                  replyOnClose: () => undefined,
                },
              )
              .catch((error: unknown) =>
                input.stderr(
                  `envoy-channel: a reinstated check settlement was not shown: ${messageFor(error)}\n`,
                ),
              )
          },
          askedFollows: input.askedFollows?.(),
          followedAfter: input.followedAfter,
        })
      const rendered = render()
      const identity =
        owed ??
        (reoffered === undefined
          ? frameIdentity(recipient, rendered, frame)
          : noticeIdentity(runtime.binding, reoffered, reoffered))
      const saved = Promise.withResolvers<true>()
      let isAnswered = owed !== undefined
      let isNoted = false
      let isGivenBack = false
      const target = rendered.delivery
      const candidate = isUserTurnCandidate(rendered) ? rendered.delivery : undefined
      const isLateQuestion = late === true && target?.mode === "btw"
      const by = cameBy(rendered, frame, identity.sessionId)
      const isOpen = (): boolean => {
        if (isAnswered) return true
        return isNoted ? !isGivenBack && input.stopping?.() !== true : lifetime.isOpen()
      }
      const check = (): void => {
        if (!isOpen() || recipient !== input.identity.id) {
          throw new DeliveryVisitEndedError()
        }
      }

      const withdrawnByStop: ConfirmedOutcome = {
        kind: "withdrawn",
        shown: false,
        reason: "a Stop withdrew the message before Claude Code got it",
      }
      const placed = async (): Promise<boolean> =>
        decideDelivery(await runtime.read(identity), identity, undefined, runtime.now()).kind ===
          "handled" || (await runtime.findRepeat(identity)) !== undefined
      let notKnown: Promise<DispatchAnswer | { readonly refused: string }> | undefined
      const entry: PersonEntry | undefined =
        candidate === undefined
          ? undefined
          : {
              id: candidate.id,
              attempt: candidate.attempt,
              delivery: candidate,
              recipient,
              open: lifetime.isOpen,
              isOnNative: () => input.endsOnNative?.(identity) !== undefined,
              holds: new Set(),
              stopped: Promise.withResolvers(),
              withdrawnInputs: Promise.withResolvers(),
              withdraw: async () => {
                const isInDoubt = await mayRun(await firstCopy())
                if ((await placed()) || notKnown !== undefined) return false
                if (isInDoubt) {
                  tellStopped(candidate, CLAUDE_STOP_NOT_KNOWN)
                  return false
                }
                lifetime.started()
                await runtime.complete(identity, withdrawnByStop)
                return true
              },
              mayHaveIt: () => {
                if (notKnown !== undefined || runtime.wasCarried(identity)) return
                tellStopped(candidate, CLAUDE_STOP_NOT_KNOWN)
                runtime.stopped(identity, saveNotKnown())
              },
              noteRefused: async () => {
                if (runtime.wasCarried(identity)) return
                await runtime.attributed(identity)
                if ((await runtime.find(identity)) === undefined) return
                tellStopped(candidate, CLAUDE_STOP_NOT_KNOWN)
              },
              leftOut: () => {
                const isCommand = isCommandBody(candidate.body)
                tellStopped(candidate, isCommand ? STOP_NOT_SAVED_COMMAND : STOP_NOT_SAVED)
              },
              state: "waiting",
              inEffect: false,
              isNamedByStop: false,
              isHandedCard: false,
            }
      const start = (): void => {
        check()
        if (entry !== undefined) entry.state = "handed"
        lifetime.started()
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

      const tellStopped = (delivery: DispatchDelivery, error: string): void => {
        if (notKnown !== undefined) return
        notKnown = tell(delivery, { error })
        notKnown.catch(() => undefined)
      }

      const isBridged = input.bridgeQueue === true
      const words = candidate === undefined ? undefined : wordsKey(identity)
      const firstCopyIn = (view: RecordView): string | undefined => {
        const first = words === undefined ? undefined : view.personAttributions.get(words)
        return first?.queueOutcome === "refused" ? undefined : first?.uuid
      }
      const firstCopy = async (): Promise<string | undefined> =>
        words === undefined ? undefined : firstCopyIn(await runtime.read(identity))
      let givenBefore: string | undefined

      const cardInput = async (): Promise<string | undefined> => {
        if (!isBridged || words === undefined) return undefined
        const uuid = personInputUuid(identity, "card")
        await runtime.attribute(identity, uuid)
        return uuid
      }

      const mayRun = async (first: string | undefined): Promise<boolean> =>
        entry !== undefined &&
        (first === undefined
          ? runtime.mayBeRepeat(identity)
          : !(await entry.withdrawnInputs.promise).includes(first))

      const tell = (
        delivery: DispatchDelivery,
        result: DeliveryReplyArgs,
      ): Promise<DispatchAnswer | { readonly refused: string }> =>
        runtime.answer(delivery, result, (client) =>
          input.reply(delivery, result, recipient, client),
        )

      const sendAgain = async (
        delivery: DispatchDelivery,
        owed: OwedAnswer,
      ): Promise<ConfirmedOutcome> => {
        check()
        if (entry !== undefined) entry.state = "handed"
        lifetime.started()
        return await runtime.answerAgain(delivery, owed, (result, client) =>
          input.reply(delivery, result, recipient, client),
        )
      }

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

      const mayWrite = async (): Promise<void> => {
        await Promise.all(stops)
        check()
        if (runtime.wasStopped(identity)) throw new MessageStopped()
      }

      const refuse = async (
        delivery: DispatchDelivery,
        reason: string,
      ): Promise<ConfirmedOutcome> => {
        await runtime.answerOnce(identity, delivery, { error: reason }, (result, client) =>
          input.reply(delivery, result, recipient, client),
        )
        return { kind: "refused", shown: false, reason }
      }

      const queueFull = async (): Promise<boolean> => {
        if (full) return true
        if (entry === undefined || input.unreadPersonMessages === undefined) return false
        const held = new Set(await input.unreadPersonMessages(SHOW_TIMEOUT_MS))
        for (const other of people) {
          if (other !== entry && other.recipient === recipient && other.open()) held.add(other.id)
        }
        return held.size >= WITHDRAWABLE_MESSAGE_LIMIT && !held.has(entry.id)
      }

      const atDispatch = async (post: DispatchDelivery) => {
        try {
          return input.dispatch && (await readAttempt(input.dispatch, recipient, post))
        } catch (error) {
          if (error instanceof StopUnreadError && error.refused) return undefined
          throw error
        }
      }

      const mayHaveBeenSeen = async (view: RecordView, post: DispatchDelivery) => {
        const take = openTake(view, identity, runtime.now())
        if (take === undefined) return false
        const lines = await runtime.takenLines()
        return (
          lines === undefined ||
          mayHoldTaken(lines, take, post.body, async () => (await atDispatch(post))?.body)
        )
      }

      let isPreparing = false
      let isAtRouter = false
      const prepare = async (): Promise<Prepared> => {
        isPreparing = true
        check()
        const view = await runtime.read(identity)
        check()
        givenBefore = firstCopyIn(view)
        if (decideDelivery(view, identity, undefined, runtime.now()).kind === "handled") {
          return { kind: "handled" }
        }
        const owed = owedAnswer(view, identity)
        const answered = target ?? rendered.rejectedDelivery
        if (answered !== undefined && owed !== undefined) {
          const work = () => settledWork(sendAgain(answered, owed))
          return { kind: "turn", turn: { kind: "stopped", work } }
        }
        if (target === undefined || rendered.rejectedDelivery !== undefined) return { kind: "card" }
        if (isLateQuestion) {
          if ((await atDispatch(target))?.delivery.reply_id == null) return { kind: "card" }
          const answer = runtime.answered(target)
          const outcome = { kind: "answered-side-question", shown: true, answer } as const
          const work = () => settledWork(Promise.resolve(outcome))
          return { kind: "turn", turn: { kind: "stopped", work } }
        }
        if (target.mode !== "btw" && (await runtime.findRepeat(identity)) !== undefined) {
          return { kind: "handled" }
        }
        const refused = (reason: string): Prepared => ({
          kind: "turn",
          turn: { kind: "refused", work: () => settledWork(refuse(target, reason)) },
        })
        if (target.mode !== "btw" && isCommandBody(target.body)) {
          for (const { payload } of view.attempts.values()) {
            if (
              payload.takenAt === undefined ||
              payload.identity.person?.id !== identity.person?.id
            )
              continue
            return {
              kind: "turn",
              turn: {
                kind: "recovered",
                work: () =>
                  recoverCommand({ identity, command: target.body, state: "result-not-known" }),
              },
            }
          }
        }
        if (target.mode !== "btw" && (await mayHaveBeenSeen(view, target))) {
          return refused(SHOWN_BEFORE_UPDATE_REFUSAL)
        }
        check()
        if (withdrawn()) return { kind: "card" }
        if (await queueFull()) {
          return refused(
            `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
          )
        }
        let turn: PreparedRecordedTurn | undefined
        isAtRouter = true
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
          await clearOfStops()
          if (!withdrawn()) throw error
        } finally {
          isAtRouter = false
        }
        return turn === undefined ? { kind: "card" } : { kind: "turn", turn }
      }

      const settleWithdrawal = async (
        outcome: ConfirmedOutcome & { readonly reason: string },
      ): Promise<ConfirmedOutcome> => {
        if (entry === undefined || candidate === undefined) return outcome
        if (
          !isBridged &&
          (givenBefore !== undefined ||
            runtime.mayBeRepeat(identity) ||
            (await runtime.find(identity)) !== undefined)
        ) {
          tellStopped(candidate, CLAUDE_STOP_NOT_KNOWN)
          return outcome
        }
        if (entry.state === "withdrawn") return outcome
        await Promise.all(stops)
        if (entry.isNamedByStop) return outcome
        const by = isBridged ? "the Legion bridge" : "a Stop"
        return await refuse(
          candidate,
          `Claude Code did not run this message: ${by} withdrew it (${outcome.reason}). Send it again to run it.`,
        )
      }

      const saveCard = async (): Promise<void> => {
        const { owed } = await runtime.read()
        const isSaved = owed.some(
          ({ identity: other, debt }) => debt.kind === "card" && isSameMessage(other, identity),
        )
        if (!isSaved) await runtime.owe(identity, { kind: "card", subject, raw })
        isAnswered = true
        saved.resolve(true)
      }
      const requestCarries = (settlement: Promise<MessageEnd>): Promise<void> =>
        openCards.whileOpen(isAnswered ? undefined : saveCard, async () => {
          if ((await runtime.carriedEnd(identity, settlement, check)) !== "taken") {
            throw new Error("Claude Code gave this card back before a request carried it")
          }
        })

      const giveCard = async (admit: () => void): Promise<ConfirmedOutcome> => {
        const whole =
          input.dispatch === undefined
            ? rendered
            : await renderWithWholeBody(rendered, recipient, input.dispatch, render)
        const card = markableCard(whole.content)
        const content = await runtime.card(
          identity,
          runtime.mayBeRepeat(identity) ? sayingRepeat(card) : card,
        )
        const eventId = whole.envelope?.event_id
        const first = await firstCopy()
        const inputUuid = first === undefined ? await cardInput() : undefined
        const isHeld = await runtime.isHeld(identity)
        const isNoted = first !== undefined || inputUuid !== undefined || runtime.knowsTakes
        if (!isHeld && !isNoted) await runtime.handOver(identity)
        const notification: ChannelNotification = {
          content,
          ...(whole.startsTurn === false ? { startsTurn: false } : {}),
          identity,
          ...(eventId === undefined ? {} : { eventId }),
          ...(candidate === undefined ? {} : { messageId: candidate.id, mayWrite }),
          ...(first === undefined || !isBridged ? {} : { repeats: first }),
          ...(inputUuid === undefined ? {} : { inputUuid }),
          ...(isTargetedPost(target) && whole.payloadShownAsText === undefined
            ? { dispatchMessageId: target.id }
            : {}),
          ...(by === undefined ? {} : { cameBy: by }),
          ...(input.notifier.checksAtHandoff === true && {
            shouldShowChecks: whole.pullRequestCardAtHandoff,
          }),
        }
        let passedOver = false
        const written = await guard(async () => {
          start()
          if (isHeld) return undefined
          const handoff =
            input.notifier.checksAtHandoff === true ? undefined : whole.pullRequestCardAtHandoff
          const prepared = handoff === undefined ? content : handoff(content)
          const shown = prepared instanceof Promise ? await prepared : prepared
          check()
          if (shown === undefined) {
            passedOver = true
            return undefined
          }
          const card = { ...notification, content: shown }
          if (entry !== undefined) entry.isHandedCard = !isBridged
          input.deliveryWritten?.(deliveryKey)
          if (input.notifier.card === undefined) {
            return await input.notifier.notification(card, deliveryKey)
          }
          const queued = input.notifier.card(card, deliveryKey)
          admit()
          return await queued
        }).catch((error: unknown) => {
          if (!(error instanceof SkippedChecksCard)) throw error
          passedOver = true
          return undefined
        })
        admit()
        if (passedOver)
          return {
            kind: "passed-over",
            shown: false,
            reason: "the check settlement changed before display",
          }
        if (written === "withdrawn" || (typeof written === "object" && "outcome" in written)) {
          if (candidate === undefined) {
            throw new Error(
              `the Legion inbox gave back ${eventId ?? "a line"}, which carries no person's message`,
            )
          }
          if (typeof written === "object" && written.outcome === "repeat-pending") {
            throw new Error(`the Legion bridge already has the input of ${eventId ?? "this card"}`)
          }
          const isInDoubt =
            written === "withdrawn" ? await mayRun(first) : written.outcome !== "withdrawn"
          const effect = await runtime.find(identity)
          if (effect !== undefined) return { kind: "conversation", shown: true, effect }
          if (isInDoubt) tellStopped(candidate, CLAUDE_STOP_NOT_KNOWN)
          if (isInDoubt || written === "withdrawn") return withdrawnByStop
          return await settleWithdrawal({ ...withdrawnByStop, reason: written.reason })
        }
        if (typeof written === "object" && "settlement" in written) {
          await requestCarries(written.settlement)
        } else if (!isHeld) runtime.carried(identity)
        return {
          kind: "conversation",
          shown: true,
          effect: await runtime.row(identity, check, undefined, isHeld),
        }
      }

      const writeCard = async (admit: () => void): Promise<ConfirmedOutcome> => {
        try {
          return await giveCard(admit)
        } catch (error) {
          if (error instanceof ModRequestUnansweredError) runtime.mayHaveShown(identity)
          throw error
        }
      }

      const takeTurn = async (
        turn: PreparedRecordedTurn,
        admit: () => void,
      ): Promise<ConfirmedOutcome> => {
        if (turn.kind === "side-question") {
          runningTurns.add(self)
          await runtime.handOver(identity)
          isNoted = true
        }
        const work = turn.work()
        void work.effect.catch(() => undefined)
        await work.admitted
        admit()
        const outcome = await work.effect
        if (outcome.kind !== "withdrawn" || turn.kind === "stopped") return outcome
        return await settleWithdrawal(outcome)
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
            if (prepared.kind === "turn") return await takeTurn(prepared.turn, admitted.resolve)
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
            const view = await runtime.read(identity)
            const owed = owedAnswer(view, identity)
            if (owed !== undefined) return await sendAgain(target, owed)
            const stopped = await input.router()?.stopOutcome?.(identity, view)
            check()
            if (stopped !== undefined) return stopped
            lifetime.started()
            const name =
              slashCommandFrom(command.command) ??
              (command.command.startsWith("!") ? "Shell command" : "Command")
            const answer = { body: `${name}: ${COMMAND_RESULT_NOT_KNOWN}`, followUp: true }
            return await runtime.answerOnce(identity, target, answer, (result, client) =>
              input.reply(target, result, recipient, client),
            )
          })(),
        )

      const isRepeated = (other: ActiveDelivery): boolean =>
        repeats(heldAs(other.identity, STILL_HELD), identity, runtime.now())
      const isJoined = (other: ActiveDelivery): boolean => joins(other.identity, identity)
      const own = [...active].filter(isRepeated)
      const left = [...runningTurns].filter((other) => !active.has(other) && isRepeated(other))
      const earlier = [...own, ...left]
      const joined = own.some(isJoined)
      const isRunning = left.some(isJoined)
      const onNative = input.endsOnNative?.(identity)
      const waits = onNative !== undefined || left.length > 0 || !own.every(isJoined)
      const full =
        entry !== undefined &&
        [...people].filter((other) => other.recipient === recipient && other.open()).length >=
          WITHDRAWABLE_MESSAGE_LIMIT
      if (entry !== undefined && !joined && !isRunning) people.add(entry)
      const stoppedAt = runtime.stoppedAt()
      if (
        candidate !== undefined &&
        stoppedAt !== undefined &&
        !isBeforeStop(rendered.envelope?.issued_at, stoppedAt)
      ) {
        madeSinceStop.add(handledAttemptKey(candidate.id, candidate.attempt))
      }
      const counting = candidate === undefined ? undefined : runtime.counts(identity)
      const isFree = onNative === undefined && earlier.length === 0
      const ahead = isFree ? preparing.then(prepare) : undefined
      if (ahead !== undefined) preparing = ahead.catch(() => undefined)

      if (target !== undefined && !isLateQuestion && input.router() !== undefined) {
        const isMovedReplyStored = async (result: DeliveryReplyArgs): Promise<boolean> => {
          try {
            await input.reply(target, result, recipient)
            return true
          } catch (error) {
            input.stderr(
              `envoy-channel: could not tell Dispatch that ${target.resource} ${target.id} did not reach the closed session — ${messageFor(error)}\n`,
            )
            return false
          }
        }
        const withdrawalSaved = async (): Promise<"done" | "nak"> =>
          (await entry?.saved?.catch(() => false)) === true ? "done" : "nak"
        const refuseMoved = async (result: DeliveryReplyArgs): Promise<"done" | "nak"> => {
          if (runtime.isClosed()) return "nak"
          const { key } = await runtime.oweAnswer(identity, target, result)
          if (!(await isMovedReplyStored({ ...result, key }))) return "nak"
          await runtime.complete(identity, {
            kind: "refused",
            shown: false,
            reason: "the session closed before it started",
          })
          return "done"
        }
        const isUnhandled = async (): Promise<boolean> => {
          const view = await runtime.read(identity)
          const { kind } = decideDelivery(view, identity, undefined, runtime.now())
          return kind !== "handled" && owedAnswer(view, identity) === undefined
        }
        const endMoved = async (): Promise<"done" | "nak"> => {
          if (withdrawn()) return await withdrawalSaved()
          if (joined || onNative !== undefined) return "nak"
          if (target.mode === "btw") {
            return (await isUnhandled().catch(() => false))
              ? await refuseMoved({ error: MOVED_BTW_REFUSAL })
              : "nak"
          }
          const prepared = isPreparing ? await ahead?.catch(() => undefined) : undefined
          if (withdrawn()) return await withdrawalSaved()
          const kind = preparedTurnKind(prepared)
          if (kind === "plain") {
            await isMovedReplyStored({ body: MOVED_ACCEPTED_SEND_REPLY })
            return "nak"
          }
          return kind === "command"
            ? await refuseMoved({ body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" })
            : "nak"
        }
        lifetime.replyOnClose(async () => {
          isGivenBack = true
          const ending = endMoved()
          if (isAtRouter) runtime.answerIsDue(ending)
          return await ending
        })
      }

      const admitted = Promise.withResolvers<void>()
      const run = admitting.then(async (): Promise<RecordedOutcome> => {
        const reopened = pullRequestReopenSeen(rendered)
        if (reopened !== undefined) {
          await runtime.append([
            runtime.record("native-session", { pullRequestReopened: reopened }),
          ])
          await runtime.retryClosedFollows()
        }
        if ((await lifetime.isWanted?.()) === false) {
          check()
          return { kind: "passed-over", shown: false, reason: "this session does not follow it" }
        }
        if (waits) {
          admitted.resolve()
          runtime.endWaitOfLost(identity)
          await openCards.whileOpen(
            onNative === undefined || target !== undefined || isAnswered ? undefined : saveCard,
            () => Promise.all([onNative, ...earlier.map((other) => other.settled)]),
          )
        }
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
          let savedClose = false
          const command = prepared?.kind === "turn" ? prepared.turn.command : undefined
          const late = prepared?.kind === "turn" ? prepared.turn.late : undefined
          const taking = prepared
          const work = runtime.deliver({
            identity,
            effect: () => handOver(taking),
            facts: (outcome) => {
              const close =
                outcome.kind === "conversation" ? pullRequestCloseShown(rendered, input) : undefined
              savedClose = close !== undefined
              return {
                pullRequestClose: close,
                pullRequestChecks: rendered.pullRequestChecksEvidence?.(),
              }
            },
            ...(command === undefined
              ? {}
              : {
                  command: {
                    ...command,
                    async withStart(reserve, begin) {
                      if (entry !== undefined) entry.inEffect = true
                      runningTurns.add(self)
                      let reserved = false
                      const started = await guard(async () => {
                        if (late?.isDue() !== true) {
                          await reserve()
                          reserved = true
                          if (target !== undefined)
                            await input.markStarted?.(handledAttemptKey(target.id, target.attempt))
                        }
                        return await guard(async () => {
                          if (late?.isDue() !== true) return begin()
                          return reserved
                            ? recoverCommand({
                                identity,
                                command: command.text,
                                state: "result-not-known",
                              })
                            : late.work()
                        })
                      })
                      if (started !== "withdrawn") return started
                      if (candidate !== undefined && (await mayRun(givenBefore))) {
                        tellStopped(candidate, CLAUDE_STOP_NOT_KNOWN)
                      }
                      return settledWork(Promise.resolve(withdrawnByStop))
                    },
                  },
                }),
            ...(target === undefined ? {} : { recoverCommand }),
            ...(candidate === undefined
              ? {}
              : { tellHidden: () => tell(candidate, { error: SHOWN_BEFORE_UPDATE_REFUSAL }) }),
          })
          let outcome: RecordedOutcome | undefined
          try {
            await work.admitted
            admitted.resolve()
            outcome = await work.effect
          } catch (error) {
            if (!(error instanceof UnpreparedDeliveryError)) throw error
          }
          const isOfMovedCopy =
            by === undefined &&
            identity.silent !== true &&
            outcome !== undefined &&
            isHeldElsewhere(outcome)
          if (outcome === undefined || isOfMovedCopy) {
            if (entry !== undefined) people.add(entry)
            prepared = await prepare()
            continue
          }
          if (outcome.kind === "conversation") {
            list(rendered, identity, runtime.now())
            if (savedClose)
              void runtime.retryClosedFollows().catch((error: unknown) => {
                input.stderr(
                  `envoy-channel: could not read saved pull request close: ${messageFor(error)}\n`,
                )
              })
          }
          if (outcome.kind === "withdrawn" && notKnown !== undefined) return await saveNotKnown()
          return outcome
        }
      })
      admitting = Promise.race([admitted.promise, run.catch(() => undefined)])
      if (counting !== undefined) void admitting.then(counting.leaves)

      const discard = () => rendered.discardPullRequestCard?.()
      const settled = run.then(discard, discard)
      const self: ActiveDelivery = { identity, settled }
      active.add(self)
      input.waits?.(settled)
      if (entry !== undefined) {
        entry.saved = run.then(
          (outcome) => outcome.kind === "withdrawn",
          () => false,
        )
      }
      void settled.then(() => {
        active.delete(self)
        runningTurns.delete(self)
        if (entry !== undefined) people.delete(entry)
        counting?.ends()
      })
      return Promise.race([run.then(() => true), saved.promise])
    },

    async showOwed() {
      const runtime = input.runtime()
      if (runtime === undefined) return
      const isCurrent = (): boolean =>
        input.runtime() === runtime &&
        input.identity.id === runtime.binding.sessionId &&
        input.stopping?.() !== true
      const lifetime: DeliveryLifetime = {
        isOpen: isCurrent,
        started: () => undefined,
        replyOnClose: () => undefined,
      }
      const show = async (owed: HandledIdentity, subject: string, raw: string): Promise<void> => {
        let wait = OWED_RETRY_FIRST_MS
        while (isCurrent()) {
          try {
            await delivery.enqueue({ subject, raw, owed }, lifetime)
            return
          } catch {
            await delay(wait, undefined, { ref: false })
            wait = Math.min(wait * 2, OWED_RETRY_MAX_MS)
          }
        }
      }
      for (const { identity, debt } of (await runtime.read()).owed) {
        if (debt.kind !== "card" || debt.handledElsewhere !== undefined) continue
        void show(identity, debt.subject, debt.raw).catch(() => undefined)
      }
    },

    markWaitingPersonMessages() {
      input.runtime()?.stopBegins()
      madeSinceStop.clear()
      const hold = Promise.withResolvers<void>()
      const captured = [...people].filter(
        (entry) => entry.recipient === input.identity.id && entry.open() && !entry.isOnNative(),
      )
      const waiting = captured.filter((entry) => entry.state === "waiting")
      for (const entry of waiting) entry.holds.add(hold.promise)
      stops.add(hold.promise)
      return {
        async ids() {
          return waiting
            .filter((entry) => entry.state === "waiting" && entry.open())
            .map((entry) => entry.id)
        },
        noteRefused() {
          for (const entry of captured) entry.noteRefused().catch(() => undefined)
        },
        finish(stopped, withdrawnInputs = []) {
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
            for (const entry of captured) {
              const isNamed = stopped.includes(entry.id)
              entry.isNamedByStop ||= isNamed
              entry.stopped.resolve(isNamed ? "withdrawn" : "not-known")
              entry.withdrawnInputs.resolve(withdrawnInputs)
              if (entry.isHandedCard) entry.mayHaveIt()
            }
          }
          stops.delete(hold.promise)
          hold.resolve()
          return withdrawn
        },
      }
    },

    async savedWithdrawals(withdrawn) {
      const runtime = input.runtime()
      const recipient = input.identity.id
      const named = new Set(withdrawn)
      const saved = new Map<string, number>()
      const takenBack: DispatchDelivery[] = []
      let view: RecordView | undefined
      const pending = new Set<PersonEntry>()
      const saves = [...people].flatMap((entry) => {
        if (!named.has(entry.id) || entry.saved === undefined || isSinceStop(entry)) return []
        if (entry.state === "waiting") return []
        if (entry.isHandedCard) {
          entry.mayHaveIt()
          return []
        }
        pending.add(entry)
        return entry.saved.then(
          (held) => {
            pending.delete(entry)
            if (!held) return
            saved.set(entry.id, Math.max(entry.attempt, saved.get(entry.id) ?? 0))
            takenBack.push(entry.delivery)
          },
          () => pending.delete(entry),
        )
      })
      const bound = new AbortController()
      await Promise.race([
        Promise.all(saves).then(async () => {
          if (saved.size > 0) view = await runtime?.read()
        }),
        delay(WITHDRAWAL_SAVE_MS, undefined, { signal: bound.signal }).catch(() => undefined),
      ])
      bound.abort()
      for (const entry of pending) entry.leftOut()
      const answer = withdrawn.filter((id) => {
        const attempt = saved.get(id)
        return attempt !== undefined && view !== undefined && isNewest(view, id, attempt)
      })
      if (runtime !== undefined) {
        void tellUnmarkedWithdrawn(
          {
            async tell(delivery, error) {
              const told = await runtime.answer(delivery, { error }, (client) =>
                input.reply(delivery, { error }, recipient, client),
              )
              if ("refused" in told) throw new Error(told.refused)
            },
            failed: (messageId, error) =>
              input.stderr(
                `envoy-channel: could not tell the person that a Stop took back an attempt of message ${messageId} — ${messageFor(error)}\n`,
              ),
          },
          takenBack,
          answer,
        )
      }
      return answer
    },

    async newestOf(withdrawn) {
      const view = withdrawn.length === 0 ? undefined : await input.runtime()?.read()
      if (view === undefined) return []
      return withdrawn.flatMap(({ id, attempt }) => (isNewest(view, id, attempt) ? [id] : []))
    },

    async notice(content, addressed, identity, session = input.identity.id) {
      if (input.stopping?.() === true) return
      if (addressed !== undefined && addressed !== input.identity.id) {
        throw new Error(
          `the notice names session ${addressed}, and this process serves ${input.identity.id}`,
        )
      }
      await show({ content, ...(identity === undefined ? { session } : { identity }) })
    },

    async status(content, context, _gap) {
      if (input.stopping?.() === true) return
      const eventId = typeof context === "string" ? context : undefined
      const line = typeof context === "object" ? context : undefined
      const about = { session: input.identity.id, ...(line === undefined ? {} : { line }) }
      await show({ content, status: true, ...about, ...(eventId === undefined ? {} : { eventId }) })
    },

    inbox: () => inbox.deliveries(),
    listed: list,
  }
  return delivery
}

function preparedTurnKind(
  prepared: Prepared | undefined,
): PreparedRecordedTurn["kind"] | undefined {
  return prepared?.kind === "turn" ? prepared.turn.kind : undefined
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
    ({ identity, debt }) =>
      debt.kind === "card" && !from.wasCarried(identity) && !from.wasStopped(identity),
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
    works: { readonly closing: readonly unknown[]; readonly saves: readonly unknown[] },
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
    { closing: relays, saves },
    { settleBy, savedBy, answersBy },
  ) => {
    recordsEnd.abort()
    for (const active of recordRuntimes) active.endRowWaits()
    const closing = Math.min(RECORDS_CLOSE_MS, (savedBy - Date.now()) / 2)
    await settledWithin(
      Promise.allSettled([...relays, ...Array.from(recordRuntimes, (active) => active.idle())]),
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
    const due = Array.from(recordRuntimes).flatMap((active) => active.answersDue())
    if (due.length > 0) {
      void settledWithin(Promise.allSettled(due), LATE_ANSWER_MS).then(closeRecords)
      return
    }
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

export function claudeRecordTurnState(
  runtime: Pick<ClaudeRecordRuntime, "messageOf">,
): UserTurnState {
  const sameIdlePromise = Promise.resolve()
  return {
    handled: () => false,
    handle: async () => {
      throw new Error("Claude acceptance must use HostRecords")
    },
    command: () => undefined,
    queueCommand: async () => {
      throw new Error("Claude commands must use HostRecords")
    },
    startCommand: async () => {
      throw new Error("Claude commands must use HostRecords")
    },
    settleCommand: async () => {
      throw new Error("Claude commands must use HostRecords")
    },
    waiting: () => undefined,
    wait: async () => {
      throw new Error("A waiting Claude message must use HostRecords")
    },
    endWait: async () => {
      throw new Error("A waiting Claude message must use HostRecords")
    },
    messageOf: runtime.messageOf,
    rowsOf: () => [],
    refusalsSettled: () => sameIdlePromise,
    delivered: async () => {
      throw new Error("Claude row attribution must use HostRecords")
    },
    idle: () => sameIdlePromise,
  }
}

function settledWork<Outcome>(effect: Promise<Outcome>): DeliveryWork<Outcome> {
  return { admitted: Promise.resolve(), effect }
}

export async function recordClaudeGap(
  runtime: ClaudeRecordRuntime,
  notifier: ChannelNotifier,
  notice: ConsumerGapNotice,
  gapId: string,
  check: () => void,
): Promise<void> {
  if ((await runtime.read()).gaps.has(gapId)) return
  const text = gapNoticeText(notice)
  const identity = noticeIdentity(runtime.binding, `gap:${gapId}`, notice.message)
  const outcome = await runtime.deliver({
    identity,
    effect: () => {
      const admitted = Promise.withResolvers<void>()
      const effect = (async (): Promise<ConfirmedOutcome> => {
        const content = await runtime.card(identity, text)
        check()
        const written =
          notifier.card === undefined
            ? notifier.notification({ content, identity })
            : notifier.card({ content, identity })
        if (notifier.card !== undefined) admitted.resolve()
        const outcome = await written
        admitted.resolve()
        requireNotWithdrawn(outcome)
        if (typeof outcome === "object" && "settlement" in outcome) {
          const end = await runtime.carriedEnd(identity, outcome.settlement, check)
          if (end !== "taken") throw new Error("no request carried the gap's notice")
        } else runtime.carried(identity)
        return {
          kind: "conversation",
          shown: true,
          effect: await runtime.row(identity, check),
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
