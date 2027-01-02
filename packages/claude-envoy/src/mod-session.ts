import { randomUUID } from "node:crypto"
import { messageFor } from "@legion/envoy-client/errors"
import { readCardMarks } from "@legion/envoy-client/host/card-correlation"
import { MessageStopped } from "@legion/envoy-client/host/placed"
import {
  type ComposerRecovery,
  type ComposerRecoveryResult,
  HOST_STOPPED,
  type ModCallArguments,
  type ModCallResults,
  type ModConfigRow,
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModSessionState,
  type ModStatusMessage,
  type ModUnreadMessage,
  type ModWithdrawal,
  RECOVERY_MARKER_PREFIX,
} from "../hooks/mod-protocol"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { claudeCommandOutput, claudeEchoedCommandLine } from "./claude-rows"
import { hostRecordsProof } from "./host-records-proof"
import type { ModHolder } from "./mod-holder"
import {
  type ModLink,
  ModRequestGoneError,
  ModRequestLateError,
  ModRequestUnansweredError,
} from "./mod-link"
import type { TmuxPaneInput } from "./session-title"

const COMPOSER_TIMEOUT_MS = 3_000

const STATE_READ_MS = 1_000

const STATE_READ_MAX_MS = 30_000

export class ComposerSendRefused extends Error {}

export class ComposerSendUnsure extends Error {}

export class PromptDropped extends Error {}

export class NoteRefused extends Error {}

export class MessageWithdrawn extends Error {}

class MessageUnsure extends ModRequestUnansweredError {
  constructor() {
    super("Claude Code did not say whether it took this message")
  }
}

export type ModStopEvent =
  | { readonly kind: "state"; readonly state: ModSessionState }
  | Extract<ModEvent, { kind: "hello" | "turn-start" | "turn-complete" }>

export interface ModStopSession {
  connected(): boolean
  stopState(timeoutMs?: number): Promise<ModSessionState>
  armStop(args: ModCallArguments["session.withdraw"], timeoutMs: number): Promise<boolean>
  cancelStop(token: string, timeoutMs: number): Promise<ModWithdrawal | undefined>
  watchStopEvents(report: (event: ModStopEvent) => void): () => void
}

export const SHOW_TIMEOUT_MS = 30_000

const COMMAND_TIMEOUT_MS = 24 * 60 * 60 * 1_000

const FORK_TIMEOUT_MINUTES = 10
const FORK_TIMEOUT_MS = FORK_TIMEOUT_MINUTES * 60 * 1_000

const SIDE_QUESTION_UNANSWERED = `This side question got no answer within ${FORK_TIMEOUT_MINUTES} minutes. Claude Code may still have been checking another message, or it was still working on the answer. Ask it again if you still need it.`

const SIDE_QUESTION_CUT_OFF =
  "This side question got no answer: Claude Code closed or stopped before it was done. Ask it again if you still need it."

const SIDE_QUESTION_TOO_EARLY =
  "This side question did not run: this session has not answered anything since it was opened. Send it as a message, or ask again after the next answer."

const TAKE_BACK_TIMEOUT_MS = 5_000

const COMMAND_OUTPUT_MS = 2_000

const COMMAND_ECHO_MS = 1_000

const CLAIMED_ROWS_MAX = 64
const ENDED_ROWS_MAX = 1_000

const ATTRIBUTED_ROWS_MAX = 256

const MODEL_CONFIG_KEY = "model"

