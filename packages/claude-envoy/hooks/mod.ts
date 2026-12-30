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
  SessionAppendDoor,
  SessionAppendHook,
  SessionAppendInput,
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
  MOD_APPEND_DOORS,
  MOD_HEALTH_MARKER,
  MOD_INSTANCE_HEADER,
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_POST_CHARS_MAX,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_STATUS_TAKEN,
  MOD_URL_BASE,
  type ModAppendDoor,
  type ModAppendMessage,
  type ModAppendOrigin,
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
  type ModEventsBody,
  type ModRequest,
  type ModResult,
  type ModResultsBody,
  type ModResultValue,
  type ModSessionEndReason,
  type ModStepPart,
  type ModStopReason,
  type ModTurnReason,
  modVersionAtLeast,
  RECOVERY_MARKER_PREFIX,
  resolveModSocketPath,
} from "./mod-protocol"
import { createMessageWriter, type WriterHost } from "./mod-writer"

function isWatchedDoor(door: SessionAppendDoor): door is ModAppendDoor {
  const watched: readonly string[] = MOD_APPEND_DOORS
  return watched.includes(door)
}

const CONNECT_DELAYS_MS = [250, 500, 1_000, 2_000, 3_000, 4_000, 5_000, 5_000, 5_000, 5_000]

const STEP_SNAPSHOT_MS = 100

const POLL_FLOOR_MS = 250
const FOREIGN_ROW =
  "A message for the session before this one was taken back. That session gets it when it is resumed."

const SESSION_ID_WAIT_MS = 30
const SESSION_ID_FOLLOW_MS = 5_000

const EVENT_QUEUE_MAX = 2048

const LONG_TEXT_HEAD_CHARS = 65_536

const LONG_TEXT_TAIL_CHARS = 1_024

const EVENTS_BODY_CHARS = JSON.stringify({ events: [] } satisfies ModEventsBody).length

function withoutBytes(block: ModContentBlock): ModContentBlock {
  const { content, source } = block
  if (Array.isArray(content)) return { ...block, content: content.map(withoutBytes) }
  if (typeof source !== "object" || source === null || !("data" in source)) return block
  const { data } = source
  if (typeof data !== "string") return block
  const padding = data.endsWith("==") ? 2 : data.endsWith("=") ? 1 : 0
  const bytes = Math.floor((data.length * 3) / 4) - padding
  return { ...block, source: { ...source, data: undefined, bytes } }
}

const leftOut = (chars: number): string => `[${chars} characters left out]`

function shortened(_key: string, value: unknown): unknown {
  if (typeof value !== "string") return value
  const cut = value.length - LONG_TEXT_HEAD_CHARS - LONG_TEXT_TAIL_CHARS
  if (cut <= 0) return value
  return `${value.slice(0, LONG_TEXT_HEAD_CHARS)}\n${leftOut(cut)}\n${value.slice(-LONG_TEXT_TAIL_CHARS)}`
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
  readonly sleep: (ms: number) => Promise<void>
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
  readonly stepRequested: () => void
  readonly row: (row: {
    readonly uuid: string
    readonly door: ModAppendDoor
    readonly origin: ModAppendOrigin
    readonly message: ModAppendMessage
  }) => void
  readonly followSessionId: () => Promise<void>
  readonly sessionEnded: (reason: ModSessionEndReason) => void
  readonly neutralRow: (row: SessionAppendInput) => SessionAppendInput["message"] | undefined
  readonly neutralRowStored: () => void
  readonly endsForeignTurn: () => boolean
  readonly effortNow: () => ModEffort | null
}

function errorText(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error)
  return message.slice(0, 500)
}

function readRequests(text: string): readonly ModRequest[] {
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    return []
  }
  if (typeof body !== "object" || body === null || !("requests" in body)) return []
  const requests = body.requests
  if (!Array.isArray(requests)) return []
  return requests.filter((request: unknown): request is ModRequest => {
    if (typeof request !== "object" || request === null) return false
    if (!("id" in request) || !("call" in request)) return false
    return typeof request.id === "string" && typeof request.call === "string"
  })
}

interface ArmedComposer {
  readonly token: string
  readonly deadline: number
  readonly recovery: ComposerRecovery
  readonly box: PromptBox
  readonly draft: PromptBox
  readonly result: PromiseWithResolvers<ComposerAdmissionResult>
  fill?: Promise<PromptFilled>
  ready: boolean
  claimed: boolean
  matching: boolean
  uuid?: string
  finishing?: Promise<ComposerAdmissionResult>
}

