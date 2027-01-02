import type {
  CommandInfo,
  CommandRunArgs,
  CommandRunInput,
  CommandRunResult,
  ConfigRow,
  ConfigSetArgs,
  ConfigSetResult,
  HttpInit,
  HttpResponse,
  ModelForkRequest,
  ModelForkResult,
  On,
  PromptBox,
  PromptFilled,
  PromptSubmitInput,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendDoor,
  SessionAppendHook,
  SessionAppendInput,
  SessionAppendResult,
  SessionVersion,
  TurnStepChunk,
  TurnStepInput,
  TurnStepResult,
} from "claude-code"
import {
  type ComposerAdmissionResult,
  type ComposerRecovery,
  HOST_STOPPED,
  isRecoveryMarker,
  MOD_ANSWER_MS,
  MOD_APPEND_DOORS,
  MOD_EVENT_QUEUE_MAX,
  MOD_HEALTH_MARKER,
  MOD_INSTANCE_HEADER,
  MOD_MIN_CLAUDE_VERSION,
  MOD_NUMBER_HEADER,
  MOD_PLUGIN_NAME,
  MOD_POLL_ANSWER_MS,
  MOD_POST_CHARS_MAX,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_STATUS_TAKEN,
  MOD_STATUS_UNNAMED,
  MOD_URL_BASE,
  type ModAppendDoor,
  type ModAppendMessage,
  type ModAppendOrigin,
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
  type ModEventsBody,
  type ModRequest,
  type ModRequestsBody,
  type ModResult,
  type ModResultsBody,
  type ModResultValue,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModSessionEndReason,
  type ModStepPart,
  type ModStopReason,
  type ModTurnReason,
  modSocketPath,
  modVersionAtLeast,
  RECOVERY_MARKER_PREFIX,
} from "./mod-protocol"
import { createMessageWriter, type RowClaim, type RowStamp, type WriterHost } from "./mod-writer"
import { cutText, tailStart } from "./text-cut"

function isWatchedDoor(door: SessionAppendDoor): door is ModAppendDoor {
  const watched: readonly string[] = MOD_APPEND_DOORS
  return watched.includes(door)
}

const CONNECT_DELAYS_MS = [250, 500, 1_000, 2_000, 3_000, 4_000, 5_000, 5_000, 5_000, 5_000]

const AWAY_PROBE_MS = 5_000

const STEP_SNAPSHOT_MS = 100

const UNSENT_STEP_MS = 250

const POLL_FLOOR_MS = 250
const FOREIGN_ROW =
  "A message for the session before this one was taken back. That session gets it when it is resumed."
const READ_ROW = "A message from Envoy stood here. You already have it."
const STOPPED_ROW = "A person took back the message that stood here."
const UNSAVED_ROW =
  "A message from Dispatch stood here. The session writes it again unless a person has taken it back."
const UNTAKEN_ROW = "A message from Dispatch stood here. The session could not take it."

const SESSION_ID_WAIT_MS = 30
const SESSION_ID_FOLLOW_MS = 5_000
const SESSION_ID_LATE_WAIT_MS = 1_000

const LONG_TEXT_HEAD_CHARS = 65_536

const LONG_TEXT_TAIL_CHARS = 1_024

const EVENTS_BODY_CHARS = JSON.stringify({ events: [] } satisfies ModEventsBody).length

function withoutBytes(block: ModContentBlock): ModContentBlock {
  const { content, source } = block
  if (Array.isArray(content)) return { ...block, content: content.map(withoutBytes) }
  if (typeof source !== "object" || source === null || !("data" in source)) return block
  const { data } = source
  if (typeof data !== "string") return block
  const encoded = data.replace(/\s+/g, "")
  const padding = encoded.endsWith("==") ? 2 : encoded.endsWith("=") ? 1 : 0
  const bytes = Math.floor((encoded.length * 3) / 4) - padding
  return { ...block, source: { ...source, data: undefined, bytes } }
}

const leftOut = (chars: number): string => `[${chars} characters left out]`

function shortened(_key: string, value: unknown): unknown {
  if (typeof value !== "string") return value
  const cut = value.length - LONG_TEXT_HEAD_CHARS - LONG_TEXT_TAIL_CHARS
  if (cut <= 0) return value
  const head = cutText(value, LONG_TEXT_HEAD_CHARS)
  const tailFrom = tailStart(value, value.length - LONG_TEXT_TAIL_CHARS)
  const tail = value.slice(tailFrom)
  return `${head}\n${leftOut(value.length - head.length - tail.length)}\n${tail}`
}

function smallerForms(event: ModEvent, chars: number): readonly ModEvent[] {
  const note = { type: "text", text: leftOut(chars) } as const
  if (event.kind === "step") return [event, { ...event, parts: [note] }]
  if (event.kind !== "append") return [event]
  const holding = (content: readonly ModContentBlock[]): ModEvent => ({
    ...event,
    message: { ...event.message, content },
  })
  const light = holding(event.message.content.map(withoutBytes))
  return [light, holding([note])]
}

function postedEvent(event: ModEvent): string {
  const fits = (text: string) => EVENTS_BODY_CHARS + text.length <= MOD_POST_CHARS_MAX
  let text = JSON.stringify(event)
  if (fits(text)) return text
  for (const form of smallerForms(event, text.length)) {
    text = JSON.stringify(form)
    if (fits(text)) return text
    text = JSON.stringify(form, shortened)
    if (fits(text)) return text
  }
  return text
}

interface ModHost extends WriterHost {
  readonly fetch: (url: string, init: HttpInit) => Promise<HttpResponse>
  readonly sleep: (ms: number, signal?: AbortSignal) => Promise<void>
  readonly sessionId: () => Promise<string>
  readonly version: () => Promise<SessionVersion>
  readonly model: () => Promise<string>
  readonly runtimeDirectory: () => Promise<string | undefined>
  readonly configDirectory: () => Promise<string | undefined>
  readonly homeDirectory: () => Promise<string | undefined>
  readonly readPrompt: () => Promise<PromptBox>
  readonly fillPrompt: (box: PromptBox) => Promise<PromptFilled>
  readonly runCommand: (args: CommandRunArgs) => Promise<CommandRunResult>
  readonly listCommands: () => Promise<CommandInfo[]>
  readonly fork: (request: ModelForkRequest) => Promise<ModelForkResult>
  readonly setConfig: (args: ConfigSetArgs) => Promise<ConfigSetResult>
  readonly listConfig: () => Promise<ConfigRow[]>
}

