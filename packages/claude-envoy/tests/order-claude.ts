import { EventEmitter } from "node:events"
import {
  appendFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import {
  COMMAND_OUTPUT,
  type Line,
  ORDER_STEPS,
  type OrderDispatch,
  type OrderHost,
  type OrderProgram,
  SIDE_ANSWER,
  type Step,
  TODAY_TOPIC,
  type TodayRecord,
} from "@legion/pi-shared/test/delivery-orders"
import type { PromptSubmitResult } from "claude-code"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
} from "../hooks/mod-protocol"
import { createMessageWriter, type MessageWriter, type WriterHost } from "../hooks/mod-writer"
import { claudeHostRecordsFile } from "../src/claude-host-records"
import type { ClaudeKeeper } from "../src/claude-keeper"
import { claudeRowText } from "../src/claude-rows"
import type { ClaudeStopHost } from "../src/claude-stop"
import {
  attributeModRow,
  type ChannelNotification,
  type ChannelNotifier,
  type ChannelSession,
  type ClaudeRecordsConfig,
  claudeNotifier,
  claudeTurnStopParts,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { createInboxNotifier, type InboxNotifier, trackPaneCards } from "../src/legion-inbox"
import { type ModSession, modSession } from "../src/mod-session"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import type { TmuxPaneInput } from "../src/session-title"
import { recordTakenMessage } from "../src/taken-messages"
import { createUserTurnRouter } from "../src/user-turn-router"
import { type StoredKind, storedRow } from "./claude-stored-rows"
import { orderIo } from "./order-io"
import { lineOf, PluginProgram } from "./order-plugin"

const SESSION = "33333333-3333-4333-8333-333333333333"
const INBOX = "/run/legion/orders-inbox.sock"
const OTHER = "55555555-5555-4555-8555-555555555555"
/** The process whose changes of session the plugin follows. */
const PLUGIN_PARENT = 797
const HOUR_MS = 60 * 60_000

const textOf = (path: string): string => {
  try {
    return readFileSync(path, "utf8")
  } catch {
    return ""
  }
}

interface BridgeLine {
  readonly id: string
  readonly kind?: "capabilities" | "stop"
  readonly content?: string
  readonly blocks?: readonly ModContentBlock[]
  readonly message?: string
  readonly inputUuid?: string
  /** The first input of the message that this line brings again. */
  readonly repeats?: string
}

type Answer = (fields: object) => void

interface Input {
  readonly line: BridgeLine
  answer: Answer
  place: "waits" | "ran" | "withdrawn" | "unsaid"
}

const refusal = (code: string, error: string) => ({ ok: false, code, error })
const REPEAT_PENDING = refusal("repeat_pending", "the bridge has the message")
const WITHDRAWN = refusal("withdrawn", "a Stop took the message back")
const NOT_KNOWN = refusal("not_known", "a Stop left its outcome unknown")

/**
 * The Legion bridge of one pod. `orders_test.go` of `internal/claudebridge` walks the real one, and
 * each answer here is the one that it gives for an input in the same place.
 */
class Bridge {
  isBusy = false
  readonly #inputs = new Map<string, Input>()
  readonly #write: (line: BridgeLine) => void

  constructor(write: (line: BridgeLine) => void) {
    this.#write = write
  }

  take(line: BridgeLine, answer: Answer): void {
    if (line.kind === "capabilities") {
      answer({ ok: true, capabilities: { inputUuid: true, correlatedAnswers: true } })
      return
    }
    if (line.kind === "stop") {
      this.#stop(answer)
      return
    }
    const first = line.repeats ?? line.inputUuid ?? line.id
    const held = this.#inputs.get(first)
    if (held === undefined) {
      this.#inputs.set(first, { line, answer, place: "waits" })
      this.run()
      return
    }
    if (line.repeats === undefined) {
      answer(REPEAT_PENDING)
      return
    }
    switch (held.place) {
      case "waits":
        held.answer(REPEAT_PENDING)
        held.answer = answer
        return
      case "ran":
        answer(REPEAT_PENDING)
        return
      case "withdrawn":
        answer(WITHDRAWN)
        return
      case "unsaid":
        answer(NOT_KNOWN)
    }
  }

  run(): void {
    if (this.isBusy) return
    for (const input of this.#inputs.values()) {
      if (input.place !== "waits") continue
      input.place = "ran"
      this.#write(input.line)
      input.answer({ ok: true })
    }
  }

  #stop(answer: Answer): void {
    if (!this.isBusy) {
      answer({ ok: true, outcome: "nothing" })
      return
    }
    const withdrawn: string[] = []
    const withdrawnInputs: string[] = []
    for (const [first, input] of this.#inputs) {
      const { message, repeats } = input.line
      if (input.place !== "waits" || message === undefined) continue
      if (repeats === undefined) {
        withdrawn.push(message)
        withdrawnInputs.push(first)
      }
      input.place = repeats === undefined ? "withdrawn" : "unsaid"
      input.answer(repeats === undefined ? WITHDRAWN : NOT_KNOWN)
    }
    this.isBusy = false
    answer({ ok: true, outcome: "stopped", withdrawn, withdrawnInputs })
    this.run()
  }
}

