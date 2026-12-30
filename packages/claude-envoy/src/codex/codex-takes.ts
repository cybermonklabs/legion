import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type HandledIdentity,
  heldAs,
  isSameMessage,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity"
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery"
import type { HostRead, Unavailable } from "@legion/envoy-client/host/records"
import { untilAborted } from "../claude-record-delivery"
import { processExists } from "../session-identity"
import { StartupDeferral } from "../startup-deferral"
import {
  type CodexCommand,
  type CodexQueueAdmission,
  type CodexQueueReader,
  CodexQueueRefusedError,
  type CodexRelayBinding,
  codexQueueReader,
  fitArgument,
  queueCodexRelayDelivery,
  queueMessage,
} from "./codex-cli"
import type { HeldMessage, HookHeldItem } from "./codex-delivery"
import {
  type CodexHeldInput,
  type CodexHostRecords,
  type CodexQueueRun,
  inputDigest,
  RUN_SAVE_MAX_MS,
} from "./codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  forgetHookTakes,
  type HookTake,
  hookFinishedAt,
  itemIdentity,
  itemsWithHooks,
  QUEUE_RUN_MAX_MS,
  recordQueued,
} from "./codex-inbox"
import { olderIdentity } from "./codex-older-item"
import { hasProcessEnded, processStartTime } from "./codex-process-reads"
import { codexThreadGone } from "./codex-session-record"
import {
  decideTake,
  type HookFact,
  type PlaceFact,
  type TakeAnswer,
  type TakeFacts,
  type TurnFact,
} from "./codex-take-rule"

export interface CodexTakes {
  queue(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    relay?: {
      readonly deliveryKey?: string | undefined
      readonly signal: AbortSignal
      readonly prepared?: CodexRelayBinding | undefined
      readonly admission?: CodexQueueAdmission | undefined
    },
  ): Promise<void>
  isWithCodex(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    waits: () => void,
  ): Promise<boolean>
  movedFrom(item: CodexInboxItem, thread: string): HandledIdentity | undefined
  heldByHook(item: CodexInboxItem): Promise<HookHeldItem | undefined>
  answer(current: string, held: HeldMessage): Promise<TakeAnswer>
  isLost(
    command: CodexCommand,
    thread: string,
    identity: HandledIdentity,
    signal: AbortSignal,
  ): Promise<boolean>
}

export interface CodexTakeRecords {
  readonly sessionOf: (thread: string) => string
  readonly of: (sessionId: string) => CodexHostRecords
  readonly hold: (sessionId: string) => StoreHold | undefined
  readonly process: () => CodexHeldInput["process"]
  readonly standing: () => Pick<TakeFacts, "isPod" | "role">
  readonly signal: AbortSignal
}

const RECORD_RETRY_MS = 250
const LOOK_AGAIN_MS = 1_500
const LOOK_AGAIN_MAX_MS = 10_000