interface SessionLink {
  readonly begin: (host: ModHost, interactive: boolean) => Promise<void>
  readonly send: (event: ModEvent) => void
  readonly turnStarted: (turnId: string) => void
  readonly turnEnded: (turnId: string, reason: ModTurnReason) => Promise<void>
  readonly composerPrompt: (
    input: PromptSubmitInput,
    next: (input: PromptSubmitInput) => Promise<PromptSubmitResult>,
  ) => Promise<PromptSubmitResult>
  readonly composerCommand: (
    input: CommandRunInput,
    next: (input: CommandRunInput) => Promise<CommandRunResult>,
  ) => Promise<CommandRunResult>
  readonly promptEnters: () => Promise<void>
  readonly stepBegins: () => {
    readonly requested: () => void
    readonly answered: () => void
    readonly ended: () => void
  }
  readonly appended: (
    row: SessionAppendInput,
    door: ModAppendDoor,
    next: (row: SessionAppendInput) => Promise<SessionAppendResult>,
  ) => Promise<SessionAppendResult>
  readonly followSessionId: () => Promise<void>
  readonly sessionEnded: (reason: ModSessionEndReason, sessionId: string) => void
  readonly endsForeignTurn: () => boolean
  readonly effortNow: () => ModEffort | null
}

function errorText(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error)
  return cutText(message, 500)
}

function readPoll(text: string): ModRequestsBody {
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    return { requests: [] }
  }
  if (typeof body !== "object" || body === null || !("requests" in body)) return { requests: [] }
  const listed: readonly unknown[] = Array.isArray(body.requests) ? body.requests : []
  const requests = listed.filter((request): request is ModRequest => {
    if (typeof request !== "object" || request === null) return false
    if (!("id" in request) || !("call" in request)) return false
    return typeof request.id === "string" && typeof request.call === "string"
  })
  const { socketPath } = "socketPath" in body ? body : { socketPath: undefined }
  return { requests, ...(typeof socketPath === "string" ? { socketPath } : {}) }
}

function readAttributionAnswer(text: string): ModRowAttributionAnswer {
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    return { saved: false }
  }
  if (typeof body !== "object" || body === null) return { saved: false }
  return {
    saved: "saved" in body && body.saved === true,
    ...("ended" in body && body.ended === true ? { ended: true } : {}),
    ...("stopped" in body && body.stopped === true ? { stopped: true } : {}),
  }
}

interface TypedPrompt {
  text: string
}

type SendEnd = ComposerAdmissionResult | { readonly kind: "not-known" }

interface ArmedComposer {
  readonly token: string
  readonly deadline: number
  readonly recovery: ComposerRecovery
  readonly box: PromptBox
  readonly draft: PromptBox
  readonly result: PromiseWithResolvers<SendEnd>
  fill?: Promise<PromptFilled>
  ready: boolean
  claimed: boolean
  matching: boolean
  uuid?: string
  isEntering?: boolean
  isRefused?: boolean
  finishing?: Promise<ComposerAdmissionResult>
}

interface AppendedRow {
  readonly uuid: string
  readonly door: ModAppendDoor
  readonly origin: ModAppendOrigin
  readonly message: ModAppendMessage
}

interface AppendClaim extends RowClaim {
  readonly armed?: ArmedComposer
  readonly token?: string | undefined
}

const NOT_REPORTED = {
  kind: "refused",
  reason: "Claude Code did not report the guarded composer submission",
} as const

const isOver = ({ deadline, isRefused }: ArmedComposer): boolean =>
  isRefused === true || Date.now() >= deadline

function refuseSend(armed: ArmedComposer, reason: string = NOT_REPORTED.reason): void {
  if (armed.isEntering === true) return
  armed.isRefused = true
  armed.result.resolve({ kind: "refused", reason })
}

function leaveRow(armed: ArmedComposer): void {
  delete armed.uuid
  armed.isEntering = false
  if (isOver(armed)) refuseSend(armed)
}

const sameBox = (a: PromptBox, b: PromptBox): boolean => a.text === b.text && a.cursor === b.cursor

function holdsText({ content }: ModAppendMessage, text: string): boolean {
  return content.some((block) => typeof block["text"] === "string" && block["text"].includes(text))
}

function isText({ content }: ModAppendMessage, text: string): boolean {
  return content.some((block) => typeof block["text"] === "string" && block["text"].trim() === text)
}

function stoppedCommand(error: unknown): boolean {
  const message = errorText(error)
  const hostError = `${MOD_PLUGIN_NAME}: $.command.run: ${HOST_STOPPED}`
  return message === hostError || message === `HooksError: ${hostError}`
}

function isOwn(origin: ModAppendOrigin): boolean {
  return origin.kind === "plugin" && origin.name === MOD_PLUGIN_NAME
}

function isOwnPrompt(door: string, origin: ModAppendOrigin): boolean {
  return (door === "prompt" || door === "delivery") && isOwn(origin)
}

interface ModServer {
  path: string
}

interface ServerAnswer {
  readonly text?: string
  readonly isRefused?: true
  readonly late?: Promise<ServerAnswer>
}