const sameBox = (a: PromptBox, b: PromptBox): boolean => a.text === b.text && a.cursor === b.cursor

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

function createLink(): SessionLink {
  const instance = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
  let host: ModHost | undefined
  let socketPath: string | undefined
  let connected = false
  let finished = false
  let started = false
  let isInteractive = false
  let composer: ArmedComposer | undefined
  let admittedCommand: ArmedComposer | undefined
  let submitting: string | undefined
  const personWrites = new Set<Promise<unknown>>()
  let currentSessionId: string | undefined
  let lastEnded:
    | { readonly sessionId: string | undefined; readonly followed: PromiseWithResolvers<void> }
    | undefined
  const endedSessions = new Set<string>()
  let claudeVersion: string | undefined
  let startsForeignTurn = false
  let effort: ModEffort | null = null
  const queued: ModEvent[] = []
  let wakeEvents: (() => void) | undefined
  let connecting: Promise<boolean> | undefined

  const sleep = async (ms: number): Promise<void> => {
    try {
      await host?.sleep(ms)
    } catch {}
  }

  const fetch = async (route: string, body: string | undefined): Promise<string | undefined> => {
    if (host === undefined || socketPath === undefined) return undefined
    try {
      const response = await host.fetch(
        `${MOD_URL_BASE}${route}`,
        body === undefined
          ? { socketPath }
          : {
              method: "POST",
              headers: { "content-type": "application/json", [MOD_INSTANCE_HEADER]: instance },
              body,
              socketPath,
            },
      )
      if (response.status === MOD_STATUS_TAKEN) {
        finished = true
        connected = false
        queued.length = 0
        wakeEvents?.()
        return undefined
      }
      return response.ok ? response.text : undefined
    } catch {
      return undefined
    }
  }

  const probe = async (): Promise<boolean> => {
    const text = await fetch(MOD_ROUTE_HEALTH, undefined)
    if (text === undefined) return false
    let body: unknown
    try {
      body = JSON.parse(text)
    } catch {
      return false
    }
    if (typeof body !== "object" || body === null || !("link" in body)) return false
    return body.link === MOD_HEALTH_MARKER
  }

  const connect = (): Promise<boolean> => {
    if (connecting !== undefined) return connecting
    const attempt = async (): Promise<boolean> => {
      for (const delay of CONNECT_DELAYS_MS) {
        if (finished) return false
        if (await probe()) {
          connected = !finished
          return connected
        }
        if (!finished) await sleep(delay)
      }
      connected = !finished && (await probe())
      return connected
    }
    connecting = attempt().then((ready) => {
      connecting = undefined
      if (!ready) {
        finished = true
        queued.length = 0
        wakeEvents?.()
      }
      return ready
    })
    return connecting
  }

  const flush = async (): Promise<void> => {
    while (!finished) {
      if (!connected && !(await connect())) return
      if (finished) return
      if (queued.length === 0) {
        const waiting = Promise.withResolvers<void>()
        wakeEvents = waiting.resolve
        await waiting.promise
        wakeEvents = undefined
        continue
      }
      const texts: string[] = []
      let chars = EVENTS_BODY_CHARS
      for (const event of queued) {
        const text = postedEvent(event)
        chars += text.length + (texts.length === 0 ? 0 : 1)
        if (texts.length > 0 && chars > MOD_POST_CHARS_MAX) break
        texts.push(text)
      }
      queued.splice(0, texts.length)
      if ((await fetch(MOD_ROUTE_EVENTS, `{"events":[${texts.join(",")}]}`)) === undefined) {
        connected = false
      }
    }
  }

  const send = (event: ModEvent): void => {
    if (finished) return
    queued.push(event)
    if (queued.length > EVENT_QUEUE_MAX) queued.splice(0, queued.length - EVENT_QUEUE_MAX)
    wakeEvents?.()
  }

  const writer = createMessageWriter({
    claudeVersion: () => claudeVersion,
    engine: () => host,
    send,
    sleep,
    sessionId: () => currentSessionId,
    isSessionOver: async (sessionId) => {
      if (!endedSessions.has(sessionId)) return false
      await lastEnded?.followed.promise
      return sessionId !== currentSessionId
    },
  })

  const finishComposer = (
    engine: ModHost,
    armed: ArmedComposer,
    sent: boolean,
  ): Promise<ComposerAdmissionResult> => {
    const missing = {
      kind: "refused",
      reason: "Claude Code did not report the guarded composer submission",
    } as const
    if (!sent) {
      armed.ready = false
      if (admittedCommand === armed) admittedCommand = undefined
      armed.result.resolve(missing)
    }
    const finish = async (): Promise<ComposerAdmissionResult> => {
      const result = sent
        ? await Promise.race([
            armed.result.promise,
            sleep(Math.max(0, armed.deadline - Date.now())).then(() => missing),
          ])
        : missing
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
      } finally {
        if (composer === armed) composer = undefined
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
      result: Promise.withResolvers<ComposerAdmissionResult>(),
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
      return await next(input)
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
    const result = await next({ ...input, text: recovery.text })
    if (result.drop !== undefined) armed.result.resolve({ kind: "refused", reason: result.drop })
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
      case "session.recorded":
        return {}
      case "session.message": {
        const { eventId } = request.args
        const writing =
          eventId === undefined
            ? writer.writeMessage(engine, request.args)
            : writer.writeOnce(engine, eventId, request.args)
        if (request.args.message.kind !== "person" || writer.turn() === undefined)
          return await writing
        personWrites.add(writing)
        try {
          return await writing
        } finally {
          personWrites.delete(writing)
        }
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
        if (personWrites.size > 0) await Promise.allSettled(personWrites)
        return { armed: isInteractive && writer.withdraw(request.args) }
      case "session.withdraw-cancel":
        return await writer.cancelWithdrawal(request.args.token)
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
        const armed = composer?.token === request.args.token ? composer : admittedCommand
        if (armed?.token !== request.args.token) {
          return { kind: "refused", reason: "the guarded composer input expired" }
        }
        return await finishComposer(engine, armed, request.args.sent)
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

  const answer = async (request: ModRequest): Promise<void> => {
    let result: ModResult
    try {
      if (host === undefined) throw new Error("the session is gone")
      result = { id: request.id, ok: true, value: await invoke(host, request) }
    } catch (error) {
      result = { id: request.id, ok: false, error: errorText(error) }
    }
    const body = { results: [result] } satisfies ModResultsBody
    await fetch(MOD_ROUTE_RESULTS, JSON.stringify(body))
  }

  const pump = async (): Promise<void> => {
    while (!finished) {
      if (!connected && !(await connect())) return
      if (finished) return
      const pollStartedAt = Date.now()
      const text = await fetch(MOD_ROUTE_REQUESTS, "{}")
      if (text === undefined) {
        connected = false
        continue
      }
      const requests = readRequests(text)
      for (const request of requests) void answer(request).catch(() => undefined)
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
    const until = Date.now() + SESSION_ID_FOLLOW_MS
    try {
      while (host !== undefined && ended === lastEnded && Date.now() < until) {
        await sleep(SESSION_ID_WAIT_MS)
        const id = await host.sessionId()
        if (id === ended.sessionId || ended !== lastEnded) continue
        currentSessionId = id
        send({ kind: "session-id", sessionId: id })
        return
      }
    } catch {
    } finally {
      ended.followed.resolve()
    }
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
      currentSessionId = sessionId
      const configDir = await engine.configDirectory()
      const resolved = resolveModSocketPath(sessionId, {
        XDG_RUNTIME_DIR: await engine.runtimeDirectory(),
        CLAUDE_CONFIG_DIR: configDir,
        HOME: await engine.homeDirectory(),
      })
      if (resolved.path === undefined) {
        finished = true
        return
      }
      socketPath = resolved.path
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

  const row = (arrived: {
    readonly uuid: string
    readonly door: ModAppendDoor
    readonly origin: ModAppendOrigin
    readonly message: ModAppendMessage
  }): void => {
    if (
      arrived.door === "note" &&
      isOwn(arrived.origin) &&
      writer.appends(arrived.message.content)
    ) {
      return
    }
    if (arrived.door === "response") writer.responded()
    const armed = composer
    const recovery = armed?.recovery
    const [block] = arrived.message.content
    if (
      arrived.door === "prompt" &&
      arrived.origin.kind === "composer" &&
      armed?.matching &&
      armed.uuid === undefined &&
      recovery?.kind === "prompt" &&
      arrived.message.type === "user" &&
      arrived.message.content.length === 1 &&
      block?.type === "text" &&
      block["text"] === recovery.text &&
      Date.now() < armed.deadline
    ) {
      armed.uuid = arrived.uuid
      send({
        kind: "append",
        at: Date.now(),
        ...arrived,
        wrote: "message",
        dispatchMessageId: recovery.messageId,
      })
      const engine = host
      const recorded =
        engine === undefined || recovery.eventId === undefined
          ? Promise.resolve()
          : writer.rememberPrompt(engine, recovery.eventId)
      void recorded.then(() => armed.result.resolve({ kind: "prompt", uuid: arrived.uuid }))
      return
    }
    const prompt = arrived.door === "prompt" || arrived.door === "command" ? submitting : undefined
    if (prompt !== undefined) submitting = undefined
    const submitted =
      prompt !== undefined &&
      arrived.message.content.some((part) => part.type === "text" && part["text"] === prompt)
    const stamp = isOwnPrompt(arrived.door, arrived.origin)
      ? writer.claimRow(arrived.message.content, arrived.uuid)
      : undefined
    send({
      kind: "append",
      at: Date.now(),
      ...arrived,
      ...stamp,
      ...(submitted ? { submitted: true as const } : {}),
    })
  }

  return {
    begin,
    send,
    turnStarted,
    turnEnded,
    composerPrompt,
    composerCommand,
    promptEnters: writer.promptEnters,
    stepRequested: writer.stepRequested,
    row,
    followSessionId,
    sessionEnded(reason) {
      send({ kind: "session-end", reason })
      writer.sessionEnded()
      if (currentSessionId !== undefined) endedSessions.add(currentSessionId)
      lastEnded?.followed.resolve()
      lastEnded = { sessionId: currentSessionId, followed: Promise.withResolvers<void>() }
    },
    neutralRow({ door, message, origin }) {
      if (!isOwnPrompt(door, origin) || !writer.claimForeignRow(message.content)) return undefined
      return { ...message, content: [{ type: "text", text: FOREIGN_ROW }] }
    },
    neutralRowStored() {
      startsForeignTurn = writer.turn() === undefined
    },
    endsForeignTurn() {
      const ends = startsForeignTurn
      startsForeignTurn = false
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

const appended: SessionAppendHook = async (_, e, next) => {
  if (!ofSubagent(e) && isWatchedDoor(e.door)) {
    const message = link.neutralRow(e)
    if (e.door === "prompt" || message !== undefined) {
      const stored = await next(message === undefined ? e : { ...e, message })
      if (stored.deny === undefined) {
        link.row({ uuid: stored.uuid, door: e.door, origin: e.origin, message: stored.message })
        if (message !== undefined) link.neutralRowStored()
      }
      return stored
    }
    link.row({ uuid: e.uuid, door: e.door, origin: e.origin, message: e.message })
  }
  return await next(e)
}

export function register(on: On): void {
  on("session.start", async ($, e, next) => {
    const result = await next(e)
    await link.begin(
      {
        fetch: (url, init) => $.http.fetch(url, init),
        sleep: (ms) => $.clock.sleep(ms),
        sessionId: () => $.session.id(),
        version: () => $.session.version(),
        model: () => $.session.model(),
        runtimeDirectory: () => $.env.get("XDG_RUNTIME_DIR"),
        configDirectory: () => $.env.get("CLAUDE_CONFIG_DIR"),
        homeDirectory: () => $.env.get("HOME"),
        append: (args) => $.session.append(args),
        submit: (args) => $.prompt.submit(args),
        rowStands: async (uuid) => {
          try {
            return Array.isArray(await $.session.messages({ after: uuid }))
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
    link.sessionEnded(e.reason)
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

  on("turn.complete", async (_, e, next) => {
    if (ofSubagent(e)) return await next(e)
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

  on("turn.step", async function* (_, e, next) {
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
    link.stepRequested()
    const stream = next(request)
    let snapshotAt = 0
    for await (const chunk of stream) {
      accumulate(step, chunk)
      const now = Date.now()
      if (now - snapshotAt >= STEP_SNAPSHOT_MS) {
        snapshotAt = now
        snapshot(false)
      }
      yield chunk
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

  on("session.append", { door: "prompt" }, appended)
  on("session.append", { door: "command" }, appended)
  on("session.append", { door: "response" }, appended)
  on("session.append", { door: "tool-result" }, appended)
  on("session.append", { door: "tool-message" }, appended)
  on("session.append", { door: "delivery" }, appended)
  on("session.append", { door: "note" }, appended)
  on("session.append", { door: "notice" }, appended)
}