export interface ModSession extends ModStopSession {
  refreshStopState(): void
  observe(event: ModEvent): void
  runsCommandRow(row: string): boolean
  runsUnreadPrompt(row: string): boolean
  appendedRow(row: string): boolean
  attributeRow(row: ModRowAttribution): Promise<ModRowAttributionAnswer>
  recordedRow(eventId: string): Promise<string | undefined>
  show(card: {
    readonly text: string
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly dispatchMessageId?: string
    readonly mayWrite?: () => Promise<void>
    readonly serverVerifiedAbsent?: true
    readonly sessionId?: string
  }): Promise<ShownCard>
  /** Hands the session a status line, which the mod appends as a row and starts no turn for. */
  showStatus(text: string, eventId?: string): Promise<void>
  showLine(
    text: string,
    mayWrite?: () => Promise<void>,
    sessionId?: string,
  ): Promise<Pick<DeliveredMessage, "end">>
  deliver(input: {
    readonly text: string
    readonly messageId: string
    readonly attempt?: number
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly serverVerifiedAbsent?: true
    readonly failed?: (error: unknown) => void
    readonly recordRecovered?: (uuid: string) => Promise<void>
    readonly mayWrite?: () => Promise<void>
    readonly saveAttempt?: () => Promise<void>
    readonly attribute?: (uuid: string) => Promise<void>
    readonly sessionId?: string
    readonly takenBy?: (holder: ModHolder) => void
  }): Promise<DeliveredMessage>
  modGivenUp(): void
  readonly waitingEnd: (messageId: string) => Promise<MessageEnd> | undefined
  takeBack(message: {
    readonly eventId?: string | undefined
    readonly messageId?: string | undefined
    readonly sessionId?: string | undefined
    readonly text: string
  }): Promise<ModCallResults["session.take-back"]["end"]>
  runCommand(command: string, args: string, dispatchLine?: string): Promise<string>
  fork(prompt: string): Promise<string>
  setModel(model: string): Promise<ModCallResults["config.set"]>
  listConfig(timeoutMs: number): Promise<readonly ModConfigRow[]>
  setEffort(effort: ModEffort | null): Promise<ModEffort | null>
}

export interface ModSessionOptions {
  readonly link: Pick<ModLink, "request" | "connected">
  readonly pane?: TmuxPaneInput
  readonly sessionId?: () => string
  readonly followsSessionId?: boolean
  readonly warn: (text: string) => void
  readonly commandOutputMs?: number
  readonly commandEchoMs?: number
  readonly showMs?: number
}

interface CommandRun {
  token: string
  rows?: Promise<string>
  claiming: boolean
  echo?: string
  claimed?: () => void
  output?: string
  arrived?: () => void
  cancel?: () => void
}

function resultOutput(result: ModCallResults["command.run"]): string | undefined {
  if (result.text !== undefined && result.text.trim() !== "") return result.text
  const context = result.context?.join("\n\n")
  return context !== undefined && context.trim() !== "" ? context : undefined
}

export type ShownCard = (
  | { readonly as: "row"; readonly uuid: string }
  | { readonly as: "prompt" }
) & { readonly end?: Promise<MessageEnd> }

export type MessageEnd = "taken" | "withdrawn" | "let go"

export interface DeliveredMessage {
  readonly row?: string
  readonly isStepOpen?: true
  readonly end?: Promise<MessageEnd>
}

type RowEnd = "taken" | "let go" | "given back" | "unsure"

type WriteAnswer = ModCallResults["session.message"] & {
  readonly late?: Promise<ModCallResults["session.message"]>
}

interface WrittenMessage {
  readonly message: ModUnreadMessage | ModStatusMessage
  readonly content: readonly ModContentBlock[]
  readonly eventId?: string | undefined
  readonly taken?: (endsBefore: number) => void
  readonly takenBy?: (holder: ModHolder) => void
  readonly attributionToken?: string | undefined
  readonly serverVerifiedAbsent?: true | undefined
  readonly recordName?: string | undefined
  readonly sessionId?: string | undefined
}

interface OpenMessage {
  readonly name: string | undefined
  readonly messageId?: string
  readonly sessionId?: string
  token?: string
  row?: string
  endsBefore?: number
  taker?: ModHolder
  readonly end: PromiseWithResolvers<MessageEnd>
}

const ROW_ENDS: ReadonlyMap<ModEvent["kind"], RowEnd> = new Map<ModEvent["kind"], RowEnd>([
  ["rows-read", "taken"],
  ["rows-let-go", "let go"],
  ["rows-given-back", "given back"],
])

function dispatchIdOf(message: ModUnreadMessage | ModStatusMessage): string | undefined {
  if (message.kind === "status") return undefined
  return message.kind === "person" ? message.messageId : message.dispatchMessageId
}

function rowEndOf(event: ModEvent): RowEnd | undefined {
  if (event.kind === "rows-given-back" && event.mayBeSeen === true) return "unsure"
  return ROW_ENDS.get(event.kind)
}