export function codexTakes(
  stateDirectory: string,
  warn: (text: string) => void,
  records: CodexTakeRecords,
): CodexTakes {
  let told: string | undefined
  const outageWait = async (reason: string): Promise<void> => {
    if (reason !== told) warn(`a Codex queue run waits for its record — ${reason}`)
    told = reason
    await delay(RECORD_RETRY_MS, undefined, { signal: records.signal })
  }
  const unopened = createStoreHold({ awaitRetry: outageWait })
  const ask = <Answer extends { readonly kind: string }>(
    sessionId: string,
    question: () => Promise<Answer | Unavailable>,
  ): Promise<Answer> =>
    (records.hold(sessionId) ?? unopened).ask(question, (work) =>
      untilAborted(work, records.signal),
    )
  const untilSaved = async <Value>(
    sessionId: string,
    save: () => Promise<HostRead<Value>>,
  ): Promise<Value> => {
    for (;;) {
      const saved = await ask(sessionId, save)
      if (saved.kind === "found") return saved.value
      await outageWait("it was not saved")
    }
  }

  const running = new Set<string>()
  const stored = new Set<string>()
  const refused = new Set<string>()

  let reader: CodexQueueReader | undefined
  let readers = 0
  let unread: string | undefined
  const closeReader = (): void => {
    reader?.end()
    reader = undefined
  }

  const findInput = async (
    command: CodexCommand,
    { thread, digest }: CodexHeldInput,
    takesOut: boolean,
  ): Promise<boolean> => {
    const isIt = (input: string): boolean => inputDigest(input) === digest
    reader ??= codexQueueReader(command)
    return await (takesOut ? reader.take(thread, isIt) : reader.holds(thread, isIt))
  }

  const look = async (
    command: CodexCommand,
    thread: string,
    held: CodexHeldInput,
  ): Promise<"shown" | "held" | "open" | "nowhere"> => {
    const { identity } = held
    const { sessionId } = identity
    const read = async () =>
      (await ask(sessionId, () => records.of(sessionId).whereShown(identity, held.thread))).value
    const isOther = held.thread !== thread
    const takesOut =
      isOther &&
      ((await codexThreadGone(stateDirectory, held.thread, held.process)) ||
        (await read()).turn?.state === "interrupted")
    const isFound = await findInput(command, held, takesOut)
    if (isFound) stored.add(held.id)
    const { turn, isShown } = await read()
    if (isShown) return "shown"
    if (isFound && !takesOut) return "held"
    if (running.has(held.id)) return "open"
    if (!stored.has(held.id) && Date.now() - held.at < QUEUE_RUN_MAX_MS) return "open"
    if (turn?.state !== "running") return "nowhere"
    const { pid } = isOther ? held.process : records.process()
    const started = await processStartTime(pid)
    const isAlive = started === undefined ? processExists(pid) : turn.at >= started
    return isAlive ? "open" : "nowhere"
  }

  const giftEnd = async (
    command: CodexCommand,
    thread: string,
    identity: HandledIdentity,
    waits: () => void,
    signal: AbortSignal,
  ): Promise<"not given" | "shown" | "answered" | "lost"> => {
    let hasWaited = false
    let wasNowhere = false
    let pause = LOOK_AGAIN_MS
    readers += 1
    try {
      for (;;) {
        const held = await ask(identity.sessionId, () =>
          records.of(identity.sessionId).heldInput(identity, refused),
        )
        if (held.kind === "absent" || !hasWaited) return hasWaited ? "answered" : "not given"
        let seen: "shown" | "held" | "open" | "nowhere" = "open"
        try {
          seen = await look(command, thread, held.value)
          unread = undefined
        } catch (error) {
          signal.throwIfAborted()
          closeReader()
          const reason = messageFor(error)
          if (reason !== unread) warn(`a message waits for a look at Codex's queue — ${reason}`)
          unread = reason
        }
        if (seen === "shown") {
          return isSameMessage(held.value.identity, identity) ? "shown" : "answered"
        }
        if (seen === "nowhere") {
          if (wasNowhere) return "lost"
          pause = LOOK_AGAIN_MS
        }
        wasNowhere = seen === "nowhere"
        hasWaited = true
        if (seen === "held") waits()
        await delay(pause, undefined, { signal })
        pause = Math.min(pause * 2, LOOK_AGAIN_MAX_MS)
      }
    } finally {
      readers -= 1
      if (readers === 0) closeReader()
    }
  }

  const notOwn = (): StartupDeferral =>
    new StartupDeferral("the message belongs to the Codex session before this one")

  const hookFact = async (
    thread: string,
    sessionId: string | undefined,
    { id, hook, codex, turnId, toolUseId }: HookTake,
  ): Promise<HookFact> => {
    if (!(await hasProcessEnded(hook))) return { state: "runs" }
    const finishedAt = await hookFinishedAt(codexInboxDirectory(stateDirectory, thread), id)
    if (finishedAt === undefined) return { state: "ended without its note" }
    const isCodexOver = await hasProcessEnded(codex)
    const canAsk = !isCodexOver && turnId !== null && sessionId !== undefined
    const calls = canAsk
      ? (await ask(sessionId, () => records.of(sessionId).endedTurnCalls(thread, turnId))).value
      : undefined
    const turn: TurnFact = canAsk ? (calls === undefined ? "open" : "over") : "not known"
    return {
      state: "finished",
      isCodexOver,
      turn,
      isCallInRollout: toolUseId !== null && calls?.has(toolUseId) === true,
      sinceNoteMs: Date.now() - finishedAt,
    }
  }

  const rowWithoutIdentity = (item: CodexInboxItem, hooks: readonly HookFact[]) => {
    if (item.dispatchMessageId !== undefined) return "not known"
    return hooks.length === 0 || hooks.some(({ state }) => state === "finished")
      ? "found"
      : "absent"
  }

  const answer: CodexTakes["answer"] = async (current, { thread, item, takes }) => {
    const standing = { thread: thread === current ? "current" : "older" } as const
    if (takes === undefined) {
      const place: PlaceFact = { kind: "waiting" }
      return decideTake({ row: "absent", place, ...standing, ...records.standing() })
    }
    const identity = itemIdentity(item)
    const hooks = await Promise.all(
      takes.map((take) => hookFact(thread, identity?.sessionId, take)),
    )
    const read =
      identity === undefined
        ? undefined
        : (
            await ask(identity.sessionId, () =>
              records.of(identity.sessionId).whereShown(identity, thread),
            )
          ).value
    const state = read?.turn?.state
    const turn: TurnFact = state === undefined ? "not known" : state === "running" ? "open" : "over"
    return decideTake({
      row: read === undefined ? rowWithoutIdentity(item, hooks) : read.isShown ? "found" : "absent",
      place: { kind: "taken", hooks, turn },
      ...standing,
      ...records.standing(),
    })
  }

  return {
    async queue(command, thread, item, relay) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      const clientId = relay?.admission?.clientId
      const sessionId = records.sessionOf(thread)
      const named = itemIdentity(item)
      if (named !== undefined && named.sessionId !== sessionId) throw notOwn()
      const shown = relay === undefined ? named : undefined
      const heldId = crypto.randomUUID()
      const held =
        shown !== undefined
          ? await untilSaved(sessionId, () =>
              records.of(sessionId).recordHeld(shown, argument, thread, records.process(), heldId),
            )
          : undefined
      const { identity } = item
      const runId = crypto.randomUUID()
      const isOwnRun = identity?.person !== undefined
      let run: CodexQueueRun | undefined
      if (held !== undefined) running.add(held)
      try {
        for (;;) {
          run = isOwnRun
            ? await untilSaved(sessionId, () =>
                records.of(sessionId).recordRun(identity, argument, clientId, runId),
              )
            : undefined
          const savedAt = run?.at ?? Date.now()
          recordQueued(
            codexInboxDirectory(stateDirectory, thread),
            argument,
            item,
            undefined,
            clientId,
            run?.runId,
          )
          if (Date.now() - savedAt < RUN_SAVE_MAX_MS) break
        }
        if (relay === undefined) await queueMessage(command, thread, argument)
        else {
          const remote = command.env["LEGION_CODEX_QUEUE_REMOTE"]
          if (remote === undefined) throw new Error("The Codex relay has no private queue")
          await queueCodexRelayDelivery(
            remote,
            command.codexHome,
            thread,
            argument,
            relay.deliveryKey,
            relay.signal,
            relay.prepared,
            relay.admission,
          )
        }
      } catch (error) {
        if (error instanceof CodexQueueRefusedError) {
          if (held !== undefined) refused.add(held)
          const made = run
          if (made !== undefined) {
            await ask(sessionId, () => records.of(sessionId).recordRunOutcome(made, "refused"))
          }
        }
        throw error
      } finally {
        if (held !== undefined) {
          running.delete(held)
          stored.add(held)
        }
        await pastMillisecond(Date.now())
      }
      if (run === undefined) return
      const outcome = await records.of(sessionId).recordRunOutcome(run, "queued")
      if (outcome.kind === "unavailable") {
        warn(`could not record that Codex queued a message — ${outcome.reason}`)
      }
    },
    async isWithCodex(command, thread, item, waits) {
      const identity = itemIdentity(item)
      if (identity === undefined) return false
      if (identity.sessionId !== records.sessionOf(thread)) throw notOwn()
      const end = await giftEnd(command, thread, identity, waits, records.signal)
      if (end === "not given" || end === "lost") return false
      if (end === "shown") return true
      throw new StartupDeferral("another copy or a new record now answers for this message")
    },
    movedFrom(item, thread) {
      const named = itemIdentity(item)
      if (named === undefined || named.sessionId === records.sessionOf(thread)) return undefined
      const answer = decideTake({
        row: "absent",
        place: { kind: "waiting" },
        thread: "older",
        ...records.standing(),
      })
      if (answer !== "next") throw notOwn()
      return named
    },
    async heldByHook(item) {
      const identity = itemIdentity(item)
      if (identity === undefined) return undefined
      const { sessionId } = identity
      const store = records.of(sessionId)
      const threads = await untilSaved(sessionId, () => store.nameThread())
      for (const thread of threads) {
        const inbox = codexInboxDirectory(stateDirectory, thread)
        for (const { name, item: held } of await itemsWithHooks(inbox)) {
          const older = olderIdentity(held, sessionId)
          const isOlderCopy =
            older !== undefined && repeats(heldAs(older, STILL_HELD), identity, Date.now())
          const own = isOlderCopy ? identity : itemIdentity(held)
          if (own === undefined) continue
          const isSought = repeats(heldAs(own, STILL_HELD), identity, Date.now())
          const { isShown } = (await ask(sessionId, () => store.whereShown(own, thread))).value
          const isRepeat = async (): Promise<boolean> =>
            (await ask(sessionId, () => store.repeatedRow(identity))).kind === "found"
          if (isShown && !(isSought && (await isRepeat()))) {
            await forgetHookTakes(inbox, name)
            continue
          }
          if (!isSought) continue
          return {
            inbox,
            entry: name,
            thread,
            item: isOlderCopy ? item : held,
            isSame: isSameMessage(own, identity),
          }
        }
      }
      return undefined
    },
    answer,
    async isLost(command, thread, identity, signal) {
      for (;;) {
        signal.throwIfAborted()
        const end = await giftEnd(command, thread, identity, () => undefined, signal)
        if (end !== "not given") return end === "lost"
        await delay(LOOK_AGAIN_MS, undefined, { signal })
      }
    },
  }
}

const PAST_MILLISECOND_MAX_MS = 1_000

async function pastMillisecond(ms: number): Promise<void> {
  const started = performance.now()
  while (Date.now() <= ms && performance.now() - started < PAST_MILLISECOND_MAX_MS) {
    await delay(1)
  }
}