function createLink(): SessionLink {
  const instance = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
  let host: ModHost | undefined
  let environment: Readonly<Record<string, string | undefined>> = {}
  let ownSocket: string | undefined
  const sockets = new Set<string>()
  let socketPath: string | undefined
  let server: ModServer | undefined
  const running = new Set<Promise<unknown>>()
  let connected = false
  let isAway = false
  const sessionOver = new AbortController()
  let finished = false
  let started = false
  let isInteractive = false
  let composer: ArmedComposer | undefined
  let admittedCommand: ArmedComposer | undefined
  let sending: ArmedComposer | undefined
  const typed = new Set<TypedPrompt>()
  let submitting: string | undefined
  let currentSessionId: string | undefined
  let lastEnded:
    | {
        readonly sessionId: string
        readonly waited: PromiseWithResolvers<void>
        readonly followed: PromiseWithResolvers<void>
      }
    | undefined
  const endedSessions = new Set<string>()
  let claudeVersion: string | undefined
  let startsForeignTurn = false
  let effort: ModEffort | null = null
  const queued: ModEvent[] = []
  let batches = 0
  let answeredPolls = 0
  let posting: Promise<unknown> = Promise.resolve()
  let oldestSessionId = ""
  let nextEvent = Promise.withResolvers<void>()
  let connecting: Promise<boolean> | undefined

  const enterSession = (sessionId: string): void => {
    if (ownSocket !== undefined) sockets.add(ownSocket)
    currentSessionId = sessionId
    ownSocket = modSocketPath(sessionId, environment)
    if (ownSocket === undefined) return
    sockets.delete(ownSocket)
    sockets.add(ownSocket)
  }

  const announce = (): void => {
    nextEvent.resolve()
    nextEvent = Promise.withResolvers<void>()
  }

  const leaveQueue = (count: number): void => {
    for (const event of queued.splice(0, count)) {
      if (event.kind === "session-id") oldestSessionId = event.sessionId
    }
  }

  const sleep = async (ms: number, signal?: AbortSignal): Promise<boolean> => {
    let left = ms
    let at = Date.now()
    while (host !== undefined) {
      try {
        await host.sleep(left, signal)
      } catch {}
      if (signal?.aborted === true) return false
      const now = Date.now()
      const passed = Math.max(0, now - at)
      left -= passed
      at = now
      if (left <= 0) return true
      if (passed === 0 && !(await probe())) return false
    }
    return false
  }

  const passes = async (engine: ModHost, ms: number, signal: AbortSignal): Promise<boolean> => {
    const dueAt = Date.now() + ms
    while (true) {
      const at = Date.now()
      try {
        await engine.sleep(dueAt - at, signal)
      } catch {}
      if (signal.aborted) return false
      const now = Date.now()
      if (now >= dueAt) return true
      if (now === at) return false
    }
  }

  const ask = async (
    engine: ModHost,
    route: string,
    body: string | undefined,
    path: string,
    number?: number,
  ): Promise<ServerAnswer> => {
    try {
      const response = await engine.fetch(
        `${MOD_URL_BASE}${route}`,
        body === undefined
          ? { socketPath: path }
          : {
              method: "POST",
              headers: {
                "content-type": "application/json",
                [MOD_INSTANCE_HEADER]: instance,
                ...(number === undefined ? {} : { [MOD_NUMBER_HEADER]: String(number) }),
              },
              body,
              socketPath: path,
            },
      )
      const isTaken = response.status === MOD_STATUS_TAKEN
      if (isTaken || response.status === MOD_STATUS_UNNAMED) {
        if (isTaken) {
          sockets.delete(path)
          if (path !== ownSocket) sockets.add(path)
        }
        connected = false
        return { isRefused: true }
      }
      return response.ok ? { text: response.text } : {}
    } catch {
      return {}
    }
  }

  const exchange = async (
    route: string,
    body: string | undefined,
    path: string | undefined,
    number?: number,
  ): Promise<ServerAnswer> => {
    if (host === undefined || path === undefined) return {}
    const answered = ask(host, route, body, path, number)
    const over = new AbortController()
    const ms = route === MOD_ROUTE_REQUESTS ? MOD_POLL_ANSWER_MS : MOD_ANSWER_MS
    const limited = passes(host, ms, over.signal).then((isLate) =>
      isLate ? { late: answered } : answered,
    )
    const reply = await Promise.race([answered, limited])
    over.abort()
    return reply
  }

  const post = (
    route: string,
    body: string | undefined,
    path = socketPath,
    number?: number,
  ): Promise<ServerAnswer> => {
    const sent = exchange(route, body, path, number)
    running.add(sent)
    return sent.finally(() => running.delete(sent))
  }

  const fetch = async (
    route: string,
    body: string | undefined,
    path?: string,
  ): Promise<string | undefined> => (await post(route, body, path)).text

  const probe = async (path?: string): Promise<{ readonly sessionId: unknown } | undefined> => {
    const text = await fetch(MOD_ROUTE_HEALTH, undefined, path)
    if (text === undefined) return undefined
    let body: unknown
    try {
      body = JSON.parse(text)
    } catch {
      return undefined
    }
    if (typeof body !== "object" || body === null || !("link" in body)) return undefined
    if (body.link !== MOD_HEALTH_MARKER) return undefined
    return { sessionId: "sessionId" in body ? body.sessionId : undefined }
  }

  const findServer = async (): Promise<string | undefined> => {
    let found: string | undefined
    for (const path of sockets) {
      const server = await probe(path)
      if (server === undefined) continue
      if (server.sessionId === currentSessionId) return path
      if (path === ownSocket) found = path
    }
    return found
  }

  const tellsSession = async (path: string): Promise<boolean> => {
    const sessionId = oldestSessionId
    const body = { events: [{ kind: "session-id", sessionId }] } satisfies ModEventsBody
    if ((await fetch(MOD_ROUTE_EVENTS, JSON.stringify(body), path)) === undefined) return false
    return sessionId === oldestSessionId || (await tellsSession(path))
  }

  const sendBatch = async (): Promise<number> => {
    const texts: string[] = []
    let chars = EVENTS_BODY_CHARS
    for (const event of queued) {
      const text = postedEvent(event)
      chars += text.length + (texts.length === 0 ? 0 : 1)
      if (texts.length > 0 && chars > MOD_POST_CHARS_MAX) break
      texts.push(text)
    }
    const before = oldestSessionId
    const batch = queued.slice(0, texts.length)
    leaveQueue(texts.length)
    const body = `{"events":[${texts.join(",")}]}`
    batches += 1
    let reply: ServerAnswer
    do {
      reply = await post(MOD_ROUTE_EVENTS, body, socketPath, batches)
    } while (reply.late !== undefined && !finished)
    if (reply.text === undefined) connected = false
    if (reply.isRefused === true) {
      queued.unshift(...batch)
      oldestSessionId = before
    }
    return texts.length
  }

  const postBatch = (): Promise<number> => {
    const sent = posting.then(sendBatch)
    posting = sent.catch(() => undefined)
    return sent
  }

  const connect = (): Promise<boolean> => {
    if (connecting !== undefined) return connecting
    const { signal } = sessionOver
    const isSearching = (): boolean => !finished && !signal.aborted
    const isLooking = (): boolean => isSearching() && sockets.size > 0
    let seen: string | undefined
    const look = async (): Promise<boolean> => {
      const sessionId = currentSessionId
      const path = await findServer()
      const isReady = isSearching() && (!isAway || path === seen)
      seen = path
      if (path === undefined || !isReady || sessionId !== currentSessionId) return false
      const isTold = await tellsSession(path)
      if (!sockets.has(path)) seen = undefined
      if (!isTold || sessionId !== currentSessionId) return false
      socketPath = path
      server = { path }
      connected = true
      let kept = queued.length
      while (connected && kept > 0) kept -= await postBatch()
      return connected
    }
    const attempt = async (): Promise<boolean> => {
      for (const delay of CONNECT_DELAYS_MS) {
        if (!isLooking()) break
        connected = await look()
        if (connected) return true
        if (isLooking()) await sleep(delay, signal)
      }
      connected = isLooking() && (await look())
      if (connected || !isSearching() || !isInteractive) return connected
      isAway = true
      let isCutOff = false
      while (!connected && isSearching()) {
        if (ownSocket !== undefined) sockets.add(ownSocket)
        const hasWaited = await sleep(AWAY_PROBE_MS, signal)
        if (isCutOff && !hasWaited && isSearching()) await nextEvent.promise
        isCutOff = !hasWaited
        connected = isSearching() && (await look())
      }
      isAway = false
      return connected
    }
    connecting = attempt().then((ready) => {
      connecting = undefined
      if (!ready) {
        finished = true
        queued.length = 0
        announce()
      }
      return ready
    })
    return connecting
  }

  const isLinked = (): boolean => connected && connecting === undefined

  const flush = async (): Promise<void> => {
    while (!finished) {
      if (!isLinked() && !(await connect())) return
      if (finished) return
      if (queued.length === 0) {
        await nextEvent.promise
        continue
      }
      await postBatch()
    }
  }

  const attribute = async (row: ModRowAttribution): Promise<ModRowAttributionAnswer> => {
    while (!finished && (connected || !isAway)) {
      const { text }: ServerAnswer = connected
        ? await exchange(MOD_ROUTE_ROW_ATTRIBUTION, JSON.stringify(row), socketPath)
        : {}
      if (text !== undefined) return readAttributionAnswer(text)
      await sleep(POLL_FLOOR_MS)
    }
    return { saved: false }
  }

  const send = (event: ModEvent): void => {
    if (finished) return
    const last = queued.at(-1)
    const isNewerSnapshot =
      !connected &&
      event.kind === "step" &&
      last?.kind === "step" &&
      last.turnId === event.turnId &&
      last.index === event.index
    if (isNewerSnapshot) queued.pop()
    queued.push(event)
    if (queued.length > MOD_EVENT_QUEUE_MAX) leaveQueue(queued.length - MOD_EVENT_QUEUE_MAX)
    announce()
  }

  const writer = createMessageWriter({
    claudeVersion: () => claudeVersion,
    engine: () => host,
    send,
    sleep: async (ms) => {
      await sleep(ms)
    },
    sessionId: () => currentSessionId,
    attribute,
    isSessionOver: async (sessionId) => {
      if (lastEnded === undefined || !endedSessions.has(sessionId)) return false
      const { followed, sessionId: left, waited } = lastEnded
      await (sessionId === left ? waited : followed).promise
      return sessionId !== currentSessionId
    },
  })

  const finishComposer = (
    engine: ModHost,
    armed: ArmedComposer,
    sent: boolean,
  ): Promise<ComposerAdmissionResult> => {
    if (!sent) {
      armed.ready = false
      if (admittedCommand === armed) admittedCommand = undefined
      refuseSend(armed)
    }
    const finish = async (): Promise<ComposerAdmissionResult> => {
      if (sent) {
        const late = sleep(Math.max(0, armed.deadline - Date.now())).then(() => refuseSend(armed))
        await Promise.race([armed.result.promise, late])
      }
      const isLeft = !sent && armed.recovery.kind === "command"
      const result = isLeft ? NOT_REPORTED : await armed.result.promise
      try {
        await armed.fill?.catch(() => undefined)
        const current = await engine.readPrompt()
        if (
          sameBox(current, armed.box) ||
          (armed.matching && sameBox(current, { text: "", cursor: 0 }))
        ) {
          const restored = await engine.fillPrompt(armed.draft)
          if (
            (!restored.isFilled || !sameBox(restored, armed.draft)) &&
            (result.kind === "refused" || result.kind === "command")
          ) {
            return { kind: "refused", reason: "Claude Code did not restore the previous draft" }
          }
        } else if (result.kind === "command" && !sameBox(current, armed.draft)) {
          return { kind: "refused", reason: "the composer changed before draft restoration" }
        }
      } catch (error) {
        if (result.kind !== "prompt") throw error
      } finally {
        if (composer === armed) composer = undefined
      }
      if (result.kind === "not-known") {
        throw new Error("a typed prompt can have the words of the guarded Dispatch Send")
      }
      if (result.kind === "command") {
        const recovery = armed.recovery
        if (
          recovery.kind !== "command" ||
          !armed.ready ||
          !armed.matching ||
          !writer.idle() ||
          Date.now() >= armed.deadline
        ) {
          return { kind: "refused", reason: "Claude Code is not idle at its composer" }
        }
        admittedCommand = armed
        return { kind: "command" }
      }
      return result
    }
    armed.finishing ??= finish()
    return armed.finishing
  }

  const prepareComposer = async (
    engine: ModHost,
    args: Extract<ModRequest, { call: "composer.prepare" }>["args"],
  ): Promise<{ readonly deny?: string }> => {
    const { recovery, deadline, token } = args
    const note = writer.notePending()
    if (note !== undefined) await note
    const pointer = writer.pointerPending()
    if (pointer !== undefined) await pointer
    if (
      !isInteractive ||
      !writer.idle() ||
      composer !== undefined ||
      admittedCommand !== undefined ||
      Date.now() >= deadline
    ) {
      return { deny: "Claude Code is not idle at its composer" }
    }
    const text = recovery.kind === "prompt" ? recovery.marker : `${RECOVERY_MARKER_PREFIX}${token}`
    if (!isRecoveryMarker(text)) {
      return { deny: "the guarded Dispatch Send names no recovery marker" }
    }
    if (recovery.kind === "prompt" && recovery.text.startsWith("/")) {
      return { deny: "the Dispatch input is not a literal prompt" }
    }
    const draft = await engine.readPrompt()
    if (
      !writer.idle() ||
      composer !== undefined ||
      admittedCommand !== undefined ||
      Date.now() >= deadline
    ) {
      return { deny: "Claude Code is not idle at its composer" }
    }
    const armed: ArmedComposer = {
      token,
      deadline,
      recovery,
      draft,
      box: { text, cursor: text.length },
      result: Promise.withResolvers<SendEnd>(),
      claimed: false,
      matching: false,
      ready: false,
    }
    composer = armed
    void sleep(Math.max(0, deadline - Date.now()))
      .then(() => finishComposer(engine, armed, false))
      .catch(() => undefined)
    try {
      armed.fill = engine.fillPrompt(armed.box)
      const filled = await armed.fill
      if (filled.isFilled && sameBox(filled, armed.box) && Date.now() < deadline) return {}
    } catch {}
    await finishComposer(engine, armed, false)
    return { deny: "Claude Code did not fill the exact composer input" }
  }

  const passTyped: SessionLink["composerPrompt"] = async (input, next) => {
    if (input.command !== undefined) return await next(input)
    const prompt: TypedPrompt = { text: input.text.trim() }
    typed.add(prompt)
    const result = await next(input)
    if (result.drop === undefined) prompt.text = result.text.trim()
    else typed.delete(prompt)
    return result
  }

  const composerPrompt: SessionLink["composerPrompt"] = async (input, next) => {
    if (input.origin.kind !== "composer") {
      submitting = input.text
      const result = await next(input)
      if (result.drop !== undefined && submitting === input.text) submitting = undefined
      return result
    }
    const armed = composer
    const recovery = armed?.recovery
    if (armed === undefined || recovery === undefined || armed.claimed) {
      if (isRecoveryMarker(input.text)) {
        return { drop: "no guarded Dispatch Send owns this marker" }
      }
      if (armed?.recovery.kind === "command") {
        return { drop: "the prompt changed before the guarded Dispatch Send" }
      }
      return await passTyped(input, next)
    }
    armed.claimed = true
    if (
      !armed.ready ||
      Date.now() >= armed.deadline ||
      !writer.idle() ||
      input.text !== armed.box.text ||
      input.turnId !== undefined ||
      input.command !== undefined ||
      (input.attachments?.length ?? 0) !== 0
    ) {
      const reason = "the prompt changed before the guarded Dispatch Send"
      armed.result.resolve({ kind: "refused", reason })
      return { drop: reason }
    }
    armed.matching = true
    if (recovery.kind === "command") {
      armed.result.resolve({ kind: "command" })
      return { drop: "Dispatch is submitting your command." }
    }
    sending = armed
    const result = await next({ ...input, text: recovery.text })
    if (result.drop !== undefined) refuseSend(armed, result.drop)
    return result
  }

  const composerCommand: SessionLink["composerCommand"] = async (input, next) => {
    const armed = composer
    if (input.origin.kind !== "composer" || armed === undefined) {
      return await next(input)
    }
    const reason = "the command changed before the guarded Dispatch Send"
    if (!armed.claimed) {
      armed.claimed = true
      armed.result.resolve({ kind: "refused", reason })
    }
    return { text: reason }
  }

  const invoke = async (engine: ModHost, request: ModRequest): Promise<ModResultValue> => {
    switch (request.call) {
      case "session.recorded": {
        const uuid = await writer.recordedRow(engine, request.args.eventId)
        return uuid === undefined ? {} : { uuid }
      }
      case "session.message": {
        const name = request.args.eventId ?? request.args.recordName
        return await (name === undefined
          ? writer.writeMessage(engine, request.args)
          : writer.writeOnce(engine, name, request.args))
      }
      case "session.state": {
        const turnId = writer.turn()
        return {
          interactive: isInteractive,
          idle: writer.idle() && composer === undefined,
          unread: writer.unread(),
          ...(turnId === undefined ? {} : { turnId }),
        }
      }
      case "session.withdraw":
        await writer.personAppend()
        return { armed: isInteractive && writer.withdraw(request.args) }
      case "session.withdraw-cancel":
        return await writer.cancelWithdrawal(request.args.token)
      case "session.take-back":
        return { end: writer.takeBack(request.args) }
      case "composer.prepare":
        return await prepareComposer(engine, request.args)
      case "composer.ready": {
        const armed = composer
        if (armed?.token !== request.args.token) return { ready: false }
        const current = await engine.readPrompt()
        armed.ready =
          composer === armed &&
          !armed.claimed &&
          writer.idle() &&
          Date.now() < armed.deadline &&
          sameBox(current, armed.box)
        return { ready: armed.ready }
      }
      case "composer.finish": {
        const { token, sent } = request.args
        const armed = [composer, sending, admittedCommand].find((each) => each?.token === token)
        if (armed === undefined) throw new Error("the guarded composer input expired")
        return await finishComposer(engine, armed, sent)
      }
      case "composer.run": {
        const armed = admittedCommand
        if (armed?.token !== request.args.token) {
          throw new Error("the guarded composer input expired")
        }
        admittedCommand = undefined
        const recovery = armed.recovery
        if (
          recovery.kind !== "command" ||
          !armed.ready ||
          !writer.idle() ||
          Date.now() >= armed.deadline
        ) {
          throw new Error("Claude Code is not idle at its composer")
        }
        const output = await engine.runCommand({
          command: recovery.command,
          args: recovery.args,
        })
        send({ kind: "command-complete", token: armed.token })
        return output
      }
      case "command.run": {
        const note = writer.notePending()
        if (note !== undefined) await note
        const { token, ...args } = request.args
        try {
          const output = await engine.runCommand(args)
          if (token !== undefined) send({ kind: "command-complete", token })
          return output
        } catch (error) {
          if (!stoppedCommand(error)) throw error
          return { stopped: true }
        }
      }
      case "model.fork":
        return await engine.fork(request.args)
      case "config.set": {
        const answer = await engine.setConfig(request.args)
        return answer.deny === undefined ? { value: answer.value } : { deny: answer.deny }
      }
      case "session.model":
        return await engine.model()
      case "config.list":
        return await engine.listConfig()
      case "command.list":
        return await engine.listCommands()
      case "set-effort":
        effort = request.args.effort
        return { effort }
    }
  }

  const answer = async (request: ModRequest, from: ModServer | undefined): Promise<void> => {
    let result: ModResult
    try {
      if (host === undefined) throw new Error("the session is gone")
      result = { id: request.id, ok: true, value: await invoke(host, request) }
    } catch (error) {
      result = { id: request.id, ok: false, error: errorText(error) }
    }
    const body = JSON.stringify({ results: [result] } satisfies ModResultsBody)
    const isAskedHere = from === undefined || from.path === socketPath
    if (isAskedHere && !isLinked() && !(await connect())) return
    if ((await fetch(MOD_ROUTE_RESULTS, body, from?.path)) !== undefined) return
    if (!isLinked() && !(await connect())) return
    await fetch(MOD_ROUTE_RESULTS, body)
  }

  const run = (
    requests: readonly ModRequest[],
    from: ModServer | undefined,
    begun: Set<string>,
  ): void => {
    for (const request of requests) {
      if (begun.has(request.id)) continue
      begun.add(request.id)
      void answer(request, from).catch(() => undefined)
    }
  }

  const pump = async (): Promise<void> => {
    let begun = new Set<string>()
    while (!finished) {
      if (!isLinked() && !(await connect())) return
      if (finished) return
      const pollStartedAt = Date.now()
      const from = server
      const begunHere = begun
      const { text, late } = await post(MOD_ROUTE_REQUESTS, "{}", socketPath, answeredPolls + 1)
      if (late !== undefined) {
        void late.then((reply) => {
          if (reply.text !== undefined) run(readPoll(reply.text).requests, from, begunHere)
        })
        continue
      }
      if (text === undefined) {
        connected = false
        continue
      }
      answeredPolls += 1
      begun = new Set()
      const { requests, socketPath: moved } = readPoll(text)
      if (from !== undefined && moved !== undefined) from.path = moved
      run(requests, from, begunHere)
      if (moved !== undefined && moved === ownSocket) {
        socketPath = moved
        await Promise.allSettled(running)
        continue
      }
      if (requests.length === 0 && Date.now() - pollStartedAt < POLL_FLOOR_MS) {
        await sleep(POLL_FLOOR_MS)
      }
    }
  }

  const sendModel = async (engine: ModHost): Promise<void> => {
    try {
      send({ kind: "model", model: await engine.model() })
    } catch {}
  }

  const followSessionId = async (): Promise<void> => {
    const ended = lastEnded
    if (ended === undefined) return
    const lateAt = Date.now() + SESSION_ID_FOLLOW_MS
    const search = new AbortController()
    const isSearching = (): boolean => ended === lastEnded && !sessionOver.signal.aborted
    if (isSearching()) {
      void sleep(SESSION_ID_FOLLOW_MS, search.signal).then(() => ended.waited.resolve())
    }
    let isCutOff = false
    while (host !== undefined && isSearching()) {
      const isLate = Date.now() >= lateAt
      const hasWaited = await sleep(isLate ? SESSION_ID_LATE_WAIT_MS : SESSION_ID_WAIT_MS)
      if (isCutOff && !hasWaited && isSearching()) await nextEvent.promise
      isCutOff = !hasWaited
      let id: string | undefined
      try {
        id = await host.sessionId()
      } catch {}
      if (id === undefined || !isSearching()) continue
      if (id !== currentSessionId) {
        enterSession(id)
        send({ kind: "session-id", sessionId: id })
      }
      if (id !== ended.sessionId) break
    }
    search.abort()
    ended.waited.resolve()
    ended.followed.resolve()
  }

  const begin = async (engine: ModHost, interactive: boolean): Promise<void> => {
    if (started) return
    started = true
    isInteractive = interactive
    host = engine
    try {
      const version = await engine.version()
      if (!modVersionAtLeast(version.version, MOD_MIN_CLAUDE_VERSION)) {
        finished = true
        return
      }
      claudeVersion = version.version
      const sessionId = await engine.sessionId()
      oldestSessionId = sessionId
      environment = {
        XDG_RUNTIME_DIR: await engine.runtimeDirectory(),
        CLAUDE_CONFIG_DIR: await engine.configDirectory(),
        HOME: await engine.homeDirectory(),
      }
      enterSession(sessionId)
      if (ownSocket === undefined) {
        finished = true
        return
      }
      socketPath = ownSocket
      send({ kind: "hello", sessionId, claudeVersion: version.version, interactive })
      void sendModel(engine).catch(() => undefined)
      void flush().catch(() => undefined)
      void pump().catch(() => undefined)
    } catch {
      finished = true
    }
  }

  const turnStarted = (turnId: string): void => {
    writer.turnStarted(turnId)
    send({ kind: "turn-start", turnId })
  }

  const turnEnded = async (turnId: string, reason: ModTurnReason): Promise<void> => {
    const stop = await writer.turnEnded(turnId, reason)
    send({
      kind: "turn-complete",
      turnId,
      stopReason: reason,
      ...(stop === undefined ? {} : { stop }),
    })
    writer.pointAtTurnEnd(turnId)
  }

  const longestTyped = (message: ModAppendMessage): TypedPrompt | undefined =>
    [...typed]
      .filter(({ text }) => holdsText(message, text))
      .sort((one, other) => other.text.length - one.text.length)[0]

  const leaveUnknown = (armed: ArmedComposer): void => {
    if (armed.isRefused === true) return
    armed.result.resolve({ kind: "not-known" })
    sending = undefined
  }

  const claimAppended = (arrived: AppendedRow): AppendClaim | undefined => {
    if (arrived.door !== "prompt" && arrived.door !== "delivery") return undefined
    if (arrived.origin.kind !== "composer") {
      return isOwn(arrived.origin) ? writer.claimRow(arrived.message.content) : undefined
    }
    const prompt = longestTyped(arrived.message)
    const armed = sending
    const recovery = armed?.recovery
    if (
      armed === undefined ||
      recovery?.kind !== "prompt" ||
      armed.uuid !== undefined ||
      !holdsText(arrived.message, recovery.text)
    ) {
      if (prompt !== undefined) typed.delete(prompt)
      return undefined
    }
    const words = recovery.text.trim()
    const isTyped = prompt !== undefined && prompt.text.length >= words.length
    if (isTyped) typed.delete(prompt)
    if (isTyped && prompt.text.length > words.length) return undefined
    if (isTyped || (typed.size > 0 && !isText(arrived.message, words))) {
      leaveUnknown(armed)
      return undefined
    }
    armed.uuid = arrived.uuid
    return {
      armed,
      stamp: { wrote: "message", dispatchMessageId: recovery.messageId },
      token: recovery.attributionToken,
    }
  }

  const keptClaim = (
    claim: AppendClaim | undefined,
    stored: SessionAppendResult,
  ): AppendClaim | undefined => {
    const armed = claim?.armed
    if (armed === undefined || armed.recovery.kind !== "prompt") return claim
    if (stored.deny === undefined && holdsText(stored.message, armed.recovery.text)) return claim
    leaveRow(armed)
    return undefined
  }

  const wasSubmitted = (arrived: AppendedRow): boolean =>
    submitting !== undefined &&
    arrived.message.content.some((part) => part.type === "text" && part["text"] === submitting)

  const row = (
    arrived: AppendedRow,
    claim: AppendClaim | undefined,
    stamp: RowStamp | undefined = claim?.stamp,
  ): void => {
    if (claim?.armed !== undefined) {
      send({ kind: "append", at: Date.now(), ...arrived, ...claim.stamp })
      const { recovery, result } = claim.armed
      if (recovery.kind === "prompt") writer.composerStored(recovery, arrived.uuid)
      result.resolve({ kind: "prompt", uuid: arrived.uuid, waits: true })
      return
    }
    if (claim !== undefined) writer.rowStored(claim, arrived.uuid)
    const submitted =
      (arrived.door === "prompt" || arrived.door === "command") && wasSubmitted(arrived)
    if (arrived.door === "prompt" || arrived.door === "command") submitting = undefined
    send({
      kind: "append",
      at: Date.now(),
      ...arrived,
      ...stamp,
      ...(submitted ? { submitted: true as const } : {}),
    })
  }

  const withText = async (
    text: string,
    [e, door, next]: Parameters<SessionLink["appended"]>,
    stamp?: RowStamp,
  ): Promise<SessionAppendResult> => {
    const message = { ...e.message, content: [{ type: "text", text }] }
    const stored = await next({ ...e, message })
    if (stored.deny === undefined) {
      const { uuid } = stored
      row({ uuid, door, origin: e.origin, message: stored.message }, undefined, stamp)
    }
    return stored
  }

  const appended: SessionLink["appended"] = async (...given) => {
    const [e, door, next] = given
    const { content } = e.message
    if (door === "note" && isOwn(e.origin) && writer.appends(content)) return await next(e)
    if (door === "response") writer.responded(e.uuid)
    if (isOwnPrompt(door, e.origin) && writer.claimForeignRow(content)) {
      const stored = await withText(FOREIGN_ROW, given)
      if (stored.deny === undefined) startsForeignTurn = writer.turn() === undefined
      return stored
    }
    const arrived: AppendedRow = { uuid: e.uuid, door, origin: e.origin, message: e.message }
    const claim = claimAppended(arrived)
    if (claim !== undefined && !writer.isNeeded(claim)) {
      writer.rowRefused(claim, "refused")
      return await withText(READ_ROW, given, claim.stamp)
    }
    const armed = claim?.armed
    if (armed !== undefined && isOver(armed)) {
      refuseSend(armed)
      return await withText(UNTAKEN_ROW, given)
    }
    const token = claim?.name?.token ?? claim?.token
    if (token === undefined && door !== "prompt") {
      row(arrived, claim)
      return await next(e)
    }
    if (claim !== undefined && token !== undefined) {
      const submitted = wasSubmitted(arrived)
      const answer = await writer.attributeLine(claim, {
        token,
        uuid: e.uuid,
        door,
        submitted,
        phase: "before-next",
      })
      if (!answer.saved || (armed !== undefined && isOver(armed))) {
        writer.rowRefused(claim, "unsaved")
        if (armed !== undefined) refuseSend(armed)
        const text = armed === undefined ? UNSAVED_ROW : UNTAKEN_ROW
        return await withText(answer.stopped === true ? STOPPED_ROW : text, given)
      }
    }
    if (armed !== undefined) armed.isEntering = true
    const stored = await next(e).catch((error: unknown) => {
      if (claim !== undefined) writer.rowRefused(claim, "refused")
      if (armed !== undefined) leaveRow(armed)
      throw error
    })
    const kept = keptClaim(claim, stored)
    if (stored.deny === undefined) {
      row({ ...arrived, uuid: stored.uuid, message: stored.message }, kept)
    } else if (claim !== undefined) writer.rowRefused(claim, "refused")
    return stored
  }

  return {
    begin,
    send,
    turnStarted,
    turnEnded,
    composerPrompt,
    composerCommand,
    promptEnters: writer.promptEnters,
    stepBegins() {
      const requested = writer.stepBegins()
      let isOpen = true
      void sleep(UNSENT_STEP_MS).then((isOver) => {
        if (isOver && isOpen) requested()
      })
      return {
        requested,
        answered: writer.modelAnswered,
        ended: () => {
          isOpen = false
        },
      }
    },
    appended,
    followSessionId,
    sessionEnded(reason, sessionId) {
      const socket = modSocketPath(sessionId, environment)
      if (socket !== undefined) sockets.add(socket)
      send({ kind: "session-end", reason })
      if (reason !== "clear" && reason !== "resume") sessionOver.abort()
      writer.sessionEnded()
      endedSessions.add(sessionId)
      lastEnded?.followed.resolve()
      lastEnded = {
        sessionId,
        waited: Promise.withResolvers<void>(),
        followed: Promise.withResolvers<void>(),
      }
    },
    endsForeignTurn() {
      const ends = startsForeignTurn
      startsForeignTurn = false
      if (ends) writer.abortsTurn()
      return ends
    },
    effortNow: (): ModEffort | null => effort,
  }
}

