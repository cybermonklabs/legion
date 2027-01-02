import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { projectRecords, type RecordView } from "@legion/envoy-client/host/records"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until, settled as waitSettled } from "@legion/test-fixtures/wait"
import type { PromptSubmitArgs } from "claude-code"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_NOTED_ROW_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  personRow,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeRowText } from "../src/claude-rows"
import { startChannelSession, terminalNotifier } from "../src/envoy-channel-server"
import { type ModLink, ModRequestLateError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { NO_CONNECTION } from "../src/native-stream"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnStateFile } from "../src/user-turn-state"
import { sessionOptions, settled } from "./channel-session-harness"
import { type StoredVersion, storedRow } from "./claude-stored-rows"
import { personSendFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"
import { StandInEnvoy } from "./stand-in-envoy"
import { heldClock, holdsRequest, startMod, untilItComes } from "./started-mod"
import { wholeLines } from "./whole-lines"

type SubmitResult = Awaited<ReturnType<WriterHost["submit"]>>

const temp = temporaryDirectories("busy-note-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const TURN = "busy"
const FIRST = "44444444-4444-4444-8444-444444444444"
const SECOND = "55555555-5555-4555-8555-555555555555"
const WORDS = "ship the release   \n\n\tthen tell me when it is out  \n"
const ACCEPTED_AT = "2026-12-28T00:00:00Z"

const OWN = { kind: "plugin", name: MOD_PLUGIN_NAME, asUser: true } as const

const STORED: Readonly<Record<string, StoredVersion>> = {
  [MOD_NOTED_ROW_CLAUDE_VERSION]: "2.1.332",
  [MOD_TURN_PROMPT_CLAUDE_VERSION]: "2.1.358",
}

const processes = new Set<{ readonly leaves: () => Promise<void> }>()
const requests = new Set<ReturnType<typeof setInterval>>()
afterEach(async () => {
  for (const timer of requests) clearInterval(timer)
  requests.clear()
  await Promise.all(Array.from(processes, ({ leaves }) => leaves()))
  processes.clear()
})

interface StoredRow {
  readonly uuid: string
  readonly text: string
}

interface Conversation {
  readonly configDir: string
  readonly transcriptPath: string
  readonly accepted: Map<string, string>
  showing(words: string): Promise<readonly StoredRow[]>
  add(row: Readonly<Record<string, unknown>>): Promise<void>
  takeBack(uuid: string): void
  stands(uuid: string): Promise<boolean>
}

async function conversation(): Promise<Conversation> {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const takenBack = new Set<string>()
  const standing = async (): Promise<readonly string[]> =>
    (await wholeLines(transcriptPath))
      .map((line) => (JSON.parse(line) as StoredRow).uuid)
      .filter((uuid) => !takenBack.has(uuid))
  return {
    configDir,
    transcriptPath,
    accepted: new Map(),
    async add(row) {
      const parentUuid = (await standing()).at(-1) ?? null
      await appendFile(transcriptPath, `${JSON.stringify({ ...row, parentUuid })}\n`)
    },
    takeBack: (uuid) => void takenBack.add(uuid),
    stands: async (uuid) => (await standing()).includes(uuid),
    async showing(words) {
      const said = words.trim().split("\n")[0]?.trim() ?? ""
      return (await wholeLines(transcriptPath))
        .map((line) => {
          const { attachment, message, uuid } = JSON.parse(line)
          return {
            uuid,
            text: claudeRowText(message?.content ?? attachment.content ?? attachment.prompt),
          }
        })
        .filter(({ text }) => text.includes(said))
    },
  }
}

type Attribute = (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
interface WaitingPrompt {
  readonly text: string
  enter(): Promise<void>
  drop(): void
}
interface ProcessOptions {
  readonly claudeVersion?: string
  readonly attribute?: (host: Attribute) => Attribute
  readonly records?: (records: ClaudeHostRecords) => Partial<ClaudeHostRecords>
  readonly append?: (store: () => Promise<string>) => Promise<string>
  readonly showMs?: number
  readonly holdsRequests?: true
  readonly isIdle?: true
  readonly lateRowMs?: number
  readonly link?: Pick<ModLink, "connected" | "request">
}

function untilEnded(records: ClaudeHostRecords, isEnded: () => boolean): ClaudeHostRecords {
  return new Proxy(records, {
    get(target, name) {
      const call: unknown = Reflect.get(target, name)
      if (typeof call !== "function" || name === "close") return call
      return (...args: readonly unknown[]) =>
        isEnded()
          ? Promise.resolve({ kind: "unavailable", reason: "the process has ended" })
          : Reflect.apply(call, target, args)
    },
  })
}

const never = (): Promise<never> => new Promise(() => undefined)

const REPLACED = "The plugin wrote this line in place of a message."

function busyProcess(at: Conversation, options: ProcessOptions = {}) {
  let isEnded = false
  const stored = createClaudeHostRecords({
    binding,
    configDir: at.configDir,
    transcriptPath: at.transcriptPath,
  })
  const records = untilEnded({ ...stored, ...options.records?.(stored) }, () => isEnded)
  const claudeVersion = options.claudeVersion ?? MOD_MIN_CLAUDE_VERSION
  let appends = 0
  const prompts: WaitingPrompt[] = []
  const sleeping: (() => void)[] = []
  const limits = new Set<() => Promise<void>>()
  const engine: WriterHost = {
    async append({ message }) {
      appends += 1
      const store = async (): Promise<string> => {
        const uuid = crypto.randomUUID()
        const row = storedRow(STORED[claudeVersion] ?? "2.1.311", "card", {
          sessionId,
          uuid,
          text: claudeRowText(message.content),
        })
        await at.add(row)
        return uuid
      }
      const uuid = await (options.append?.(store) ?? store())
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    async submit({ asUser, text, wait }) {
      if (wait !== false) {
        return options.isIdle === true ? await enter(text, "prompt", asUser) : { text }
      }
      const { promise, resolve } = Promise.withResolvers<SubmitResult>()
      prompts.push({
        text,
        drop: () => resolve({ drop: "the prompt was removed from the queue before it ran" }),
        enter: async () => resolve(await enter(text, "delivery")),
      })
      return await promise
    },
    rowStands: (uuid) => at.stands(uuid),
    placeOf: async (uuid) => {
      if (!(await at.stands(uuid))) return "gone"
      return answered.includes(uuid) ? "above" : "below"
    },
    storeGet: async () => undefined,
    storeSet: async () => undefined,
    storeDelete: async () => undefined,
    storeKeys: async () => [],
  }
  const enter = async (
    text: string,
    door: "delivery" | "prompt",
    asUser?: true,
  ): Promise<SubmitResult> => {
    const uuid = crypto.randomUUID()
    const claim = writer.claimRow([{ type: "text", text }])
    if (claim === undefined) throw new Error("the plugin awaits no row with these words")
    const token = claim.name?.token
    const isSaved =
      token === undefined ||
      (await ask({ token, uuid, door, submitted: true, phase: "before-next" })).saved
    if (!isSaved) writer.rowRefused(claim, "unsaved")
    const said = isSaved ? text : REPLACED
    const row = { sessionId, uuid, text: said }
    const started = { type: "user", sessionId, uuid, origin: OWN }
    if (door === "delivery") await at.add(storedRow("2.1.358", "post", row))
    else if (asUser !== true) await at.add(storedRow("2.1.358", "prompt", row))
    else await at.add({ ...started, message: { role: "user", content: said } })
    if (isSaved) writer.rowStored(claim, uuid)
    known.push(uuid)
    session.observe({
      kind: "append",
      at: Date.now(),
      uuid,
      door,
      origin: OWN,
      message: { type: "user", role: "user", content: [{ type: "text", text: said }] },
      ...(isSaved ? claim.stamp : {}),
    })
    return { text }
  }
  const asked: ModRowAttribution[] = []
  const known: string[] = []
  let answered: readonly string[] = []
  const read: string[] = []
  const host: Attribute = (row) => session.attributeRow(row)
  const attribute = options.attribute?.(host) ?? host
  const ask: Attribute = (row) => {
    asked.push(row)
    return attribute(row)
  }
  const writer = createMessageWriter({
    claudeVersion: () => claudeVersion,
    engine: () => engine,
    send: (event) => {
      if (event.kind === "append") known.push(event.uuid)
      if (event.kind === "rows-read") read.push(...event.uuids)
      session.observe(event)
    },
    sleep: () => new Promise((resolve) => sleeping.push(resolve)),
    sessionId: () => sessionId,
    isSessionOver: async () => false,
    attribute: ask,
  })
  if (options.isIdle !== true) writer.turnStarted(TURN)
  const session = modSession({
    link: options.link ?? {
      connected: () => true,
      async request(call, args, requestOptions) {
        switch (call) {
          case "session.recorded":
            return {} as never
          case "session.state":
            return {
              interactive: true,
              idle: false,
              turnId: TURN,
              unread: writer.unread(),
            } as never
          case "session.withdraw":
            await writer.personAppend()
            return {
              armed: writer.withdraw(args as ModCallArguments["session.withdraw"]),
            } as never
          case "session.take-back":
            return {
              end: writer.takeBack(args as ModCallArguments["session.take-back"]),
            } as never
          case "session.message":
            break
          default:
            throw new Error(`${call} is no call of this test`)
        }
        const input = args as ModCallArguments["session.message"]
        const name = input.eventId ?? input.recordName
        const answer =
          name === undefined
            ? writer.writeMessage(engine, input)
            : writer.writeOnce(engine, name, input)
        const late = Promise.withResolvers<never>()
        const reach = async (): Promise<void> => {
          if ((await requestOptions?.isStillAtWork?.()) === true) return
          late.reject(new ModRequestLateError("the mod did not answer in time"))
        }
        const timer = setTimeout(() => void reach(), requestOptions?.timeoutMs)
        limits.add(reach)
        return (await Promise.race([answer, late.promise]).finally(() => {
          clearTimeout(timer)
          limits.delete(reach)
        })) as never
      },
    },
    warn: () => undefined,
    ...(options.showMs === undefined ? {} : { showMs: options.showMs }),
  })
  const request = (): void => {
    writer.stepBegins()()
    writer.modelAnswered()
    writer.responded("answer")
    answered = [...known]
  }
  if (options.isIdle !== true) {
    request()
    if (options.holdsRequests !== true) requests.add(setInterval(request, 10))
  }
  const bodies = new Map<string, string>()
  const dispatch = async () =>
    ({
      acceptMessageDelivery: async (message_id: string) => {
        const body = bodies.get(message_id) ?? ""
        if (at.accepted.has(message_id)) {
          throw new DispatchServiceError("ACCEPT_ALREADY_ACCEPTED", 409, "accepted before")
        }
        at.accepted.set(message_id, body)
        return { message_id, body, delivery: "steer" }
      },
      getMessageThread: async (id: string) => ({
        message: {
          id,
          body: at.accepted.get(id) ?? "",
          deliveries: at.accepted.has(id)
            ? [{ attempt: 1, session_id: sessionId, state: "sent", accepted_at: ACCEPTED_AT }]
            : [],
        },
      }),
    }) as unknown as DispatchClient
  const envoy = new StandInEnvoy()
  const opening = startChannelSession(
    sessionOptions(new SessionIdentity(sessionId, "/tmp"), at.configDir, {
      native: envoy.options(claudeMailHarness(session)),
      notifier: terminalNotifier(session),
      dispatch,
      connection: NO_CONNECTION,
      router: (state, reply, taken, tell, runtime) =>
        createUserTurnRouter({
          ...NO_TRANSCRIPT,
          records: runtime,
          sessionId: () => sessionId,
          state,
          taken,
          tell,
          session,
          dispatch,
          reply,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: () => undefined,
          lateRowMs: options.lateRowMs ?? 50,
        }),
      hostRecords: {
        file: () => at.transcriptPath,
        async open() {
          const saved = await stored.read(binding)
          const view = saved.kind === "absent" ? projectRecords(binding, []) : saved
          return view.kind === "found"
            ? { kind: "found", value: { records, view: view.value } }
            : view
        },
      },
    }),
  )
  const opened = opening.then(() =>
    until("the path to Envoy to open", () => envoy.libraries.length > 0),
  )
  const process = {
    async leaves() {
      isEnded = false
      await (await opening).shutdown()
    },
  }
  processes.add(process)
  const give = async (raw: string): Promise<void> => {
    await opened
    const { event_id } = JSON.parse(raw) as { readonly event_id: string }
    const word = await envoy.library.give(`m-${event_id}`, raw)
    if (word !== "handled" && word !== "handled-before") throw new Error(`Envoy heard ${word}`)
  }
  const view = async (): Promise<RecordView> => {
    const saved = await stored.read(binding)
    const read = saved.kind === "absent" ? projectRecords(binding, []) : saved
    if (read.kind !== "found") throw new Error(JSON.stringify(read))
    return read.value
  }
  return {
    asked,
    known,
    read,
    prompts,
    appends: () => appends,
    pass() {
      for (const wake of sleeping.splice(0)) wake()
    },
    reachLimit() {
      for (const reach of limits) void reach()
    },
    session,
    writer,
    view,
    send(
      messageId: string,
      words = WORDS,
      sent: Partial<Parameters<typeof personSendFrame>[0]> = {},
    ) {
      bodies.set(messageId, words)
      const state = { done: false, failed: false }
      const ended = give(
        personSendFrame({
          session: sessionId,
          eventId: `event-${messageId}`,
          messageId,
          body: words,
          ...sent,
        }),
      ).then(
        () => {
          state.done = true
        },
        () => {
          state.failed = true
        },
      )
      return {
        state,
        ended,
        get settled(): Promise<void> {
          return waitSettled(`message ${messageId} to end`, ended)
        },
      }
    },
    card: (words: string, eventId = "card"): Promise<void> =>
      give(
        JSON.stringify({
          source: "agent",
          source_session: "sender",
          event_id: eventId,
          topic: subject,
          payload_summary: words,
        }),
      ),
    request,
    outcomes: async () => (await view()).completions.map(({ outcome }) => outcome.kind),
    async named(messageId: string): Promise<string | undefined> {
      return [...(await view()).personAttributions.values()].find(({ id }) => id === messageId)
        ?.uuid
    },
    async end(): Promise<void> {
      await opened
      isEnded = true
    },
  }
}

const ENTERS = { claudeVersion: MOD_TURN_PROMPT_CLAUDE_VERSION } as const
const WORD_COMES_MS = 5_000
const A_LONG_WAIT_MS = 90_000

async function overARestart() {
  const { clock, passes } = heldClock()
  const at = await conversation()
  const waiting: { readonly args: PromptSubmitArgs; readonly answer: (text: string) => void }[] = []
  let notes = 0
  let taken = 0
  const mod = await startMod({
    clock,
    async append({ message }) {
      notes += 1
      const uuid = crypto.randomUUID()
      const text = claudeRowText(message.content)
      await at.add(storedRow("2.1.358", "card", { sessionId, uuid, text }))
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    submit: (args) => {
      const { promise, resolve } = Promise.withResolvers<SubmitResult>()
      waiting.push({ args, answer: (text) => resolve({ text }) })
      return promise
    },
    observe: (event) => server.session.observe(event),
    attribute: (row) => server.session.attributeRow(row),
  })
  let link = mod.server
  const options: ProcessOptions = {
    ...ENTERS,
    holdsRequests: true,
    link: {
      connected: () => link.connected(),
      request: (...call) => {
        const answer = link.request(...call)
        const counts = (): void => {
          if (call[0] === "session.message") taken += 1
        }
        void answer.then(counts, () => undefined)
        return answer
      },
    },
  }
  let server: ReturnType<typeof busyProcess> = busyProcess(at, options)
  await mod.run("session.start", { cwd: mod.directory, isInteractive: true })
  await until("the mod's first poll", () => link.connected())
  await mod.run("turn.start", { text: "go", turnId: TURN })
  await mod.request(TURN)
  server.send(FIRST)
  await until("the message to wait for the turn", () => waiting.length === 1 && taken === 1)
  return {
    at,
    mod,
    passes,
    waiting,
    server: () => server,
    isLinked: () => link.connected(),
    writes: () => notes + waiting.length,
    taken: () => taken,
    async enters(door: "delivery" | "prompt", { isAnsweredFirst = false } = {}): Promise<string> {
      const prompt = waiting.shift()
      if (prompt === undefined) throw new Error("no prompt waits")
      const { args, answer } = prompt
      if (isAnsweredFirst) answer(args.text)
      const uuid = crypto.randomUUID()
      const text = await mod.enters({ text: args.text, uuid, door })
      const row = { sessionId, uuid, text }
      if (door === "delivery") await at.add(storedRow("2.1.358", "post", row))
      else if (args.asUser !== true) await at.add(storedRow("2.1.358", "prompt", row))
      else {
        const message = { role: "user", content: text }
        await at.add({ type: "user", sessionId, uuid, origin: OWN, message })
      }
      answer(text)
      return uuid
    },
    async stops(): Promise<void> {
      await server.end()
      await link.close()
    },
    async starts(): Promise<void> {
      server = busyProcess(at, options)
      link = await mod.startServer()
      await untilItComes(passes, () => link.connected())
    },
    async ends(turnId: string): Promise<void> {
      const how = { answer: "", durationMs: 1, isAborted: false, reason: "answer" }
      await mod.run("turn.complete", { ...how, turnId })
    },
  }
}

test("a message that Envoy sends again over a minute later, while the plugin still waits for its line, is handled by that line", async () => {
  const host = await overARestart()
  await host.stops()
  await host.starts()
  host.passes(A_LONG_WAIT_MS)
  const again = host.server().send(FIRST)
  await until("the mod's answer to the message that comes again", () => host.taken() === 2)
  const line = await host.enters("delivery")
  await host.mod.request(TURN)
  await Promise.race([again.ended, Bun.sleep(WORD_COMES_MS)])
  expect(again.state.done).toBe(true)
  expect((await host.at.showing(WORDS)).map(({ uuid }) => uuid)).toEqual([line])
  expect(await host.server().named(FIRST)).toBe(line)
  expect(await host.server().outcomes()).toEqual(["conversation"])
})

test("a message that waited for over a minute, and whose line waits for its save as the plugin's server starts again, comes again as no card and is handled once", async () => {
  useRowGuard(30_000)
  const host = await overARestart()
  const { at, mod } = host
  host.passes(A_LONG_WAIT_MS)
  const save = holdsRequest(mod.engine, MOD_ROUTE_ROW_ATTRIBUTION, mod.server.socketPath)
  const line = host.enters("delivery", { isAnsweredFirst: true })
  await until("the line to wait for its save", save.isHeld)
  await host.stops()
  await host.starts()

  const again = host.server().send(FIRST)
  await until("the mod's answer to the message that comes again", () => host.taken() === 2)
  expect(await at.showing(WORDS)).toEqual([])

  save.goesOn()
  await line
  await mod.request(TURN)
  await until("the message's own row", () =>
    mod.events.some((event) => event.kind === "append" && event.dispatchMessageId === FIRST),
  )
  await mod.request(TURN)
  await Promise.race([again.ended, Bun.sleep(WORD_COMES_MS)])
  expect(again.state.done).toBe(true)
  expect(await at.showing(WORDS)).toHaveLength(1)
  expect(await host.server().outcomes()).toEqual(["conversation"])
}, 30_000)
