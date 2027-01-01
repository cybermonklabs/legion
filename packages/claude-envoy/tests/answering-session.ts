import { afterEach, beforeEach } from "bun:test"
import { mkdtempSync } from "node:fs"
import { appendFile, mkdir, readFile, rm, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { IDEMPOTENCY_KEY_HEADER, legacyAgentSubject } from "@legion/contracts"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import type { DirectReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { type ManualClock, manualClock } from "@legion/envoy-client/test/manual-clock"
import type { RetainedUserTurnRequest } from "@legion/pi-shared/accept-user-turn"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { settled, until } from "@legion/test-fixtures/wait"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type DeliveryRecords,
  LATE_ANSWER_MS,
  RECORDS_CLOSE_MS,
} from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { codexCardNotifier } from "../src/codex/codex-server"
import { type CodexUserTurnOptions, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import {
  type ChannelNotification,
  type ChannelNotificationOutcome,
  type ChannelNotifier,
  type ChannelSessionOptions,
  claudeNotifier,
  type OpenHostRecords,
  STOP_ANSWERS_WAIT_MS,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { withHostFileLock } from "../src/host-file-records"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import {
  createUserTurnRouter,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import {
  FakeNats,
  optionsWithoutRecords,
  optionsWithRecords,
  type StoreCalls,
  storeCalls,
  storeContext,
} from "./channel-session-harness"
import { codexDelivery } from "./codex-delivery-options"
import { inputRows, writeRollout } from "./codex-record-fixture"
import { NO_TRANSCRIPT } from "./no-transcript"

export const SESSION = "33333333-3333-4333-8333-333333333333"
export const ANSWER = "The migration guard.\nIt waits for the second replica."

export type Host = "Claude Code" | "Codex"

interface Machine {
  readonly host: Host
  readonly directory: string
  readonly hostRecords: ChannelSessionOptions["hostRecords"]
  readonly write: (words: string) => Promise<void>
  readonly completions: () => Promise<readonly string[]>
  readonly kinds: () => Promise<readonly string[]>
  rowsWait: Promise<void> | undefined
  sentAt: number | undefined
}

interface Shown {
  readonly as: "row" | "turn" | "card"
  readonly text: string
}

type Turns = Pick<UserTurnRouterOptions, "records" | "reply" | "state" | "taken" | "tell">

export const claudeTranscript = (directory: string): string =>
  join(directory, "home", "projects", "workspace", `${SESSION}.jsonl`)

function managedAcceptance(): NonNullable<CodexUserTurnOptions["managedAcceptance"]> {
  const requests = new Map<string, RetainedUserTurnRequest>()
  return () => ({
    request: async ({ id, attempt }, create) => {
      const key = `${id}#${attempt}`
      const request = requests.get(key) ?? create?.()
      if (request !== undefined) requests.set(key, request)
      return request
    },
    forget: async ({ id, attempt }) => void requests.delete(`${id}#${attempt}`),
    handoff: async () => undefined,
  })
}

const completionsIn = async (file: string): Promise<readonly string[]> =>
  completeLines(await readFile(file, "utf8"))
    .map((line) => JSON.parse(line))
    .filter(({ kind }) => kind === "completion")
    .map(({ payload }) => payload.outcome.kind)

const kindsIn = async (file: string): Promise<readonly string[]> =>
  completeLines(await readFile(file, "utf8")).map((line) => JSON.parse(line).kind)

type Opening = ReturnType<OpenHostRecords>

interface Row {
  readonly clock: ManualClock
  readonly stored: StoreCalls
  readonly releases: (() => void)[]
  readonly sessions: { readonly end: () => Promise<void>; readonly close: () => Promise<void> }[]
  sessionsStarted: number
  readonly joins: Promise<unknown>[]
  readonly closes: (() => unknown)[]
  readonly scratch: string[]
}

const STOP_BUDGET = STOP_ANSWERS_WAIT_MS + RECORDS_CLOSE_MS

export interface Ending {
  readonly session: string
  readonly startedAt: number
  isEnded(): boolean
  endedAt(): number
  advanceTo(to: number): Promise<void>
  finish(): Promise<number>
  joined(): Promise<number>
}

export function observeEnding(
  session: string,
  clock: ManualClock,
  shutdown: () => Promise<unknown>,
  onEnd?: () => void,
): Ending {
  const startedAt = clock.now()
  let at: number | undefined
  const errors: unknown[] = []
  const complete = (): void => {
    at = clock.now()
    try {
      onEnd?.()
    } catch (error) {
      errors.push(error)
    }
  }
  const observed = (async () => await shutdown())().then(complete, (error: unknown) => {
    errors.push(error)
    complete()
  })
  const isEnded = (): boolean => at !== undefined
  const endedAt = (): number => {
    if (at === undefined) throw new Error(`${session} has not ended`)
    return at
  }
  const joined = async (): Promise<number> => {
    await settled(`the end of ${session}`, observed)
    if (errors.length === 1) throw errors[0]
    if (errors.length > 1) throw new AggregateError(errors, `the end of ${session} failed`)
    return endedAt()
  }
  return {
    session,
    startedAt,
    isEnded,
    endedAt,
    advanceTo: (to) =>
      clock.advance(to, { owner: `${session}/stop`, done: isEnded, what: `the end of ${session}` }),
    async finish() {
      if (!isEnded()) {
        await clock.advanceUntil(`the end of ${session}`, isEnded, {
          within: STOP_BUDGET,
          owner: `${session}/stop`,
        })
      }
      return await joined()
    },
    joined,
  }
}

export function useAnsweringSessions() {
  const realFetch = globalThis.fetch
  const scratchRoot = memoryRoot()
  let current: Row | undefined

  const row = (): Row => {
    if (current === undefined) throw new Error("the answering sessions serve only inside a row")
    return current
  }

  beforeEach(() => {
    const stored = storeCalls()
    current = {
      stored,
      clock: manualClock({
        start: Date.now(),
        storeCalls: stored.open,
        storeCall: () => storeContext.getStore()?.name,
      }),
      releases: [],
      sessions: [],
      sessionsStarted: 0,
      joins: [],
      closes: [],
      scratch: [],
    }
  })

  afterEach(async () => {
    const ending = row()
    current = undefined
    const failures: unknown[] = []
    const attempt = async (what: string, work: () => unknown): Promise<void> => {
      try {
        await settled(what, Promise.resolve().then(work))
      } catch (error) {
        failures.push(error)
      }
    }
    try {
      for (const release of ending.releases.splice(0)) await attempt("a gate to open", release)
      for (const session of ending.sessions) await attempt("the session to end", session.end)
      for (const session of ending.sessions) await attempt("the records to close", session.close)
      failures.push(...ending.clock.violations().map((violation) => new Error(violation)))
      const pending = ending.clock.pending().filter(({ keepsAlive }) => keepsAlive)
      if (pending.length > 0)
        failures.push(new Error(`timers still pending: ${Bun.inspect(pending)}`))
      for (const join of ending.joins.splice(0)) await attempt("a holder to let go", () => join)
      for (const close of ending.closes.splice(0).reverse()) await attempt("a close", close)
    } finally {
      globalThis.fetch = realFetch
    }
    for (const directory of ending.scratch.splice(0)) {
      await attempt(`the removal of ${directory}`, () =>
        rm(directory, { recursive: true, force: true }),
      )
    }
    if (failures.length === 1) throw failures[0]
    if (failures.length > 1) {
      const each = failures.map((error) =>
        error instanceof Error ? (error.stack ?? error.message) : String(error),
      )
      throw new AggregateError(
        failures,
        `${failures.length} cleanups of this row failed:\n${each.join("\n")}`,
      )
    }
  })

  function scratchState(): string {
    const directory = mkdtempSync(join(scratchRoot, "claude-envoy-state-"))
    row().scratch.push(directory)
    return directory
  }

  const clock = (): ManualClock => row().clock
  const stored = (): StoreCalls => row().stored

  async function waitUntil(
    what: string,
    done: () => unknown | PromiseLike<unknown>,
  ): Promise<void> {
    await until(what, done)
  }

  const waitThrough = settled

  function gate<T = void>(opened?: T): PromiseWithResolvers<T> {
    const gated = Promise.withResolvers<T>()
    row().releases.push(() => gated.resolve(opened as T))
    return gated
  }

  function hold({
    release,
    join,
  }: {
    readonly release: () => void
    readonly join?: Promise<unknown>
  }) {
    const { releases, joins } = row()
    releases.push(release)
    if (join !== undefined) joins.push(join)
  }

  function heldResponses(standIn: DirectReplyStandIn, path: string) {
    const release = Promise.withResolvers<void>()
    hold({ release: release.resolve })
    const keys: (string | null)[] = []
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      const response = await standIn.fetchImpl(input, init)
      if (new URL(input instanceof Request ? input.url : input).pathname.endsWith(path)) {
        keys.push(new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER))
        await release.promise
      }
      return response
    }) as typeof fetch
    return { keys, release: release.resolve, standIn: { ...standIn, fetchImpl } }
  }

  function machineWithoutRecords(): Machine {
    return {
      host: "Claude Code",
      directory: scratchState(),
      hostRecords: undefined,
      write: async () => undefined,
      completions: async () => [],
      kinds: async () => [],
      rowsWait: undefined,
      sentAt: undefined,
    }
  }

  async function machineOf(host: Host): Promise<Machine> {
    const { stored } = row()
    const directory = scratchState()
    const home = join(directory, "home")
    const guarded = <Records extends DeliveryRecords>(records: Records): Records =>
      stored.of(records)
    const parts = await (host === "Codex" ? codexParts : claudeParts)(directory, home, guarded)
    const machine: Machine = {
      host,
      directory,
      ...parts,
      rowsWait: undefined,
      sentAt: undefined,
    }
    return machine
  }

  type Guard = <Records extends DeliveryRecords>(records: Records) => Records
  type MachineParts = Pick<Machine, "completions" | "hostRecords" | "kinds" | "write">

  async function codexParts(
    directory: string,
    home: string,
    guarded: Guard,
  ): Promise<MachineParts> {
    await mkdir(home, { recursive: true })
    const { closes } = row()
    const rollout = writeRollout(home, { thread: SESSION, made: 1 })
    closes.push(rollout.close)
    return {
      write: async (words) => rollout.append(...inputRows(words)),
      completions: () => completionsIn(codexHostRecordsFile(directory, SESSION)),
      kinds: () => kindsIn(codexHostRecordsFile(directory, SESSION)),
      hostRecords: {
        file: (session) => codexHostRecordsFile(directory, session),
        knowsTakes: true,
        async open({ binding, listenerTopics, steps }) {
          const records = guarded(
            createCodexHostRecords({
              binding,
              codexHome: home,
              stateDirectory: directory,
              transcriptPath: () => rollout.path,
              steps,
            }),
          )
          closes.push(() => records.close())
          const view = await takeOverCodexRecords({
            binding,
            records,
            stateDirectory: directory,
            listenerTopics,
          })
          return view.kind === "found"
            ? { kind: "found", value: { records, view: view.value } }
            : view
        },
      },
    }
  }

  async function claudeParts(
    directory: string,
    home: string,
    guarded: Guard,
  ): Promise<MachineParts> {
    const transcript = claudeTranscript(directory)
    await mkdir(dirname(transcript), { recursive: true })
    await writeFile(transcript, "")
    return {
      write: (content) =>
        appendFile(
          transcript,
          `${JSON.stringify({ type: "user", sessionId: SESSION, uuid: crypto.randomUUID(), message: { role: "user", content } })}\n`,
        ),
      completions: () => completionsIn(claudeHostRecordsFile(home, SESSION)),
      kinds: () => kindsIn(claudeHostRecordsFile(home, SESSION)),
      hostRecords: {
        file: (session) => claudeHostRecordsFile(home, session),
        async open({ binding, listenerTopics, steps }) {
          const records = guarded(createClaudeHostRecords({ binding, configDir: home, steps }))
          const view = await takeOverClaudeRecords({
            binding,
            records,
            stateDirectory: directory,
            listenerTopics,
          })
          return view.kind === "found"
            ? { kind: "found", value: { records, view: view.value } }
            : view
        },
      },
    }
  }

  async function start(
    machine: Machine,
    standIn: DirectReplyStandIn,
    {
      linked = true,
      inPane = false,
      unread = 0,
      turnEnd,
      runCommand = async () => "",
      ask = async () => ANSWER,
      nats = new FakeNats(),
      givesBack = [],
      listener = {},
      managed = false,
      queueRefuses = () => false,
      closeRuntime,
      beforeNotice,
    }: {
      readonly linked?: boolean
      readonly inPane?: boolean
      readonly unread?: number
      readonly turnEnd?: Promise<void>
      readonly runCommand?: () => Promise<string>
      readonly ask?: () => Promise<string>
      readonly nats?: FakeNats
      readonly givesBack?: readonly (() => Promise<ChannelNotificationOutcome>)[]
      readonly listener?: Partial<
        Pick<ChannelSessionOptions, "client" | "handoffPid" | "scheduleRetry">
      >
      readonly managed?: boolean
      readonly queueRefuses?: (content: string) => boolean
      readonly closeRuntime?: (close: () => Promise<void>) => Promise<void>
      readonly beforeNotice?: () => Promise<void>
    } = {},
  ) {
    const { directory, host, hostRecords } = machine
    const started = row()
    const scope = `s${++started.sessionsStarted}`
    const sessionClock = started.clock.scope(scope)
    const configPath = join(directory, "envoy.json")
    await writeFile(
      configPath,
      JSON.stringify({
        dispatch: { serverUrl: "http://dispatch.test", token: fixtureSecret("dsp") },
      }),
    )
    const configFile = sessionConfigFile("claude", { ENVOY_CONFIG_FILE: configPath })
    globalThis.fetch = standIn.fetchImpl
    const identity = new SessionIdentity(SESSION, "/tmp")
    const shown: Shown[] = []
    const heldRows: string[] = []
    const queuedCards: (HandledIdentity | undefined)[] = []
    const isLinked = linked
    let asked = 0
    let ran = 0
    let reads = 0

    const show = async (as: Shown["as"], text: string): Promise<void> => {
      shown.push({ as, text })
      const { rowsWait } = machine
      if (rowsWait === undefined) await machine.write(text)
      else {
        const writing = rowsWait.then(() => machine.write(text))
        writing.catch(() => undefined)
        started.joins.push(writing)
      }
    }
    const answers: { [N in ModCallName]?: (args: ModCallArguments[N]) => Promise<unknown> } = {
      "model.fork": async () => {
        asked += 1
        return { isAnswered: true, text: await ask() }
      },
      "config.set": async ({ value }) => {
        ran += 1
        return { value }
      },
      "command.run": async () => {
        ran += 1
        return { text: await runCommand() }
      },
      "session.message": async ({ message }) => {
        const isRow = message.kind === "status"
        if (isRow && inPane) {
          heldRows.push(message.text)
          return { as: "row", uuid: "row-held-until-the-next-turn" }
        }
        await show(isRow ? "row" : "turn", message.text)
        return isRow ? { as: "row", uuid: "row-notice" } : { as: "prompt" }
      },
    }
    const claude = modSession({
      link: {
        connected: () => isLinked,
        request: <N extends ModCallName>(call: N, args: ModCallArguments[N]) =>
          ((isLinked ? answers[call]?.(args) : undefined) ??
            Promise.reject(new Error(`unexpected mod call: ${call}`))) as Promise<
            ModCallResults[N]
          >,
      },
      warn: () => undefined,
    })
    const codex = codexDelivery({
      sessionId: () => identity.id,
      inboxDirectory: (session) => codexInboxDirectory(directory, session),
      synchronize: async () => {
        reads += 1
        if (reads <= unread) throw new StartupDeferral("the Codex transcript is still being read")
        return () => true
      },
      queue: async ({ content, cardIdentity }) => {
        if (queueRefuses(content)) throw new Error("codex queue ended with status 1")
        queuedCards.push(cardIdentity)
        await show("turn", content)
      },
      warn: () => undefined,
    })
    const queued = codexCardNotifier(codex.deliver)
    const atBridge: ChannelNotification[] = []
    const pane: ChannelNotifier = {
      notification: async (notification) => {
        atBridge.push(notification)
        await turnEnd
        const refusal = givesBack[atBridge.length - 1]
        if (refusal !== undefined) return await refusal()
        await show("card", notification.content)
        return "taken"
      },
    }
    const dispatch = (ms: number) => userTurnDispatchClient(identity, configFile, ms, sessionClock)
    const notifier: ChannelNotifier =
      host === "Codex"
        ? queued
        : claudeNotifier(claude, undefined, undefined, inPane ? pane : undefined)
    const notices = new Set<Promise<unknown>>()
    const trackNotice = <Result extends Promise<unknown> | undefined>(notice: Result): Result => {
      if (notice === undefined) return notice
      notices.add(notice)
      const remove = () => {
        notices.delete(notice)
      }
      void notice.then(remove, remove)
      return notice
    }
    const note = notifier.note
    const common = {
      ...listener,
      configFile,
      connection: nats,
      clock: sessionClock,
      notifier: {
        ...notifier,
        notification: (...args: Parameters<ChannelNotifier["notification"]>) =>
          trackNotice(notifier.notification(...args)),
        ...(note === undefined
          ? {}
          : {
              note: (text: string) =>
                trackNotice(
                  beforeNotice === undefined ? note(text) : beforeNotice().then(() => note(text)),
                ),
            }),
      },
    }
    let hasEnded = false
    let refuses: (() => void) | undefined
    let writesAfterKill = 0
    const afterKill = gate()
    const killedWrite = async () => {
      writesAfterKill += 1
      await afterKill.promise
      return { kind: "unavailable", reason: "the process was killed before this record" } as const
    }
    const lasting = <Records extends DeliveryRecords>(records: Records): Records => ({
      ...records,
      append: async (...args: Parameters<DeliveryRecords["append"]>) => {
        if (hasEnded) return await killedWrite()
        if (refuses !== undefined && JSON.stringify(args).includes('"kind":"completion"')) {
          refuses()
          return {
            kind: "unavailable",
            reason: "the process was killed before this record",
          } as const
        }
        return await records.append(...args)
      },
      appendIf: async (...args: Parameters<DeliveryRecords["appendIf"]>) =>
        hasEnded ? await killedWrite() : await records.appendIf(...args),
    })
    const openLasting: OpenHostRecords | undefined =
      hostRecords !== undefined && "open" in hostRecords
        ? async (request) => {
            const opened = await hostRecords.open(request)
            if (opened.kind !== "found") return opened
            return {
              kind: "found",
              value: { ...opened.value, records: lasting(opened.value.records) },
            }
          }
        : undefined
    const sending = new Set<() => boolean>()
    const routers = new Set<UserTurnRouter & { answersPosted?(): Promise<void> }>()
    const observeRouter = <Router extends UserTurnRouter & { answersPosted?(): Promise<void> }>(
      router: Router,
    ): Router => {
      routers.add(router)
      return router
    }
    const watched =
      (reply: Turns["reply"]): Turns["reply"] =>
      async (...answer) => {
        if (hasEnded) {
          await afterKill.promise
          return
        }
        const tried = standIn.tries.length
        const isAtDispatch = () => standIn.tries.length > tried
        sending.add(isAtDispatch)
        try {
          await reply(...answer)
        } finally {
          sending.delete(isAtDispatch)
        }
      }
    const claudeRouter = (turns: Turns) =>
      observeRouter(
        createUserTurnRouter({
          ...NO_TRANSCRIPT,
          ...turns,
          dispatch,
          clock: sessionClock,
          effortPicked: () => undefined,
          refreshSettings: () => undefined,
          reply: watched(turns.reply),
          session: claude,
          sessionId: () => identity.id,
          warn: () => undefined,
        }),
      )
    const session = await startChannelSession(
      hostRecords === undefined
        ? optionsWithoutRecords(identity, directory, {
            ...common,
            router: (state, reply, taken, tell) => claudeRouter({ state, reply, taken, tell }),
          })
        : optionsWithRecords(identity, directory, {
            ...common,
            dispatch,
            hostRecords:
              openLasting === undefined ? hostRecords : { ...hostRecords, open: openLasting },
            router: (state, reply, taken, tell, records) => {
              if (closeRuntime !== undefined) {
                const close = records.close
                records.close = () => closeRuntime(close)
              }
              return host === "Codex"
                ? observeRouter(
                    createCodexUserTurnRouter({
                      ask: async () => {
                        asked += 1
                        return await ask()
                      },
                      deliver: codex.deliver,
                      dispatch,
                      clock: sessionClock,
                      ...(managed ? { managedAcceptance: managedAcceptance() } : {}),
                      records,
                      reply: watched(reply),
                      runningSession: () => identity.id,
                      sessionId: () => identity.id,
                      warn: () => undefined,
                    }),
                  )
                : claudeRouter({ state, reply, taken, tell, records })
            },
          }),
    )
    let ending: Ending | undefined
    let joined = false
    let closeSettled = false
    let closeJoined = false
    const closed = session.recordsClosed()
    const markClosed = (): void => {
      closeSettled = true
    }
    void closed.then(markClosed, markClosed)
    const stop = ({
      processLives = false,
      onEnd,
    }: {
      processLives?: boolean
      onEnd?: () => void
    } = {}): Ending => {
      ending ??= observeEnding(
        scope,
        started.clock,
        () => Promise.all([session.shutdown(), codex.stop()]),
        () => {
          if (!processLives) hasEnded = true
          onEnd?.()
        },
      )
      return ending
    }
    const end = async (options?: { processLives?: boolean }): Promise<void> => {
      if (joined) return
      await stop(options).finish()
      joined = true
      if (hasEnded) {
        await waitUntil(
          "the last post of the ended process to reach Dispatch",
          () => started.stored.areOver() && [...sending].every((isAtDispatch) => isAtDispatch()),
        )
      }
    }
    const joinClose = async (): Promise<void> => {
      if (closeJoined) return
      if (!closeSettled) {
        await started.clock.advanceUntil(`the records to close for ${scope}`, () => closeSettled, {
          within: LATE_ANSWER_MS,
          owner: `${scope}/late close`,
        })
      }
      closeJoined = true
      await closed
    }
    started.sessions.push({ end, close: joinClose })
    let relayed = 0
    return {
      atBridge,
      asked: () => asked,
      end,
      stop,
      scope,
      recordsClosed: () => closed,
      joinClose,
      answersInFlight: session.answersInFlight,
      repliesSettled: () => sending.size === 0,
      async noticesDone(): Promise<void> {
        await Promise.all(Array.from(routers, (router) => router.answersPosted?.()))
        while (notices.size > 0) await Promise.all(notices)
      },
      heldRows,
      identity,
      notices: () =>
        shown.filter(({ text }) => !text.startsWith("envoy:") || /^ {2}notice: /m.test(text)),
      ran: () => ran,
      refuseCompletions(refusal: () => void): void {
        refuses = refusal
      },
      queuedCards: () => queuedCards,
      reads: () => reads,
      relay(raw: string, seq = 1, delivered = 1): () => readonly string[] {
        relayed += 1
        machine.sentAt ??= Date.now()
        const reply = `_INBOX.${relayed}`
        nats.emitRelay(SESSION, {
          subject: legacyAgentSubject(SESSION),
          seq,
          raw: JSON.stringify({ ...JSON.parse(raw), issued_at: machine.sentAt }),
          reply,
          delivered,
        })
        return () =>
          nats.published
            .filter(({ subject }) => subject === reply)
            .map(({ data }) => new TextDecoder().decode(data))
      },
      shown,
      writesAfterKill: () => writesAfterKill,
    }
  }

  async function machineThatOpens(host: Host, around: (open: () => Opening) => Opening) {
    const machine = await machineOf(host)
    const { hostRecords } = machine
    if (hostRecords === undefined || !("open" in hostRecords)) {
      throw new Error(`a ${host} session of this harness opens its own records`)
    }
    const { open } = hostRecords
    const watched: OpenHostRecords = (request) => around(() => open(request))
    return { ...machine, hostRecords: { ...hostRecords, open: watched } }
  }

  async function machineWithHeldSave(
    host: Host,
    held: "completion" | "owed",
    { thenSilent = false } = {},
  ) {
    const order: string[] = []
    const release = Promise.withResolvers<void>()
    hold({ release: release.resolve })
    const silence = gate()
    const machine = await machineThatOpens(host, async (open) => {
      const opened = await open()
      if (opened.kind !== "found" || order.length > 0) return opened
      const { records, view } = opened.value
      const append: DeliveryRecords["append"] = async (address, batch) => {
        if (!batch.some(({ kind }) => kind === held)) {
          if (thenSilent && order.length > 0) {
            await silence.promise
            return { kind: "unavailable", reason: "the store did not answer" } as const
          }
          return await records.append(address, batch)
        }
        order.push("the save began")
        await release.promise
        const saved = await records.append(address, batch)
        order.push(saved.kind)
        return saved
      }
      return { kind: "found", value: { records: { ...records, append }, view } }
    })
    return { machine, order, release: release.resolve }
  }

  async function machineWithLockHolder(host: Host) {
    const { stored, releases, joins } = row()
    let openedRecords: DeliveryRecords | undefined
    let isHeld = false
    let waits = 0
    let before: { readonly kind: string; readonly take: () => Promise<void> } | undefined
    const machine = await machineOf(host)
    const { hostRecords } = machine
    if (hostRecords === undefined || !("open" in hostRecords)) {
      throw new Error(`a ${host} session of this harness opens its own records`)
    }
    const { file, open } = hostRecords
    const watched: OpenHostRecords = async ({ steps, ...request }) => {
      const opened = await open({
        ...request,
        steps: {
          ...steps,
          check: () => {
            if (isHeld) {
              stored.noteLockTry()
              waits += 1
            }
            steps.check()
          },
        },
      })
      if (opened.kind !== "found") return opened
      const { records, view } = opened.value
      openedRecords = records
      const append: DeliveryRecords["append"] = async (address, batch) => {
        const armed = before
        if (armed !== undefined && batch.some(({ kind }) => kind === armed.kind)) {
          before = undefined
          await armed.take()
        }
        return await records.append(address, batch)
      }
      return { kind: "found", value: { records: { ...records, append }, view } }
    }
    function lockHolder() {
      const held = Promise.withResolvers<void>()
      const release = Promise.withResolvers<void>()
      releases.push(release.resolve)
      let holding: Promise<void> = Promise.resolve()
      held.promise.catch(() => undefined)
      const take = async (): Promise<void> => {
        holding = withHostFileLock(file(SESSION), async () => {
          isHeld = true
          held.resolve()
          await release.promise
          isHeld = false
        })
        joins.push(holding)
        void holding.catch(held.reject)
        await held.promise
      }
      return {
        held: held.promise,
        take,
        release: async (): Promise<void> => {
          release.resolve()
          await holding
        },
      }
    }
    return {
      machine: { ...machine, hostRecords: { ...hostRecords, open: watched } },
      holdLockBefore(kind: string) {
        const holder = lockHolder()
        before = { kind, take: holder.take }
        return holder
      },
      async holdLockNow() {
        const holder = lockHolder()
        await holder.take()
        return holder
      },
      openedRecords(): DeliveryRecords {
        if (openedRecords === undefined)
          throw new Error("the test session has not opened its records")
        return openedRecords
      },
      lockWaits: () => waits,
    }
  }

  return {
    clock,
    stored,
    gate,
    heldResponses,
    hold,
    machineOf,
    machineThatOpens,
    machineWithHeldSave,
    machineWithLockHolder,
    machineWithoutRecords,
    waitUntil,
    waitThrough,
    start,
  }
}