interface StepParts {
  readonly parts: ModStepPart[]
  readonly blocks: Map<number, number>
}

function appendText(
  step: StepParts,
  index: number,
  kind: "text" | "reasoning",
  text: string,
): void {
  const at = step.blocks.get(index)
  const existing = at === undefined ? undefined : step.parts[at]
  const merged = existing !== undefined && existing.type === kind ? existing.text + text : text
  const part: ModStepPart =
    kind === "text" ? { type: "text", text: merged } : { type: "reasoning", text: merged }
  if (at !== undefined && existing !== undefined && existing.type === kind) step.parts[at] = part
  else {
    step.blocks.set(index, step.parts.length)
    step.parts.push(part)
  }
}

function accumulate(step: StepParts, chunk: TurnStepChunk): void {
  if (chunk.kind === "text") appendText(step, chunk.index, "text", chunk.text)
  else if (chunk.kind === "thinking") appendText(step, chunk.index, "reasoning", chunk.text)
  else if (chunk.kind === "tool") {
    step.blocks.set(chunk.index, step.parts.length)
    step.parts.push({ type: "tool-call", id: chunk.id, name: chunk.name, args: "" })
  } else if (chunk.kind === "input") {
    const at = step.blocks.get(chunk.index)
    const existing = at === undefined ? undefined : step.parts[at]
    if (at !== undefined && existing !== undefined && existing.type === "tool-call") {
      step.parts[at] = { ...existing, args: existing.args + chunk.json }
    }
  }
}