export function modSession(options: ModSessionOptions): ModSession {
  const { link, warn } = options
  let turnRevision = 0
  let stateRefresh = 0
  let lastStopEvent: ModStopEvent | undefined
  const stopListeners = new Set<(event: ModStopEvent) => void>()
  const reportStopEvent = (event: ModStopEvent): void => {
    lastStopEvent = event
    for (const report of stopListeners) report(event)
  }
  const stopState = async (timeoutMs = 1_000): Promise<ModSessionState> => {
    const result = await link.request("session.state", undefined, { timeoutMs })
    if (typeof result?.interactive !== "boolean" || !Array.isArray(result.unread)) {
      throw new Error("the Claude Code mod did not report its current state")
    }
    return result
  }
  const recover = async (
    recovery: ComposerRecovery,
    sessionId: string | undefined,
    beforeCommand?: (token: string) => void,
  ): Promise<ComposerRecoveryResult> => {
    const pane = options.pane
    if (pane === undefined) throw new Error("this session has no verified tmux pane")
    const revision = turnRevision
    await pane.verify()
    const token = randomUUID()
    const deadline = Date.now() + COMPOSER_TIMEOUT_MS
    const signal = AbortSignal.timeout(COMPOSER_TIMEOUT_MS)
    const remaining = (): number => Math.max(1, deadline - Date.now())
    const stillCurrent = (): boolean =>
      revision === turnRevision && !signal.aborted && Date.now() < deadline
    let sent = false
    let isTyped = false
    try {
      const prepared = await link.request(
        "composer.prepare",
        { token, deadline, recovery },
        { sessionId, timeoutMs: remaining() },
      )
      if (prepared.deny !== undefined) throw new Error(prepared.deny)
      sent = await pane.key(
        "Enter",
        {
          ready: async () => {
            const result = await link.request(
              "composer.ready",
              { token },
              { timeoutMs: remaining() },
            )
            return result.ready && stillCurrent()
          },
          current: stillCurrent,
          beforeWrite: () => {
            isTyped = true
          },
        },
        signal,
      )
      if (!sent) throw new Error("the composer changed before the guarded Enter")
      const result = await link.request(
        "composer.finish",
        { token, sent },
        { timeoutMs: remaining() + (recovery.kind === "prompt" ? 300 : 0) },
      )
      if (result.kind !== "command") return result
      if (recovery.kind !== "command" || !stillCurrent()) {
        throw new Error("the guarded command admission expired")
      }
      beforeCommand?.(token)
      const output = await link.request(
        "composer.run",
        { token },
        { sessionId, timeoutMs: COMMAND_TIMEOUT_MS },
      )
      return { kind: "command", output }
    } catch (error) {
      const cleanup = link
        .request("composer.finish", { token, sent: false }, { timeoutMs: 300 })
        .catch(() => undefined)
      if (recovery.kind !== "prompt") throw error
      const end = await cleanup
      if (end?.kind === "prompt") return end
      if (end === undefined && isTyped) throw new ComposerSendUnsure(messageFor(error))
      throw error
    }
  }
  const commandRuns: CommandRun[] = []
  const claimedEchoes = new Set<string>()
  const claimedUnreadPrompts = new Set<string>()
  const claimedAppends = new Set<string>()
  let behindEcho: CommandRun | undefined
  const outputMs = options.commandOutputMs ?? COMMAND_OUTPUT_MS
  const echoMs = options.commandEchoMs ?? COMMAND_ECHO_MS
  const showMs = options.showMs ?? SHOW_TIMEOUT_MS

  const runsCommandRow = (row: string): boolean => claimedEchoes.has(row)
  const runsUnreadPrompt = (row: string): boolean => claimedUnreadPrompts.has(row)
  const appendedRow = (row: string): boolean => claimedAppends.has(row)

  const commandRow = (uuid: string, content: readonly ModContentBlock[]): void => {
    if (claudeEchoedCommandLine(content) !== undefined) {
      const claiming = commandRuns.find((waiting) => waiting.claiming)
      behindEcho = claiming
      if (claiming === undefined) return
      claiming.claiming = false
      claiming.echo = uuid
      rememberBounded(claimedEchoes, uuid, CLAIMED_ROWS_MAX)
      claiming.claimed?.()
      return
    }
    const run = behindEcho
    behindEcho = undefined
    const output = claudeCommandOutput(content)
    if (output === undefined || run === undefined) return
    run.output = output
    run.arrived?.()
  }

  const endRun = (run: CommandRun): void => {
    run.claiming = false
    run.cancel?.()
    delete run.cancel
    delete run.claimed
    delete run.arrived
    if (behindEcho === run) behindEcho = undefined
    const at = commandRuns.indexOf(run)
    if (at !== -1) commandRuns.splice(at, 1)
  }

  const commandRowsOf = async (run: CommandRun): Promise<string> => {
    let cancelled = false
    let release: (() => void) | undefined
    run.cancel = () => {
      cancelled = true
      release?.()
    }
    try {
      const echoed = Promise.withResolvers<void>()
      const echoTimer = setTimeout(echoed.resolve, echoMs)
      echoTimer.unref()
      run.claimed = () => {
        clearTimeout(echoTimer)
        echoed.resolve()
      }
      release = run.claimed
      run.claiming = true
      await echoed.promise
      run.claiming = false
      if (cancelled || run.echo === undefined) return ""
      if (run.output === undefined) {
        const waited = Promise.withResolvers<void>()
        const timer = setTimeout(waited.resolve, outputMs)
        timer.unref()
        run.arrived = () => {
          clearTimeout(timer)
          waited.resolve()
        }
        release = run.arrived
        await waited.promise
      }
      return run.output ?? ""
    } finally {
      endRun(run)
    }
  }

  interface RowAttribution {
    readonly messageId?: string
    readonly cardOf?: string
    readonly ended: (error: unknown) => void
    readonly mayWrite: (() => Promise<void>) | undefined
    readonly saveAttempt: (() => Promise<void>) | undefined
    readonly save: (uuid: string) => Promise<void>
    uuid?: string
    attempting?: Promise<void>
    saving?: Promise<void>
  }
  const attributions = new Map<string, RowAttribution>()
  const attributed = (row: RowAttribution): string => {
    const token = randomUUID()
    rememberBoundedEntry(attributions, token, row, ATTRIBUTED_ROWS_MAX)
    return token
  }

  const saveRow = async (row: RowAttribution, uuid: string): Promise<ModRowAttributionAnswer> => {
    if (row.uuid !== undefined && row.uuid !== uuid) return { saved: false }
    if (row.messageId !== undefined)
      await hostRecordsProof("mod-before-next", { uuid, dispatchMessageId: row.messageId })
    row.uuid = uuid
    row.saving ??= row.save(uuid)
    try {
      await row.saving
    } catch (error) {
      delete row.saving
      warn(`could not save which message a person's row carries — ${messageFor(error)}`)
      return { saved: false }
    }
    return { saved: true }
  }

  let endsSeen = 0
  let namedSession: string | undefined
  const claudeSession = (sessionId = options.sessionId?.()): string | undefined =>
    options.followsSessionId === false ? undefined : sessionId
  const isOfOther = ({ sessionId }: OpenMessage, ended = namedSession): boolean =>
    sessionId !== undefined && ended !== undefined && sessionId !== ended
  const open = new Set<OpenMessage>()
  const left = new Set<OpenMessage>()
  const endedRows = new Map<string, RowEnd>()

  const opened = (
    name: string | undefined,
    messageId?: string,
    addressed?: string,
  ): OpenMessage => {
    const sessionId = claudeSession(addressed)
    const message: OpenMessage = {
      end: Promise.withResolvers<MessageEnd>(),
      name,
      ...(messageId === undefined ? {} : { messageId }),
      ...(sessionId === undefined ? {} : { sessionId }),
    }
    open.add(message)
    return message
  }

  const close = (message: OpenMessage, end: MessageEnd): void => {
    if (open.delete(message)) message.end.resolve(end)
  }

  const fail = (message: OpenMessage, error: unknown): void => {
    if (!open.delete(message) && !left.delete(message)) return
    message.end.promise.catch(() => undefined)
    message.end.reject(error)
  }

  const endIfGivenUp = (message: OpenMessage): void => {
    if (message.taker?.isGivenUp !== true) return
    fail(message, new ModRequestGoneError("the mod that took this message is gone"))
  }

  const endRow = (message: OpenMessage, end: RowEnd): void => {
    if (end === "unsure") fail(message, new MessageUnsure())
    else if (end !== "given back") close(message, end)
    else fail(message, new NoteRefused("Claude Code refused the message's row"))
  }

  const waitForRow = (message: OpenMessage, row: string): void => {
    message.row = row
    const end = endedRows.get(row)
    if (end !== undefined) endRow(message, end)
  }

  const observeEnds = (event: ModEvent): void => {
    if (event.kind === "hello" || event.kind === "session-id") namedSession = event.sessionId
    if (event.kind === "session-end") {
      endsSeen += 1
      for (const message of open) {
        const { endsBefore } = message
        if (endsBefore === undefined || endsBefore >= endsSeen) continue
        if (isOfOther(message, event.sessionId)) continue
        open.delete(message)
        left.add(message)
      }
      endedRows.clear()
    }
    const rowEnd = rowEndOf(event)
    if (rowEnd !== undefined && "uuids" in event) {
      for (const uuid of event.uuids) {
        rememberBoundedEntry(endedRows, uuid, rowEnd, ENDED_ROWS_MAX)
        for (const message of open) if (message.row === uuid) endRow(message, rowEnd)
      }
    }
    if (event.kind === "rows-waiting") {
      warn(
        `no further prompt quotes messages that no request has carried yet (rows ${event.uuids.join(", ")}); they come with the next prompt`,
      )
    }
    if (event.kind === "rows-given-back") {
      const { messageIds, tokens } = event
      const isOwn = ({ token }: OpenMessage): boolean =>
        token === undefined || tokens === undefined || tokens.includes(token)
      for (const messageId of messageIds) {
        const sent = [...open].filter((message) => message.messageId === messageId)
        if (rowEnd === undefined || !sent.some(isOwn)) continue
        for (const message of sent) endRow(message, rowEnd)
      }
    }
    if (event.kind === "turn-complete") {
      const { withdrawn = [], letGo = [] } = event.stop ?? {}
      for (const message of open) {
        const { messageId, token } = message
        if (messageId !== undefined && withdrawn.includes(messageId)) close(message, "withdrawn")
        else if (token !== undefined && letGo.includes(token)) close(message, "let go")
      }
    }
    if (event.kind === "append" && event.dispatchMessageId !== undefined && event.isCard !== true) {
      void hostRecordsProof("mod-after-next", {
        uuid: event.uuid,
        dispatchMessageId: event.dispatchMessageId,
      }).catch(() => undefined)
      for (const message of open) {
        if (message.messageId !== event.dispatchMessageId || message.row !== undefined) continue
        waitForRow(message, event.uuid)
      }
    }
  }

  const askBack = async (
    args: ModCallArguments["session.take-back"],
  ): Promise<ModCallResults["session.take-back"]["end"]> => {
    const timeoutMs = TAKE_BACK_TIMEOUT_MS
    return (await link.request("session.take-back", args, { timeoutMs })).end
  }

  const written = async ({
    message,
    content,
    eventId,
    taken = () => undefined,
    takenBy = () => undefined,
    attributionToken,
    serverVerifiedAbsent,
    recordName,
    sessionId = options.sessionId?.(),
  }: WrittenMessage): Promise<WriteAnswer> => {
    const name = eventId ?? recordName
    const messageId = dispatchIdOf(message)
    const addressed = {
      ...(recordName === undefined ? {} : { recordName }),
      ...(sessionId === undefined ? {} : { sessionId }),
    }
    const late = Promise.withResolvers<undefined>()
    let wasAtWork = false
    const isStillAtWork = async (): Promise<boolean> => {
      const isRecorded = recordName !== undefined || attributionToken !== undefined
      if (name === undefined || !isRecorded) return false
      const end = await askBack({
        eventId: name,
        ...(messageId === undefined ? {} : { messageId }),
        ...addressed,
        forRepeat: true,
      }).catch(() => (wasAtWork ? "seen" : "not-known"))
      if (end === "seen") late.resolve(undefined)
      wasAtWork = end === "seen"
      return wasAtWork
    }
    const answered = link.request(
      "session.message",
      {
        content,
        message,
        ...(eventId === undefined ? {} : { eventId }),
        ...(attributionToken === undefined ? {} : { attributionToken }),
        ...(serverVerifiedAbsent === true ? { serverVerifiedAbsent: true as const } : {}),
        ...addressed,
      },
      {
        timeoutMs: showMs,
        taken: (olderEnds) => taken(endsSeen + olderEnds),
        takenBy,
        isStillAtWork,
      },
    )
    const inTime = await Promise.race([answered, late.promise])
    return inTime ?? { as: "prompt", waits: true, late: answered }
  }

  const followLate = (message: OpenMessage, late: WriteAnswer["late"]): void => {
    void late?.then(
      (answer) => {
        if (answer.deny !== undefined) {
          if (answer.withdrawn === true) close(message, "withdrawn")
          else fail(message, new NoteRefused(answer.deny))
        } else if (answer.as === "prompt" && answer.mayBeSeen === true) endRow(message, "unsure")
        else if (answer.waits !== true) close(message, "taken")
        else if (answer.as === "row" && message.row === undefined) waitForRow(message, answer.uuid)
      },
      (error: unknown) =>
        fail(message, error instanceof ModRequestUnansweredError ? error : new MessageUnsure()),
    )
  }

  return {
    connected: () => link.connected(),
    stopState,
    async armStop(args, timeoutMs) {
      const result = await link.request("session.withdraw", args, { timeoutMs })
      return result.armed
    },
    async cancelStop(token, timeoutMs) {
      try {
        const { stop } = await link.request("session.withdraw-cancel", { token }, { timeoutMs })
        return stop?.token === token ? stop : undefined
      } catch (error) {
        warn(
          `a Stop's cancel of token ${token} got no answer from the mod, which may have withdrawn its messages — ${messageFor(error)}`,
        )
        return undefined
      }
    },
    watchStopEvents(report) {
      stopListeners.add(report)
      if (lastStopEvent !== undefined) report(lastStopEvent)
      return () => {
        stopListeners.delete(report)
      }
    },
    refreshStopState() {
      const refresh = ++stateRefresh
      const read = (timeoutMs: number): void => {
        const revision = turnRevision
        const began = Date.now()
        const again = (): void => {
          const wait = setTimeout(
            () => {
              if (refresh !== stateRefresh || !link.connected()) return
              read(Math.min(timeoutMs * 2, STATE_READ_MAX_MS))
            },
            Math.max(0, began + timeoutMs - Date.now()),
          )
          wait.unref()
        }
        void stopState(timeoutMs).then((state) => {
          if (refresh !== stateRefresh) return
          if (revision === turnRevision) reportStopEvent({ kind: "state", state })
          else again()
        }, again)
      }
      read(STATE_READ_MS)
    },
    waitingEnd: (messageId) =>
      [...open].find((message) => message.messageId === messageId)?.end.promise,
    async takeBack({ eventId, messageId, sessionId = options.sessionId?.(), text }) {
      const [recordName] = readCardMarks(text) ?? []
      const name = eventId ?? recordName
      if (name === undefined) return "not-known"
      const end = await askBack({
        eventId: name,
        ...(messageId === undefined ? {} : { messageId }),
        ...(recordName === undefined ? {} : { recordName }),
        ...(sessionId === undefined ? {} : { sessionId }),
      })
      if (end === "withdrawn") {
        for (const message of open) if (message.name === name) close(message, "withdrawn")
      }
      return end
    },
    observe(event) {
      observeEnds(event)
      if (event.kind === "hello" || event.kind === "turn-start" || event.kind === "turn-complete") {
        turnRevision += 1
        reportStopEvent(event)
      }
      if (event.kind === "command-complete") {
        const run = commandRuns.find((waiting) => waiting.token === event.token)
        if (run !== undefined) run.rows ??= commandRowsOf(run)
      }
      if (event.kind !== "append") return
      if (event.door === "command") commandRow(event.uuid, event.message.content)
      if (event.wrote === "message") rememberBounded(claimedAppends, event.uuid, CLAIMED_ROWS_MAX)
      if (event.wrote === "pointer") {
        rememberBounded(claimedUnreadPrompts, event.uuid, CLAIMED_ROWS_MAX)
      }
    },
    async show(input) {
      const { text, content, eventId, dispatchMessageId, mayWrite } = input
      const [recordName] = readCardMarks(text) ?? []
      let card: OpenMessage | undefined
      let endsBefore = 0
      let taker: ModHolder | undefined
      const token =
        mayWrite &&
        attributed({
          ended: (error) => {
            if (card !== undefined) fail(card, error)
          },
          ...(dispatchMessageId === undefined ? {} : { cardOf: dispatchMessageId }),
          mayWrite,
          saveAttempt: async () => undefined,
          save: async () => undefined,
        })
      const answer = await written({
        message: {
          kind: "card",
          text,
          ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
        },
        content,
        eventId,
        taken: (ends) => {
          endsBefore = ends
        },
        takenBy: (holder) => {
          taker = holder
        },
        attributionToken: token,
        serverVerifiedAbsent: input.serverVerifiedAbsent,
        recordName,
        sessionId: input.sessionId,
      })
      if (answer.deny !== undefined) throw new Error(`the session refused the card: ${answer.deny}`)
      if (answer.as === "prompt" && answer.mayBeSeen === true) throw new MessageUnsure()
      const as =
        answer.as === "row" ? { as: "row" as const, uuid: answer.uuid } : { as: "prompt" as const }
      if (answer.waits !== true) return as
      card = opened(eventId ?? recordName, undefined, input.sessionId)
      card.endsBefore = endsBefore
      if (taker !== undefined) card.taker = taker
      if (answer.as === "row") waitForRow(card, answer.uuid)
      followLate(card, answer.late)
      endIfGivenUp(card)
      return { ...as, end: card.end.promise }
    },
    async showStatus(text, eventId) {
      const answer = await written({
        eventId,
        message: { kind: "status", text },
        content: [{ type: "text", text }],
      })
      if (answer.deny !== undefined) {
        throw new Error(`the session refused the status line: ${answer.deny}`)
      }
    },
    async showLine(text, mayWrite, sessionId) {
      const [recordName] = readCardMarks(text) ?? []
      let line: OpenMessage | undefined
      let endsBefore = 0
      let taker: ModHolder | undefined
      const token =
        mayWrite &&
        attributed({
          ended: (error) => {
            if (line !== undefined) fail(line, error)
          },
          mayWrite,
          saveAttempt: async () => undefined,
          save: async () => undefined,
        })
      const answer = await written({
        message: { kind: "status", text },
        content: [{ type: "text", text }],
        taken: (ends) => {
          endsBefore = ends
        },
        takenBy: (holder) => {
          taker = holder
        },
        attributionToken: token,
        recordName,
        sessionId,
      })
      if (answer.deny !== undefined) throw new Error(`the session refused a line: ${answer.deny}`)
      if (answer.waits !== true) return {}
      line = opened(recordName, undefined, sessionId)
      line.endsBefore = endsBefore
      if (taker !== undefined) line.taker = taker
      if (answer.as === "row") waitForRow(line, answer.uuid)
      followLate(line, answer.late)
      endIfGivenUp(line)
      return { end: line.end.promise }
    },
    async attributeRow(arrived) {
      const row = attributions.get(arrived.token)
      if (row === undefined) {
        await hostRecordsProof(
          arrived.phase === "before-write" ? "unknown-write" : "unknown-line",
          arrived.phase === "after-write" ? { uuid: arrived.uuid } : {},
        )
        return { saved: false }
      }
      if (arrived.phase === "before-write")
        await hostRecordsProof("before-write", { dispatchMessageId: row.messageId ?? row.cardOf })
      if (arrived.phase === "after-write") return await saveRow(row, arrived.uuid)
      try {
        await row.mayWrite?.()
        if (arrived.phase === "before-write") {
          if (row.saveAttempt === undefined) return { saved: false }
          if (row.uuid !== undefined) {
            delete row.uuid
            delete row.attempting
            delete row.saving
          }
          row.attempting ??= row.saveAttempt()
          await row.attempting
          return { saved: true }
        }
        const answer = await saveRow(row, arrived.uuid)
        await row.mayWrite?.()
        return answer
      } catch (error) {
        row.ended(error)
        warn(`a message is not written — ${messageFor(error)}`)
        const stopped = error instanceof MessageStopped ? { stopped: true as const } : {}
        return { saved: false, ended: true, ...stopped }
      }
    },
    async recordedRow(eventId) {
      return (await link.request("session.recorded", { eventId })).uuid
    },
    async deliver(input) {
      const { text, messageId, attempt, content, eventId, attribute, failed, recordRecovered } =
        input
      const message = opened(eventId, messageId, input.sessionId)
      const token =
        attribute &&
        attributed({
          messageId,
          ended: (error) => fail(message, error),
          mayWrite: input.mayWrite,
          saveAttempt: input.saveAttempt,
          save: attribute,
        })
      if (token !== undefined) message.token = token
      let answer: WriteAnswer
      try {
        answer = await written({
          message: {
            kind: "person",
            messageId,
            ...(attempt === undefined ? {} : { attempt }),
            text,
          },
          content,
          eventId,
          taken: (endsBefore) => {
            message.endsBefore = endsBefore
          },
          takenBy: (holder) => {
            message.taker = holder
            input.takenBy?.(holder)
          },
          attributionToken: token,
          serverVerifiedAbsent: input.serverVerifiedAbsent,
          sessionId: input.sessionId,
        })
      } catch (error) {
        fail(message, error)
        warn(`a message from Dispatch did not enter this session — ${messageFor(error)}`)
        throw error
      }
      if (answer.deny !== undefined) {
        if (answer.withdrawn === true) {
          const withdrawn = new MessageWithdrawn(answer.deny)
          fail(message, withdrawn)
          throw withdrawn
        }
        let reason = answer.deny
        if (
          answer.as === "prompt" &&
          reason === HOST_STOPPED &&
          recordRecovered !== undefined &&
          !text.startsWith("/")
        ) {
          try {
            const recovery: ComposerRecovery = {
              kind: "prompt",
              marker: `${RECOVERY_MARKER_PREFIX}${randomUUID()}`,
              text,
              messageId,
              ...(attempt === undefined ? {} : { attempt }),
              ...(eventId === undefined ? {} : { eventId }),
              ...(token === undefined ? {} : { attributionToken: token }),
            }
            const result = await recover(recovery, message.sessionId)
            if (result.kind === "prompt") {
              if (result.waits !== true) close(message, "taken")
              else if (message.row === undefined) waitForRow(message, result.uuid)
              await recordRecovered(result.uuid).catch((error: unknown) => {
                throw new ComposerSendUnsure(messageFor(error))
              })
              return result.waits === true ? { end: message.end.promise } : {}
            }
            reason = result.kind === "refused" ? result.reason : "the guarded prompt wrote no row"
          } catch (error) {
            if (error instanceof ComposerSendUnsure) {
              fail(message, error)
              throw error
            }
            reason = messageFor(error)
          }
          const refused = new ComposerSendRefused(reason)
          fail(message, refused)
          throw refused
        }
        const refusal = `the session dropped the prompt: ${reason}`
        const dropped =
          answer.as === "prompt" ? new PromptDropped(refusal) : new NoteRefused(refusal)
        fail(message, dropped)
        if (answer.as !== "prompt" || failed === undefined) throw dropped
        warn(`a message from Dispatch did not enter this session — ${messageFor(dropped)}`)
        failed(dropped)
        return {}
      }
      if (answer.as === "prompt" && answer.mayBeSeen === true) {
        const unsure = new MessageUnsure()
        fail(message, unsure)
        throw unsure
      }
      const row = answer.as === "row" ? { row: answer.uuid } : {}
      if (answer.waits !== true) {
        close(message, "taken")
        return row
      }
      if (answer.as === "row" && message.row === undefined) waitForRow(message, answer.uuid)
      followLate(message, answer.late)
      const step = answer.late === undefined ? {} : { isStepOpen: true as const }
      return { ...row, ...step, end: message.end.promise }
    },
    modGivenUp() {
      for (const message of [...open, ...left]) endIfGivenUp(message)
    },
    appendedRow,
    runsCommandRow,
    runsUnreadPrompt,
    async runCommand(command, args, dispatchLine) {
      const run: CommandRun = { claiming: false, token: randomUUID() }
      const sessionId = claudeSession()
      commandRuns.push(run)
      try {
        let result = await link.request(
          "command.run",
          { command, ...(args === "" ? {} : { args }), token: run.token },
          { sessionId, timeoutMs: COMMAND_TIMEOUT_MS },
        )
        if (result.stopped === true) {
          if (dispatchLine === undefined || options.pane === undefined)
            throw new Error(HOST_STOPPED)
          const recovered = await recover(
            { kind: "command", text: dispatchLine, command, args },
            sessionId,
            (token) => {
              run.token = token
            },
          )
          if (recovered.kind === "refused") throw new Error(recovered.reason)
          if (recovered.kind !== "command") {
            throw new Error("Claude Code did not run the guarded command")
          }
          result = recovered.output
        }
        run.rows ??= commandRowsOf(run)
        return resultOutput(result) ?? (await run.rows)
      } catch (error) {
        endRun(run)
        throw error
      }
    },
    async fork(prompt) {
      const result = await link
        .request(
          "model.fork",
          { prompt },
          { sessionId: claudeSession(), timeoutMs: FORK_TIMEOUT_MS },
        )
        .catch((error: unknown) => {
          const isLate = error instanceof ModRequestLateError
          if (!isLate && !(error instanceof ModRequestGoneError)) throw error
          warn(`a side question got no answer — ${messageFor(error)}`)
          const reason = isLate ? SIDE_QUESTION_UNANSWERED : SIDE_QUESTION_CUT_OFF
          throw new Error(reason, { cause: error })
        })
      if (!result.isAnswered) {
        const isTooEarly = result.reason === "nothing-to-fork"
        throw new Error(isTooEarly ? SIDE_QUESTION_TOO_EARLY : result.reason)
      }
      return result.text
    },
    async setModel(model) {
      return await link.request(
        "config.set",
        { key: MODEL_CONFIG_KEY, value: model },
        { sessionId: claudeSession() },
      )
    },
    async listConfig(timeoutMs) {
      return await link.request("config.list", undefined, { timeoutMs })
    },
    async setEffort(effort) {
      const result = await link.request("set-effort", { effort }, { sessionId: claudeSession() })
      return result.effort
    },
  }
}