/** The plugin's end of the bridge's socket. What the bridge sends reaches only the process that opened it. */
class BridgeSocket extends EventEmitter {
  destroyed = false
  readonly #inLife = orderIo.lifeOf.getStore()
  readonly #took: (line: BridgeLine, answer: Answer) => void

  constructor(took: (line: BridgeLine, answer: Answer) => void) {
    super()
    this.#took = took
  }

  setEncoding(): this {
    return this
  }

  write(text: string): boolean {
    const line = JSON.parse(text) as BridgeLine
    queueMicrotask(() => {
      if (this.destroyed) return
      this.#took(line, (fields) => {
        this.#emit("data", `${JSON.stringify({ id: line.id, ...fields })}\n`)
      })
    })
    return true
  }

  destroy(): this {
    if (this.destroyed) return this
    this.destroyed = true
    queueMicrotask(() => this.#emit("close"))
    return this
  }

  #emit(event: "data" | "close", ...values: readonly string[]): void {
    const life = this.#inLife
    if (life === undefined || life.isOver || (this.destroyed && event === "data")) return
    orderIo.lifeOf.run(life, () => this.emit(event, ...values))
  }
}

type Shown = { text: string; isNotice: boolean }

/** The door by which the plugin's messages reach Claude Code. */
interface Door {
  readonly notifier: ChannelNotifier
  readonly claudeStop: ClaudeStopHost
  readonly hostRecords: ClaudeRecordsConfig
  readonly inbox?: InboxNotifier
  readonly handoffPid?: number
}

const messageContent = (line: string): unknown =>
  (JSON.parse(line) as { readonly message: { readonly content: unknown } }).message.content

/** Claude Code with the plugin's server beside it, and the files of both. */
abstract class ClaudeProgram extends PluginProgram {
  protected readonly root = mkdtempSync(join(tmpdir(), "claude-orders-"))
  protected readonly config = join(this.root, "claude")
  protected readonly state = join(this.root, "plugin-data")
  protected readonly transcript = this.transcriptOf(SESSION)
  protected readonly records = claudeHostRecordsFile(this.config, SESSION)
  protected lines: Shown[] = []
  protected session: ChannelSession | undefined

  constructor(dispatch: OrderDispatch) {
    super(SESSION, dispatch)
    mkdirSync(dirname(this.transcript), { recursive: true })
    mkdirSync(this.state)
    writeFileSync(this.transcript, "")
  }

  protected abstract door(claude: ModSession): Door
  /** What the mod in Claude Code answers to a call of the plugin. */
  protected abstract modAnswers(call: string, args: unknown): Promise<unknown>
  protected abstract runningTurn(): string

  protected transcriptOf(session: string): string {
    return join(this.config, "projects", "workspace", `${session}.jsonl`)
  }