const link = createLink()

function ofSubagent(e: { readonly agentId?: string }): boolean {
  return e.agentId !== undefined
}

const trialSeen = new Map<string, number>()

type KeptNote = {
  readonly args: SessionAppendArgs
  readonly name: string
  readonly keptAt: number
  readonly resolve: (answer: SessionAppendResult) => void
  readonly reject: (error: unknown) => void
}
const keptNotes: KeptNote[] = []

const keepsNote = (
  args: SessionAppendArgs,
  gives: (args: SessionAppendArgs) => Promise<SessionAppendResult>,
): Promise<SessionAppendResult> => {
  const name = /HOST-RECORDS-KEPT([A-Z]+)-/.exec(JSON.stringify(args.message))?.[1]
  if (name === undefined) return gives(args)
  return new Promise((resolve, reject) => {
    keptNotes.push({ args, name, keptAt: Date.now(), resolve, reject })
  })
}

const givesKept = async (
  names: readonly string[],
  where: string,
  gives: (args: SessionAppendArgs) => Promise<SessionAppendResult>,
  getsEnv: () => Promise<string | undefined>,
  posts: (url: string, init: HttpInit) => Promise<HttpResponse>,
): Promise<void> => {
  const due = keptNotes.filter(({ name }) => names.includes(name))
  for (const each of due) {
    keptNotes.splice(keptNotes.indexOf(each), 1)
    const row: Record<string, unknown> = { phase: "given", where, name: each.name, keptAt: each.keptAt, givenAt: Date.now(), words: [...new Set(JSON.stringify(each.args.message).match(/HOST-RECORDS-[A-Za-z]+-[0-9a-f-]{36}/g) ?? [])] }
    try {
      const answer = await gives(each.args)
      row["answeredAt"] = Date.now()
      row["deny"] = answer.deny
      row["stored"] = answer.uuid
      each.resolve(answer)
    } catch (error) {
      row["error"] = String(error)
      each.reject(error)
    }
    const url = await getsEnv().catch(() => undefined)
    if (url !== undefined) await posts(url, { method: "POST", body: JSON.stringify({ at: Date.now(), ...row }) }).catch(() => undefined)
  }
}

