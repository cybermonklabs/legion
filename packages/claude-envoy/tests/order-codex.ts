import { createHash } from "node:crypto"
import { mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import {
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
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  INBOX_CONTEXT_HEADER,
  inboxContext,
  takeInbox,
} from "../src/codex/codex-inbox"
import { processStarted } from "../src/codex/codex-process-reads"
import { runCodexEnvoyServer } from "../src/codex/codex-server"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  hookContextRow,
  inputRows,
  type Rollout,
  type RolloutRow,
  typedRows,
  writeRollout,
} from "./codex-record-fixture"
import { orderIo } from "./order-io"
import { lineOf, PluginProgram } from "./order-plugin"

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const OTHER = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
/** Codex takes a message from its own queue some time after `codex queue` has returned. */
const CODEX_TAKES_MS = 1_000
const HOUR_MS = 60 * 60_000

type TurnEnd = "task_complete" | "turn_aborted"

const turnStarted = (turn: string): RolloutRow => ({
  type: "event_msg",
  payload: { type: "task_started", turn_id: turn, root_turn_id: turn },
})

const turnEnded = (turn: string, type: TurnEnd): RolloutRow => ({
  type: "event_msg",
  payload: { type, turn_id: turn },
})

/** A conversation, with the queue that Codex itself keeps for it. */
class Thread {
  readonly rollout: Rollout
  readonly lines: Line[] = []
  readonly queue: { readonly message: string; readonly clientId: string; readonly at: number }[] = []

  /** The turn that runs, or that a kill has left open: Codex never writes an end for that one. */
  #turn = ""

  constructor(home: string, thread: string, made: number) {
    this.rollout = writeRollout(home, { thread, made })
  }