  protected row(
    content: unknown,
    uuid: string = crypto.randomUUID(),
    { sessionId = SESSION, at = this.now() } = {},
  ): Shown {
    const row = this.storedForm(content, { sessionId, uuid, at })
    appendFileSync(this.transcriptOf(sessionId), `${JSON.stringify(row)}\n`)
    const line = lineOf(claudeRowText(content))
    if (sessionId === SESSION) this.lines.push(line)
    return line
  }

  /** How this Claude Code stores a line that it was given. */
  protected storedForm(
    content: unknown,
    { sessionId, uuid, at }: { sessionId: string; uuid: string; at: number },
  ): object {
    const timestamp = new Date(at).toISOString()
    return { type: "user", sessionId, uuid, timestamp, message: { role: "user", content } }
  }

  protected override lineCount(): number {
    return this.lines.length
  }

  /** The files that today's release leaves, by its own names, and the line that Claude Code wrote for the message. */
  protected async leavesToday(record: TodayRecord): Promise<string | undefined> {
    const { step, raw, event, id, words } = record
    const at = this.now() - HOUR_MS
    const { dedupe_key } = JSON.parse(raw) as { readonly dedupe_key: string }
    const isShown = step === "today's message" || step === "today's mail"
    const uuid = isShown ? crypto.randomUUID() : undefined
    await writeReplayState(replayStateFile(this.state, SESSION), {
      ledger: isShown || step === "today's question" ? [{ event_id: event, dedupe_key, at }] : [],
      state: { topics: [TODAY_TOPIC] },
      consumer: { follows: { [TODAY_TOPIC]: at } },
    })
    const turns = join(this.state, "turns")
    mkdirSync(turns, { recursive: true })
    const isHandled = step !== "today's mail" && step !== "today's question"
    writeFileSync(
      join(turns, `${SESSION}.json`),
      JSON.stringify({
        handled: isHandled ? [`${id}#1`] : [],
        commands: step === "today's command" ? [[`${id}#1`, "started"]] : [],
        rows: step === "today's message" ? [{ row: uuid, message_id: id }] : [],
      }),
    )
    if (step === "today's message" || step === "today's question")
      await recordTakenMessage(this.state, { sessionId: SESSION, messageId: id })
    if (uuid === undefined) return undefined
    const card = renderInbound(raw, SESSION, `notifications.agent.${SESSION}`).content
    this.row(step === "today's mail" ? card : words, uuid, { at })
    return uuid
  }

  async start(today?: TodayRecord): Promise<void> {
    if (today !== undefined) await this.leavesToday(today)
    this.serve({
      HOME: this.root,
      XDG_RUNTIME_DIR: this.root,
      DISPATCH_STATE_DIR: join(this.root, "dispatch-state"),
    })
    await this.boot()
  }