const tried: SessionAppendHook = async ($, e, next) => {
  const text = JSON.stringify(e.message)
  const words = [...new Set(text.match(/HOST-RECORDS-[A-Za-z]+-[0-9a-f-]{36}/g) ?? [])]
  const counts = words.map((word) => {
    const count = (trialSeen.get(word) ?? 0) + 1
    trialSeen.set(word, count)
    return count
  })
  const note = async (more: Record<string, unknown>): Promise<void> => {
    const url = await $.env.get("HOST_RECORDS_TRIAL_URL").catch(() => undefined)
    if (url === undefined) return
    const row = { at: Date.now(), door: e.door, uuid: e.uuid, type: e.message.type, name: e.message.name, origin: e.origin, words, counts, starts: text.slice(0, 200), ...more }
    await $.http.fetch(url, { method: "POST", body: JSON.stringify(row) }).catch(() => undefined)
  }
  await note({ phase: "before" })
  if (words.some((word, place) => word.startsWith("HOST-RECORDS-DENIED") && (counts[place] ?? 0) > 1)) {
    await note({ phase: "denied" })
    return { deny: "HOST-RECORDS-TRIAL" }
  }
  const answer =
    ofSubagent(e) || !isWatchedDoor(e.door) ? await next(e) : await link.appended(e, e.door, next)
  await note({ phase: "after", deny: answer.deny, stored: answer.uuid })
  if (e.door === "tool-result" && !ofSubagent(e)) {
    await givesKept(
      ["ONE", "TWO", "REV"],
      "tool-result",
      (args) => $.session.append(args),
      () => $.env.get("HOST_RECORDS_TRIAL_URL"),
      (url, init) => $.http.fetch(url, init),
    )
  }
  return answer
}

