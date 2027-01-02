import { afterEach, jest } from "bun:test"
import { once } from "node:events"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import { EnvoyApiError } from "@legion/envoy-client/transport"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { turn as nextTurn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  type ModCallArguments,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModTurnReason,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { claudeMailHarness } from "../src/claude-mail-harness"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordRuntime,
  type DeliveryRecords,
} from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeRowText } from "../src/claude-rows"
import { claudeHostRecordsFile } from "../src/claude-session"
import type { ProcessIdentity } from "../src/codex/codex-process-reads"
import {
  type ChannelSessionOptions,
  claudeTurnStopParts,
  startChannelSession,
  terminalNotifier,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { withHostFileLock } from "../src/host-file-records"
import { createInboxNotifier } from "../src/legion-inbox"
import { createModSeat } from "../src/mod-holder"
import { ModRequestLateError } from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import type { NativeSessionOptions } from "../src/native-channel"
import { NO_CONNECTION } from "../src/native-stream"
import {
  forgetNotesOf,
  noteClearedSession,
  SessionIdentity,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import { createUserTurnRouter, type TellSession } from "../src/user-turn-router"
import {
  type FakeClient,
  FakeNats,
  noInterest,
  optionsWithoutRecords,
  recordingClient,
  sessionOptions,
  storeCalls,
} from "./channel-session-harness"
import { personPostFrame, personSendFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"
import { wholeLines } from "./whole-lines"

export const SESSION = "33333333-3333-4333-8333-333333333333"
export const MESSAGE = "44444444-4444-4444-8444-444444444444"
export const ELSEWHERE = "55555555-5555-4555-8555-555555555555"
export const WORDS = "ship the release and tell me when it is out"
export const sideAnswer = (question: string): string => `the side answer to: ${question}`
export const PEOPLE = { sessionId: SESSION, journalId: SESSION }
const REFUSED_TAKE_MS = 1_000
const STOP_NOTE = "The person withdrew "

export type Host = "the bridge of a pod" | "a terminal"
export const HOSTS: Host[] = ["the bridge of a pod", "a terminal"]

export type Harness =
  | "writes its row"
  | "has not written it"
  | "wrote it and has not named its row"
  | "took it and lost its row"
  | "left its row out"
  | "refuses its row"
  | "wrote it as a step began"
  | "wrote it as a step began and has not named its row"
  | "wrote it behind a busy reply"
  | "answers its write late"
  | "fails its write"

const running = new Map<{ readonly kill: () => Promise<void> }, ReturnType<typeof storeCalls>>()
afterEach(async () => {
  for (const process of [...running.keys()].reverse()) await process.kill()
})

const directories = temporaryDirectories("stopped-session")
const socketPrefix = "stopped-session-inbox"
const sockets = temporaryDirectories(socketPrefix, {
  root: socketRoot("claude-stop-told.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${socketPrefix}-XXXXXX`, "inbox.sock")),
  ),
})

export const personMail = (
  mail: {
    readonly id?: string
    readonly attempt?: number
    readonly body?: string
    readonly issuedAt?: number
    readonly mode?: "aside" | "btw" | "steer"
    readonly post?: boolean
    readonly editedAt?: string
  } = {},
): string => {
  const { id = MESSAGE } = mail
  const frame = {
    session: SESSION,
    eventId: `event-${id === MESSAGE ? "" : `${id}-`}${mail.attempt ?? 1}`,
    body: mail.body ?? WORDS,
    ...(mail.attempt === undefined ? {} : { attempt: mail.attempt }),
    ...(mail.mode === undefined ? {} : { mode: mail.mode }),
  }
  const { editedAt } = mail
  const correction =
    editedAt === undefined ? {} : { eventId: "event-edited", dedupeKey: "edited", editedAt }
  return mail.post === true
    ? personPostFrame({ ...frame, postId: id, ...correction })
    : personSendFrame({ ...frame, messageId: id, issuedAt: mail.issuedAt ?? Date.now() })
}

export class Machine {
  readonly configDir = directories()
  readonly stateDirectory = directories()
  readonly asked: string[] = []
  answersWaitFor: Promise<void> | undefined
  dispatch = new RecordedDispatch()
  takenMsAgo = 0
  startedBy: ProcessIdentity | undefined

  constructor() {
    this.dispatch.oncePerMessage = true
  }

  transcript(session: string): string {
    return join(this.configDir, "projects", "workspace", `${session}.jsonl`)
  }

  async create(): Promise<this> {
    await mkdir(join(this.configDir, "projects", "workspace"), { recursive: true })
    for (const session of [SESSION, ELSEWHERE]) await writeFile(this.transcript(session), "")
    return this
  }

  async row(session: string, uuid: string, content: unknown): Promise<void> {
    const path = this.transcript(session)
    const last = (await wholeLines(path)).at(-1)
    const parentUuid =
      last === undefined ? null : (JSON.parse(last) as { readonly uuid: string }).uuid
    const message = { role: "user", content }
    const timestamp = new Date().toISOString()
    const row = { type: "user", sessionId: session, uuid, parentUuid, timestamp, message }
    await appendFile(path, `${JSON.stringify(row)}\n`)
  }

  async texts(session = SESSION): Promise<readonly string[]> {
    return (await wholeLines(this.transcript(session)))
      .map((line) => JSON.parse(line) as { readonly message: { readonly content: unknown } })
      .map(({ message }) => claudeRowText(message.content))
  }

  async shown(words = WORDS, session = SESSION): Promise<number> {
    return (await this.texts(session)).filter(
      (text) => text.includes(words) && !text.startsWith(STOP_NOTE),
    ).length
  }

  async stopNotes(): Promise<number> {
    return (await this.texts()).filter((text) => text.startsWith(STOP_NOTE)).length
  }

  #records(binding = PEOPLE) {
    return createClaudeHostRecords({ binding, configDir: this.configDir })
  }

  async outcome(attempt = 1): Promise<string | undefined> {
    return (await this.completions())
      .filter(({ identity }) => identity.person?.attempt === attempt)
      .at(-1)?.outcome.kind
  }

  async #view(session = SESSION) {
    const binding = { sessionId: session, journalId: session }
    const read = await this.#records(binding).read(binding)
    if (read.kind === "unavailable") throw new Error(read.reason)
    return read.kind === "found" ? read.value : undefined
  }

  async queueOutcomes() {
    const attributions = (await this.#view())?.personAttributions.values() ?? []
    return Array.from(attributions, ({ queueOutcome }) => queueOutcome)
  }

  async completions(session = SESSION) {
    return (await this.#view(session))?.completions ?? []
  }

  async owed() {
    return (await this.#view())?.owed ?? []
  }

  async follows(): Promise<readonly string[]> {
    const view = await this.#view()
    return view === undefined ? [] : (savedFollows(view).state?.topics ?? [])
  }

  async openChanges() {
    return [...((await this.#view())?.native.changes.values() ?? [])]
  }

  async notices(): Promise<readonly string[]> {
    return [...((await this.#view())?.native.noticeIds ?? [])]
  }

  async begun(raw: string, ...steps: readonly ("queued" | "started" | "withdrawn")[]) {
    const runtime = createClaudeRecordRuntime({ binding: PEOPLE, records: this.#records() })
    const rendered = renderInbound(raw, SESSION, legacyAgentSubject(SESSION))
    const identity = frameIdentity(PEOPLE.sessionId, rendered)
    const command = rendered.delivery?.body ?? ""
    await runtime.append([
      runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
      runtime.record("acceptance-attempt", {
        identity,
        acceptedAt: runtime.now() - this.takenMsAgo,
      }),
      ...steps.map((step) =>
        step === "withdrawn"
          ? runtime.record("completion", {
              identity,
              confirmation: "confirmed",
              outcome: { kind: step, shown: false, reason: "a Stop withdrew the message" },
            })
          : runtime.record("command-state", {
              identity,
              command,
              state: step,
              ...(step === "started" ? { process: this.startedBy } : {}),
            }),
      ),
    ])
    await runtime.close()
  }

  async forgetOutcomes(): Promise<void> {
    const file = claudeHostRecordsFile(this.configDir, SESSION)
    const lines = (await readFile(file, "utf8")).split("\n")
    await writeFile(file, lines.filter((line) => !line.includes('"kind":"completion"')).join("\n"))
  }
}

type SavedBatch = Parameters<DeliveryRecords["append"]>[1]

interface Opening {
  refuses: "nothing" | "saves" | "everything"
  beforeSave?: (batch: SavedBatch) => Promise<void>
}

function throughOutages(records: DeliveryRecords, opening: Opening): DeliveryRecords {
  const down = { kind: "unavailable", reason: "the records' store did not answer" } as const
  const unless =
    <Args extends readonly unknown[], Answer>(
      refused: readonly Opening["refuses"][],
      call: ((...args: Args) => Promise<Answer>) | undefined,
    ) =>
    async (...args: Args): Promise<Answer | typeof down> => {
      if (call === undefined) throw new Error("Claude Code's records have each call")
      return refused.includes(opening.refuses) ? down : await call(...args)
    }
  const saves = ["saves", "everything"] as const
  const reads = ["everything"] as const
  return {
    capability: records.capability,
    read: unless(reads, records.read),
    findRow: unless(reads, records.findRow),
    findRepeat: unless(reads, records.findRepeat),
    confirmRow: unless(reads, records.confirmRow),
    prepareCard: unless(reads, records.prepareCard),
    findChangedRow: unless(reads, records.findChangedRow),
    findNamedRow: unless(reads, records.findNamedRow),
    isFirstStart: unless(reads, records.isFirstStart),
    isUnread: unless(reads, records.isUnread),
    append: unless(saves, async (...[binding, batch]: Parameters<DeliveryRecords["append"]>) => {
      await opening.beforeSave?.(batch)
      return await records.append(binding, batch)
    }),
    appendIf: unless(saves, async (...asked: Parameters<DeliveryRecords["appendIf"]>) => {
      await opening.beforeSave?.(asked[1])
      return await records.appendIf(...asked)
    }),
    recordPersonAttempt: unless(saves, records.recordPersonAttempt),
    refusePersonAttempt: unless(saves, records.refusePersonAttempt),
    recordPersonAttribution: unless(saves, records.recordPersonAttribution),
  }
}

type Part = "the process" | "the plugin"

interface BridgeLink {
  readonly lose: (abilities: "given" | "withheld") => Promise<void>
  readonly giveAbilities: () => void
  readonly withdraw: () => void
  readonly echo: () => Promise<void>
  readonly drop: () => void
  readonly send: () => Promise<void>
  readonly copies: () => number
}

type Entered = "written" | "refused" | "failed" | "nothing" | "a prompt that waits"

interface Claude {
  readonly options: Pick<ChannelSessionOptions, "claudeStop" | "notifier"> & {
    readonly router: ReturnType<typeof routing>
  }
  readonly holds: () => boolean
  readonly link?: BridgeLink
  readonly mod?: ModSession
  readonly startTurn: () => string
  readonly endTurn: (reason?: ModTurnReason) => Promise<void>
  readonly escapeAsAStepBegins?: () => Promise<void>
  readonly changeMod?: () => void
  readonly endSession?: () => void
  readonly passModTime?: () => void
  readonly reachLimit?: () => void
  readonly reachOpenLimits?: () => void
  readonly answersLate?: () => void
  readonly writeLostRow: () => Promise<void>
  readonly nextPlugin?: (around: Around) => Claude
  readonly refreshStopState?: () => void
  readonly given?: () => ModCallArguments["session.message"]["message"]["kind"] | undefined
  readonly entered?: () => Promise<Entered>
  readonly asksToWrite?: (door: "before-write" | "before-next") => Promise<ModRowAttributionAnswer>
  readonly end: (part: Part) => void
}

interface Around {
  readonly machine: Machine
  readonly identity: SessionIdentity
  readonly harness: () => Harness
  readonly refusesStopNote: () => boolean
  readonly atStop: () => Promise<void>
  readonly handOver: () => Promise<void> | undefined
  readonly lineHeld: (text: string) => Promise<void>
  readonly losesTakeBack: () => boolean
  readonly savesPrompts: () => boolean
  readonly claudeVersion: string
  readonly lateRowMs: number | undefined
  readonly dispatch: NonNullable<ChannelSessionOptions["dispatch"]>
  readonly ran: string[]
  readonly prompts: string[]
  readonly writtenFor: (string | undefined)[]
  readonly command: () => Promise<string>
}

type RouterOptions = Parameters<typeof createUserTurnRouter>[0]

const routing =
  (around: Around, session: RouterOptions["session"], inbox?: RouterOptions["inbox"]) =>
  (
    state: RouterOptions["state"],
    reply: RouterOptions["reply"],
    taken: RouterOptions["taken"],
    tell: TellSession,
    records?: ClaudeRecordRuntime,
  ) =>
    createUserTurnRouter({
      ...NO_TRANSCRIPT,
      state,
      reply,
      taken,
      session,
      dispatch: around.dispatch,
      sessionId: () => around.identity.id,
      tell,
      ...(records === undefined ? {} : { records }),
      ...(inbox === undefined ? {} : { inbox }),
      ...(around.lateRowMs === undefined ? {} : { lateRowMs: around.lateRowMs }),
      refreshSettings: () => undefined,
      effortPicked: () => undefined,
      warn: () => undefined,
    })

async function forkAnswer({ asked, answersWaitFor }: Machine, args: unknown) {
  const { prompt } = args as ModCallArguments["model.fork"]
  asked.push(prompt)
  await answersWaitFor
  return { isAnswered: true, text: sideAnswer(prompt) }
}

async function bridge(first: Around): Promise<Claude> {
  const { machine, identity } = first
  let { harness } = first
  interface Line {
    readonly id: string
    readonly kind?: string
    readonly content: string
    readonly inputUuid?: string
    readonly message?: string
    readonly repeats?: string
  }
  const firstInput = ({ repeats, inputUuid }: Line): string | undefined => repeats ?? inputUuid
  const held: { readonly line: Line; answer: (fields: object) => void }[] = []
  const received = new Set<string>()
  const given = new Set<Line>()
  const confirmed = new Set<string | undefined>()
  const run = async (line: Line, answer: (fields: object) => void): Promise<void> => {
    await machine.row(identity.id, line.inputUuid ?? crypto.randomUUID(), line.content)
    confirmed.add(firstInput(line))
    answer({ ok: true })
  }
  let lost: Line | undefined
  let turns = 0
  const path = join(sockets(), "inbox.sock")
  const connections = new Set<Socket>()
  let offers = 0
  let gives = true
  const withheld: (() => void)[] = []
  let handed = 0
  let copies = 0
  const take = async (line: Line, answer: (fields: object) => void): Promise<void> => {
    if (line.kind === "capabilities") {
      offers += 1
      const offer = (): void =>
        answer({ ok: true, capabilities: { inputUuid: true, correlatedAnswers: true } })
      if (gives) offer()
      else withheld.push(offer)
      return
    }
    if (line.kind === "stop") {
      lost = held[0]?.line
      const withdrawn: string[] = []
      const withdrawnInputs: string[] = []
      const staying: typeof held = []
      for (const input of held.splice(0)) {
        const { message, repeats } = input.line
        if (message === undefined) {
          staying.push(input)
          continue
        }
        const own = firstInput(input.line)
        const mayRun =
          (repeats !== undefined && !received.has(repeats)) ||
          [...given].some((other) => other === input.line || firstInput(other) === own)
        if (!mayRun) {
          withdrawn.push(message)
          if (own !== undefined) withdrawnInputs.push(own)
        }
        const code = mayRun ? "not_known" : "withdrawn"
        input.answer({ ok: false, code, error: "stopped by a test" })
      }
      answer({ ok: true, outcome: "stopped", withdrawn, withdrawnInputs })
      for (const input of staying) await run(input.line, input.answer)
      return
    }
    copies += 1
    if (line.inputUuid !== undefined) received.add(line.inputUuid)
    if (line.repeats !== undefined && confirmed.has(line.repeats)) {
      answer({ ok: false, code: "repeat_pending", error: "Claude Code confirmed the message" })
      return
    }
    const waiting = held.find(
      (input) =>
        line.repeats !== undefined &&
        !given.has(input.line) &&
        firstInput(input.line) === line.repeats,
    )
    if (waiting !== undefined) {
      waiting.answer({ ok: false, code: "repeat_pending", error: "a later copy took its place" })
      waiting.answer = answer
      return
    }
    if (harness() === "writes its row") {
      await run(line, answer)
      return
    }
    if (harness() === "took it and lost its row") given.add(line)
    held.push({ line, answer })
  }
  const server = createServer((socket) => {
    connections.add(socket)
    socket.on("error", () => undefined)
    socket.setEncoding("utf8")
    let buffered = ""
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as Line
        buffered = buffered.slice(end + 1)
        void take(line, (fields) => {
          socket.write(`${JSON.stringify({ id: line.id, ...fields })}\n`)
        })
      }
    })
  })
  server.listen(path)
  await once(server, "listening")
  const mod = modSession({
    link: {
      connected: () => true,
      async request(call, args) {
        if (call !== "model.fork") throw new Error("the bridge must deliver a person's message")
        return (await forkAnswer(machine, args)) as never
      },
    },
    warn: () => undefined,
  })
  const send = async (): Promise<void> => {
    for (const { line, answer } of held.splice(0)) await run(line, answer)
  }
  const refuse = (fields: { readonly error: string; readonly code?: string }): void => {
    for (const { answer } of held.splice(0)) answer({ ok: false, ...fields })
  }
  const plugin = (around: Around): Claude => {
    harness = around.harness
    const inbox = createInboxNotifier(path)
    return {
      options: {
        notifier: inbox,
        claudeStop: { inboxSocket: path, stopSocket: path, inbox },
        router: routing(around, mod, (input) => {
          handed += 1
          return inbox.notification(input)
        }),
      },
      holds: () => held.length > 0 || (withheld.length > 0 && handed > 0),
      link: {
        async lose(abilities) {
          const earlier = offers
          gives = abilities === "given"
          for (const socket of connections) socket.destroy()
          connections.clear()
          await until("the plugin to open its next link to the bridge", () => {
            void inbox.capabilities().catch(() => undefined)
            return offers > earlier
          })
        },
        giveAbilities() {
          gives = true
          for (const offer of withheld.splice(0)) offer()
        },
        withdraw: () =>
          refuse({ code: "withdrawn", error: "withdrawn by a stop of another client" }),
        drop: () => refuse({ error: "Claude Code ended the step without taking the delivery" }),
        send,
        async echo() {
          const line = held.shift()?.line
          if (line === undefined) throw new Error("the bridge holds no message")
          await machine.row(identity.id, line.inputUuid ?? crypto.randomUUID(), line.content)
          confirmed.add(firstInput(line))
        },
        copies: () => copies,
      },
      startTurn: () => `bridge-turn-${++turns}`,
      endTurn: async () => undefined,
      async writeLostRow() {
        if (lost?.inputUuid === undefined) throw new Error("the bridge lost no row")
        await machine.row(identity.id, lost.inputUuid, lost.content)
      },
      nextPlugin: plugin,
      end(part) {
        if (part === "the process") server.close()
        for (const socket of connections) socket.destroy()
        connections.clear()
      },
    }
  }
  return plugin(first)
}

function terminal(around: Around): Claude {
  const { machine, identity } = around
  let turns = 0
  let turn: string | undefined
  let lost: { readonly uuid: string; readonly content: unknown } | undefined
  let waiting: PromiseWithResolvers<void> | undefined
  let takenAs: Harness | undefined
  let token: string | undefined
  let given: ModCallArguments["session.message"]["message"]["kind"] | undefined
  let entering: Promise<Entered> = Promise.resolve("nothing")
  const prompted = Promise.withResolvers<Entered>()
  let isOnItsWay = false
  const sleeping: (() => void)[] = []
  const limits = new Set<() => Promise<void>>()
  const late = Promise.withResolvers<void>()
  const savePrompt = async (text: string): Promise<void> => {
    const content = [{ type: "text", text }]
    const claim = writer.claimRow(content)
    if (claim === undefined) throw new Error("the mod waits for no row with these words")
    const uuid = crypto.randomUUID()
    const row = { uuid, door: "prompt" } as const
    const named = claim.name?.token
    if (named !== undefined) {
      await session.attributeRow({ ...row, token: named, submitted: true, phase: "before-next" })
    }
    await machine.row(identity.id, uuid, content)
    writer.rowStored(claim, uuid)
    session.observe({
      ...row,
      kind: "append",
      at: Date.now(),
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME, asUser: true },
      message: { type: "user", role: "user", content },
      ...claim.stamp,
    })
  }
  const engine: WriterHost = {
    async append({ message }) {
      if (around.refusesStopNote() && claudeRowText(message.content).startsWith(STOP_NOTE)) {
        return { deny: "Claude Code refused the note" }
      }
      await around.lineHeld(claudeRowText(message.content))
      const harness = around.harness()
      if (harness === "refuses its row") return { deny: "Claude Code refused the row" }
      if (harness === "fails its write") throw new Error("the session is busy")
      if (harness === "answers its write late") {
        takenAs = harness
        await late.promise
      }
      const uuid = crypto.randomUUID()
      if (harness === "left its row out") takenAs = harness
      else if (harness === "took it and lost its row") lost = { uuid, content: message.content }
      else await machine.row(identity.id, uuid, message.content)
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    async submit({ text }) {
      around.prompts.push(text)
      prompted.resolve("a prompt that waits")
      const isLate = around.harness() === "answers its write late"
      if (isLate) {
        takenAs = around.harness()
        await late.promise
      }
      if (isLate || around.savesPrompts()) await savePrompt(text)
      return { text }
    },
    rowStands: async (uuid) =>
      (await readFile(machine.transcript(identity.id), "utf8")).includes(uuid),
    placeOf: async () => undefined,
    storeGet: async () => undefined,
    storeSet: async () => undefined,
    storeDelete: async () => undefined,
    storeKeys: async () => [],
  }
  const attribute = async (row: ModRowAttribution) => {
    if (row.phase === "after-write" && around.harness().endsWith("has not named its row")) {
      if (around.harness() !== "wrote it and has not named its row") writer.stepBegins()
      waiting = Promise.withResolvers()
      await waiting.promise
    }
    const answer = await session.attributeRow(row)
    if (row.phase === "before-write" && around.harness() === "has not written it") {
      waiting = Promise.withResolvers()
      await waiting.promise
    } else if (row.phase === "after-write" && around.harness() === "took it and lost its row") {
      writer.stepBegins()()
      takenAs = around.harness()
    } else if (row.phase === "after-write" && around.harness() === "wrote it as a step began") {
      writer.stepBegins()
      takenAs = around.harness()
    }
    return answer
  }
  const endedSessions = new Set<string>()
  let lastEnded: string | undefined
  const newWriter = () =>
    createMessageWriter({
      claudeVersion: () => around.claudeVersion,
      engine: () => engine,
      send: (event) => session.observe(event),
      sleep: () => new Promise((resolve) => sleeping.push(resolve)),
      sessionId: () => identity.id,
      isSessionOver: async (sessionId) =>
        sessionId === lastEnded || (sessionId !== identity.id && endedSessions.has(sessionId)),
      attribute,
    })
  let writer = newWriter()
  const seat = createModSeat(() => session.modGivenUp())
  const session: ModSession = modSession({
    sessionId: () => identity.id,
    link: {
      connected: () => true,
      async request(call, args, options) {
        options?.takenBy?.(seat.holder)
        const answer = async (): Promise<unknown> => {
          switch (call) {
            case "session.recorded":
              return {}
            case "session.state":
              return {
                interactive: true,
                idle: turn === undefined,
                turnId: turn,
                unread: writer.unread(),
              }
            case "session.withdraw":
              return { armed: writer.withdraw(args as ModCallArguments["session.withdraw"]) }
            case "session.withdraw-cancel": {
              const { token } = args as ModCallArguments["session.withdraw-cancel"]
              return await writer.cancelWithdrawal(token)
            }
            case "session.take-back":
              if (around.losesTakeBack()) throw new Error("the answer to a take-back was lost")
              return { end: writer.takeBack(args as ModCallArguments["session.take-back"]) }
            case "session.message": {
              const input = args as ModCallArguments["session.message"]
              around.writtenFor.push(input.sessionId)
              const name = input.eventId ?? input.recordName
              const onItsWay = around.handOver()
              isOnItsWay = onItsWay !== undefined
              await onItsWay
              isOnItsWay = false
              token = input.attributionToken
              if (token !== undefined) given = input.message.kind
              const answered =
                name === undefined
                  ? writer.writeMessage(engine, input)
                  : writer.writeOnce(engine, name, input)
              entering = answered.then(
                ({ deny }) => (deny === undefined ? "written" : "refused"),
                () => "failed",
              )
              const limit = Promise.withResolvers<never>()
              const reach = async (): Promise<void> => {
                if ((await options?.isStillAtWork?.()) === true) return
                limit.reject(new ModRequestLateError("the mod did not answer in time"))
              }
              limits.add(reach)
              return await Promise.race([answered, limit.promise]).finally(() =>
                limits.delete(reach),
              )
            }
            case "model.fork":
              return await forkAnswer(machine, args)
            case "command.run": {
              const { command } = args as ModCallArguments["command.run"]
              around.ran.push(command)
              await machine.answersWaitFor
              return { text: await around.command() }
            }
            default:
              throw new Error(`${call} is no call of this test`)
          }
        }
        return (await answer()) as never
      },
    },
    warn: () => undefined,
  })
  const requests = setInterval(() => {
    if (turn !== undefined && around.harness() === "writes its row") writer.stepBegins()()
  }, 10)
  return {
    options: {
      notifier: terminalNotifier(session),
      claudeStop: {
        inboxSocket: undefined,
        stopSocket: undefined,
        tmux: {
          mod: session,
          pane: {
            verify: async () => undefined,
            async key(_, { ready, current, beforeWrite }) {
              if (!(await ready()) || !current() || turn === undefined) return false
              await around.atStop()
              beforeWrite()
              const turnId = turn
              void writer.turnEnded(turnId, "aborted").then((stop) => {
                session.observe({
                  kind: "turn-complete",
                  turnId,
                  stopReason: "aborted",
                  ...(stop === undefined ? {} : { stop }),
                })
                waiting?.resolve()
                waiting = undefined
              })
              return true
            },
          },
        },
      },
      router: routing(around, session),
    },
    holds: () => takenAs === around.harness() || waiting !== undefined || isOnItsWay,
    mod: session,
    given: () => given,
    async entered() {
      await nextTurn()
      return await Promise.race([entering, prompted.promise])
    },
    async asksToWrite(door) {
      if (token === undefined) throw new Error("the mod got no message with a token")
      return await session.attributeRow(
        door === "before-write"
          ? { token, door: "note", phase: door }
          : { token, uuid: crypto.randomUUID(), door: "prompt", submitted: true, phase: door },
      )
    },
    startTurn() {
      turn = `terminal-turn-${++turns}`
      writer.turnStarted(turn)
      writer.stepBegins()()
      writer.modelAnswered()
      session.observe({
        kind: "hello",
        sessionId: identity.id,
        claudeVersion: "2.1.311",
        interactive: true,
      })
      session.observe({ kind: "turn-start", turnId: turn })
      return turn
    },
    async endTurn(reason: ModTurnReason = "answer") {
      if (turn === undefined) throw new Error("the terminal runs no turn")
      const turnId = turn
      turn = undefined
      await writer.turnEnded(turnId, reason)
      session.observe({ kind: "turn-complete", turnId, stopReason: reason })
      writer.pointAtTurnEnd(turnId)
    },
    async escapeAsAStepBegins() {
      if (turn === undefined) throw new Error("the terminal runs no turn")
      const turnId = turn
      turn = undefined
      writer.stepBegins()
      await writer.turnEnded(turnId, "aborted")
      session.observe({ kind: "turn-complete", turnId, stopReason: "aborted" })
    },
    changeMod() {
      writer = newWriter()
      seat.givesUp()
    },
    endSession() {
      writer.sessionEnded()
      endedSessions.add(identity.id)
      lastEnded = identity.id
    },
    passModTime() {
      for (const wake of sleeping.splice(0)) wake()
    },
    reachLimit() {
      const [oldest] = limits
      if (oldest === undefined) throw new Error("the mod has no open message request")
      void oldest()
    },
    reachOpenLimits() {
      for (const reach of limits) void reach()
    },
    answersLate: () => late.resolve(),
    async writeLostRow() {
      if (lost === undefined) throw new Error("the terminal lost no row")
      await machine.row(identity.id, lost.uuid, lost.content)
    },
    refreshStopState: session.refreshStopState,
    end: () => clearInterval(requests),
  }
}

export async function claudeProcess(
  host: Host,
  machine: Machine,
  options: {
    readonly heartbeatMs?: number
    readonly command?: () => Promise<string>
    readonly claudeVersion?: string
    readonly lateRowMs?: number
    readonly claudeStartedAt?: number
    readonly clockOffset?: () => number
    readonly keepsRecords?: boolean
    readonly plugin?: Claude["nextPlugin"]
    readonly native?: (harness: NativeSessionOptions["harness"]) => NativeSessionOptions
    readonly client?: Partial<FakeClient>
    readonly startsAs?: string
    readonly reads?: string
    readonly handoffPid?: number
  } = {},
) {
  let harness: Harness = "writes its row"
  let refusesStopNote = false
  let atStop: () => Promise<void> = async () => undefined
  let handOver: PromiseWithResolvers<void> | undefined
  let losesTakeBack = false
  let savesPrompts = false
  let lineHeld: (text: string) => Promise<void> = async () => undefined
  const { dispatch } = machine
  const token = fixtureSecret("dsp")
  const service = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      const { method, headers } = request
      const init = { method, headers, body: await request.text() }
      return (
        (await dispatch.answer(new URL(request.url), init)) ??
        Response.json({ code: "NOT_FOUND", error: "no route of this test" }, { status: 404 })
      )
    },
  })
  const configPath = join(directories(), "envoy.json")
  await writeFile(
    configPath,
    JSON.stringify({ dispatch: { serverUrl: service.url.origin, token } }),
  )
  const configFile = sessionConfigFile("claude", { ENVOY_CONFIG_FILE: configPath })
  const identity = new SessionIdentity(options.startsAs ?? SESSION, "/tmp")
  const ran: string[] = []
  const prompts: string[] = []
  const writtenFor: (string | undefined)[] = []
  const around: Around = {
    machine,
    identity,
    harness: () => harness,
    refusesStopNote: () => refusesStopNote,
    atStop: () => atStop(),
    handOver: () => handOver?.promise,
    lineHeld: (text) => lineHeld(text),
    losesTakeBack: () => losesTakeBack,
    savesPrompts: () => savesPrompts,
    claudeVersion: options.claudeVersion ?? MOD_MIN_CLAUDE_VERSION,
    lateRowMs: options.lateRowMs,
    dispatch: (ms) =>
      userTurnDispatchClient(
        identity,
        configFile,
        dispatch.refusesTakes === undefined ? ms : Math.min(ms, REFUSED_TAKE_MS),
      ),
    ran,
    prompts,
    writtenFor,
    command: options.command ?? (async () => "it ran"),
  }
  const claude =
    options.plugin?.(around) ?? (host === "a terminal" ? terminal(around) : await bridge(around))
  let turn = claude.startTurn()
  const { handoffPid = process.pid } = options
  const handoff = sessionHandoffFile(machine.stateDirectory, handoffPid)
  await writeSessionHandoff(handoff, options.reads ?? SESSION)
  const nats = new FakeNats()
  const openings: Opening[] = []
  const store = storeCalls()
  let refusesRegistrations = false
  let refusesOpening = false
  let refusedOpenings = 0
  let refusedRegistrations = 0
  let acceptedAfterRefusal = 0
  let openingHeld: () => Promise<void> = async () => undefined
  let lockTried: () => void = () => undefined
  const shared = {
    ...claude.options,
    connection: nats,
    configFile,
    dispatch: around.dispatch,
    ...(options.clockOffset === undefined ? {} : { clockOffset: options.clockOffset }),
    handoffPid,
    registrationSettleMs: 50,
    heartbeatMs: options.heartbeatMs ?? 60_000,
    client: recordingClient([], {
      async subscribe({ sessionID }) {
        if (!refusesRegistrations) {
          if (refusedRegistrations > 0) acceptedAfterRefusal += 1
          return noInterest(sessionID)
        }
        refusedRegistrations += 1
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener/v1/interests/subscribe",
          status: 409,
          responseBody: JSON.stringify({ error: "the listener takes no session" }),
        })
      },
      ...options.client,
    }),
    ...(options.native === undefined || claude.mod === undefined
      ? {}
      : { native: options.native(claudeMailHarness(claude.mod)), connection: NO_CONNECTION }),
  }
  const session = await startChannelSession(
    options.keepsRecords === false
      ? optionsWithoutRecords(identity, machine.stateDirectory, shared)
      : sessionOptions(identity, machine.stateDirectory, {
          ...shared,
          hostRecords: {
            file: (sessionId) => claudeHostRecordsFile(machine.configDir, sessionId),
            async open({ binding, listenerTopics, steps }) {
              await openingHeld()
              if (refusesOpening) {
                refusedOpenings += 1
                return { kind: "unavailable", reason: "the records' store did not open" }
              }
              const { configDir } = machine
              const records = createClaudeHostRecords({
                binding,
                claudeStartedAt: options.claudeStartedAt,
                configDir,
                steps: {
                  ...steps,
                  check() {
                    lockTried()
                    steps.check()
                  },
                },
              })
              const view = await takeOverClaudeRecords({
                binding,
                records,
                stateDirectory: machine.stateDirectory,
                listenerTopics,
              })
              if (view.kind !== "found") return view
              const opening: Opening = { refuses: "nothing" }
              openings.push(opening)
              return {
                kind: "found",
                value: { records: throughOutages(store.of(records), opening), view: view.value },
              }
            },
          },
        }),
    claudeTurnStopParts,
  )
  claude.refreshStopState?.()
  await nextTurn()
  const holdSave = (isHeld: (record: SavedBatch[number]) => boolean) => {
    const opening = openings.at(-1)
    if (opening === undefined) throw new Error("the session has no records open")
    const reached = Promise.withResolvers<void>()
    const letIn = Promise.withResolvers<void>()
    opening.beforeSave = async (batch) => {
      if (!batch.some(isHeld)) return
      reached.resolve()
      await letIn.promise
    }
    return { reached: reached.promise, letIn: letIn.resolve }
  }
  let relayed = 0
  const switchTo = async (next: string): Promise<void> => {
    await writeSessionHandoff(handoff, next)
    await until(`the relay of ${next} to open`, () => nats.subscriptions.has(deliverSubject(next)))
  }
  const live = {
    ran,
    prompts,
    writtenFor,
    dispatch,
    session,
    identity,
    async change(next: string, reason: "clear" | "resume"): Promise<void> {
      claude.endSession?.()
      session.observe({ kind: "session-end", reason })
      if (reason === "clear") await noteClearedSession(machine.stateDirectory, handoff, next)
      else await forgetNotesOf(machine.stateDirectory, next)
      await writeSessionHandoff(handoff, next)
      await until(`the session to be ${next}`, () => identity.id === next)
    },
    holds: claude.holds,
    async escapeAsAStepBegins(): Promise<void> {
      if (claude.escapeAsAStepBegins === undefined) throw new Error("only a terminal has an Escape")
      await claude.escapeAsAStepBegins()
    },
    changeMod(): void {
      if (claude.changeMod === undefined) throw new Error("only a terminal has a mod")
      claude.changeMod()
    },
    passModTime(): void {
      if (claude.passModTime === undefined) throw new Error("only a terminal has a mod")
      claude.passModTime()
    },
    reachLimit(): void {
      if (claude.reachLimit === undefined) throw new Error("only a terminal has a mod")
      claude.reachLimit()
    },
    reachOpenLimits(): void {
      claude.reachOpenLimits?.()
    },
    answersLate(): void {
      if (claude.answersLate === undefined) throw new Error("only a terminal has a mod")
      claude.answersLate()
    },
    savePrompts(): void {
      savesPrompts = true
    },
    writeLostRow: claude.writeLostRow,
    get link(): BridgeLink {
      if (claude.link === undefined) throw new Error("a terminal has no link to a bridge")
      return claude.link
    },
    harness(next: Harness) {
      harness = next
    },
    refuseStopNote() {
      refusesStopNote = true
    },
    atStop(run: () => Promise<void>) {
      atStop = run
    },
    holdHandOver() {
      handOver = Promise.withResolvers()
    },
    given: () => claude.given?.(),
    entered: async (): Promise<Entered | undefined> => await claude.entered?.(),
    loseTakeBack() {
      losesTakeBack = true
    },
    holdLine(words: string) {
      const reached = Promise.withResolvers<void>()
      const letIn = Promise.withResolvers<void>()
      lineHeld = async (text) => {
        if (!text.includes(words)) return
        reached.resolve()
        await letIn.promise
      }
      return { reached: reached.promise, letIn: letIn.resolve }
    },
    async letHandOverIn(): Promise<Entered | undefined> {
      handOver?.resolve()
      handOver = undefined
      return await claude.entered?.()
    },
    async asksToWrite(door: "before-write" | "before-next") {
      return await claude.asksToWrite?.(door)
    },
    holdOpening() {
      const reached = Promise.withResolvers<void>()
      const letIn = Promise.withResolvers<void>()
      openingHeld = async () => {
        reached.resolve()
        await letIn.promise
      }
      return { reached: reached.promise, letIn: letIn.resolve }
    },
    async lockRecords() {
      const taken = Promise.withResolvers<void>()
      const held = Promise.withResolvers<void>()
      const tries = { onRealClock: 0, onFakeClock: 0 }
      const lock = withHostFileLock(
        claudeHostRecordsFile(machine.configDir, identity.id),
        async () => {
          taken.resolve()
          await held.promise
        },
      )
      await Promise.race([taken.promise, lock])
      lockTried = () => {
        tries[jest.isFakeTimers() ? "onFakeClock" : "onRealClock"] += 1
      }
      return {
        tries,
        async free(): Promise<void> {
          held.resolve()
          await lock
        },
      }
    },
    holdSave,
    holdHandOverSave: () => holdSave(({ kind }) => kind === "hand-over"),
    refuses(what: Opening["refuses"]) {
      const opening = openings.at(-1)
      if (opening === undefined) throw new Error("the session has no records open")
      opening.refuses = what
    },
    relay(
      raw: string,
      seq = 1,
      frame: { readonly delivered?: number; readonly storedAt?: string } = {},
    ): string {
      relayed += 1
      const reply = `_INBOX.${relayed}`
      nats.emitRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq,
        raw,
        reply,
        delivered: relayed,
        ...frame,
      })
      return reply
    },
    settled: (reply: string): Promise<string> => nats.settled(reply),
    ends: (reply: string): readonly string[] =>
      nats.repliesOn(reply).filter((body) => body === "done" || body === "nak"),
    async stop(): Promise<readonly string[]> {
      const outcome = await session.turnStop?.stopTurn(turn)
      if (outcome?.outcome !== "stopped") throw new Error(JSON.stringify(outcome))
      return outcome.withdrawn
    },
    refuseRegistrations(refused: boolean) {
      refusesRegistrations = refused
    },
    get registrationRefusals() {
      return refusedRegistrations
    },
    get registrationRecoveries() {
      return acceptedAfterRefusal
    },
    startTurn() {
      turn = claude.startTurn()
    },
    endTurn: claude.endTurn,
    leave: (): Promise<void> => switchTo(ELSEWHERE),
    async comeBack(): Promise<void> {
      await switchTo(SESSION)
      harness = "writes its row"
      turn = claude.startTurn()
    },
    async leaveAndReturn(): Promise<void> {
      await live.leave()
      await live.comeBack()
    },
    async leaveWithoutRecords(): Promise<void> {
      refusesOpening = true
      await writeSessionHandoff(handoff, ELSEWHERE)
      await until("the next session's records to stay closed", () => refusedOpenings > 0)
    },
    nextPlugin: claude.nextPlugin,
    async kill(part: Part = "the process"): Promise<void> {
      const stores = [...running.values()]
      if (!running.delete(live)) return
      for (const opening of openings) opening.refuses = "everything"
      claude.end(part)
      await service.stop(true)
      jest.useFakeTimers()
      try {
        let hasEnded = false
        const hurry = store.passTime(100)
        let rest: (() => void)[] | undefined
        const ending = session.shutdown().finally(() => {
          hasEnded = true
        })
        await turnsUntil(
          "the killed process to end, with no call of a store left on the fake clock",
          () => hasEnded && stores.every(({ areOver }) => areOver()),
          {
            each: () => {
              if (!hasEnded) return hurry()
              rest ??= stores.map((one) => one.passTime(0))
              for (const pass of rest) pass()
            },
          },
        )
        await ending
      } finally {
        jest.useRealTimers()
      }
    },
  }
  running.set(live, store)
  return live
}

export type ClaudeProcess = Awaited<ReturnType<typeof claudeProcess>>