  protected async boot(): Promise<void> {
    this.beginLife()
    this.session = undefined
    this.inside(() => {
      this.#serveSession().then(
        (session) => {
          this.session = session
        },
        (error: unknown) => {
          this.failure ??= error
        },
      )
    })
    await this.opened()
  }

  #serveSession(): Promise<ChannelSession> {
    const identity = new SessionIdentity(SESSION, this.root)
    const configFile = sessionConfigFile("claude", process.env)
    const dispatch = (ms: number) => userTurnDispatchClient(identity, configFile, ms)
    const warn = (text: string): void => orderIo.say(text)
    const claude = modSession({
      link: {
        connected: () => true,
        request: async (call, args) => (await this.#asked(call, args)) as never,
      },
      warn,
    })
    const { claudeStop, handoffPid, hostRecords, inbox, notifier } = this.door(claude)
    return startChannelSession(
      {
        identity,
        connection: this.nats,
        notifier,
        hostRecords,
        claudeStop,
        ...(handoffPid === undefined ? {} : { handoffPid }),
        capabilities: () => ["aside", "steer"],
        router: (state, reply, taken, tell, records) =>
          createUserTurnRouter({
            state,
            reply,
            taken,
            tell,
            records,
            dispatch,
            session: claude,
            sessionId: () => identity.id,
            ...(inbox === undefined
              ? {}
              : { inbox: (input: ChannelNotification) => inbox.notification(input) }),
            refreshSettings: () => undefined,
            effortPicked: () => undefined,
            warn,
          }),
        client: createEnvoyClient({ baseUrl: "http://envoy.test", fetch: globalThis.fetch }),
        heartbeatMs: 60_000,
        configFile,
        dispatch,
        stateDirectory: this.state,
        clientInstanceID: crypto.randomUUID().replaceAll("-", ""),
        pluginName: "@sjawhar/claude-envoy",
        pluginVersion: "source",
      },
      claudeTurnStopParts,
    )
  }

  async #asked(call: string, args: unknown): Promise<unknown> {
    this.calls += 1
    switch (call) {
      case "command.run": {
        const { command } = args as ModCallArguments["command.run"]
        this.ran.push(command)
        return { text: await this.result(COMMAND_OUTPUT) }
      }
      case "model.fork": {
        const { prompt } = args as ModCallArguments["model.fork"]
        this.asked.push(prompt)
        return { isAnswered: true, text: await this.result(SIDE_ANSWER) }
      }
      default:
        return await this.modAnswers(call, args)
    }
  }

  async stop(): Promise<void> {
    let isOver = false
    this.inside(() => {
      const stopping = this.session?.turnStop?.stopTurn(this.runningTurn())
      void Promise.resolve(stopping)
        .then((outcome) => {
          if (outcome?.outcome !== "stopped") return
          this.dispatch.takesStop(outcome.withdrawn)
          for (const id of outcome.withdrawn) this.takenBack?.(id)
        })
        .finally(() => {
          isOver = true
        })
    })
    await this.until("the Stop to be answered", () => isOver)
  }

  /** The answer to a Stop names this message as not run. */
  protected takenBack?(id: string): void

  conversation(): readonly Line[] {
    return this.lines
  }

  async end(): Promise<void> {
    await this.die()
    rmSync(this.root, { recursive: true, force: true })
  }
}

type Saves = "all" | "one" | "none"

/** Claude Code in a Legion pod: the bridge writes its input, and the launcher saves its files off the pod. */
class ClaudePodProgram extends ClaudeProgram implements OrderProgram {
  readonly #sockets = new Set<BridgeSocket>()
  readonly #saved = new Map<string, string>()
  #saves: Saves = "all"
  #bridge = this.#newBridge()
  #pods = 0