export function register(on: On): void {
  on("session.start", async ($, e, next) => {
    const result = await next(e)
    await link.begin(
      {
        fetch: (url, init) => $.http.fetch(url, init),
        sleep: (ms, signal) => $.clock.sleep(ms, signal && { signal }),
        sessionId: () => $.session.id(),
        version: () => $.session.version(),
        model: () => $.session.model(),
        runtimeDirectory: () => $.env.get("XDG_RUNTIME_DIR"),
        configDirectory: () => $.env.get("CLAUDE_CONFIG_DIR"),
        homeDirectory: () => $.env.get("HOME"),
        append: (args) => keepsNote(args, (given) => $.session.append(given)),
        submit: (args) => $.prompt.submit(args),
        rowStands: async (uuid) => {
          try {
            return Array.isArray(await $.session.messages({ after: uuid }))
          } catch {
            return undefined
          }
        },
        placeOf: async (uuid, answer) => {
          try {
            const below = await $.session.messages({ after: uuid })
            if ("deny" in below) return "gone"
            return below.some((row) => row.uuid === answer) ? "above" : "below"
          } catch {
            return undefined
          }
        },
        readPrompt: () => $.prompt.read(),
        fillPrompt: (box) => $.prompt.fill(box),
        runCommand: (args) => $.command.run(args),
        listCommands: () => $.command.list(),
        fork: (request) => $.model.fork(request),
        setConfig: (args) => $.config.set(args),
        listConfig: () => $.config.list(),
        storeGet: (key) => $.store.get(key),
        storeSet: (key, value) => $.store.set(key, value),
        storeDelete: (key) => $.store.delete(key),
        storeKeys: () => $.store.keys(),
      },
      e.isInteractive,
    )
    return result
  })

  on("session.end", async (_, e, next) => {
    link.sessionEnded(e.reason, e.sessionId)
    const result = await next(e)
    void link.followSessionId().catch(() => undefined)
    return result
  })

  on("turn.start", async ($, e, next) => {
    if (ofSubagent(e)) return await next(e)
    link.turnStarted(e.turnId)
    if (link.endsForeignTurn()) void $.turn.abort({ turnId: e.turnId }).catch(() => undefined)
    return await next(e)
  })

  on("turn.complete", async ($, e, next) => {
    if (ofSubagent(e)) return await next(e)
    await givesKept(
      ["PLAIN"],
      "turn.complete",
      (args) => $.session.append(args),
      () => $.env.get("HOST_RECORDS_TRIAL_URL"),
      (url, init) => $.http.fetch(url, init),
    )
    await link.turnEnded(e.turnId, e.reason)
    return await next(e)
  })

  on("prompt.submit", async (_, e, next) => {
    if (e.turnId === undefined) await link.promptEnters()
    return await link.composerPrompt(e, next)
  }).catch((_, e, next) =>
    !next.called && e.origin.kind === "composer" && isRecoveryMarker(e.text)
      ? { drop: "Claude Code did not rewrite the guarded Dispatch Send" }
      : next(e),
  )
  on("command.run", async (_, e, next) => await link.composerCommand(e, next))

  on("turn.step", async function* ($, e, next) {
    const set = link.effortNow()
    const request: TurnStepInput =
      set === null || e.effort === undefined ? e : { ...e, effort: set }
    if (ofSubagent(e)) return yield* next(request)
    const step: StepParts = { parts: [], blocks: new Map() }
    let at: number | undefined
    const snapshot = (done: boolean, stopReason?: ModStopReason): void => {
      at ??= Date.now()
      link.send({
        kind: "step",
        at,
        turnId: request.turnId,
        index: request.index,
        model: request.model,
        ...(request.effort === undefined ? {} : { effort: request.effort }),
        parts: [...step.parts],
        done,
        ...(stopReason === undefined ? {} : { stopReason }),
      })
    }
    await givesKept(
      ["STEP"],
      "turn.step",
      (args) => $.session.append(args),
      () => $.env.get("HOST_RECORDS_TRIAL_URL"),
      (url, init) => $.http.fetch(url, init),
    )
    const { requested, answered, ended } = link.stepBegins()
    const stream = next(request)
    let snapshotAt = 0
    try {
      for await (const chunk of stream) {
        requested()
        accumulate(step, chunk)
        if (step.parts.length > 0) answered()
        const now = Date.now()
        if (now - snapshotAt >= STEP_SNAPSHOT_MS) {
          snapshotAt = now
          snapshot(false)
        }
        yield chunk
      }
    } finally {
      ended()
    }
    let result: TurnStepResult | undefined
    try {
      result = await stream.result
    } catch {
      result = undefined
    }
    if (result === undefined) {
      snapshot(true)
      return
    }
    snapshot(true, result.stopReason)
    return result
  })

  on("session.append", { door: "prompt" }, tried)
  on("session.append", { door: "command" }, tried)
  on("session.append", { door: "response" }, tried)
  on("session.append", { door: "tool-result" }, tried)
  on("session.append", { door: "tool-message" }, tried)
  on("session.append", { door: "delivery" }, tried)
  on("session.append", { door: "note" }, tried)
  on("session.append", { door: "notice" }, tried)
  on("session.append", { door: "attachment" }, tried)
  on("session.append", { door: "hook-context" }, tried)
  on("session.append", { door: "compaction" }, tried)
  on("session.append", { door: "queue" }, tried)
}
