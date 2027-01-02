import { afterEach } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import {
  appendFileSync,
  closeSync,
  existsSync,
  fstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
  writeSync,
} from "node:fs"
import { basename, join, resolve } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { TOKEN_PATH } from "@legion/cipher-client/wire"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { UnsubscribeRequest } from "@legion/envoy-client/dispatch-http"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { FollowListener } from "@legion/envoy-client/test/follow-answers-conformance"
import { pathGrant } from "@legion/envoy-client/test/native-modules"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import type { DeliveryRequest, EnvoyGapKey } from "@legion/envoy-client/transport"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { type Truthy, until } from "@legion/test-fixtures/wait"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { codexServersDirectory } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import {
  codexSessionRecordFile,
  readCodexSessionRecord,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { codexRoleBindingPath } from "../src/legion/codex-role-binding"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { runStops, type Stop } from "./cleanup-sequence"
import type { NativeSettings } from "./codex-native-entry"
import { NativeLink } from "./codex-native-link"
import {
  clientIdOf,
  holdFiles,
  queueAppServer,
  queuedCalls,
  storeCall,
  takeCall,
} from "./codex-queue-standin"
import { codexRecordOutage } from "./codex-record-outage"
import {
  ISSUE_MESSAGE_TOPIC,
  issueMessageFrame,
  personPostFrame,
  personSendFrame,
} from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"
import { type Collected, collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const nativeEntry = resolve(import.meta.dir, "codex-native-entry.ts")
const toolHookEntry = resolve(import.meta.dir, "..", "hooks", "codex-tool-hook.ts")
const sessionHookEntry = resolve(import.meta.dir, "..", "hooks", "codex-hook.ts")
const promptHookEntry = resolve(import.meta.dir, "..", "hooks", "codex-prompt-hook.ts")

const TURN = "01a2b5d3-57b1-79e1-b2ff-a59d8d977e16"
export const CLOCK_AHEAD_MS = 60_000
export const MANAGED_ROLE = "managed-codex-role"

export interface HistoryBase {
  readonly thread_id: string
  readonly end_ordinal_exclusive: number
  readonly end_byte_offset: number
}

export interface RolloutRow {
  readonly type: string
  readonly payload: Readonly<Record<string, unknown>>
  readonly at?: number | null
}

export interface Rollout {
  readonly path: string
  readonly thread: string
  append(...rows: readonly RolloutRow[]): void
  here(): HistoryBase
  close(): void
}

export interface RolloutStart {
  readonly thread: string
  readonly made: number
  readonly suffix?: string
  readonly base?: HistoryBase
  readonly forkedFrom?: string
  readonly client?: Readonly<Record<string, unknown>>
}

export const PROGRAMS_THREAD = {
  originator: "legion",
  source: "vscode",
  thread_source: undefined,
} as const

export function writeRollout(home: string, of: RolloutStart): Rollout {
  const day = join(home, "sessions", "2026", "12", "27")
  mkdirSync(day, { recursive: true })
  const time = `2026-12-27T05-${String(of.made).padStart(2, "0")}-00`
  const suffix = of.suffix === undefined ? "" : `_${of.suffix}`
  const path = join(day, `rollout-${time}-${of.thread}${suffix}.jsonl`)
  const file = openSync(path, "a")
  let ordinal = of.base?.end_ordinal_exclusive ?? 0
  const append = (...rows: readonly RolloutRow[]): void => {
    for (const { at = Date.now(), type, payload } of rows) {
      const named =
        payload["type"] === "item_completed" ? { ...payload, thread_id: of.thread } : payload
      const time = at === null ? {} : { timestamp: new Date(at).toISOString() }
      const row = { ...time, ordinal, type, payload: named }
      writeSync(file, `${JSON.stringify(row)}\n`)
      ordinal += 1
    }
  }
  append({
    type: "session_meta",
    payload: {
      id: of.thread,
      session_id: of.thread,
      timestamp: new Date().toISOString(),
      cwd: home,
      originator: "codex-tui",
      cli_version: "0.171.0",
      source: "cli",
      thread_source: "user",
      model_provider: "standin",
      history_mode: "paginated",
      ...of.client,
      ...(of.base === undefined ? {} : { history_base: of.base }),
      ...(of.forkedFrom === undefined
        ? {}
        : { forked_from_id: of.forkedFrom, forked_from_ordinal_exclusive: ordinal }),
    },
  })
  return {
    path,
    thread: of.thread,
    append,
    here: () => ({
      thread_id: of.suffix ?? of.thread,
      end_ordinal_exclusive: ordinal,
      end_byte_offset: fstatSync(file).size,
    }),
    close: () => closeSync(file),
  }
}

export function codexWrites(transcript: string, ...rows: readonly RolloutRow[]): void {
  const timestamp = new Date().toISOString()
  for (const { type, payload } of rows) {
    appendFileSync(transcript, `${JSON.stringify({ timestamp, type, payload })}\n`)
  }
}

function messageRow(
  role: "developer" | "user",
  words: string,
  kind: string,
  provenance: Readonly<Record<string, unknown>>,
  at: number,
): RolloutRow {
  return {
    at,
    type: "response_item",
    payload: {
      type: "message",
      id: `msg_${Bun.randomUUIDv7("hex", at)}`,
      role,
      content: [{ type: "input_text", text: words }],
      internal_chat_message_metadata_passthrough: {
        turn_id: TURN,
        create_time: at / 1_000,
        content_item_kinds: [kind],
        content_item_metadata: [{ provenance }],
      },
    },
  }
}

export function userRow(words: string, at: number = Date.now()): RolloutRow {
  return messageRow("user", words, "user.text", { type: "user" }, at)
}

export function completedRow(words: string, clientId: string, at: number = Date.now()): RolloutRow {
  return {
    at,
    type: "event_msg",
    payload: {
      type: "item_completed",
      turn_id: TURN,
      item: {
        type: "UserMessage",
        id: Bun.randomUUIDv7("hex", at),
        client_id: clientId,
        content: [{ type: "text", text: words, text_elements: [] }],
      },
      started_at_ms: at,
      completed_at_ms: at,
    },
  }
}

export function inputRows(
  words: string,
  clientId: string = Bun.randomUUIDv7(),
  at: number = Date.now(),
): readonly RolloutRow[] {
  return [userRow(words, at), completedRow(words, clientId, at)]
}

export function typedRows(words: string): readonly RolloutRow[] {
  return inputRows(words, crypto.randomUUID())
}

export function hookContextRow(words: string): RolloutRow {
  const provenance = { type: "harness", hook: true }
  return messageRow("developer", words, "hooks.additional_context", provenance, Date.now())
}

export const TOOL_USE = "call_1"

export function toolCallRow(callId = TOOL_USE): RolloutRow {
  return {
    type: "response_item",
    payload: {
      type: "function_call",
      id: `fc_${Bun.randomUUIDv7()}`,
      name: "exec_command",
      arguments: "{}",
      call_id: callId,
    },
  }
}

export function toolResultRow(output: string, callId = TOOL_USE): RolloutRow {
  return {
    type: "response_item",
    payload: {
      type: "function_call_output",
      id: `fco_${Bun.randomUUIDv7()}`,
      call_id: callId,
      output,
      internal_chat_message_metadata_passthrough: {
        turn_id: TURN,
        create_time: Date.now() / 1_000,
      },
    },
  }
}

export const turnStarted: RolloutRow = {
  type: "event_msg",
  payload: { type: "task_started", turn_id: TURN, root_turn_id: TURN },
}

export const turnStartedBy = (trigger: "queue" | "user"): RolloutRow => ({
  ...turnStarted,
  payload: {
    ...turnStarted.payload,
    turn_attribution: { turn_id: TURN, turn_trigger: trigger },
  },
})

export const turnEnded: RolloutRow = {
  type: "event_msg",
  payload: { type: "task_complete", turn_id: TURN, last_agent_message: null },
}

export const turnLeftOpen = (): RolloutRow => ({ ...turnStarted, at: Date.now() - 60 * 60_000 })

export const turnRunsAhead = (): RolloutRow => ({
  ...turnStarted,
  at: Date.now() + CLOCK_AHEAD_MS,
})

export const turnInterrupted: RolloutRow = {
  type: "event_msg",
  payload: { type: "turn_aborted", turn_id: TURN, reason: "interrupted" },
}

export const compacted: RolloutRow = {
  type: "compacted",
  payload: {
    message: "A summary of the earlier turns.",
    replacement_history: [],
    window_number: 2,
  },
}

interface QueueExit {
  readonly code: number
  readonly stderr: string
}

const STORED: QueueExit = { code: 0, stderr: "" }

export const REFUSED: QueueExit = {
  code: 1,
  stderr:
    "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than 100 submissions (code -32600)\n",
}

export const NO_ANSWER: QueueExit = {
  code: 1,
  stderr: "Error: the app server closed the connection before it replied\n",
}

export interface QueueRun {
  readonly thread: string | undefined
  readonly message: string
  readonly clientId: string
  readonly pid: number
  end(exit?: QueueExit): void
  take(): void
  waits(): boolean
}

export interface RelayedFrame {
  readonly subject: string
  readonly payload: string
  readonly scopeSubject?: string
  readonly storedAt?: string
  readonly seq?: number
  readonly delivered?: number
}

export interface PersonOptions {
  readonly attempt?: number
  readonly post?: boolean
  readonly mode?: "steer" | "aside" | "btw"
  readonly stored?: string
  readonly editedAt?: string
  readonly issuedAt?: number
}

export interface TokenRequest {
  readonly session: string | null
  readonly paths: string | null
  readonly token: string
}

export interface RecordedAttempt {
  readonly attempt: number
  readonly kind: string
  readonly row?: number
}

export type Fate = "done" | "queued"

export type DispatchStep = "accept" | "reply"

export type KillAt = "before it" | "with its answer lost" | "before the record"

interface HeldRequest {
  readonly store: () => Promise<void>
  readonly answer: () => Promise<void>
}

interface CodexFixtureRemoval {
  readonly topics: readonly string[]
  readonly left: readonly string[]
}

interface CodexFixtureRegistration {
  readonly instance: string
  readonly topics: readonly string[]
  readonly delivery: DeliveryRequest
}

export interface ToolAnswer {
  readonly id?: number
  readonly result?: { readonly content: readonly { readonly text?: string }[] } | null
  readonly error?: { readonly message: string }
}

export function codexConversations() {
  const stops: Stop[] = []
  afterEach(async () => {
    useRowGuard(60_000)
    await runStops(stops)
  }, 60_000)
  const makeDirectory = temporaryDirectories("codex-record")
  const makeSocketDirectory = temporaryDirectories("codex-record-queue-", {
    root: socketRoot("the managed Codex queue", (root) =>
      socketPathRefusal(join(root, "codex-record-queue-XXXXXX", "queue.sock")),
    ),
  })
  const makeToolSockets = temporaryDirectories("codex-record-tools-", {
    root: socketRoot("the Codex plugin server's tool socket", (root) =>
      socketPathRefusal(
        join(root, "codex-record-tools-XXXXXX", "codex-envoy-tools-XXXXXX", "sock"),
      ),
    ),
  })

  return (
    thread: string,
    options: {
      readonly follows?: readonly string[]
      readonly listener?: FollowListener
      readonly registrationReply?: Promise<void>
      readonly managed?: boolean
      readonly podSession?: string
      readonly signsIn?: boolean
      readonly brokerSays?: "legacy" | "native"
      readonly roleHolder?: string
    } = {},
  ) => {
    const root = makeDirectory()
    const toolSockets = makeToolSockets()
    const home = join(root, "codex-home")
    const state = join(root, "plugin-data")
    const queue = join(root, "queue")
    for (const directory of [home, state, queue]) mkdirSync(directory)
    let running: { readonly thread: string; readonly path: string | null } = { thread, path: null }
    const session = (): string => options.podSession ?? running.thread
    const inbox = (): string => codexInboxDirectory(state, running.thread)
    const podEnv: Readonly<Record<string, string>> =
      options.podSession === undefined
        ? {}
        : {
            AGENT_SESSION_OMP_ID: options.podSession,
            CODEX_ENVOY_POD_REGISTRATION_PID: String(process.pid),
          }

    const signsIn = options.managed === true || options.signsIn === true
    const hub = new FakeNatsServer(signsIn ? { nonce: crypto.randomUUID() } : {})
    const native = new NativeLink()
    const tokenRequests: TokenRequest[] = []
    const dispatch = new RecordedDispatch()
    const holds = new Map<DispatchStep, (request: HeldRequest) => void>()
    const registrations: CodexFixtureRegistration[] = []
    const confirmedGaps: EnvoyGapKey[] = []
    const interests = new Set(options.follows)
    const unsubscribes: UnsubscribeRequest[] = []
    const unsubscribeReports: string[] = []
    const heldReports: {
      readonly at: number
      readonly count: unknown
      readonly reason: unknown
    }[] = []
    const releases: string[] = []
    const removals: CodexFixtureRemoval[] = []
    const listed = new Map<string, Set<string>>()
    const listedFor = (id: string): Set<string> => {
      const topics = listed.get(id) ?? new Set<string>()
      listed.set(id, topics)
      return topics
    }
    const roleClaims: { readonly role: string; readonly session_id: string }[] = []
    const sends: { readonly from: unknown; readonly to: unknown; readonly message: unknown }[] = []
    let gap: EnvoyGapKey | undefined
    let hasGapWithoutKey = false
    let firstRegistration = 0
    let refusesRegistrations = false
    let refusedCount = 0
    let refusesReleases = false
    const services = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      idleTimeout: 0,
      fetch: async (request) => {
        const url = new URL(request.url)
        const { pathname } = url
        if (pathname === TOKEN_PATH) {
          const token = fixtureSecret("envoy")
          const form = new URLSearchParams(await request.text())
          const paths = form.get("envoy_paths")
          tokenRequests.push({ session: form.get("session"), paths, token })
          if (paths !== null && options.brokerSays !== undefined) {
            return Response.json(pathGrant(token, { envoy_path: options.brokerSays }))
          }
          return Response.json({
            access_token: token,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: 600,
            credential_id: "codex-record-fixture",
          })
        }
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const interest = { session_id: session(), machine_id: "test", dir: root }
        if (request.method === "DELETE" || pathname === "/v1/interests/unsubscribe") {
          releases.push(`${request.method} ${pathname}`)
          if (refusesReleases) {
            return Response.json({ error: "the listener ends no follow" }, { status: 503 })
          }
          const isLeaving = request.method === "DELETE"
          if (isLeaving) await options.listener?.leave()
          const failure = isLeaving ? undefined : options.listener?.failure()
          if (failure !== undefined) return failure
          const ended = read.body["topics"]
          const removed: readonly string[] = Array.isArray(ended) ? ended : []
          for (const topic of removed) interests.delete(topic)
          if (!isLeaving) {
            const row = listedFor(read.body["session_id"] as string)
            for (const topic of removed) row.delete(topic)
            removals.push({ topics: removed, left: [...row] })
            return Response.json({ removed })
          }
        }
        if (options.managed !== true && pathname.startsWith("/v1/roles/")) {
          if (request.method === "GET") {
            const role = decodeURIComponent(pathname.slice("/v1/roles/".length))
            const holder = options.roleHolder ?? roleClaims.at(-1)?.session_id ?? session()
            return Response.json({ role, holder, last_seen: 1 })
          }
          const claim = read.body as { role: string; session_id: string }
          roleClaims.push(claim)
          return Response.json({ ...interest, session_id: claim.session_id, topics: [] })
        }
        if (pathname === "/v1/messages/send") {
          const { source_session: from, target_session: to, message } = read.body
          sends.push({ from, to, message })
          const topic = legacyAgentSubject(String(to))
          return Response.json({
            event_id: `evt-sent-${sends.length}`,
            source_event_id: `evt-sent-${sends.length}`,
            trace_id: `trace-sent-${sends.length}`,
            source: "agent",
            source_session: from,
            topic,
            dedupe_key: `delivery-evt-sent-${sends.length}`,
            issued_at: 1_760_000_000_000,
            payload_summary: message,
            recipient: to,
            recipient_state: "live",
            state: "connected",
          })
        }
        if (pathname === "/v1/interests/subscribe") {
          if (refusesRegistrations) {
            refusedCount += 1
            return Response.json({ error: "the listener takes no session" }, { status: 409 })
          }
          const asking = read.body["session_id"] as string
          const delivery = read.body["delivery"] as DeliveryRequest
          const topics = read.body["topics"] as string[]
          const failure = options.listener?.failure(topics)
          if (failure !== undefined) return failure
          const instance = read.body["client_instance_id"] as string
          registrations.push({ instance, topics, delivery })
          if (options.registrationReply !== undefined) await options.registrationReply
          for (const topic of topics) listedFor(asking).add(topic)
          const confirmed = delivery.confirmed_gap
          if (
            gap !== undefined &&
            confirmed?.stream_id === gap.stream_id &&
            confirmed.sequence === gap.sequence
          ) {
            confirmedGaps.push({ ...gap })
            gap = undefined
          }
          const withoutKey = hasGapWithoutKey ? { gap: true } : {}
          hasGapWithoutKey = false
          return Response.json({
            ...interest,
            session_id: asking,
            topics: read.body["topics"],
            ...options.listener?.warnings(asking),
            delivery: {
              ...consumerDelivery(asking),
              ...(gap === undefined ? withoutKey : { gap: true, gap_key: gap }),
            },
          })
        }
        if (pathname === `/v1/interests/${session()}`) {
          return Response.json({ ...interest, topics: [...interests] })
        }
        if (request.method === "PATCH" && pathname === `/api/v2/agents/${session()}`) {
          const { held_messages: held } = (await request.json()) as {
            readonly held_messages?: { readonly count?: unknown; readonly reason?: unknown }
          }
          heldReports.push({ at: Date.now(), count: held?.count, reason: held?.reason })
          const key = request.headers.get("Idempotency-Key") ?? ""
          return Response.json({ outcome: "changed" }, { headers: { "Idempotency-Key": key } })
        }
        if (pathname.includes("/unsubscribe-requests")) {
          const reported = /\/unsubscribe-requests\/([^/]+)\/report$/.exec(pathname)?.[1]
          if (reported === undefined) {
            const total = unsubscribes.length
            return Response.json({ items: unsubscribes, total, limit: 200, offset: 0 })
          }
          unsubscribeReports.push(reported)
          const at = unsubscribes.findIndex(({ event_id }) => event_id === reported)
          if (at >= 0) unsubscribes.splice(at, 1)
          const key = request.headers.get("Idempotency-Key") ?? ""
          return new Response(null, { status: 204, headers: { "Idempotency-Key": key } })
        }
        const respond = async (): Promise<Response> =>
          (await dispatch.answer(url, {
            method: request.method,
            headers: request.headers,
            body: JSON.stringify(read.body),
          })) ??
          (request.method === "DELETE"
            ? new Response(null, { status: 200 })
            : Response.json({ error: "not found" }, { status: 404 }))
        const called = pathname.replace(/direct-replies$/, "reply").replace(/\/state$/, "/accept")
        const step = /\/(accept|reply)$/.exec(called)?.[1]
        const hold = holds.get(step as DispatchStep)
        if (hold !== undefined) {
          holds.delete(step as DispatchStep)
          const { promise, resolve } = Promise.withResolvers<Response>()
          hold({
            store: async () => {
              await respond()
            },
            answer: async () => resolve(await respond()),
          })
          return await promise
        }
        return await respond()
      },
    })
    stops.push(() => {
      services.stop(true)
      hub.stopNow()
    })

    const codex = join(root, "codex")
    writeFileSync(
      codex,
      `#!/bin/sh
${queueAppServer(queue)}
n=1
until mkdir '${queue}'/$n 2>/dev/null; do
  [ -d '${queue}' ] || exit 1
  n=$((n + 1))
done
call='${queue}'/$n
echo $$ > "$call/pid"
for arg in "$@"; do printf '%s\\0' "$arg"; done > "$call/args.part"
mv "$call/args.part" "$call/args"
while [ -d "$call" ] && [ ! -e "$call/exit" ]; do sleep 0.02; done
[ -e "$call/exit" ] || exit 1
cat "$call/stderr" >&2
exit "$(cat "$call/exit")"
`,
      { mode: 0o755 },
    )

    const runs: QueueRun[] = []
    let taken = 0
    const queuedRuns = (): number => {
      for (;;) {
        const call = join(queue, String(runs.length + 1))
        if (!existsSync(join(call, "args"))) return runs.length
        const words = readFileSync(join(call, "args"), "utf8").split("\0")
        const message = words.find((word) => word.startsWith("--message="))
        if (message === undefined) throw new Error(`codex ran with ${JSON.stringify(words)}`)
        runs.push({
          thread: words[words.indexOf("--thread") + 1],
          message: message.slice("--message=".length),
          clientId: clientIdOf(queue, basename(call)),
          pid: Number(readFileSync(join(call, "pid"), "utf8")),
          end({ code, stderr } = STORED) {
            writeFileSync(join(call, "stderr"), stderr)
            writeFileSync(join(call, "exit.part"), String(code))
            renameSync(join(call, "exit.part"), join(call, "exit"))
          },
          take: () => takeCall(queue, basename(call)),
          waits: () => queuedCalls(queue).some(({ id }) => id === basename(call)),
        })
      }
    }

    let server: Bun.Subprocess<"pipe", "pipe", "pipe"> | undefined
    let serverChildPid: number | undefined
    let codexPid = process.pid
    let stdout: Collected | undefined
    let stderr: Collected | undefined
    const describe = (): string =>
      `codex queue ran ${queuedRuns()} times; relay answers ${JSON.stringify(hub.published)}; stderr:\n${stderr?.text() ?? ""}`
    const waitUntil = async <T>(what: string, probe: () => T): Promise<Truthy<Awaited<T>>> => {
      try {
        return await until(what, probe)
      } catch (error) {
        throw new Error(`${messageFor(error)}; ${describe()}`, { cause: error })
      }
    }

    const subscribed = (of: string = session()): boolean =>
      hub.openSubscribers(deliverSubject(of)).length > 0
    const timesLogged = (text: string): number => (stderr?.text().split(text).length ?? 1) - 1
    const logs = (text: string): boolean => timesLogged(text) > 0
    const takesNoMail = (): boolean => logs("durable delivery is disconnected")
    const waitsForRecords = (): boolean => logs("durable delivery waits for this session's records")

    const stopServer = async (): Promise<void> => {
      const killed = server
      if (killed === undefined) return
      server = undefined
      if (serverChildPid === undefined) killed.kill("SIGKILL")
      else {
        try {
          process.kill(serverChildPid, "SIGKILL")
        } catch (error) {
          if (!hasErrnoCode(error, "ESRCH")) throw error
        }
        serverChildPid = undefined
      }
      await killed.exited
    }
    const kill = async (): Promise<void> => {
      await stopServer()
      await waitUntil("the killed server's connection to close", () => hub.liveConnections === 0)
    }
    const end = async (): Promise<void> => {
      const ending = server
      if (ending === undefined) throw new Error("no Codex Envoy server runs")
      await ending.stdin.end()
      await waitUntil("the server to end with its input", () => ending.exitCode !== null)
      server = undefined
      serverChildPid = undefined
    }
    stops.push(stopServer)

    const record = async (
      transcript: Rollout,
      isFork = false,
      source: "fork" | "resume" | "startup" = "startup",
      cwd = root,
    ): Promise<void> => {
      const started = processStarted(codexPid)
      if (started === undefined) throw new Error("this process's start cannot be read")
      running = transcript
      await writeCodexSessionRecord(codexSessionRecordFile(state, codexPid), {
        codex_executable: codex,
        codex_home: home,
        codex_started: started,
        cwd,
        session_id: transcript.thread,
        source,
        transcript_path: transcript.path,
      })
      await writeSessionHandoff(sessionHandoffFile(state, codexPid), transcript.thread, isFork)
    }

    const serverEnv = (): Record<string, string> => ({
      PATH: process.env["PATH"] ?? "",
      HOME: root,
      XDG_RUNTIME_DIR: root,
      TMPDIR: toolSockets,
      CODEX_HOME: home,
      PLUGIN_DATA: state,
      ENVOY_NATS_URL: hub.url,
      ENVOY_NATIVE_NATS_URL: hub.url,
      ENVOY_URL: services.url.origin,
      ENVOY_HEARTBEAT_MS: "200",
      DISPATCH_URL: services.url.origin,
      ...(signsIn ? {} : { DISPATCH_TOKEN: fixtureSecret("codex") }),
      ...(options.signsIn === true ? { ...signInEnv(), NATS_AUTH: "broker" } : {}),
      DISPATCH_STATE_DIR: join(root, "dispatch-state"),
      ...NO_TRANSPILER_CACHE,
      ...podEnv,
    })
    const start = async (
      transcript: Rollout,
      launch: {
        readonly env?: Readonly<Record<string, string>>
        readonly preload?: string
        readonly native?: NativeSettings
        readonly entry?: string
      } = {},
    ): Promise<void> => {
      const privateQueue = launch.env?.["LEGION_CODEX_QUEUE_REMOTE"] !== undefined
      const childFile = join(root, "envoy-child")
      if (privateQueue) rmSync(childFile, { force: true })
      else {
        codexPid = process.pid
        await record(transcript)
      }
      const before = registrations.length
      firstRegistration = before
      const child = Bun.spawn(
        [
          ...(privateQueue
            ? [
                "/bin/sh",
                "-c",
                'exec 3<&0; "$@" <&3 & child=$!; printf "%s\\n" "$child" > "$LEGION_TEST_CODEX_ENVOY_CHILD"; wait "$child"',
                "codex-exec-fixture",
              ]
            : []),
          process.execPath,
          ...(launch.preload === undefined ? [] : ["--preload", launch.preload]),
          ...(launch.native === undefined
            ? [launch.entry ?? channelEntry, "--host", "codex"]
            : [nativeEntry]),
        ],
        {
          cwd: root,
          env: {
            ...serverEnv(),
            ...(launch.native === undefined
              ? {}
              : { LEGION_TEST_CODEX_NATIVE: JSON.stringify(launch.native) }),
            ...(privateQueue ? { LEGION_TEST_CODEX_ENVOY_CHILD: childFile } : {}),
            ...launch.env,
          },
          stdin: "pipe",
          stdout: "pipe",
          stderr: "pipe",
          ...(launch.native === undefined ? {} : { ipc: native.answered }),
        },
      )
      native.opened((call) => child.send(call))
      server = child
      stdout = collected(child.stdout)
      stderr = collected(child.stderr)
      if (privateQueue) {
        serverChildPid = await waitUntil("the managed Codex parent to start Envoy", () => {
          if (child.exitCode !== null) throw new Error("the managed Codex parent exited")
          if (!existsSync(childFile)) return undefined
          const pid = Number(readFileSync(childFile, "utf8").trim())
          return Number.isInteger(pid) && pid > 1 ? pid : undefined
        })
        codexPid = child.pid
        await record(transcript)
      }
      await waitUntil("the session to register, or to say that it takes no mail", () => {
        if (child.exitCode !== null || child.signalCode !== null) {
          throw new Error("the Codex Envoy server exited while starting")
        }
        if (launch.env?.["ENVOY_NATS_URL"] === "") return true
        if (options.brokerSays === "native") return true
        return (
          (subscribed() && registrations.length > before) ||
          takesNoMail() ||
          native.hasOpened(transcript.thread)
        )
      })
    }

    let calls = 0
    const callOnce = async (
      to: Pick<Bun.Subprocess<"pipe">, "stdin">,
      said: Collected | undefined,
      name: string,
      args: Readonly<Record<string, unknown>>,
      caller?: string,
    ): Promise<ToolAnswer> => {
      calls += 1
      const id = calls
      const params = {
        name,
        arguments: args,
        ...(caller === undefined ? {} : { _meta: { threadId: caller } }),
      }
      to.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method: "tools/call", params })}\n`)
      await to.stdin.flush()
      return await waitUntil(`the answer of ${name}`, () =>
        completeLines(said?.text() ?? "")
          .map((line): ToolAnswer => JSON.parse(line))
          .find((answer) => answer.id === id),
      )
    }
    const askServer = async (
      name: string,
      args: Readonly<Record<string, unknown>>,
    ): Promise<ToolAnswer> => {
      if (server === undefined) throw new Error("no Codex Envoy server runs")
      return await callOnce(server, stdout, name, args)
    }
    const callTool = async (
      name: string,
      args: Readonly<Record<string, unknown>>,
    ): Promise<NonNullable<ToolAnswer["result"]>> => {
      const answered = await waitUntil(`a result of ${name}`, async () => {
        const { result } = await askServer(name, args)
        return result == null ? undefined : { result }
      })
      return answered.result
    }
    const startBeside = async (transcript: Rollout) => {
      const before = registrations.length
      const codex = Bun.spawn(
        [
          "/bin/sh",
          "-c",
          'exec 3<&0; "$@" <&3 & wait "$!"',
          "codex-beside",
          process.execPath,
          channelEntry,
          "--host",
          "codex",
        ],
        { cwd: root, env: serverEnv(), stdin: "pipe", stdout: "pipe", stderr: "ignore" },
      )
      stops.push(async () => {
        await codex.stdin.end()
        await codex.exited
      })
      const said = collected(codex.stdout)
      const own = codexPid
      codexPid = codex.pid
      try {
        await record(transcript)
      } finally {
        codexPid = own
      }
      await waitUntil("the second Codex to register", () =>
        registrations.slice(before).some(({ instance }) => instance !== registrations[0]?.instance),
      )
      return (name: string, args: Readonly<Record<string, unknown>>) =>
        waitUntil(`a result of ${name} in the second Codex`, async () => {
          const { result } = await callOnce(codex, said, name, args)
          return result ?? undefined
        })
    }
    const startWaiting = async ({ thread: caller }: Rollout) => {
      const servers = codexServersDirectory(state, codexPid)
      const listed = (): number =>
        readdirSync(servers).filter((name) => name.endsWith(".json")).length
      const before = listed()
      const child = Bun.spawn([process.execPath, channelEntry, "--host", "codex"], {
        cwd: root,
        env: serverEnv(),
        stdin: "pipe",
        stdout: "pipe",
        stderr: "ignore",
      })
      stops.push(async () => {
        child.kill("SIGKILL")
        await child.exited
      })
      const said = collected(child.stdout)
      await waitUntil("the waiting server to list itself", () => listed() > before)
      return (name: string, args: Readonly<Record<string, unknown>>): Promise<ToolAnswer> =>
        callOnce(child, said, name, args, caller)
    }

    let sequence = 0
    const send = (frame: RelayedFrame): { answers(): string[] } => {
      sequence += 1
      const reply = `_INBOX.record-${sequence}`
      hub.deliverRelay(session(), { seq: sequence, ...frame, reply })
      return {
        answers: () =>
          hub.published.filter(({ subject }) => subject === reply).map(({ payload }) => payload),
      }
    }

    const nextRun = async (): Promise<QueueRun> => {
      const run = await waitUntil("another codex queue run", () => {
        queuedRuns()
        return runs[taken]
      })
      taken += 1
      return run
    }

    const handOver = async (frame: RelayedFrame, exit: QueueExit): Promise<QueueRun> => {
      const sent = send(frame)
      const run = await nextRun()
      run.end(exit)
      await waitUntil("the failed run's answer", () => sent.answers().includes("nak"))
      return run
    }

    const relayOnce = async (frame: RelayedFrame): Promise<Fate | "nak"> => {
      const sent = send(frame)
      return await waitUntil(
        "the message to be answered as handled or handed to Codex",
        (): Fate | "nak" | undefined => {
          if (queuedRuns() > taken) return "queued"
          const answers = sent.answers()
          if (answers.includes("done")) return "done"
          return answers.includes("nak") ? "nak" : undefined
        },
      )
    }

    const relayUntilTaken = async (frame: RelayedFrame): Promise<Fate> => {
      for (;;) {
        const fate = await relayOnce(frame)
        if (fate !== "nak") return fate
      }
    }

    const relay = async (frame: RelayedFrame): Promise<Fate> => {
      const fate = await relayUntilTaken(frame)
      if (fate === "queued") (await nextRun()).end()
      return fate
    }

    const holdStep = (step: DispatchStep): Promise<HeldRequest> => {
      const { promise, resolve } = Promise.withResolvers<HeldRequest>()
      holds.set(step, resolve)
      return promise
    }

    const killAt = async (frame: RelayedFrame, step: DispatchStep, at: KillAt): Promise<void> => {
      const outage = codexRecordOutage(codexHostRecordsFile(state, session()))
      const arrival = holdStep(step)
      send(frame)
      const request = await arrival
      if (at === "with its answer lost") await request.store()
      if (at === "before the record") {
        outage.begin()
        await request.answer()
        await waitUntil("the record to be refused", waitsForRecords)
      }
      await kill()
      if (at === "before the record") outage.end()
    }

    const fates = async <Name extends string>(
      frames: Readonly<Record<Name, RelayedFrame>>,
    ): Promise<Record<Name, Fate>> => {
      const read: Partial<Record<Name, Fate>> = {}
      for (const name of Object.keys(frames) as Name[]) read[name] = await relay(frames[name])
      return read as Record<Name, Fate>
    }

    const waitingEntries = (): readonly string[] => {
      const directory = join(inbox(), "waiting")
      return existsSync(directory) ? readdirSync(directory) : []
    }
    const waiting = (): number => waitingEntries().length

    const nativeRuns: {
      readonly thread: string
      readonly message: string
      readonly clientId: string
    }[] = []
    let nativeTaken = 0
    let cutAdd:
      | { readonly isStored: boolean; readonly closes: boolean; readonly arrived: () => void }
      | undefined
    const cutNextAdd = (isStored: boolean, closes = false): Promise<void> => {
      const { promise, resolve } = Promise.withResolvers<void>()
      cutAdd = { isStored, closes, arrived: resolve }
      return promise
    }
    const nextNativeRun = async () => {
      const run = await waitUntil("another native Codex queue input", () => nativeRuns[nativeTaken])
      nativeTaken += 1
      return run
    }

    const nativeQueue = (): Readonly<Record<string, string>> => {
      const socket = join(makeSocketDirectory(), "queue.sock")
      const native = Bun.serve<{ initialized: boolean; ready: boolean }>({
        unix: socket,
        fetch(request, server) {
          return server.upgrade(request, { data: { initialized: false, ready: false } })
            ? undefined
            : new Response(null, { status: 400 })
        },
        websocket: {
          message(connection, bytes) {
            const { id, method, params } = JSON.parse(String(bytes)) as {
              readonly id?: number
              readonly method: string
              readonly params?: {
                readonly capabilities?: { readonly experimentalApi?: boolean }
                readonly threadId?: string
                readonly clientUserMessageId?: string
                readonly input?: readonly { readonly type: string; readonly text: string }[]
              }
            }
            if (
              method === "initialize" &&
              id !== undefined &&
              params?.capabilities?.experimentalApi === true
            ) {
              connection.data.initialized = true
              connection.send(JSON.stringify({ id, result: { userAgent: "codex-record-fixture" } }))
              return
            }
            if (method === "initialized" && id === undefined && connection.data.initialized) {
              connection.data.ready = true
              return
            }
            const input = params?.input?.[0]
            const clientId = params?.clientUserMessageId
            if (
              method !== "thread/queue/add" ||
              id === undefined ||
              !connection.data.ready ||
              params?.threadId !== thread ||
              !clientId ||
              params.input?.length !== 1 ||
              input?.type !== "text" ||
              typeof input.text !== "string"
            ) {
              connection.send(
                JSON.stringify({
                  id,
                  error: { code: -32600, message: "Invalid managed Codex queue request" },
                }),
              )
              return
            }
            const cut = cutAdd
            cutAdd = undefined
            if (cut?.isStored !== false) {
              storeCall(queue, { id: clientId, thread, text: input.text })
              nativeRuns.push({ thread, message: input.text, clientId })
            }
            if (cut !== undefined) {
              cut.arrived()
              if (cut.closes) connection.close()
              return
            }
            connection.send(
              JSON.stringify({
                id,
                result: {
                  queuedSubmission: {
                    id: clientId,
                    clientUserMessageId: clientId,
                    input: params.input,
                  },
                },
              }),
            )
          },
        },
      })
      stops.push(() => native.stop(true))
      return { LEGION_CODEX_QUEUE_REMOTE: `unix://${socket}` }
    }

    const writePrivate = (files: Readonly<Record<string, string>>): void => {
      for (const [path, content] of Object.entries(files)) {
        writeFileSync(path, content, { mode: 0o600 })
      }
    }

    const signInEnv = (): Readonly<Record<string, string>> => {
      const machineToken = join(root, "machine-token")
      const { privateKey } = generateKeyPairSync("ec", {
        namedCurve: "P-256",
        privateKeyEncoding: { type: "pkcs8", format: "pem" },
        publicKeyEncoding: { type: "spki", format: "pem" },
      })
      writePrivate({
        [machineToken]: `${fixtureSecret("project")}\n`,
        [join(home, ROLE_KEY_FILE)]: privateKey,
      })
      return {
        DISPATCH_TOKEN_BROKER: "1",
        AGENT_SECRETS_URL: services.url.origin,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: machineToken,
        AGENT_SECRETS_KEY_DIR: home,
      }
    }

    const managedRole = (transcript: Rollout, generation = 1): Readonly<Record<string, string>> => {
      const marker = join(home, `thread-${generation}.json`)
      writePrivate({
        [marker]: JSON.stringify({ threadId: thread, transcriptPath: transcript.path }),
        [codexRoleBindingPath(marker)]: JSON.stringify({
          threadId: thread,
          claimToken: MANAGED_ROLE,
        }),
      })
      return {
        CODEX_HOME: home,
        LEGION_CODEX_THREAD_FILE: marker,
        LEGION_GENERATION: String(generation),
        ...signInEnv(),
      }
    }

    const postToolUse = async (env: Readonly<Record<string, string>> = {}): Promise<string> => {
      await waitUntil("a card waiting for the hook", () => waiting() > 0)
      const hook = Bun.spawn([process.execPath, toolHookEntry], {
        env: {
          PATH: process.env["PATH"] ?? "",
          PLUGIN_DATA: state,
          ...NO_TRANSPILER_CACHE,
          ...podEnv,
          ...env,
        },
        stdin: new TextEncoder().encode(
          JSON.stringify({
            session_id: running.thread,
            turn_id: TURN,
            tool_use_id: TOOL_USE,
            transcript_path: running.path,
          }),
        ),
        stdout: "pipe",
        stderr: "inherit",
      })
      const printed = await new Response(hook.stdout).text()
      await hook.exited
      return JSON.parse(printed).hookSpecificOutput.additionalContext
    }

    const clockMovedBy = (ms: number): string => {
      const preload = join(root, `clock-moved-by-${ms}.ts`)
      const source = `const now = Date.now\nDate.now = () => now() + ${ms}\n`
      writeFileSync(preload, source)
      return preload
    }

    const clockThatJumps = (ahead = 0) => {
      const jumps = join(root, "clock-jumps")
      writeFileSync(jumps, "")
      const preload = join(root, "clock-that-jumps.ts")
      writeFileSync(
        preload,
        `import { spyOn } from "bun:test"
import { statSync } from "node:fs"
import * as timers from "node:timers/promises"
const now = Date.now
Date.now = () => now() + ${ahead} + statSync(${JSON.stringify(jumps)}).size * 120_000
const delay = timers.setTimeout
spyOn(timers, "setTimeout").mockImplementation(async (ms, value, options) => {
  const end = Date.now() + ms
  do {
    await delay(Math.max(0, Math.min(20, end - Date.now())), undefined, options)
  } while (Date.now() < end)
  return value
})
`,
      )
      return { preload, jump: () => appendFileSync(jumps, "1") }
    }

    const runHook = async (
      argv: readonly string[],
      input: Readonly<Record<string, unknown>>,
    ): Promise<string> => {
      const hook = Bun.spawn([process.execPath, ...argv], {
        env: {
          HOME: root,
          PATH: process.env["PATH"] ?? "",
          PLUGIN_DATA: state,
          ...NO_TRANSPILER_CACHE,
        },
        stdin: new TextEncoder().encode(JSON.stringify(input)),
        stdout: "pipe",
        stderr: "inherit",
      })
      const printed = await new Response(hook.stdout).text()
      if ((await hook.exited) !== 0) throw new Error(`the hook ${argv.join(" ")} failed`)
      return printed
    }

    const unload = async (unloaded: string): Promise<void> => {
      await runHook([sessionHookEntry, "session-end"], { session_id: unloaded })
    }

    const sessionStart = async (transcript: Rollout): Promise<void> => {
      await runHook([sessionHookEntry, "session-start"], {
        cwd: root,
        session_id: transcript.thread,
        source: "resume",
        transcript_path: transcript.path,
      })
    }

    const promptContext = async (transcript: Rollout): Promise<string> => {
      const printed = await runHook([promptHookEntry], {
        session_id: transcript.thread,
        turn_id: TURN,
        cwd: root,
        transcript_path: transcript.path,
      })
      return printed === "" ? "" : JSON.parse(printed).hookSpecificOutput.additionalContext
    }

    const prompt = async (
      transcript: Rollout,
      trigger: "queue" | "user",
    ): Promise<string | undefined> => {
      const words = "Go on in this thread."
      transcript.append(turnStartedBy(trigger))
      await promptContext(transcript)
      transcript.append(...(trigger === "queue" ? inputRows(words) : typedRows(words)), turnEnded)
      const served = await readCodexSessionRecord(codexSessionRecordFile(state, codexPid))
      if (served?.session_id === transcript.thread) running = transcript
      return served?.session_id
    }

    const completions = () =>
      completeLines(readFileSync(codexHostRecordsFile(state, session()), "utf8"))
        .map((line) => JSON.parse(line))
        .filter(({ kind }) => kind === "completion")
        .map(({ payload }) => payload)

    const recorded = (): readonly RecordedAttempt[] =>
      completions().flatMap(({ identity, outcome }): RecordedAttempt[] => {
        const attempt = identity.person?.attempt
        if (attempt === undefined) return []
        const row = outcome.effect?.row.person?.attempt
        return [{ attempt, kind: outcome.kind, ...(row === undefined ? {} : { row }) }]
      })

    const holdQueueReads = () => {
      const { hold, held } = holdFiles(queue)
      writeFileSync(hold, "")
      return {
        arrived: () => waitUntil("a reading of Codex's queue", () => existsSync(held)),
        release: (): void => {
          rmSync(held, { force: true })
          rmSync(hold)
        },
      }
    }

    const holdQueueRemovals = (): (() => void) => {
      const { removalHold } = holdFiles(queue)
      writeFileSync(removalHold, "")
      return () => rmSync(removalHold)
    }

    const holdSideQuestions = (): (() => void) => {
      const { forkHold } = holdFiles(queue)
      writeFileSync(forkHold, "")
      return () => rmSync(forkHold)
    }
    const sideQuestions = (): number => {
      const { forks } = holdFiles(queue)
      return existsSync(forks) ? completeLines(readFileSync(forks, "utf8")).length : 0
    }

    const breakQueueReads = (): (() => void) => {
      const broken = `${queue}.broken`
      writeFileSync(broken, "")
      return () => rmSync(broken)
    }

    return {
      holdQueueReads,
      holdQueueRemovals,
      holdSideQuestions,
      sideQuestions,
      breakQueueReads,
      clockAhead: () => clockMovedBy(CLOCK_AHEAD_MS),
      clockBehind: () => clockMovedBy(-CLOCK_AHEAD_MS),
      clockThatJumps,
      sessionStart,
      unload,
      root,
      home,
      state,
      registrations,
      native,
      tokenRequests,
      hubTokens: () => hub.connects.map((frame) => frame["auth_token"]),
      signatures: hub.signatures,
      confirmedGaps,
      releases,
      refuseReleases: (next: boolean): void => {
        refusesReleases = next
      },
      unsubscribes,
      unsubscribeReports,
      heldReports,
      removals,
      roleClaims,
      firstRegistration: () => registrations[firstRegistration],
      reportGap: (loss: EnvoyGapKey): void => {
        gap = loss
      },
      reportGapWithoutKey: (): void => {
        hasGapWithoutKey = true
      },
      rollout: (of: Omit<RolloutStart, "thread"> & Partial<Pick<RolloutStart, "thread">>) => {
        const rollout = writeRollout(home, { thread, ...of })
        stops.push(rollout.close)
        return rollout
      },
      record,
      holdStep,
      start,
      kill,
      end,
      subscribed,
      logs,
      timesLogged,
      takesNoMail,
      recordOutage: (of: string = session()) => codexRecordOutage(codexHostRecordsFile(state, of)),
      cannotRead: (left: string): boolean => logs(`Codex session ${left} cannot be read`),
      waitsForRecords,
      send,
      nextRun,
      nextNativeRun,
      firstNativeInput: () => nativeRuns[0],
      cutNextAdd,
      handOver,
      nativeQueue,
      relay,
      relayOnce,
      relayUntilTaken,
      killAt,
      fates,
      queuedRuns,
      waiting,
      waitingEntries,
      postToolUse,
      prompt,
      promptContext,
      askServer,
      callTool,
      startBeside,
      startWaiting,
      sends,
      dropConnections: () => hub.dropClients(),
      terminate: (): void => server?.kill("SIGTERM"),
      listed: (): readonly string[] => [...listedFor(session())],
      managedRole,
      completions,
      recorded,
      dispatch,
      outage: async (): Promise<void> => {
        const beforeRefused = refusedCount
        const beforeAccepted = registrations.length
        refusesRegistrations = true
        await waitUntil(
          "the outage to refuse at least one registration",
          () => refusedCount > beforeRefused,
        )
        refusesRegistrations = false
        await waitUntil(
          "the recovery to accept a registration",
          () => registrations.length > beforeAccepted,
        )
      },
      unstage: (): void => rmSync(join(inbox(), "waiting"), { recursive: true }),
      until: waitUntil,
      mail: (eventId: string, words: string, topic?: string): RelayedFrame => {
        const subject = legacyAgentSubject(session())
        return {
          subject,
          payload: JSON.stringify({
            event_id: eventId,
            source: "agent",
            source_session: "ses_peer",
            topic: topic ?? subject,
            dedupe_key: `delivery-${eventId}`,
            issued_at: 1_760_000_000_000,
            payload_summary: words,
          }),
        }
      },
      topicPost: (eventId: string, words: string): RelayedFrame => ({
        subject: ISSUE_MESSAGE_TOPIC,
        payload: issueMessageFrame({ eventId, messageId: crypto.randomUUID(), body: words }),
      }),
      person: (messageId: string, words: string, options: PersonOptions = {}): RelayedFrame => {
        const {
          attempt = 1,
          post = false,
          mode = "steer",
          stored = words,
          editedAt,
          issuedAt,
        } = options
        const payload = (body: string, isCut: boolean): string => {
          const copy = attempt === 1 ? messageId : `${messageId}-${attempt}`
          const eventId = `event-${copy}${editedAt === undefined ? "" : "-edited"}`
          const frame = {
            session: session(),
            eventId,
            body,
            isCut,
            attempt,
            mode,
            ...(issuedAt === undefined ? {} : { issuedAt }),
          }
          return post
            ? personPostFrame({
                ...frame,
                postId: messageId,
                ...(editedAt === undefined ? {} : { editedAt, dedupeKey: eventId }),
              })
            : personSendFrame({ ...frame, messageId })
        }
        dispatch.stores(payload(stored, false))
        return {
          subject: legacyAgentSubject(session()),
          payload: payload(words.slice(0, 4_000), words.length > 4_000),
        }
      },
      card: ({ payload, subject }: RelayedFrame): string =>
        renderInbound(payload, session(), subject).content,
    }
  }
}
