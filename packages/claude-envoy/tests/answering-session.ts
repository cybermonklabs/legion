import { afterEach, jest } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { IDEMPOTENCY_KEY_HEADER, legacyAgentSubject } from "@legion/contracts"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import type { DirectReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import type { RetainedUserTurnRequest } from "@legion/pi-shared/accept-user-turn"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { codexCardNotifier, SAVES_AT_STOP_MS } from "../src/codex/codex-server"
import { type CodexUserTurnOptions, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import {
  type ChannelNotification,
  type ChannelNotificationOutcome,
  type ChannelNotifier,
  type ChannelSessionOptions,
  claudeNotifier,
  type OpenHostRecords,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import { createUserTurnRouter, type UserTurnRouterOptions } from "../src/user-turn-router"
import {
  FakeNats,
  optionsWithoutRecords,
  optionsWithRecords,
  storeCalls,
  useScratchState,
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
  refusesCompletion: (() => void) | undefined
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

const second = () => jest.advanceTimersByTime(1_000)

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

async function settle(): Promise<void> {
  for (let turns = 4; turns > 0; turns -= 1) await turn()
}

const completionsIn = async (file: string): Promise<readonly string[]> =>
  completeLines(await readFile(file, "utf8"))
    .map((line) => JSON.parse(line))
    .filter(({ kind }) => kind === "completion")
    .map(({ payload }) => payload.outcome.kind)

type Opening = ReturnType<OpenHostRecords>

export function heldResponses(standIn: DirectReplyStandIn, path: string) {
  const release = Promise.withResolvers<void>()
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

export function useAnsweringSessions() {
  const realFetch = globalThis.fetch
  const stops: (() => Promise<void> | void)[] = []
  const sending = new Set<() => boolean>()
  const stored = storeCalls()
  const clockMayMove = () =>
    stored.areOver() && [...sending].every((isAtDispatch) => isAtDispatch())

  async function pass(ms: number): Promise<void> {
    for (let left = ms; left > 0; left -= 1_000) {
      second()
      await settle()
      if (clockMayMove()) continue
      await turnsUntil("each answer to reach Dispatch, and the store to answer", clockMayMove, {
        each: stored.passTime(0),
      })
      await settle()
    }
  }

  const passUntil = (what: string, done: () => boolean): Promise<void> =>
    turnsUntil(what, done, {
      each: () => {
        if (clockMayMove()) second()
      },
    })

  async function passThrough(what: string, work: Promise<unknown>): Promise<void> {
    let ended = false
    void work.finally(() => {
      ended = true
    })
    await passUntil(what, () => ended)
    await work
  }

  afterEach(async () => {
    try {
      for (const stop of stops.splice(0).reverse()) await stop()
    } finally {
      jest.useRealTimers()
      globalThis.fetch = realFetch
    }
  })

  const scratchState = useScratchState()

  function machineWithoutRecords(): Machine {
    return {
      host: "Claude Code",
      directory: scratchState(),
      hostRecords: undefined,
      write: async () => undefined,
      completions: async () => [],
      refusesCompletion: undefined,
      rowsWait: undefined,
      sentAt: undefined,
    }
  }

  async function machineOf(host: Host): Promise<Machine> {
    const directory = scratchState()
    const home = join(directory, "home")
    const guarded = <Records extends DeliveryRecords>(records: Records): Records => {
      const store = stored.of(records)
      return {
        ...store,
        append: async (...args: Parameters<DeliveryRecords["append"]>) => {
          const refuses = machine.refusesCompletion
          if (refuses === undefined || !JSON.stringify(args).includes('"kind":"completion"')) {
            return await store.append(...args)
          }
          refuses()
          return {
            kind: "unavailable",
            reason: "the process was killed before this record",
          } as const
        },
      }
    }
    const parts = await (host === "Codex" ? codexParts : claudeParts)(directory, home, guarded)
    const machine: Machine = {
      host,
      directory,
      ...parts,
      refusesCompletion: undefined,
      rowsWait: undefined,
      sentAt: undefined,
    }
    return machine
  }

  type Guard = <Records extends DeliveryRecords>(records: Records) => Records
  type MachineParts = Pick<Machine, "completions" | "hostRecords" | "write">

  async function codexParts(
    directory: string,
    home: string,
    guarded: Guard,
  ): Promise<MachineParts> {
    await mkdir(home, { recursive: true })
    const rollout = writeRollout(home, { thread: SESSION, made: 1 })
    stops.push(rollout.close)
    return {
      write: async (words) => rollout.append(...inputRows(words)),
      completions: () => completionsIn(codexHostRecordsFile(directory, SESSION)),
      hostRecords: {
        file: (session) => codexHostRecordsFile(directory, session),
        knowsTakes: true,
        async open({ binding, listenerTopics, steps }) {
          const records = createCodexHostRecords({
            binding,
            codexHome: home,
            stateDirectory: directory,
            transcriptPath: () => rollout.path,
            steps,
          })
          stops.push(() => records.close())
          const view = await takeOverCodexRecords({
            binding,
            records,
            stateDirectory: directory,
            listenerTopics,
          })
          return view.kind === "found"
            ? { kind: "found", value: { records: guarded(records), view: view.value } }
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
      hostRecords: {
        file: (session) => claudeHostRecordsFile(home, session),
        async open({ binding, listenerTopics, steps }) {
          const records = createClaudeHostRecords({ binding, configDir: home, steps })
          const view = await takeOverClaudeRecords({
            binding,
            records,
            stateDirectory: directory,
            listenerTopics,
          })
          return view.kind === "found"
            ? { kind: "found", value: { records: guarded(records), view: view.value } }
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
    } = {},
  ) {
    const { directory, host, hostRecords } = machine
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
      else void rowsWait.then(() => machine.write(text))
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
    const dispatch = (ms: number) => userTurnDispatchClient(identity, configFile, ms)
    const common = {
      ...listener,
      configFile,
      connection: nats,
      notifier:
        host === "Codex"
          ? queued
          : claudeNotifier(claude, undefined, undefined, inPane ? pane : undefined),
    }
    let hasEnded = false
    const watched =
      (reply: Turns["reply"]): Turns["reply"] =>
      async (...answer) => {
        if (hasEnded) await new Promise<never>(() => undefined)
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
      createUserTurnRouter({
        ...NO_TRANSCRIPT,
        ...turns,
        dispatch,
        effortPicked: () => undefined,
        refreshSettings: () => undefined,
        reply: watched(turns.reply),
        session: claude,
        sessionId: () => identity.id,
        warn: () => undefined,
      })
    const session = await startChannelSession(
      hostRecords === undefined
        ? optionsWithoutRecords(identity, directory, {
            ...common,
            router: (state, reply, taken, tell) => claudeRouter({ state, reply, taken, tell }),
          })
        : optionsWithRecords(identity, directory, {
            ...common,
            dispatch,
            hostRecords,
            ...(host === "Codex" ? { savesAtStopMs: SAVES_AT_STOP_MS } : {}),
            router: (state, reply, taken, tell, records) =>
              host === "Codex"
                ? createCodexUserTurnRouter({
                    ask: async () => {
                      asked += 1
                      return await ask()
                    },
                    deliver: codex.deliver,
                    dispatch,
                    ...(managed ? { managedAcceptance: managedAcceptance() } : {}),
                    records,
                    reply: watched(reply),
                    runningSession: () => identity.id,
                    sessionId: () => identity.id,
                    warn: () => undefined,
                  })
                : claudeRouter({ state, reply, taken, tell, records }),
          }),
    )
    let ending: Promise<unknown> | undefined
    const end = async ({ processLives = false } = {}): Promise<unknown> => {
      ending ??= Promise.all([session.shutdown(), codex.stop()])
      const ended = await ending
      if (!processLives) {
        hasEnded = true
        await turnsUntil("the last post of the ended process to reach Dispatch", clockMayMove)
      }
      return ended
    }
    stops.push(() => passThrough("the session to end", end()))
    await turnsUntil("each store call of the start to end", stored.areOver)
    jest.useFakeTimers()
    let relayed = 0
    return {
      atBridge,
      asked: () => asked,
      end,
      heldRows,
      identity,
      notices: () =>
        shown.filter(({ text }) => !text.startsWith("envoy:") || /^ {2}notice: /m.test(text)),
      ran: () => ran,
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
    const machine = await machineThatOpens(host, async (open) => {
      const opened = await open()
      if (opened.kind !== "found" || order.length > 0) return opened
      const { records, view } = opened.value
      const append: DeliveryRecords["append"] = async (address, batch) => {
        if (!batch.some(({ kind }) => kind === held)) {
          if (thenSilent && order.length > 0) return await new Promise<never>(() => undefined)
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

  return {
    machineOf,
    machineThatOpens,
    machineWithHeldSave,
    machineWithoutRecords,
    pass,
    passThrough,
    passUntil,
    start,
    passStoreTime: stored.passTime,
    storeCallsAreOver: stored.areOver,
  }
}