  startTurn(...inputs: readonly RolloutRow[]): void {
    this.#turn = crypto.randomUUID()
    this.rollout.append(turnStarted(this.#turn), ...inputs)
  }

  endTurn(type: TurnEnd): void {
    this.rollout.append(turnEnded(this.#turn, type))
  }

  take(now: number): boolean {
    for (let taken = 0; ; taken += 1) {
      const [next] = this.queue
      if (next === undefined || next.at + CODEX_TAKES_MS > now) return taken > 0
      this.queue.shift()
      this.startTurn(...inputRows(next.message, next.clientId, now))
      this.endTurn("task_complete")
      this.lines.push(lineOf(next.message))
    }
  }
}

class CodexProgram extends PluginProgram implements OrderProgram {
  readonly #root = mkdtempSync(join(tmpdir(), "codex-orders-"))
  readonly #home = join(this.#root, "codex-home")
  readonly #state = join(this.#root, "plugin-data")
  readonly #records = codexHostRecordsFile(this.#state, THREAD)
  readonly #main: Thread
  readonly #other: Thread
  #current: Thread
  #isBusy = false

  constructor(dispatch: OrderDispatch) {
    super(THREAD, dispatch)
    for (const directory of [this.#home, this.#state]) mkdirSync(directory)
    this.#main = new Thread(this.#home, THREAD, 1)
    this.#other = new Thread(this.#home, OTHER, 2)
    this.#current = this.#main
  }

  /** The files that today's release leaves, by its own names, and the line that Codex wrote for the message. */
  #leavesToday({ step, raw, event, id, words }: TodayRecord): void {
    const at = this.now() - HOUR_MS
    const { dedupe_key } = JSON.parse(raw) as { readonly dedupe_key: string }
    const isMail = step === "today's mail"
    const isQuestion = step === "today's question"
    const text = isMail
      ? renderInbound(raw, THREAD, `notifications.agent.${THREAD}`).content
      : words
    const save = (path: string, value: unknown): void => {
      const file = join(this.#state, path)
      mkdirSync(dirname(file), { recursive: true })
      writeFileSync(file, typeof value === "string" ? value : JSON.stringify(value))
    }
    const take = { sessionId: THREAD, messageId: id }
    const sent = isMail
      ? { at, eventId: event }
      : { at, eventId: event, dispatchMessageId: id, take }
    const digest = createHash("sha256").update(text).digest("hex")
    if (!isQuestion)
      save(join("codex-inbox", THREAD, "sent", `${digest}.json`), { sent: [sent] })
    save(`replay-${THREAD}.json`, {
      ledger: [{ event_id: event, dedupe_key, at }],
      state: { topics: [TODAY_TOPIC] },
      consumer: { follows: { [TODAY_TOPIC]: at } },
    })
    if (!isMail) {
      const handled = isQuestion ? [] : [`${id}#1`]
      save(join("turns", `${THREAD}.json`), { handled, commands: [], rows: [] })
      save(join("turns", `${THREAD}.taken`, `${id}.taken`), "")
    }
    if (isQuestion) return
    this.#main.startTurn(...inputRows(text, Bun.randomUUIDv7("hex", at), at))
    this.#main.endTurn("task_complete")
    this.#main.lines.push(lineOf(text))
  }

  async start(today?: TodayRecord): Promise<void> {
    if (today !== undefined) this.#leavesToday(today)
    this.serve({
      PLUGIN_DATA: this.#state,
      CODEX_HOME: this.#home,
      HOME: this.#root,
      XDG_RUNTIME_DIR: this.#root,
      DISPATCH_STATE_DIR: join(this.#root, "dispatch-state"),
    })
    orderIo.queueMessage = async (thread, message) => {
      this.calls += 1
      const at = [this.#main, this.#other].find(({ rollout }) => rollout.thread === thread)
      if (at === undefined) throw new Error(`Codex has no thread ${thread}`)
      const now = this.now()
      at.queue.push({ message, clientId: Bun.randomUUIDv7("hex", now), at: now })
    }
    const queued = async (thread: string, isIt: (input: string) => boolean) => {
      this.calls += 1
      const queue = [this.#main, this.#other].find(({ rollout }) => rollout.thread === thread)?.queue
      return { queue, at: queue?.findIndex(({ message }) => isIt(message)) ?? -1 }
    }
    orderIo.queue = {
      holds: async (thread, isIt) => (await queued(thread, isIt)).at !== -1,
      take: async (thread, isIt) => {
        const { queue, at } = await queued(thread, isIt)
        if (at === -1) return false
        queue?.splice(at, 1)
        return true
      },
    }
    orderIo.askSideQuestion = async (question) => {
      this.asked.push(question)
      return await this.result(SIDE_ANSWER)
    }
    await this.#boot()
  }

  async #record(): Promise<readonly string[]> {
    const { thread, path } = this.#current.rollout
    const record = codexSessionRecordFile(this.#state, process.ppid)
    const handoff = sessionHandoffFile(this.#state, process.ppid)
    await writeCodexSessionRecord(record, {
      codex_executable: "codex",
      codex_home: this.#home,
      codex_started: processStarted(process.ppid) ?? null,
      cwd: this.#root,
      session_id: thread,
      source: "startup",
      transcript_path: path,
    })
    await writeSessionHandoff(handoff, thread)
    return [record, handoff]
  }

  /** Codex runs the plugin's start hook inside the first turn, so a person's prompt comes before it. */
  async #boot(): Promise<void> {
    this.beginLife()
    orderIo.connect = async () => this.nats
    this.#isBusy = true
    this.#current.startTurn(...typedRows("a person's own prompt"))
    await this.#record()
    this.inside(() => {
      runCodexEnvoyServer().then(
        () => {
          this.failure ??= new Error("the plugin's server ended by itself")
        },
        (error: unknown) => {
          this.failure ??= error
        },
      )
    })
    await this.opened()
    await this.#endTurn("task_complete")
  }

  protected override lineCount(): number {
    return this.#main.lines.length + this.#other.lines.length
  }

  protected override harnessGoesOn(): void {
    if (!this.#isBusy && this.#current.take(this.now())) this.#wrote()
  }

  /** The file system tells the plugin that Codex wrote to the open conversation. */
  #wrote(): void {
    for (const changed of this.life?.watches.get(this.#current.rollout.path) ?? [])
      this.inside(changed)
  }

  override relay(): object | undefined {
    return this.#current === this.#main ? super.relay() : undefined
  }

  async turnStarts(): Promise<void> {
    this.#isBusy = true
    this.#current.startTurn()
    this.#wrote()
    await this.quiet()
  }

  async toolRuns(): Promise<void> {
    const { rollout, lines } = this.#current
    const inbox = codexInboxDirectory(this.#state, rollout.thread)
    const taken = await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES)
    if (taken.length > 0) {
      const items = taken.map(({ item }) => item)
      rollout.append(hookContextRow(inboxContext(items)))
      for (const item of items)
        lines.push(lineOf(inboxContext([item]).slice(INBOX_CONTEXT_HEADER.length + 2)))
      this.#wrote()
    }
    await this.quiet()
  }

  async #endTurn(type: TurnEnd, isSeen = true): Promise<void> {
    if (!this.#isBusy) return
    this.#isBusy = false
    this.#current.endTurn(type)
    if (isSeen) this.#wrote()
    await this.quiet()
  }

  turnEnds(isSeen: boolean): Promise<void> {
    return this.#endTurn("task_complete", isSeen)
  }

  stop(): Promise<void> {
    throw new Error("a Codex session offers no Stop")
  }

  storeFallsSilent(): void {
    orderIo.refusesWrite = (path) => path === this.#records
  }

  storeSavesOneLine(): void {
    let saved = 0
    orderIo.refusesWrite = (path) => path === this.#records && saved++ > 0
  }

  storeAnswers(): void {
    orderIo.refusesWrite = () => false
  }

  protected override async die(): Promise<void> {
    process.stdin.removeAllListeners("end")
    await super.die()
  }

  async killAndStart(): Promise<void> {
    await this.die()
    this.#current = this.#main
    await this.#boot()
  }

  async #switchTo(next: Thread): Promise<void> {
    await this.#endTurn("turn_aborted")
    orderIo.refusesWrite = () => false
    this.#current = next
    for (const path of await this.#record()) {
      const stats = statSync(path)
      for (const listener of this.life?.watchers.get(path) ?? [])
        this.inside(() => listener(stats, stats))
    }
    await this.quiet()
  }

  leave(): Promise<void> {
    return this.#switchTo(this.#other)
  }

  async comeBack(): Promise<void> {
    await this.#switchTo(this.#main)
    await this.opened()
  }

  isSaved(names: readonly string[]): boolean {
    const saved = [this.#records, this.#main.rollout.path].map((path) => {
      try {
        return readFileSync(path, "utf8")
      } catch {
        return ""
      }
    })
    return names.some((name) => saved.some((text) => text.includes(name)))
  }

  conversation(): readonly Line[] {
    return this.#main.lines
  }

  otherConversation(): readonly Line[] {
    return this.#other.lines
  }

  async end(): Promise<void> {
    await this.die()
    for (const { rollout } of [this.#main, this.#other]) rollout.close()
    rmSync(this.#root, { recursive: true, force: true })
  }
}

/** Codex offers a Stop no message and runs no command, and a crash loses none of the lines that it has written. */
const NOT_ON_CODEX: readonly Step[] = [
  "Stop",
  "link breaks",
  "killed, unsaved lines kept",
  "today's command",
  "today's stopped message",
]

export const codexHost: OrderHost = {
  program: (dispatch) => new CodexProgram(dispatch),
  session: THREAD,
  steps: ORDER_STEPS.filter((step) => !NOT_ON_CODEX.includes(step)),
  command: { mark: "/", result: CODEX_COMMAND_REFUSAL },
  allows: {
    repeatAfterBreak: true,
    questionLostAtBreak: true,
    unreadCountsAsSeen: false,
    waitingMailMovesAtStop: false,
    takesSendsOneByOne: false,
    hiddenRetryUntold: true,
  },
}
