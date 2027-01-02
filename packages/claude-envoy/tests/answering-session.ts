import { afterEach, expect, jest } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts"
import type { HostRecord } from "@legion/envoy-client/host/records"
import type { SessionMailHarness } from "@legion/envoy-client/host/session-mail-host"
import type { HostWord } from "@legion/envoy-client/host/session-transport"
import type { NativeClock } from "@legion/envoy-client/native/clock"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import type { DirectReplyStandIn } from "@legion/envoy-client/test/direct-reply-stand-in"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { claudeMailHarness } from "../src/claude-mail-harness"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory, inboxContext, shownContent, takeInbox } from "../src/codex/codex-inbox"
import { codexMailHarness } from "../src/codex/codex-mail-harness"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { codexCardNotifier, SAVES_AT_STOP_MS } from "../src/codex/codex-server"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import {
  type ChannelSessionOptions,
  claudeNotifier,
  type OpenHostRecords,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import { sessionOptions, storeCalls, useScratchState } from "./channel-session-harness"
import { codexDelivery } from "./codex-delivery-options"
import { hookContextRow, inputRows, writeRollout } from "./codex-record-fixture"
import { StandInEnvoy } from "./stand-in-envoy"

export const SESSION = "33333333-3333-4333-8333-333333333333"
export const ANSWER = "The migration guard.\nIt waits for the second replica."

export type Host = "Claude Code" | "Codex"

interface Machine {
  readonly host: Host
  readonly directory: string
  readonly hostRecords: ChannelSessionOptions["hostRecords"]
  readonly write: (shown: Shown) => Promise<void>
  readonly completions: () => Promise<readonly string[]>
  refusesCompletion: (() => void) | undefined
  rowsWait: Promise<void> | undefined
  sentAt: number | undefined
}

interface Shown {
  readonly as: "row" | "turn" | "line"
  readonly text: string
}

interface Given {
  readonly word: () => HostWord | undefined
  readonly isHandled: () => boolean
}

const TIMER_CLOCK: NativeClock = {
  now: () => Date.now(),
  setTimer(ms, run) {
    const timer = setTimeout(run, ms)
    return () => clearTimeout(timer)
  },
}

export const claudeTranscript = (directory: string): string =>
  join(directory, "home", "projects", "workspace", `${SESSION}.jsonl`)

const second = () => jest.advanceTimersByTime(1_000)

async function settle(): Promise<void> {
  for (let turns = 4; turns > 0; turns -= 1) await turn()
}

const endsMessage = ({ kind, payload }: HostRecord): boolean =>
  kind === "completion" && payload.identity.sender !== "envoy"

const completionsIn = async (file: string): Promise<readonly string[]> =>
  completeLines(await readFile(file, "utf8"))
    .map((line) => JSON.parse(line))
    .filter(endsMessage)
    .map(({ payload }) => payload.outcome.kind)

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
  const post =
    (harness: SessionMailHarness, { tries }: DirectReplyStandIn): SessionMailHarness["post"] =>
    async (...answer) => {
      const tried = tries.length
      const isAtDispatch = () => tries.length > tried
      sending.add(isAtDispatch)
      try {
        await harness.post(...answer)
      } finally {
        sending.delete(isAtDispatch)
      }
    }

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

  async function passUntilRecorded(
    machine: Pick<Machine, "completions">,
    recorded: readonly string[],
  ): Promise<void> {
    let kinds: readonly string[] = []
    await turnsUntil(
      `the record of ${recorded.join(", ")}`,
      () => kinds.length >= recorded.length,
      {
        state: () => Bun.inspect(kinds),
        each: () => {
          if (clockMayMove()) second()
        },
        turn: async () => {
          await turn()
          kinds = await machine.completions()
        },
      },
    )
    expect(kinds).toEqual([...recorded])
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

  async function machineOf(host: Host): Promise<Machine> {
    const directory = scratchState()
    const home = join(directory, "home")
    const guarded = <Records extends DeliveryRecords>(records: Records): Records => {
      const store = stored.of(records)
      return {
        ...store,
        append: async (...[address, batch]: Parameters<DeliveryRecords["append"]>) => {
          const refuses = machine.refusesCompletion
          if (refuses === undefined || !batch.some(endsMessage)) {
            return await store.append(address, batch)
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
      write: async ({ as, text }) =>
        rollout.append(...(as === "line" ? [hookContextRow(text)] : inputRows(text))),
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
      write: ({ text: content }) =>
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
      runCommand = async () => "",
      ask = async () => ANSWER,
    }: {
      readonly runCommand?: () => Promise<string>
      readonly ask?: () => Promise<string>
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
    let asked = 0
    let ran = 0

    const show = async (as: Shown["as"], text: string, written = text): Promise<void> => {
      shown.push({ as, text })
      const row = { as, text: written }
      const { rowsWait } = machine
      if (rowsWait === undefined) await machine.write(row)
      else void rowsWait.then(() => machine.write(row))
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
        await show(isRow ? "row" : "turn", message.text)
        return isRow ? { as: "row", uuid: "row-notice" } : { as: "prompt" }
      },
    }
    const claude = modSession({
      link: {
        connected: () => true,
        request: <N extends ModCallName>(call: N, args: ModCallArguments[N]) =>
          (answers[call]?.(args) ??
            Promise.reject(new Error(`unexpected mod call: ${call}`))) as Promise<
            ModCallResults[N]
          >,
      },
      warn: () => undefined,
    })
    const inbox = (session: string) => codexInboxDirectory(directory, session)
    const codex = codexDelivery({
      sessionId: () => identity.id,
      inboxDirectory: inbox,
      queue: ({ content }) => show("turn", content),
    })
    const runToolHook = async (): Promise<void> => {
      let taken: Awaited<ReturnType<typeof takeInbox>> = []
      codex.turnStarted()
      await turnsUntil("the line to wait in the inbox", () => taken.length > 0, {
        turn: async () => {
          await turn()
          taken = await takeInbox(inbox(identity.id), "hook")
        },
      })
      const items = taken.map(({ item }) => item)
      await show("line", items.map(shownContent).join("\n"), inboxContext(items))
      await codex.turnEnded()
    }
    const envoy = new StandInEnvoy()
    const harness =
      host === "Codex"
        ? codexMailHarness({
            delivery: {
              ...codex,
              async showLine(line) {
                await Promise.all([codex.showLine(line), runToolHook()])
              },
            },
            takeFromQueue: async () => false,
            mayHaveSeen: async () => false,
            isLost: async () => false,
          })
        : claudeMailHarness(claude)
    const dispatch = (ms: number) => userTurnDispatchClient(identity, configFile, ms)
    const session = await startChannelSession(
      sessionOptions(identity, directory, {
        configFile,
        dispatch,
        hostRecords,
        native: {
          ...envoy.options((host) => {
            const opened = harness(host)
            return { ...opened, post: post(opened, standIn) }
          }),
          clock: TIMER_CLOCK,
        },
        notifier:
          host === "Codex" ? codexCardNotifier((item) => codex.deliver(item)) : claudeNotifier(claude),
        ...(host === "Codex" ? { savesAtStopMs: SAVES_AT_STOP_MS } : {}),
        router: (reply, records) =>
          host === "Codex"
            ? createCodexUserTurnRouter({
                ask: async () => {
                  asked += 1
                  return await ask()
                },
                deliver: codex.deliver,
                records,
                runningSession: () => identity.id,
              })
            : createUserTurnRouter({
                dispatch,
                effortPicked: () => undefined,
                records,
                refreshSettings: () => undefined,
                reply,
                session: claude,
                warn: () => undefined,
              }),
      }),
    )
    let ending: Promise<unknown> | undefined
    const end = (): Promise<unknown> => {
      ending ??= Promise.all([session.shutdown(), codex.stop()])
      return ending
    }
    stops.push(() => passThrough("the session to end", end()))
    await turnsUntil("the session to take mail", () => envoy.libraries.length > 0)
    await turnsUntil("each store call of the start to end", stored.areOver)
    jest.useFakeTimers()
    const { library } = envoy
    return {
      asked: () => asked,
      end,
      hasLeft: () => library.isClosed,
      identity,
      notices: () =>
        shown.filter(({ text }) => !text.startsWith("envoy:") || /^ {2}notice: /m.test(text)),
      ran: () => ran,
      give(raw: string): Given {
        machine.sentAt ??= Date.now()
        const envelope = { ...JSON.parse(raw), issued_at: machine.sentAt }
        let word: HostWord | undefined
        void library.give(envelope.event_id, JSON.stringify(envelope)).then((answer) => {
          word = answer
        })
        return {
          word: () => word,
          isHandled: () => word === "handled" || word === "handled-before",
        }
      },
      shown,
    }
  }

  async function machineWithHeldCompletion(host: Host) {
    const machine = await machineOf(host)
    const { hostRecords } = machine
    if (!("open" in hostRecords)) {
      throw new Error(`a ${host} session of this harness opens its own records`)
    }
    const { open } = hostRecords
    const order: string[] = []
    const release = Promise.withResolvers<void>()
    const held: OpenHostRecords = async (request) => {
      const opened = await open(request)
      if (opened.kind !== "found") return opened
      const { records, view } = opened.value
      const append: DeliveryRecords["append"] = async (address, batch) => {
        if (!batch.some(({ kind }) => kind === "completion")) {
          return await records.append(address, batch)
        }
        order.push("the save began")
        await release.promise
        const saved = await records.append(address, batch)
        order.push(saved.kind)
        return saved
      }
      return { kind: "found", value: { records: { ...records, append }, view } }
    }
    return {
      machine: { ...machine, hostRecords: { ...hostRecords, open: held } },
      order,
      release: release.resolve,
    }
  }

  return {
    machineOf,
    machineWithHeldCompletion,
    pass,
    passThrough,
    passUntil,
    passUntilRecorded,
    start,
  }
}