  #newBridge(): Bridge {
    return new Bridge(({ blocks, content, inputUuid }) => this.row(blocks ?? content, inputUuid))
  }

  protected override async boot(): Promise<void> {
    this.#saves = "all"
    this.#sockets.clear()
    this.#bridge = this.#newBridge()
    orderIo.openSocket = () => {
      const socket = new BridgeSocket((line, answer) => {
        this.calls += 1
        this.#bridge.take(line, answer)
      })
      this.#sockets.add(socket)
      return socket
    }
    await super.boot()
  }

  protected override door(): Door {
    const inbox = createInboxNotifier(INBOX)
    return {
      inbox,
      notifier: trackPaneCards(inbox, SESSION),
      claudeStop: { inboxSocket: INBOX, stopSocket: INBOX, inbox },
      hostRecords: {
        configDir: this.config,
        requiresKeeper: true,
        keeper: this.#keeper(),
        ready: async () => {
          await inbox.capabilities()
        },
      },
    }
  }

  protected override modAnswers(call: string): Promise<unknown> {
    throw new Error(`${call} is no call of a pod's session in these orders`)
  }

  protected override runningTurn(): string {
    return "a-turn-of-its-own"
  }

  #keeper(): ClaudeKeeper {
    this.#pods += 1
    const owner = { generation: String(this.#pods), owner: `pod-${this.#pods}` }
    const down = { kind: "unavailable", reason: "the launcher's store did not answer" } as const
    return {
      capability: async () => ({
        kind: "ready",
        sessionId: SESSION,
        ...owner,
        incarnation: `incarnation-${this.#pods}`,
        transcriptFile: this.transcript,
        recordsFile: this.records,
      }),
      save: async ({ rows, recordsThrough }) => {
        this.calls += 1
        if (this.#saves === "none") return down
        if (this.#saves === "one") this.#saves = "none"
        for (const path of [this.transcript, this.records]) this.#saved.set(path, textOf(path))
        return {
          kind: "committed",
          ...owner,
          rows,
          receipts: rows.map((row) => {
            if (row.location.kind !== "bytes") throw new Error("a Claude row is a byte range")
            const { binding, journal, location } = row
            return { binding, journal, frontier: location, fence: { kind: "keeper", ...owner } }
          }),
          ...(recordsThrough === undefined ? {} : { recordsThrough }),
        }
      },
      acknowledgeTakeover: async () => {
        this.calls += 1
        return this.#saves === "none" ? down : { kind: "committed" }
      },
    }
  }

  async turnStarts(): Promise<void> {
    this.#bridge.isBusy = true
    await this.quiet()
  }

  async turnEnds(): Promise<void> {
    this.#bridge.isBusy = false
    this.#bridge.run()
    await this.quiet()
  }

  toolRuns(): Promise<void> {
    throw new Error("a pod's Claude Code takes no message at a tool's end")
  }

  linkBreaks(): void {
    for (const socket of this.#sockets) socket.destroy()
    this.#sockets.clear()
  }

  storeFallsSilent(): void {
    this.#saves = "none"
  }

  storeSavesOneLine(): void {
    this.#saves = "one"
  }

  storeAnswers(): void {
    this.#saves = "all"
  }

  /** A new pod gets the files as the launcher saved them last; a new process in the same pod has them as they are. */
  async killAndStart(unsaved: "lost" | "kept"): Promise<void> {
    await this.die()
    if (unsaved === "lost") {
      for (const path of [this.transcript, this.records]) {
        const saved = this.#saved.get(path)
        if (saved === undefined && path === this.records) rmSync(path, { force: true })
        else writeFileSync(path, saved ?? "")
      }
      this.lines = textOf(this.transcript)
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => lineOf(claudeRowText(messageContent(line))))
    }
    await this.boot()
  }

  leave(): Promise<void> {
    throw new Error("a pod's Claude Code keeps its session")
  }

  comeBack(): Promise<void> {
    throw new Error("a pod's Claude Code keeps its session")
  }

  isSaved(names: readonly string[]): boolean {
    const saved = [...this.#saved.values()]
    return names.some((name) => saved.some((text) => text.includes(name)))
  }

  otherConversation(): readonly Line[] {
    return []
  }
}

type StoredAs = StoredKind | "a person's prompt"

/** Claude Code in a terminal: its mod writes the messages, and a person can change the session. */
class ClaudeTerminalProgram extends ClaudeProgram implements OrderProgram {
  /** The mod's own store, which outlives Claude Code. */
  readonly #modStore = new Map<string, unknown>()
  readonly #handoff = sessionHandoffFile(this.state, PLUGIN_PARENT)
  readonly #others: Shown[] = []
  #isAway = false
  #turn: string | undefined
  #turns = 0
  readonly #texts = new Map<string, string>()
  #claude: ModSession | undefined
  #writer: MessageWriter | undefined
  /** Prompts that a newer Claude Code holds until the turn's next request, or until the turn has ended. */
  #queue: { readonly text: string; readonly answer: (answer: PromptSubmitResult) => void }[] = []
  #storedAs: StoredAs = "card"
  readonly #isNewer: boolean

  constructor(dispatch: OrderDispatch, isNewer: boolean) {
    super(dispatch)
    this.#isNewer = isNewer
  }

  get #version(): string {
    return this.#isNewer ? MOD_TURN_PROMPT_CLAUDE_VERSION : MOD_MIN_CLAUDE_VERSION
  }

  protected override storedForm(
    content: unknown,
    row: { sessionId: string; uuid: string; at: number },
  ): object {
    const plain = super.storedForm(content, row)
    if (!this.#isNewer) return plain
    if (this.#storedAs === "a person's prompt")
      return { ...plain, origin: { kind: "plugin", name: MOD_PLUGIN_NAME, asUser: true } }
    return storedRow("2.1.358", this.#storedAs, { ...row, text: claudeRowText(content) })
  }

  readonly #engine: WriterHost = {
    append: async ({ message }) => {
      this.calls += 1
      const uuid = crypto.randomUUID()
      const line = this.#line(message.content, uuid)
      line.isNotice ||= line.text.startsWith("The person withdrew ")
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    submit: async ({ text, asUser, wait }) => {
      this.calls += 1
      if (wait === false)
        return await new Promise<PromptSubmitResult>((answer) => this.#queue.push({ text, answer }))
      queueMicrotask(() => {
        this.#prompted(text, asUser === true).catch((error: unknown) => {
          this.failure ??= error
        })
      })
      return { text }
    },
    storeGet: async (key) => this.#modStore.get(key),
    storeSet: async (key, value) => {
      this.#modStore.set(key, value)
    },
    storeDelete: async (key) => {
      this.#modStore.delete(key)
    },
    storeKeys: async () => [...this.#modStore.keys()],
  }

  #line(content: unknown, uuid: string, storedAs: StoredAs = "card"): Shown {
    this.#storedAs = storedAs
    const line = this.row(content, uuid, { sessionId: this.#isAway ? OTHER : SESSION })
    if (this.#isAway) this.#others.push(line)
    return line
  }

  protected override lineCount(): number {
    return super.lineCount() + this.#others.length
  }

  protected override async leavesToday(record: TodayRecord): Promise<string | undefined> {
    const uuid = await super.leavesToday(record)
    if (uuid !== undefined)
      this.#modStore.set(`message:${SESSION}:${record.event}`, { as: "row", uuid })
    return uuid
  }

  protected override async boot(): Promise<void> {
    this.#isAway = false
    this.#turn = undefined
    this.#queue = []
    appendFileSync(this.transcriptOf(OTHER), "")
    await writeSessionHandoff(this.#handoff, SESSION)
    await super.boot()
    this.inside(() => {
      this.#observe({ kind: "hello", sessionId: SESSION, claudeVersion: this.#version, interactive: true })
      this.#claude?.refreshStopState()
    })
    await this.quiet()
  }

  protected override door(claude: ModSession): Door {
    this.#claude = claude
    const attribute = (row: ModRowAttribution) =>
      attributeModRow(row, {
        sessionId: SESSION,
        attribute: (arrived) => claude.attributeRow(arrived),
        messageOf: (token) => claude.attributedMessage(token),
        warn: (text) => orderIo.say(text),
        stopping: () => false,
      })
    this.#writer = createMessageWriter({
      claudeVersion: () => this.#version,
      engine: () => this.#engine,
      send: (event) => this.#observe(event),
      sleep: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
      sessionId: () => (this.#isAway ? OTHER : SESSION),
      attribute,
    })
    const pane: TmuxPaneInput = {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current() || this.#turn === undefined) return false
        beforeWrite()
        void this.#endTurn("aborted")
        return true
      },
    }
    return {
      notifier: claudeNotifier(claude),
      claudeStop: { inboxSocket: undefined, stopSocket: undefined, tmux: { mod: claude, pane } },
      hostRecords: { configDir: this.config, requiresKeeper: false },
      handoffPid: PLUGIN_PARENT,
    }
  }

  /** Its line stays in the conversation, with the mod's note behind it that takes it back. */
  protected override takenBack(id: string): void {
    const words = this.#texts.get(id)
    if (words === undefined) return
    for (const line of this.lines) line.isNotice ||= line.text.endsWith(words)
  }

  #observe(event: ModEvent): void {
    this.calls += 1
    this.#claude?.observe(event)
    this.session?.observe(event)
  }

  protected override async modAnswers(call: string, args: unknown): Promise<unknown> {
    const writer = this.#writer
    if (writer === undefined) throw new Error("the mod has not started")
    switch (call) {
      case "session.recorded": {
        const { eventId } = args as ModCallArguments["session.recorded"]
        const uuid = await writer.recordedRow(this.#engine, eventId)
        return uuid === undefined ? {} : { uuid }
      }
      case "session.state":
        return {
          interactive: true,
          idle: writer.idle(),
          turnId: writer.turn(),
          unread: writer.unread(),
        }
      case "session.withdraw":
        return { armed: writer.withdraw(args as ModCallArguments["session.withdraw"]) }
      case "session.withdraw-cancel":
        return await writer.cancelWithdrawal(
          (args as ModCallArguments["session.withdraw-cancel"]).token,
        )
      case "session.message": {
        const input = args as ModCallArguments["session.message"]
        if (input.message.kind === "person")
          this.#texts.set(input.message.messageId, input.message.text)
        return await (input.eventId === undefined
          ? writer.writeMessage(this.#engine, input)
          : writer.writeOnce(this.#engine, input.eventId, input))
      }
      default:
        throw new Error(`${call} is no call of these orders`)
    }
  }

  /** A prompt of the mod becomes a row, as `hooks/mod.ts` sees it, unless its record cannot be saved. */
  async #enters(text: string, storedAs: "post" | "prompt" | "a person's prompt"): Promise<boolean> {
    const door = storedAs === "post" ? "delivery" : "prompt"
    const writer = this.#writer
    const claude = this.#claude
    if (writer === undefined || claude === undefined) return false
    const content = [{ type: "text" as const, text }]
    const origin = { kind: "plugin" as const, name: MOD_PLUGIN_NAME }
    const uuid = crypto.randomUUID()
    const claim = writer.claimRow(content, origin)
    if (claim?.attributionToken !== undefined) {
      const named = { token: claim.attributionToken, uuid, door, submitted: true }
      const saved = await claude.attributeRow({ ...named, phase: "before-next" }).catch(() => undefined)
      if (saved === undefined) {
        writer.rowRefused(claim)
        return false
      }
    }
    const line = this.#line(content, uuid, storedAs)
    if (claim?.stamp.wrote === "pointer") {
      line.isNotice = true
      line.text = "the mod quotes what the agent has not read yet"
    }
    this.#observe({
      kind: "append",
      at: this.now(),
      uuid,
      door,
      origin,
      message: { type: "user", role: "user", content },
      ...claim?.stamp,
      submitted: true as const,
    })
    return true
  }

  async #prompted(text: string, asUser: boolean): Promise<boolean> {
    if (!(await this.#enters(text, asUser ? "a person's prompt" : "prompt"))) return false
    this.#startTurn()
    this.#writer?.stepRequested()
    await this.#endTurn("answer")
    return true
  }

  /** The prompts that wait in Claude Code's own queue go on, each by `enter`, or are dropped. */
  async #empty(enter?: (text: string) => Promise<boolean>): Promise<void> {
    for (const { text, answer } of this.#queue.splice(0)) {
      if (enter === undefined) answer({ drop: "the prompt was removed from the queue before it ran" })
      else answer((await enter(text)) ? { text } : { drop: "a hook refused the row" })
    }
  }

  #startTurn(): void {
    this.#turns += 1
    const turnId = `terminal-turn-${this.#turns}`
    this.#turn = turnId
    this.#writer?.turnStarted(turnId)
    this.#observe({ kind: "turn-start", turnId })
  }

  async #endTurn(reason: "answer" | "aborted"): Promise<void> {
    const turnId = this.#turn
    if (turnId === undefined) return
    this.#turn = undefined
    if (reason === "aborted") await this.#empty()
    const stop = await this.#writer?.turnEnded(turnId, reason)
    this.#observe({
      kind: "turn-complete",
      turnId,
      stopReason: reason,
      ...(stop === undefined ? {} : { stop }),
    })
    this.#writer?.pointAtTurnEnd(turnId)
    await this.#empty((text) => this.#prompted(text, true))
  }

  protected override runningTurn(): string {
    if (this.#turn === undefined) throw new Error("no turn runs")
    return this.#turn
  }

  async turnStarts(): Promise<void> {
    this.inside(() => this.#startTurn())
    await this.quiet()
  }

  async turnEnds(): Promise<void> {
    await this.inside(() => this.#endTurn("answer"))
    await this.quiet()
  }

  async toolRuns(): Promise<void> {
    await this.inside(async () => {
      await this.#empty((text) => this.#enters(text, "post"))
      this.#writer?.stepRequested()
    })
    await this.quiet()
  }

  storeFallsSilent(): void {
    orderIo.refusesWrite = (path) => path === this.records
  }

  storeSavesOneLine(): void {
    let saved = 0
    orderIo.refusesWrite = (path) => path === this.records && saved++ > 0
  }

  storeAnswers(): void {
    orderIo.refusesWrite = () => false
  }

  async killAndStart(): Promise<void> {
    await this.die()
    await this.boot()
  }

  async #switchTo(session: string): Promise<void> {
    await this.inside(() => this.#endTurn("aborted"))
    orderIo.refusesWrite = () => false
    this.#isAway = session !== SESSION
    this.#writer?.conversationEnded()
    await writeSessionHandoff(this.#handoff, session)
    const stats = statSync(this.#handoff)
    for (const listener of this.life?.watchers.get(this.#handoff) ?? [])
      this.inside(() => listener(stats, stats))
    await this.quiet()
  }

  leave(): Promise<void> {
    return this.#switchTo(OTHER)
  }

  async comeBack(): Promise<void> {
    await this.#switchTo(SESSION)
    await this.opened()
  }

  override relay(): object | undefined {
    return this.#isAway ? undefined : super.relay()
  }

  isSaved(names: readonly string[]): boolean {
    const saved = [this.records, this.transcript].map(textOf)
    return names.some((name) => saved.some((text) => text.includes(name)))
  }

  otherConversation(): readonly Line[] {
    return this.#others
  }
}

const NOT_IN_A_POD: readonly Step[] = ["a tool runs", "turn ends unseen", "other session", "back"]

/** A crash loses none of the lines that Claude Code has written in a terminal. */
const NOT_IN_A_TERMINAL: readonly Step[] = [
  "turn ends unseen",
  "link breaks",
  "killed, unsaved lines kept",
]

export const claudeTerminalHost: OrderHost = {
  program: (dispatch) => new ClaudeTerminalProgram(dispatch, false),
  session: SESSION,
  steps: ORDER_STEPS.filter((step) => !NOT_IN_A_TERMINAL.includes(step)),
  command: { mark: "/", result: COMMAND_OUTPUT, meanwhile: " is still running: " },
  allows: {
    repeatAfterBreak: true,
    questionLostAtBreak: true,
    unreadCountsAsSeen: true,
    waitingMailMovesAtStop: false,
    takesSendsOneByOne: false,
    hiddenRetryUntold: true,
  },
}

/** A Claude Code of 2.1.333 or later, where a message goes into the turn that runs. */
export const claudeNewerTerminalHost: OrderHost = {
  ...claudeTerminalHost,
  program: (dispatch) => new ClaudeTerminalProgram(dispatch, true),
}

export const claudePodHost: OrderHost = {
  program: (dispatch) => new ClaudePodProgram(dispatch),
  session: SESSION,
  steps: ORDER_STEPS.filter((step) => !NOT_IN_A_POD.includes(step)),
  command: { mark: "/", result: COMMAND_OUTPUT, meanwhile: " is still running: " },
  allows: {
    repeatAfterBreak: true,
    questionLostAtBreak: true,
    unreadCountsAsSeen: false,
    waitingMailMovesAtStop: false,
    takesSendsOneByOne: false,
    hiddenRetryUntold: true,
  },
}
