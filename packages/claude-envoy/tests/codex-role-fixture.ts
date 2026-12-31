import { expect } from "bun:test"
import {
  appendFile,
  mkdir,
  open,
  readFile,
  rename,
  rmdir,
  stat,
  unlink,
  writeFile,
} from "node:fs/promises"
import { basename, join, resolve } from "node:path"
import { legacyAgentSubject, roleTopic } from "@legion/contracts"
import { LegionWaitNewsRequest, LegionWaitRequest } from "@legion/contracts/legion-api"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import type { ClaudeRecordRuntime } from "../src/claude-record-delivery"
import {
  codexRelayDeliveryWasHandled,
  prepareCodexRelayDelivery,
  queueCodexRelayDelivery,
  readCodexRelayDelivery,
} from "../src/codex/codex-cli"
import { type CodexHostRecords, createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory, putInbox, takenBy, withdrawWaiting } from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { codexCardNotifier } from "../src/codex/codex-server"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { startChannelSession } from "../src/envoy-channel-server"
import {
  codexHookContextDigest,
  codexPhaseNewsDirectory,
  hasConfirmedCodexHookTake,
  isCodexReminder,
  prepareCodexHookNews,
  readCodexPhaseNews,
  releaseCodexHookTake,
} from "../src/legion/codex-phase-news"
import { readCodexThreadMarker } from "../src/legion/codex-role-binding"
import { SessionIdentity } from "../src/session-identity"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { markVersionedUpdateAnswered, readUpdateAnsweredMark } from "../src/update-answered-marker"
import { FakeNats, optionsWithRecords } from "./channel-session-harness"
import { codexDelivery, managedHandoffs, takesOf } from "./codex-delivery-options"
import { codexWrites, inputRows } from "./codex-record-fixture"
import { recordedTakes } from "./codex-recorded-takes"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

export const entry = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
export const threadId = "019bff36-a138-7711-84e7-8179c908062e"
export const childId = "019bff36-a138-7711-84e7-8179c908062f"
export const bootToken = fixtureSecret("boot")
export const registration = {
  claimToken: "legion-legion-legion-208-implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  generation: 3,
  secret: fixtureSecret("claim"),
  promptAgents: [],
}
export const neverEnds = new AbortController().signal

const STATE_NEED = 8 * 1024 * 1024

export function codexRoleFixture() {
  const root = memoryRoot({ need: STATE_NEED })
  const queueSocketRefusal = (parent: string) =>
    socketPathRefusal(join(parent, "codex-phase-XXXXXX", "launch-3", "queue.sock"))
  const scratch = temporaryDirectories("codex-role-server-", { root })
  const socketScratch = temporaryDirectories("codex-phase-", {
    root:
      queueSocketRefusal(root) === undefined
        ? root
        : socketRoot("the native queue socket", queueSocketRefusal),
  })
  return {
    scratch,
    socketScratch,
    checkNativePhaseWait: checkNativePhaseWait.bind(null, socketScratch),
  }
}

export function nativeQueueStandIn(
  socket: string,
  thread: string,
  holds: {
    readonly greeting?: Promise<void>
    readonly answer?: Promise<void>
    readonly leaves?: boolean
  } = {},
) {
  const methods: string[] = []
  const queued: { readonly text: string; readonly clientId: string }[] = []
  const waiting = new Set<string>()
  const server = Bun.serve({
    unix: socket,
    fetch(request, server) {
      return server.upgrade(request) ? undefined : new Response(null, { status: 400 })
    },
    websocket: {
      async message(socket, bytes) {
        const { id, method, params } = JSON.parse(String(bytes)) as {
          id?: number
          method: string
          params?: {
            capabilities?: { experimentalApi?: boolean }
            threadId?: string
            clientUserMessageId?: string
            input?: readonly { type: string; text: string }[]
          }
        }
        methods.push(method)
        if (method === "initialize" && params?.capabilities?.experimentalApi === true) {
          await holds.greeting
          socket.send(JSON.stringify({ id, result: { userAgent: "codex-fixture" } }))
        } else if (method === "thread/queue/add" && methods.at(-2) === "initialized") {
          const input = params?.input?.[0]
          const clientId = params?.clientUserMessageId
          if (
            id === undefined ||
            params?.threadId !== thread ||
            input?.type !== "text" ||
            !clientId
          ) {
            throw new Error("the fixture received an invalid native queue request")
          }
          queued.push({ text: input.text, clientId })
          waiting.add(clientId)
          if (holds.leaves === true) {
            socket.close()
            return
          }
          await holds.answer
          socket.send(
            JSON.stringify({
              id,
              result: {
                queuedSubmission: {
                  id: "native-queue-entry",
                  clientUserMessageId: clientId,
                  input: params.input,
                },
              },
            }),
          )
        }
      },
    },
  })
  return { methods, queued, waiting, stop: () => server.stop(true) }
}

export async function startPhaseFixture(options: {
  readonly home: string
  readonly daemon: string
  readonly generation: number
  readonly thread?: string
  readonly env?: Readonly<Record<string, string>>
  readonly holdQueue?: "greeting" | "answer"
  readonly queueLeaves?: boolean
  readonly initialWait?: { readonly waitingOn: string; readonly id: string }
  readonly lifecyclePreload?: string
}) {
  const { home, generation } = options
  const thread = options.thread ?? threadId
  const marker = join(home, `thread-${generation}.json`)
  const launch = join(home, `launch-${generation}`)
  const token = join(launch, "boot")
  const queueSocket = join(launch, "queue.sock")
  const transcripts = join(home, "sessions")
  const transcriptPath = join(transcripts, `rollout-2026-01-02T03-04-05-${thread}.jsonl`)
  await mkdir(transcripts, { mode: 0o700, recursive: true })
  await appendFile(transcriptPath, "", { mode: 0o600 })
  await mkdir(launch, { mode: 0o700 })
  await writeFile(token, `${bootToken}\n`, { mode: 0o600 })
  await writeFile(marker, JSON.stringify({ threadId: thread, transcriptPath }), { mode: 0o600 })
  const queueHold = Promise.withResolvers<void>()
  const queue = nativeQueueStandIn(queueSocket, thread, {
    ...(options.holdQueue !== undefined && { [options.holdQueue]: queueHold.promise }),
    leaves: options.queueLeaves === true,
  })
  const child = {
    cwd: home,
    env: {
      ...NO_TRANSPILER_CACHE,
      HOME: home,
      CODEX_HOME: home,
      LEGION_BOOT_TOKEN_FILE: token,
      LEGION_CODEX_CLAIM_FILE: join(launch, "claim.json"),
      LEGION_CODEX_QUEUE_REMOTE: `unix://${queueSocket}`,
      LEGION_CODEX_THREAD_FILE: marker,
      LEGION_DAEMON_URL: options.daemon,
      LEGION_GENERATION: String(generation),
      LEGION_ISSUE: registration.issue,
      LEGION_ROLE: registration.role,
      LEGION_STALL_RESUME_MS: "60000",
      LEGION_STALL_REMINDER_MS: "60000",
      ...options.env,
    },
    stderr: "pipe",
    stdout: "ignore",
  } as const
  const binding = Bun.spawn([process.execPath, entry, "register"], child)
  const [code, stderr] = await Promise.all([binding.exited, new Response(binding.stderr).text()])
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
  const declareWait = async (
    waitingOn: string,
    whilePending?: (pid: number) => Promise<void>,
    wakeAt?: string,
  ) => {
    const client = new Client({ name: "codex-app-server-fixture", version: "0" })
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [entry],
      cwd: home,
      env: child.env,
    })
    try {
      await client.connect(transport)
      const answer = client.callTool({
        name: "legion",
        arguments: {
          op: "declare_wait",
          waiting_on: waitingOn,
          wake_at: wakeAt ?? new Date(Date.now() + 60_000).toISOString(),
        },
        _meta: { threadId: thread },
      })
      if (whilePending !== undefined) {
        const pid = transport.pid
        if (pid === null) throw new Error("the fixture role MCP process did not start")
        await Promise.race([
          whilePending(pid),
          answer.then(() => {
            throw new Error("the role MCP process received the held wait declaration")
          }),
        ])
      }
      return await answer
    } finally {
      await client.close()
    }
  }
  if (options.initialWait !== undefined) {
    const { waitingOn, id } = options.initialWait
    const declared = await declareWait(waitingOn)
    expect(declared.content).toEqual([
      { type: "text", text: expect.stringContaining(`"id":"${id}"`) },
    ])
  }
  const preload =
    options.lifecyclePreload === undefined ? [] : ["--preload", options.lifecyclePreload]
  const role = Bun.spawn([process.execPath, ...preload, entry, "lifecycle", "/unused-codex"], {
    ...child,
    stdin: "pipe",
    stdout: "pipe",
  })
  const errors = collected(role.stderr)
  const progress = collected(role.stdout)
  let sent = 0
  const finish = async () => {
    await role.stdin.end()
    const [code, stderr] = await Promise.all([role.exited, errors.ended, progress.ended])
    await queue.stop()
    return { code, stderr }
  }
  return {
    pid: role.pid,
    queueSocket,
    queueMethods: queue.methods,
    queued: queue.queued,
    waitingInputs: queue.waiting,
    releaseQueue: queueHold.resolve,
    transcriptPath,
    updateDirectory: `${marker}.update`,
    env: child.env,
    declareWait,
    stderr: errors.text,
    async send(...events: readonly object[]) {
      sent += events.length
      role.stdin.write(events.map((event) => `${JSON.stringify(event)}\n`).join(""))
      await role.stdin.flush()
    },
    async sendLine(line: string) {
      role.stdin.write(`${line}\n`)
      await role.stdin.flush()
    },
    async handled() {
      const expected = `ready\n${"handled\n".repeat(sent)}`
      await until(
        "the Codex lifecycle to acknowledge its events",
        () => progress.text() === expected || role.exitCode !== null,
      )
      expect(progress.text()).toBe(expected)
    },
    finish,
    async close() {
      const { code, stderr } = await finish()
      expect(code).toBe(0)
      return stderr
    },
    async killAlone() {
      role.kill("SIGKILL")
      await role.exited
    },
    async kill(signal?: "SIGKILL") {
      if (role.exitCode === null && role.signalCode === null) role.kill(signal)
      await role.exited
      await queue.stop()
      return role.signalCode
    },
  }
}

export const waitNewsControls = [
  "ordinary native input",
  "ordinary Envoy delivery",
  "native input replayed on a fresh thread before the parent resumes",
] as const
const PhaseRequest = z.object({ sessionId: z.string() })
export const dispatchMessageId = "33333333-3333-4333-8333-333333333333"
const dispatchAcceptedBody = "The check succeeded and the log is ready."
const hookTurnId = "019bff36-a138-7711-84e7-8179c9080630"

async function runCodexPostToolUse(
  env: Readonly<Record<string, string>>,
  output: "pipe" | number = "pipe",
  preload?: string,
  killSignal?: AbortSignal,
): Promise<string> {
  const args = preload === undefined ? [] : ["--preload", preload]
  const markerFile = env["LEGION_CODEX_THREAD_FILE"]
  if (markerFile === undefined) throw new Error("the role fixture names no Codex thread marker")
  const { transcriptPath } = await readCodexThreadMarker(markerFile)
  const child = Bun.spawn(
    [process.execPath, ...args, join(import.meta.dir, "../hooks/codex-tool-hook.ts")],
    {
      env,
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: threadId,
          transcript_path: transcriptPath,
          turn_id: hookTurnId,
          hook_event_name: "PostToolUse",
          tool_name: "Bash",
          tool_input: { command: "true" },
          tool_response: {},
        }),
      ),
      stdout: output,
      stderr: "pipe",
    },
  )
  const terminate = () => {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
  }
  if (killSignal?.aborted === true) terminate()
  else killSignal?.addEventListener("abort", terminate, { once: true })
  try {
    const context = child.stdout
    const [code, stdout, stderr] = await settled(
      "the real Codex PostToolUse hook to finish",
      Promise.all([
        child.exited,
        context instanceof ReadableStream ? new Response(context).text() : "",
        new Response(child.stderr).text(),
      ]),
    )
    if (killSignal?.aborted === true) {
      expect(child.signalCode).toBe("SIGKILL")
      expect(stdout).toBe("")
      return stdout
    }
    expect(code).toBe(0)
    if (output === "pipe") {
      expect(stderr).toBe("")
    } else {
      expect(stderr).toContain("envoy: codex-tool-hook:")
      expect(stderr).toMatch(/ENOSPC|no space left on device|context was not written in full/i)
    }
    return stdout
  } finally {
    killSignal?.removeEventListener("abort", terminate)
    if (child.exitCode === null && child.signalCode === null) child.kill()
    await child.exited
  }
}

async function appendSyntheticHookContext(transcriptPath: string, text: string): Promise<void> {
  const row = {
    timestamp: new Date().toISOString(),
    type: "response_item",
    payload: {
      type: "message",
      role: "developer",
      content: [{ type: "input_text", text }],
      internal_chat_message_metadata_passthrough: {
        turn_id: hookTurnId,
        content_item_kinds: ["hooks.additional_context"],
      },
    },
  }
  await appendFile(transcriptPath, `${JSON.stringify(row)}\n`)
}

function hookContextEvent(text: string, turnId = hookTurnId) {
  return { event: "hook-context", turnId, digest: codexHookContextDigest(text) }
}

async function checkNativePhaseWait(
  socketScratch: TemporaryDirectoryMaker,
  control:
    | (typeof waitNewsControls)[number]
    | "update"
    | "ordinary"
    | "hook"
    | "interrupted hook"
    | "crashed hook"
    | "crashed hook confirmation"
    | "interrupted declaration"
    | "interrupted relay"
    | "consumed relay"
    | "legacy relay"
    | "relay with zero declaration sequence"
    | "relay update mark"
    | "newer relay update mark"
    | "uncommitted replacement"
    | "committed replacement"
    | "refused replacement"
    | "program mail",
): Promise<void> {
  const competingReplacement =
    control === "uncommitted replacement" || control === "committed replacement"
  const crashedHookConfirmation = control === "crashed hook confirmation"
  const home = socketScratch()
  const reports: z.output<typeof LegionWaitNewsRequest>[] = []
  const replacementCommitted = control === "committed replacement"
  const interruptedDeclaration = control === "interrupted declaration" || competingReplacement
  const interruptedRelay = control === "interrupted relay"
  const consumedRelay = control === "consumed relay"
  const zeroFence = control === "relay with zero declaration sequence"
  const legacyRelay = control === "legacy relay" || zeroFence
  const newerRelayUpdateMark = control === "newer relay update mark"
  const relayUpdateMark = control === "relay update mark" || newerRelayUpdateMark
  const refusedReplacement = control === "refused replacement"
  const programMail = control === "program mail"
  const beforeOwed =
    control === "update" ||
    control === "ordinary" ||
    interruptedDeclaration ||
    interruptedRelay ||
    consumedRelay ||
    refusedReplacement ||
    relayUpdateMark ||
    programMail
  const interruptedHook = control === "interrupted hook"
  const crashedHook = control === "crashed hook"
  const hook = control === "hook" || interruptedHook || crashedHook || crashedHookConfirmation
  const declare = beforeOwed || hook
  const waitId = beforeOwed ? "issued-wait-before-owed" : "wait-for-ci"
  const replacementWaitId = "replacement-wait-after-restart"
  const replacementWaitingOn = "the competing CI check"
  const otherWaitId = interruptedDeclaration
    ? "wait-before-interrupted-declaration"
    : replacementWaitId
  const issuedAt = Date.now()
  const key = `envoy.role.forward.legion-update-ask:${registration.claimToken}:42:${issuedAt * 1_000}`
  const topic = roleTopic(registration.claimToken)
  const programTopic = "notifications.team.program.deploys"
  const ordinaryKey = "envoy.role.forward.publish.fixture-ordinary-notice"
  const text = "The issue pod needs an update. Push your work and call ready_for_update."
  const owedBy = new Map<string, number>()
  const owedWaitIds = new Set<string>()
  let owedBeforeFirstParentReport: boolean | undefined
  const waiting = new Map<string, string>([[childId, waitId]])
  if (!declare && !zeroFence) waiting.set(threadId, waitId)
  let refuseNews = control === "ordinary"
  const rejectFirstHookReport = Promise.withResolvers<void>()
  const hookAtStdout = Promise.withResolvers<void>()
  const releaseHookStdout = Promise.withResolvers<void>()
  const declarationRecorded = Promise.withResolvers<{
    id: string
    waitingOn: string
    wakeAt: string
  }>()
  const releaseDeclaration = Promise.withResolvers<void>()
  const replacementRequested = Promise.withResolvers<{
    id: string
    waitingOn: string
    wakeAt: string
  }>()
  const releaseReplacement = Promise.withResolvers<void>()
  const releaseFirstRelayReport = Promise.withResolvers<void>()
  const waitRefusal = {
    code: "WAIT_NOT_OPEN_PHASE",
    error: "The fixture refused the replacement wait",
  }
  const refusedWaits: z.output<typeof LegionWaitRequest>[] = []
  let declaredParentWait: { id: string; waitingOn: string; wakeAt: string } | undefined =
    legacyRelay && !zeroFence
      ? {
          id: waitId,
          waitingOn: "pre-existing CI",
          wakeAt: new Date(issuedAt + 60_000).toISOString(),
        }
      : undefined
  const accepts: unknown[] = []
  const dispatchToken = fixtureSecret("dispatch")
  const acceptDispatchMessage = keyedLayer(async (request: Request) => {
    if (
      request.method !== "POST" ||
      request.headers.get("Authorization") !== `Bearer ${dispatchToken}`
    ) {
      return new Response(null, { status: 403 })
    }
    accepts.push(await request.json())
    return Response.json({
      message_id: dispatchMessageId,
      body: dispatchAcceptedBody,
      delivery: "steer",
    })
  })
  let active = registration
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case `/api/v1/messages/${dispatchMessageId}/deliveries/1/accept`:
          return acceptDispatchMessage(request)
        case "/fixture/hook-stdout":
          hookAtStdout.resolve()
          await releaseHookStdout.promise
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/register":
          return Response.json(active)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/wait": {
          const requestBody = LegionWaitRequest.parse(await request.json())
          if (
            requestBody.sessionId !== threadId ||
            requestBody.claimToken !== active.claimToken ||
            requestBody.secret !== active.secret
          ) {
            return new Response(null, { status: 403 })
          }
          if (refusedReplacement && requestBody.waitingOn === replacementWaitingOn) {
            refusedWaits.push(requestBody)
            return Response.json(waitRefusal, { status: 409 })
          }
          const isReplacement =
            competingReplacement && requestBody.waitingOn === replacementWaitingOn
          const id =
            requestBody.waitingOn === "CI"
              ? waitId
              : isReplacement
                ? replacementWaitId
                : otherWaitId
          const wait = { id, waitingOn: requestBody.waitingOn, wakeAt: requestBody.wakeAt }
          if (!isReplacement || replacementCommitted) {
            waiting.set(threadId, id)
            declaredParentWait = wait
          }
          if (isReplacement) {
            replacementRequested.resolve(wait)
            await releaseReplacement.promise
          } else if (interruptedDeclaration && id === waitId) {
            declarationRecorded.resolve(wait)
            await releaseDeclaration.promise
          }
          return Response.json({ wait })
        }
        case "/legion/v1/claims/owed": {
          const { sessionId } = PhaseRequest.parse(await request.json())
          owedBy.set(sessionId, (owedBy.get(sessionId) ?? 0) + 1)
          const id = waiting.get(sessionId)
          if (sessionId === threadId && id !== undefined) owedWaitIds.add(id)
          const issued =
            sessionId === threadId && declaredParentWait?.id === id ? declaredParentWait : undefined
          return Response.json({
            owes: true,
            work: "the implementation",
            ...(id === undefined ? {} : { wait: issued ?? { id, waitingOn: "CI" } }),
          })
        }
        case "/legion/v1/claims/task":
          return Response.json({ task: "" })
        case "/legion/v1/claims/wait-news": {
          const owedAtArrival = owedWaitIds.has(waitId)
          const report = LegionWaitNewsRequest.parse(await request.json())
          if (report.sessionId === threadId && report.waitId === waitId) {
            owedBeforeFirstParentReport ??= owedAtArrival
          }
          reports.push(report)
          if ((interruptedRelay || legacyRelay) && reports.length === 1) {
            await releaseFirstRelayReport.promise
            return Response.json(
              { error: "fixture refused the interrupted relay report" },
              { status: 500 },
            )
          }
          if (refuseNews) {
            if (interruptedHook) await rejectFirstHookReport.promise
            return Response.json({ error: "fixture refused the report" }, { status: 500 })
          }
          if (waiting.get(report.sessionId) !== report.waitId)
            return Response.json({ ended: false })
          if (report.deliveryKey === key) return Response.json({ ended: false, updateAsk: true })
          waiting.delete(report.sessionId)
          return Response.json({ ended: true })
        }
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const launch = (
    thread: string,
    initialWait?: { waitingOn: string; id: string },
    lifecyclePreload?: string,
  ) =>
    startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: active.generation,
      thread,
      ...(initialWait === undefined ? {} : { initialWait }),
      ...(lifecyclePreload === undefined ? {} : { lifecyclePreload }),
      env: {
        PLUGIN_DATA: home,
        ...(beforeOwed && active.generation === registration.generation
          ? { LEGION_STALL_RESUME_MS: "25" }
          : {}),
      },
    })
  try {
    await mkdir(join(home, ".legion-phase-news"), { mode: 0o700 })
    const confirmationStarted = join(home, "before-hook-confirmation")
    let confirmationPreload: string | undefined
    if (crashedHookConfirmation) {
      confirmationPreload = join(home, "hold-hook-confirmation.ts")
      await writeFile(
        confirmationPreload,
        `
import { Database } from "bun:sqlite"
import { writeFileSync } from "node:fs"
const run = Database.prototype.run
Database.prototype.run = function (query, ...args) {
  if (/UPDATE\\s+phase_input\\s+SET\\s+host_confirmed\\s*=\\s*1/.test(query)) {
    writeFileSync(${JSON.stringify(confirmationStarted)}, "", { mode: 0o600 })
    process.kill(process.pid, "SIGSTOP")
    throw new Error("The stopped hook confirmation unexpectedly resumed")
  }
  return run.call(this, query, ...args)
}
`,
      )
    }
    let role = await launch(threadId, undefined, confirmationPreload)
    try {
      if (zeroFence) {
        const response = await fetch(new URL("/legion/v1/claims/wait", daemon.url), {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({
            claimToken: active.claimToken,
            sessionId: threadId,
            secret: active.secret,
            waitingOn: "CI",
            wakeAt: new Date(issuedAt + 60_000).toISOString(),
          }),
        })
        expect(response.status).toBe(200)
        expect(await response.json()).toMatchObject({ wait: { id: waitId } })
      }
      const { queued, waitingInputs } = role
      const nats = new FakeNats()
      let store: CodexHostRecords | undefined
      let runtime: ClaudeRecordRuntime | undefined
      const stopping = new AbortController()
      const takes = takesOf({
        stateDirectory: home,
        command: () => ({
          executable: "/unused-codex-cli",
          codexHome: home,
          env: { LEGION_CODEX_QUEUE_REMOTE: `unix://${role.queueSocket}` },
        }),
        of: () => {
          if (store === undefined) throw new Error("the fixture's records are not open")
          return store
        },
        hold: () => runtime?.hold,
        standing: () => ({ isPod: true, role: "held" }),
        signal: stopping.signal,
      })
      const inbox = codexInboxDirectory(home, threadId)
      await mkdir(inbox, { recursive: true })
      const nativeWithoutKey: string[] = []
      const hookConfirmations: { entry: string; confirmed: boolean }[] = []
      const delivery = codexDelivery({
        entry: async () => "wait",
        inboxDirectory: (sessionId) => codexInboxDirectory(home, sessionId),
        sessionId: () => threadId,
        managed: managedHandoffs({
          prepare: async (proposed, item) => ({ ...proposed, item, stage: true }),
          async isTaken({ inbox: directory, entry }) {
            const source = { home, sessionID: threadId, retryLockedUntil: neverEnds }
            const confirmed = await hasConfirmedCodexHookTake(source, directory, entry)
            hookConfirmations.push({ entry, confirmed })
            return confirmed
          },
        }),
        warn: () => undefined,
        async queue(item, deliveryKey) {
          if (deliveryKey === undefined) {
            nativeWithoutKey.push(item.content)
            return
          }
          if (legacyRelay) {
            const prepared = await prepareCodexRelayDelivery(
              home,
              threadId,
              role.env.LEGION_CODEX_THREAD_FILE,
              active.generation,
              neverEnds,
            )
            expect(prepared).toBeUndefined()
            await queueCodexRelayDelivery(
              `unix://${role.queueSocket}`,
              home,
              threadId,
              item.content,
              deliveryKey,
              stopping.signal,
              prepared,
            )
            return
          }
          if (consumedRelay || relayUpdateMark) {
            const source = {
              home,
              sessionID: threadId,
              claimToken: active.claimToken,
              generation: active.generation,
              retryLockedUntil: neverEnds,
            }
            const { wait } = await readCodexPhaseNews(source, false)
            if (wait?.id == null) throw new Error("the native queue fixture needs a confirmed wait")
            await queueCodexRelayDelivery(
              `unix://${role.queueSocket}`,
              home,
              threadId,
              item.content,
              deliveryKey,
              stopping.signal,
              {
                claimToken: source.claimToken,
                generation: source.generation,
                target: { kind: "wait", id: wait.id },
              },
            )
            return
          }
          await takes.queue(threadId, item, { deliveryKey, signal: stopping.signal })
        },
      })
      const notifier = codexCardNotifier(delivery.deliver)
      const dispatchClient = new DispatchClient(daemon.url.origin, bearerCredential(dispatchToken))
      const dispatch = async () => dispatchClient
      try {
        const session = await settled(
          "the Codex relay session to register",
          startChannelSession(
            optionsWithRecords(new SessionIdentity(threadId, home), home, {
              connection: nats,
              dispatch,
              notifier,
              pluginName: "@sjawhar/codex-envoy",
              hostRecords: {
                file: (sessionId) => codexHostRecordsFile(home, sessionId),
                open: async ({ binding, listenerTopics, steps }) => {
                  store ??= createCodexHostRecords({
                    binding,
                    codexHome: home,
                    stateDirectory: home,
                    steps,
                    transcriptPath: () => role.transcriptPath,
                  })
                  const opened = await takeOverCodexRecords({
                    binding,
                    records: store,
                    stateDirectory: home,
                    listenerTopics,
                  })
                  return opened.kind === "found"
                    ? { kind: "found", value: { records: store, view: opened.value } }
                    : opened
                },
              },
              router: (_state, reply, _taken, _tell, records) => {
                runtime = records
                return createCodexUserTurnRouter({
                  ask: async () => {
                    throw new Error("the fixture received a side question")
                  },
                  deliver: delivery.deliver,
                  dispatch,
                  records,
                  reply,
                  runningSession: () => threadId,
                  sessionId: () => threadId,
                  warn: () => undefined,
                })
              },
            }),
          ),
        )
        try {
          if (beforeOwed) {
            const reminder = await until("the initial reminder to reach the native queue", () =>
              queued.shift(),
            )
            expect(reminder.text).toContain("the implementation still owed")
            expect(waitingInputs.delete(reminder.clientId)).toBe(true)
            expect(isCodexReminder(home, threadId, reminder.clientId)).toBe(true)
            expect(isCodexReminder(home, threadId, Bun.randomUUIDv7())).toBe(false)
            await role.send({ event: "turn-started" }, { event: "turn-input", ...reminder })
          } else {
            await role.send({ event: "turn-started", text: "Implement the change." })
          }
          const owedReadsBeforeDeclaration = owedBy.get(threadId) ?? 0
          if (declare) {
            await role.handled()
            if (beforeOwed) {
              expect(await Bun.file(join(home, `phase-${threadId}.json`)).json()).toMatchObject({
                count: 1,
              })
            }
            if (interruptedDeclaration) {
              const previous = await role.declareWait("the previous CI check")
              expect(previous.content).toEqual([
                { type: "text", text: expect.stringContaining(`"id":"${otherWaitId}"`) },
              ])
              await role.send({ event: "probe" })
              await role.handled()
              try {
                await expect(
                  role.declareWait("CI", async (pid) => {
                    const issued = await settled(
                      "the daemon to record the blocked declaration",
                      declarationRecorded.promise,
                    )
                    const phase = await readCodexPhaseNews(
                      {
                        home,
                        sessionID: threadId,
                        claimToken: active.claimToken,
                        generation: active.generation,
                        retryLockedUntil: neverEnds,
                      },
                      false,
                    )
                    expect(issued.id).toBe(waitId)
                    expect(phase.wait).toMatchObject({
                      id: null,
                      waitingOn: issued.waitingOn,
                      wakeAt: issued.wakeAt,
                    })
                    process.kill(pid, "SIGKILL")
                  }),
                ).rejects.toThrow("Connection closed")
              } finally {
                releaseDeclaration.resolve()
              }
            } else {
              const declared = await role.declareWait("CI")
              expect(declared.content).toEqual([
                { type: "text", text: expect.stringContaining(`"id":"${waitId}"`) },
              ])
              if (refusedReplacement) {
                const source = {
                  home,
                  sessionID: threadId,
                  claimToken: active.claimToken,
                  generation: active.generation,
                  retryLockedUntil: neverEnds,
                }
                const first = (await readCodexPhaseNews(source, false)).wait
                if (first === null) throw new Error("the first wait was not recorded")
                expect(first).toMatchObject({ id: waitId, waitingOn: "CI" })
                expect(waiting.get(threadId)).toBe(waitId)

                const wakeAt = new Date(Date.parse(first.wakeAt) + 60_000).toISOString()
                await expect(
                  role.declareWait(replacementWaitingOn, undefined, wakeAt),
                ).rejects.toThrow(waitRefusal.error)
                expect(refusedWaits).toEqual([
                  {
                    claimToken: active.claimToken,
                    secret: active.secret,
                    sessionId: threadId,
                    waitingOn: replacementWaitingOn,
                    wakeAt,
                  },
                ])
                expect((await readCodexPhaseNews(source, false)).wait).toEqual(first)
                expect(waiting.get(threadId)).toBe(waitId)
              }
            }
          }
          if (!beforeOwed) {
            await role.send({ event: "turn-ended", lastAssistantText: "Waiting for CI." })
            if (declare) await role.handled()
            else
              await until("the native role to learn its standing wait", () => owedBy.has(threadId))
          }
          const deliver = async (
            seq: number,
            deliveryKey: string,
            words: string,
            fromProgram = false,
          ) => {
            const reply = `_INBOX.notice${seq}`
            nats.emitRelay(threadId, {
              subject: fromProgram ? programTopic : legacyAgentSubject(threadId),
              seq,
              reply,
              raw: JSON.stringify({
                event_id: `fixture-notice${seq}`,
                source_event_id: `fixture-source${seq}`,
                source: fromProgram ? "program" : "agent",
                topic: fromProgram ? programTopic : topic,
                dedupe_key: deliveryKey,
                issued_at: issuedAt,
                payload_summary: words,
                payload: JSON.stringify(words),
                trace_id: `fixture-trace${seq}`,
              }),
            })
            const queuedInput = await until(
              `notice ${seq} to reach the native queue`,
              () => queued[seq - 1],
            )
            codexWrites(role.transcriptPath, ...inputRows(queuedInput.text, queuedInput.clientId))
            const receipt = await settled(`the relay to settle notice ${seq}`, nats.settled(reply))
            expect(receipt).toBe("done")
            expect(queued).toHaveLength(seq)
            return queuedInput
          }
          const markRelayConsumed = async (clientId: string, updateMark?: string) => {
            expect(waitingInputs.delete(clientId)).toBe(true)
            const path = join(codexPhaseNewsDirectory(home, threadId), `${clientId}.consumed.json`)
            const marker = {
              threadId,
              clientId,
              ...(updateMark === undefined ? {} : { updateMark }),
              ...(zeroFence ? { declarationSequence: 0 } : {}),
            }
            await writeFile(path, `${JSON.stringify(marker)}\n`, { mode: 0o600, flag: "wx" })
          }
          const acceptHookMessage = async (seq: number) => {
            delivery.turnStarted()
            const reply = "_INBOX.dispatch-send"
            const subject = legacyAgentSubject(threadId)
            const actor = { kind: "user", id: "fixture-person" }
            const relayBody = "preview text from the relay"
            nats.emitRelay(threadId, {
              subject,
              seq,
              reply,
              raw: JSON.stringify({
                event_id: "fixture-dispatch-send",
                source: "dispatch",
                source_event_id: "fixture-dispatch-send-source",
                topic: subject,
                dedupe_key: `agent.${threadId}.${dispatchMessageId}:steer`,
                issued_at: issuedAt,
                payload_summary: relayBody,
                payload: JSON.stringify({
                  event: {
                    actor,
                    issue_key: null,
                    payload: {
                      author: actor,
                      body: relayBody,
                      created_at: new Date(issuedAt).toISOString(),
                      deliveries: [],
                      id: dispatchMessageId,
                      in_reply_to: null,
                      issue_key: null,
                      target: `session:${threadId}`,
                    },
                    type: "message.created",
                  },
                  delivery: { attempt: 1, mode: "steer" },
                }),
                trace_id: "fixture-dispatch-send-trace",
              }),
            })
            const entry = await until(
              "the accepted Dispatch handoff to enter the hook inbox",
              async () => {
                for await (const path of new Bun.Glob("waiting/*.json").scan({ cwd: inbox })) {
                  return basename(path)
                }
                return undefined
              },
            )
            expect(accepts).toEqual([
              expect.objectContaining({ actor: { kind: "session", id: threadId } }),
            ])
            expect(nats.repliesOn(reply)).not.toContain("done")
            expect(await recordedTakes(home, threadId)).toEqual(new Set())
            return { entry, reply, relayBody }
          }
          const expectHookUnacknowledged = async (reply: string) => {
            await delivery.sessionResumed()
            expect(nats.repliesOn(reply)).not.toContain("done")
            expect(await recordedTakes(home, threadId)).toEqual(new Set())
          }
          const showHookContext = async (text: string) => {
            await appendSyntheticHookContext(role.transcriptPath, text)
            await role.send(hookContextEvent(text))
          }
          const hookSource = { home, sessionID: threadId, retryLockedUntil: neverEnds }
          const expectHookAcknowledged = async (entry: string, reply: string) => {
            expect(await takenBy(inbox, entry)).toBe("hook")
            expect(await hasConfirmedCodexHookTake(hookSource, inbox, entry)).toBe(true)
            const receipt = await settled(
              "the accepted Dispatch handoff to settle",
              nats.settled(reply),
            )
            expect(receipt).toBe("done")
            expect(await recordedTakes(home, threadId)).toEqual(new Set([dispatchMessageId]))
          }
          const withHookStdoutHeld = async (
            output: "pipe" | number,
            check: () => Promise<void>,
            killSignal?: AbortSignal,
          ) => {
            const preload = join(home, "hold-hook-stdout.ts")
            await writeFile(
              preload,
              `
const write = Bun.write
Bun.write = async (destination, value, ...options) => {
  if (typeof value === "string" && value.startsWith('{"hookSpecificOutput":')) {
    const response = await fetch(${JSON.stringify(`${daemon.url.origin}/fixture/hook-stdout`)}, {
      method: "POST",
    })
    if (response.status !== 204) throw new Error("the fixture could not release hook stdout")
  }
  return write(destination, value, ...options)
}
`,
            )
            const running = runCodexPostToolUse(role.env, output, preload, killSignal)
            try {
              const reached = await settled(
                "the real hook to reach stdout after taking the accepted message",
                Promise.race([hookAtStdout.promise.then(() => true), running.then(() => false)]),
              )
              expect(reached).toBe(true)
              await check()
            } finally {
              if (killSignal?.aborted === true) await running.catch(() => undefined)
              releaseHookStdout.resolve()
              await running.catch(() => undefined)
            }
            return await running
          }
          if (competingReplacement) {
            const source = {
              home,
              sessionID: threadId,
              claimToken: registration.claimToken,
              generation: registration.generation,
              retryLockedUntil: neverEnds,
            }
            const first = (await readCodexPhaseNews(source, false)).wait
            if (first === null) throw new Error("the first wait has no pending declaration")
            expect(first).toMatchObject({ waitingOn: "CI", id: null })
            const { entry, reply, relayBody } = await acceptHookMessage(1)
            const reservation = { inbox, entry, declaration: first.sequence, waitId: null }
            const stdout = await withHookStdoutHeld("pipe", async () => {
              expect(await takenBy(inbox, entry)).toBe("hook")
              expect((await readCodexPhaseNews(source, true)).hooks).toEqual([
                expect.objectContaining(reservation),
              ])
              const wakeAt = new Date(Date.parse(first.wakeAt) + 60_000).toISOString()
              try {
                await expect(
                  role.declareWait(
                    replacementWaitingOn,
                    async (pid) => {
                      const request = await settled(
                        "the daemon to receive the competing declaration before answering",
                        replacementRequested.promise,
                      )
                      expect(request).toEqual({
                        id: replacementWaitId,
                        waitingOn: replacementWaitingOn,
                        wakeAt,
                      })
                      const phase = await readCodexPhaseNews(source, true)
                      expect(phase.wait).toMatchObject({
                        id: null,
                        waitingOn: replacementWaitingOn,
                        wakeAt,
                      })
                      expect(phase.wait?.sequence).toBeGreaterThan(first.sequence)
                      expect(phase.hooks).toEqual([expect.objectContaining(reservation)])
                      expect(waiting.get(threadId)).toBe(
                        replacementCommitted ? replacementWaitId : waitId,
                      )
                      process.kill(pid, "SIGKILL")
                    },
                    wakeAt,
                  ),
                ).rejects.toThrow("Connection closed")
              } finally {
                releaseReplacement.resolve()
              }
              expect(owedWaitIds.has(waitId)).toBe(false)
              expect(reports).toEqual([])
            })
            const completed = await readCodexPhaseNews(source, true)
            expect(completed.wait).toMatchObject({ id: null, waitingOn: replacementWaitingOn })
            expect(completed.hooks).toEqual([expect.objectContaining(reservation)])
            const output = z
              .object({
                hookSpecificOutput: z.object({
                  hookEventName: z.literal("PostToolUse"),
                  additionalContext: z.string(),
                }),
              })
              .parse(JSON.parse(stdout))
            expect(output.hookSpecificOutput.additionalContext).toContain(dispatchAcceptedBody)
            expect(output.hookSpecificOutput.additionalContext).not.toContain(relayBody)
            await role.send({ event: "probe" })
            await role.handled()
            await expectHookUnacknowledged(reply)
            expect(reports).toEqual([])
            await showHookContext(output.hookSpecificOutput.additionalContext)
            await role.handled()
            await expectHookAcknowledged(entry, reply)
            await delivery.turnEnded()
            expect(queued).toEqual([])
            expect(nativeWithoutKey).toEqual([])
            if (replacementCommitted) {
              expect(owedWaitIds.has(replacementWaitId)).toBe(true)
              expect(reports).toEqual([])
              expect(waiting.get(threadId)).toBe(replacementWaitId)
            } else {
              expect(owedBeforeFirstParentReport).toBe(true)
              expect(reports).toEqual([
                {
                  claimToken: registration.claimToken,
                  secret: registration.secret,
                  sessionId: threadId,
                  waitId,
                },
              ])
              expect(waiting.has(threadId)).toBe(false)
            }
            await role.close()
            return
          }
          if (beforeOwed || legacyRelay) {
            if (legacyRelay) {
              await role.handled()
              const phase = await Bun.file(join(home, `phase-${threadId}.json`)).json()
              expect(phase).toMatchObject({ waitId })
              const journal = await readCodexPhaseNews(
                {
                  home,
                  sessionID: threadId,
                  claimToken: active.claimToken,
                  generation: active.generation,
                  retryLockedUntil: neverEnds,
                },
                false,
              )
              expect(journal.wait).toBeNull()
              if (zeroFence) {
                expect(
                  await Bun.file(
                    join(codexPhaseNewsDirectory(home, threadId), "wait-declaration-sequence"),
                  ).exists(),
                ).toBe(false)
              }
            }
            const sentKey = control === "update" || programMail ? key : ordinaryKey
            const deliveryKey = programMail ? `envoy.program.${programTopic} ${sentKey}` : sentKey
            const words = control === "update" ? text : `${text}\nA copied delivery key: ${key}`
            if (programMail) {
              await session.follow([programTopic])
              delivery.turnStarted()
            }
            const input = await deliver(1, sentKey, words, programMail)
            const report = {
              claimToken: registration.claimToken,
              secret: registration.secret,
              sessionId: threadId,
              waitId,
              deliveryKey,
            }
            expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toMatchObject({
              deliveryKey,
            })
            expect(owedWaitIds.has(waitId)).toBe(legacyRelay)
            const nextTurn = legacyRelay
              ? [{ event: "turn-started" }]
              : [
                  control === "ordinary"
                    ? { event: "turn-ended", refused: true }
                    : { event: "turn-ended", lastAssistantText: "Waiting for CI." },
                  { event: "turn-started" },
                ]
            if (relayUpdateMark) {
              await role.send(...nextTurn)
              await role.handled()
              const writeUpdateMark = async () => {
                await markVersionedUpdateAnswered(role.updateDirectory)
                const mark = readUpdateAnsweredMark(role.updateDirectory)
                if (mark === undefined)
                  throw new Error("the fixture did not write an update marker")
                return mark
              }
              const originalMark = await writeUpdateMark()
              await markRelayConsumed(input.clientId, originalMark)
              expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toMatchObject({
                consumed: true,
                updateMark: originalMark,
              })
              let newerMark: string | undefined
              if (newerRelayUpdateMark) {
                newerMark = await writeUpdateMark()
                expect(newerMark).not.toBe(originalMark)
              }

              await role.send({ event: "probe" })
              await role.handled()
              expect(reports).toEqual([report])
              expect(owedBeforeFirstParentReport).toBe(false)
              expect(await codexRelayDeliveryWasHandled(home, threadId, input.clientId)).toBe(true)
              expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toBeUndefined()

              await role.send({ event: "turn-input", ...input })
              await role.handled()
              expect(reports).toEqual([report])
              expect(readUpdateAnsweredMark(role.updateDirectory)).toBe(newerMark ?? originalMark)
              await role.send({ event: "turn-ended", lastAssistantText: "The CI result is noted." })
              await role.handled()
              const phase = await Bun.file(join(home, `phase-${threadId}.json`)).json()
              expect(phase).toMatchObject({
                state: newerRelayUpdateMark ? "waiting" : "active",
                count: 0,
              })
              expect(reports).toEqual([report])
              await role.close()
              return
            }
            if (consumedRelay) {
              const deletedKey = "envoy.role.forward.publish.fixture-deleted-notice"
              const deleted = await deliver(
                2,
                deletedKey,
                "This queued message is deleted before use.",
              )
              expect(deleted.clientId).not.toBe(input.clientId)
              const directory = codexPhaseNewsDirectory(home, threadId)
              const receipt = join(directory, `${input.clientId}.json`)
              const deletedReceipt = join(directory, `${deleted.clientId}.json`)
              const consumed = join(directory, `${input.clientId}.consumed.json`)
              const deletedConsumed = join(directory, `${deleted.clientId}.consumed.json`)
              const originalReceipt = await readFile(receipt, "utf8")
              const originalDeletedReceipt = await readFile(deletedReceipt, "utf8")
              const prepared = {
                claimToken: registration.claimToken,
                generation: registration.generation,
                target: { kind: "wait", id: waitId },
              }
              const receipts = [
                [originalReceipt, deliveryKey],
                [originalDeletedReceipt, deletedKey],
              ] as const
              for (const [contents, key] of receipts) {
                const entry = JSON.parse(contents)
                expect(entry).toMatchObject({ threadId, deliveryKey: key, prepared })
                expect(entry).not.toHaveProperty("binding")
              }
              expect(await Bun.file(consumed).exists()).toBe(false)
              expect(await Bun.file(deletedConsumed).exists()).toBe(false)

              await role.send(...nextTurn)
              await role.handled()
              await markRelayConsumed(input.clientId)
              expect((await stat(consumed)).mode & 0o777).toBe(0o600)
              expect(waitingInputs.delete(deleted.clientId)).toBe(true)
              expect(waitingInputs.size).toBe(0)
              expect(await role.kill("SIGKILL")).toBe("SIGKILL")
              expect(await readFile(receipt, "utf8")).toBe(originalReceipt)
              expect(await readFile(deletedReceipt, "utf8")).toBe(originalDeletedReceipt)
              expect(await Bun.file(deletedConsumed).exists()).toBe(false)
              expect(reports).toEqual([])

              active = { ...registration, generation: 4, secret: fixtureSecret("resumed") }
              role = await launch(threadId, {
                waitingOn: "the replacement CI check",
                id: replacementWaitId,
              })
              await role.handled()
              await until(
                "the resumed sidecar to recover the consumed relay before ingress",
                () => reports.length > 0,
              )
              const recovered = { ...report, secret: active.secret }
              expect(reports).toEqual([recovered])
              expect(waiting.get(threadId)).toBe(replacementWaitId)
              expect(await codexRelayDeliveryWasHandled(home, threadId, input.clientId)).toBe(true)
              expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toBeUndefined()

              await role.send(
                { event: "probe" },
                { event: "turn-started" },
                { event: "turn-input", ...input },
              )
              await role.handled()
              expect(reports).toEqual([recovered])
              expect(waiting.get(threadId)).toBe(replacementWaitId)
              expect(await readFile(deletedReceipt, "utf8")).toBe(originalDeletedReceipt)
              expect(await Bun.file(deletedConsumed).exists()).toBe(false)
              expect(await codexRelayDeliveryWasHandled(home, threadId, deleted.clientId)).toBe(
                false,
              )
              expect(queued).toEqual([input, deleted])
              expect(nativeWithoutKey).toEqual([])
              await role.close()
              return
            }
            if (interruptedRelay || legacyRelay) {
              await role.send(...nextTurn)
              await role.handled()
              const unbound = zeroFence
                ? await deliver(2, `${ordinaryKey}-unbound`, "A result the sidecar never saw.")
                : undefined
              if (unbound !== undefined) {
                await markRelayConsumed(unbound.clientId)
                const receipt = await readCodexRelayDelivery(home, threadId, unbound.clientId)
                expect(receipt).toMatchObject({ consumed: true, declarationSequence: 0 })
                expect(receipt?.prepared).toBeUndefined()
                expect(receipt?.binding).toBeUndefined()
              }
              const phaseFile = join(home, `phase-${threadId}.json`)
              const savedPhase = join(home, "phase-before-interrupted-relay.json")
              await rename(phaseFile, savedPhase)
              await mkdir(phaseFile, { mode: 0o700 })
              try {
                if (legacyRelay) await markRelayConsumed(input.clientId)
                if (zeroFence) {
                  expect(
                    await readCodexRelayDelivery(home, threadId, input.clientId),
                  ).toMatchObject({
                    consumed: true,
                    declarationSequence: 0,
                  })
                }
                await role.send({ event: "turn-input", ...input })
                await until(
                  "the daemon to receive the original relay report",
                  () => reports.length > 0,
                )
                expect(reports).toEqual([report])
                expect(owedBeforeFirstParentReport).toBe(legacyRelay)
                await until("the lifecycle to fail saving phase state", () =>
                  role.stderr().includes("could not persist the Codex phase reminder state"),
                )
                expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toMatchObject({
                  deliveryKey: ordinaryKey,
                  binding: {
                    claimToken: registration.claimToken,
                    generation: registration.generation,
                    target: { kind: "wait", id: waitId },
                  },
                })
              } finally {
                await role.kill("SIGKILL")
                releaseFirstRelayReport.resolve()
                await rmdir(phaseFile)
                await rename(savedPhase, phaseFile)
              }
              active = { ...registration, generation: 4, secret: fixtureSecret("resumed") }
              role = await launch(threadId, {
                waitingOn: "the replacement CI check",
                id: replacementWaitId,
              })
              await role.send({ event: "probe" })
              await role.handled()
              await until(
                "the relaunched sidecar to report the original relay wait",
                () => reports.length >= 2,
              )
              expect(reports).toEqual([report, { ...report, secret: active.secret }])
              expect(waiting.get(threadId)).toBe(replacementWaitId)
              expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toBeUndefined()
              expect(queued).toEqual(unbound === undefined ? [input] : [input, unbound])
              expect(nativeWithoutKey).toEqual([])
              if (unbound !== undefined) {
                await role.send({ event: "turn-started" }, { event: "turn-input", ...unbound })
                await role.handled()
                expect(reports).toEqual([report, { ...report, secret: active.secret }])
                expect(waiting.get(threadId)).toBe(replacementWaitId)
                expect(await codexRelayDeliveryWasHandled(home, threadId, unbound.clientId)).toBe(
                  true,
                )
              }
              await role.close()
              return
            }
            if (refusedReplacement) await role.send({ event: "turn-input", ...input })
            else await role.send(...nextTurn, { event: "turn-input", ...input })
            await role.handled()
            expect(reports[0]).toEqual(report)
            if (interruptedDeclaration || refusedReplacement || programMail) {
              expect(owedBeforeFirstParentReport).toBe(interruptedDeclaration)
              if (refusedReplacement)
                expect(owedBy.get(threadId) ?? 0).toBe(owedReadsBeforeDeclaration)
              expect(reports).toEqual([report])
              expect(waiting.has(threadId)).toBe(false)
              expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toBeUndefined()
              await role.close()
              return
            }
            expect(owedBeforeFirstParentReport).toBe(false)
            expect(waiting.get(threadId)).toBe(waitId)

            if (control === "update") {
              expect(reports).toEqual([report])
              expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toBeUndefined()
              const ordinary = await deliver(2, ordinaryKey, "CI finished.")
              await role.send({ event: "turn-input", ...ordinary })
              await role.handled()
              expect(reports).toEqual([report, { ...report, deliveryKey: ordinaryKey }])
              expect(waiting.has(threadId)).toBe(false)
              await role.close()
              return
            }

            expect(await role.close()).toContain("the wait news report is kept")
            refuseNews = false
            active = { ...registration, generation: 4, secret: fixtureSecret("resumed") }
            role = await launch(threadId)
            await until(
              "the resumed parent to complete the original wait news",
              () => !waiting.has(threadId),
            )
            const resumedReport = { ...report, secret: active.secret }
            expect(reports).toEqual([report, resumedReport])
            await role.send({ event: "turn-started" })
            await role.handled()
            const replacement = await role.declareWait("the replacement CI check")
            expect(replacement.content).toEqual([
              { type: "text", text: expect.stringContaining(`"id":"${replacementWaitId}"`) },
            ])
            await role.send({ event: "turn-input", ...input })
            await role.handled()
            expect(reports).toEqual([report, resumedReport])
            expect(waiting.get(threadId)).toBe(replacementWaitId)
            await role.close()
            return
          }
          const input = await deliver(1, key, text)
          expect(input.text).toContain(text)
          expect(input.text).not.toContain(key)
          if (control === "native input replayed on a fresh thread before the parent resumes") {
            await role.close()

            active = { ...registration, generation: 4, secret: fixtureSecret("fresh") }
            role = await launch(childId)
            await role.send(
              { event: "turn-started", text: "Start work in the new thread." },
              { event: "turn-ended", lastAssistantText: "Waiting for CI." },
            )
            await until("the fresh thread to learn its standing wait", () => owedBy.has(childId))
            await role.send({ event: "turn-started" }, { event: "turn-input", ...input })
            await until("the fresh thread to report news", () => reports.length === 1)
            expect(reports[0]).toMatchObject({ sessionId: childId })
            expect(reports[0]).not.toHaveProperty("deliveryKey")
            expect(waiting.has(childId)).toBe(false)
            await role.close()

            owedBy.delete(threadId)
            active = { ...registration, generation: 5, secret: fixtureSecret("resumed") }
            role = await launch(threadId)
            await until("the resumed parent to read its standing wait", () => owedBy.has(threadId))
          }
          const beforeUpdate = reports.length
          if (hook) {
            await role.send({ event: "turn-started" }, { event: "turn-input", ...input })
            await role.handled()
            const report = {
              claimToken: registration.claimToken,
              secret: registration.secret,
              sessionId: threadId,
              waitId,
            }
            const updateReport = { ...report, deliveryKey: key }
            expect(reports).toEqual([updateReport])
            expect(waiting.get(threadId)).toBe(waitId)
            const source = {
              home,
              sessionID: threadId,
              claimToken: active.claimToken,
              generation: active.generation,
              retryLockedUntil: neverEnds,
            }
            if (interruptedHook) {
              const abandonedMessageId = "44444444-4444-4444-8444-444444444444"
              const abandoned = await putInbox(inbox, {
                content: "A prepared hook take that never happened.",
                dispatchMessageId: abandonedMessageId,
                take: { sessionId: threadId, messageId: abandonedMessageId },
              })
              expect(
                await prepareCodexHookNews(source, inbox, abandoned, {
                  messageId: abandonedMessageId,
                  turnId: hookTurnId,
                  reservation: Bun.randomUUIDv7(),
                }),
              ).toBe(true)
              await role.send({ event: "probe" })
              await role.handled()
              expect(reports).toEqual([updateReport])
              expect(waiting.get(threadId)).toBe(waitId)
              expect(await takenBy(inbox, abandoned)).toBeUndefined()
              expect(await withdrawWaiting(inbox, abandoned)).toBe(true)
            }

            const { entry, reply, relayBody } = await acceptHookMessage(2)
            await role.send({ event: "probe" })
            await role.handled()
            expect(reports).toEqual([updateReport])

            if (interruptedHook) {
              const winner = Bun.randomUUIDv7()
              expect(
                await prepareCodexHookNews(source, inbox, entry, {
                  messageId: dispatchMessageId,
                  turnId: hookTurnId,
                  reservation: winner,
                }),
              ).toBe(true)
              try {
                expect(await runCodexPostToolUse(role.env)).toBe("")
                expect(await Bun.file(join(inbox, "waiting", entry)).json()).toMatchObject({
                  content: dispatchAcceptedBody,
                  dispatchMessageId,
                })
                expect(await takenBy(inbox, entry)).toBeUndefined()
                const { hooks } = await readCodexPhaseNews(source, true)
                expect(hooks.find((receipt) => receipt.entry === entry)).toMatchObject({
                  reservation: winner,
                })
                await expectHookUnacknowledged(reply)
              } finally {
                await releaseCodexHookTake(source, inbox, entry, winner)
              }
            }

            const resumeWithUnconfirmedHook = async () => {
              active = { ...registration, generation: 4, secret: fixtureSecret("resumed") }
              const preload = join(home, "check-hook-take-at-ready.ts")
              const waitingPath = join(inbox, "waiting", entry)
              const takenPath = join(inbox, "taken", entry)
              await writeFile(
                preload,
                `
import { existsSync } from "node:fs"
const write = process.stdout.write.bind(process.stdout)
process.stdout.write = (chunk, ...args) => {
  if (chunk === "ready\\n" && (existsSync(${JSON.stringify(waitingPath)}) || !existsSync(${JSON.stringify(takenPath)}))) {
    throw new Error("The lifecycle gave back a hook's take, whose row it does not look for")
  }
  return write(chunk, ...args)
}
`,
              )
              role = await launch(threadId, undefined, preload)
              await role.handled()
              expect(await Bun.file(takenPath).json()).toMatchObject({
                dispatchMessageId,
                content: dispatchAcceptedBody,
                take: { sessionId: threadId, messageId: dispatchMessageId },
              })
              expect(await takenBy(inbox, entry)).toBe("hook")
              expect(await hasConfirmedCodexHookTake(hookSource, inbox, entry)).toBe(false)
              await expectHookUnacknowledged(reply)
              await role.send({ event: "probe" })
              await role.handled()
              expect(reports).toEqual([updateReport])
              expect(waiting.get(threadId)).toBe(waitId)
              expect(queued).toEqual([input])
              expect(nativeWithoutKey).toEqual([])
              await role.close()
            }

            if (crashedHook) {
              const stopHook = new AbortController()
              await withHookStdoutHeld(
                "pipe",
                async () => {
                  expect(await takenBy(inbox, entry)).toBe("hook")
                  expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(false)
                  await role.send({ event: "probe" })
                  await role.handled()
                  await expectHookUnacknowledged(reply)
                  expect(reports).toEqual([updateReport])
                  stopHook.abort()
                },
                stopHook.signal,
              )
              expect(await takenBy(inbox, entry)).toBe("hook")
              await expectHookUnacknowledged(reply)
              await role.close()
              await resumeWithUnconfirmedHook()
              return
            }

            if (interruptedHook && process.platform === "linux") {
              const full = await open("/dev/full", "r+")
              try {
                const failedOutput = await withHookStdoutHeld(full.fd, async () => {
                  expect(await takenBy(inbox, entry)).toBe("hook")
                  expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(false)
                  await role.send({ event: "probe" })
                  await role.handled()
                  await expectHookUnacknowledged(reply)
                  const marker = join(
                    takenMessagesDirectory(home, threadId),
                    takenMarkerName(dispatchMessageId),
                  )
                  await recordTakenMessage(home, {
                    sessionId: threadId,
                    messageId: dispatchMessageId,
                  })
                  try {
                    expect(await recordedTakes(home, threadId)).toEqual(
                      new Set([dispatchMessageId]),
                    )
                    await role.send({ event: "probe" })
                    await role.handled()
                    expect(await takenBy(inbox, entry)).toBe("hook")
                    const checkedBeforeSweep = hookConfirmations.length
                    await delivery.sessionResumed()
                    expect(hookConfirmations.slice(checkedBeforeSweep)).toContainEqual({
                      entry,
                      confirmed: false,
                    })
                    expect(nats.repliesOn(reply)).not.toContain("done")
                  } finally {
                    await unlink(marker)
                  }
                  expect(reports).toEqual([updateReport])
                  expect(waiting.get(threadId)).toBe(waitId)
                })
                expect(failedOutput).toBe("")
              } finally {
                await full.close()
              }
              expect(await Bun.file(join(inbox, "waiting", entry)).exists()).toBe(true)
              expect(await takenBy(inbox, entry)).toBeUndefined()
              await role.send({ event: "probe" })
              await role.handled()
              await expectHookUnacknowledged(reply)
              expect(reports).toEqual([updateReport])
              expect(waiting.get(threadId)).toBe(waitId)
            }

            const createUpdateMark = async () => {
              await markVersionedUpdateAnswered(role.updateDirectory)
              const version = readUpdateAnsweredMark(role.updateDirectory)
              if (version === undefined)
                throw new Error("the fixture did not write an update marker")
              return version
            }
            const originalUpdateMark = control === "hook" ? await createUpdateMark() : undefined
            const output = z
              .object({
                hookSpecificOutput: z.object({
                  hookEventName: z.literal("PostToolUse"),
                  additionalContext: z.string(),
                }),
              })
              .parse(JSON.parse(await runCodexPostToolUse(role.env)))
            expect(output.hookSpecificOutput.additionalContext).toContain(dispatchAcceptedBody)
            expect(output.hookSpecificOutput.additionalContext).not.toContain(relayBody)
            if (originalUpdateMark !== undefined) {
              expect(readUpdateAnsweredMark(role.updateDirectory)).toBe(originalUpdateMark)
            }
            await role.send({ event: "probe" })
            await role.handled()
            await expectHookUnacknowledged(reply)
            expect(reports).toEqual([updateReport])
            const additionalContext = output.hookSpecificOutput.additionalContext
            if (originalUpdateMark !== undefined) {
              await appendSyntheticHookContext(role.transcriptPath, additionalContext)
              await role.send({ event: "probe" })
              await role.handled()
              await expectHookUnacknowledged(reply)
              expect(reports).toEqual([updateReport])
              expect(readUpdateAnsweredMark(role.updateDirectory)).toBe(originalUpdateMark)

              await role.send(hookContextEvent(additionalContext, Bun.randomUUIDv7()))
              await role.handled()
              await expectHookUnacknowledged(reply)
              expect(reports).toEqual([updateReport])
              expect(readUpdateAnsweredMark(role.updateDirectory)).toBe(originalUpdateMark)
              const { hooks } = await readCodexPhaseNews(source, true)
              expect(hooks.find((receipt) => receipt.entry === entry)).toMatchObject({
                updateMark: originalUpdateMark,
                hostConfirmed: 0,
              })
            }
            if (crashedHookConfirmation) {
              try {
                await showHookContext(additionalContext)
                await until("the lifecycle to reach the private hook confirmation write", () =>
                  Bun.file(confirmationStarted).exists(),
                )
                expect(await takenBy(inbox, entry)).toBe("hook")
                expect(await hasConfirmedCodexHookTake(hookSource, inbox, entry)).toBe(false)
                await expectHookUnacknowledged(reply)
                expect(reports).toEqual([updateReport])
              } finally {
                expect(await role.kill("SIGKILL")).toBe("SIGKILL")
              }
              expect(await hasConfirmedCodexHookTake(hookSource, inbox, entry)).toBe(false)
              await resumeWithUnconfirmedHook()
              return
            }

            let laterUpdateMark: string | undefined
            if (originalUpdateMark !== undefined) {
              laterUpdateMark = await createUpdateMark()
              expect(laterUpdateMark).not.toBe(originalUpdateMark)
            }
            refuseNews = interruptedHook
            await showHookContext(additionalContext)
            if (interruptedHook) {
              await until(
                "the daemon to receive the original hook report before refusing it",
                () => reports.length >= 2,
              )
            } else {
              await role.handled()
              await expectHookAcknowledged(entry, reply)
            }
            if (laterUpdateMark !== undefined) {
              expect(readUpdateAnsweredMark(role.updateDirectory)).toBe(laterUpdateMark)
              const phase = Bun.file(join(home, `phase-${threadId}.json`))
              expect(await phase.json()).toMatchObject({ state: "active" })
              await role.send({
                event: "turn-ended",
                turnId: hookTurnId,
                lastAssistantText: "The update is acknowledged.",
              })
              await role.handled()
              expect(await phase.json()).toMatchObject({ state: "waiting", count: 0 })
            }
            await delivery.turnEnded()
            expect(queued).toEqual([input])
            expect(nativeWithoutKey).toEqual([])
            expect(reports).toEqual([updateReport, report])
            if (!interruptedHook) expect(waiting.has(threadId)).toBe(false)

            const replacement = await role.declareWait("the replacement CI check")
            expect(replacement.content).toEqual([
              { type: "text", text: expect.stringContaining(`"id":"${replacementWaitId}"`) },
            ])
            const expectedReports = [updateReport, report]
            if (interruptedHook) {
              expect(waiting.get(threadId)).toBe(replacementWaitId)
              rejectFirstHookReport.resolve()
              await role.handled()
              await expectHookAcknowledged(entry, reply)
              expect(reports).toEqual(expectedReports)
              await role.close()
              refuseNews = false
              active = { ...registration, generation: 4, secret: fixtureSecret("resumed") }
              role = await launch(threadId)
              await role.send({ event: "probe" })
              await role.handled()
              await until(
                "the resumed parent to retry the original hook report",
                () => reports.length >= 3,
              )
              expectedReports.push({ ...report, secret: active.secret })
              expect(reports).toEqual(expectedReports)
            }
            expect(await runCodexPostToolUse(role.env)).toBe("")
            await role.send({ event: "probe" })
            await role.handled()
            expect(reports).toEqual(expectedReports)
            expect(waiting.get(threadId)).toBe(replacementWaitId)
            await role.close()
            return
          }
          await role.send(
            { event: "turn-started" },
            { event: "turn-input", ...input },
            { event: "turn-ended", lastAssistantText: "I will push my work." },
          )
          await until(
            "the daemon to receive the update ask key for the parent thread",
            () => reports.length === beforeUpdate + 1,
          )
          expect(reports.at(-1)).toMatchObject({ waitId, deliveryKey: key, sessionId: threadId })
          expect(waiting.has(threadId)).toBe(true)
          const ordinary =
            control === "ordinary Envoy delivery"
              ? await deliver(2, ordinaryKey, `${text}\nA copied delivery key: ${key}`)
              : { text: input.text, clientId: Bun.randomUUIDv7() }

          await role.send(
            { event: "turn-started" },
            { event: "turn-input", ...ordinary },
            { event: "turn-ended", lastAssistantText: "Ordinary news received." },
          )
          await until(
            "ordinary news to close the same standing wait",
            () => reports.length === beforeUpdate + 2,
          )
          expect(reports.at(-1)).toMatchObject({ waitId, sessionId: threadId })
          if (control === "ordinary Envoy delivery") {
            expect(reports.at(-1)).toHaveProperty("deliveryKey", ordinaryKey)
          } else expect(reports.at(-1)).not.toHaveProperty("deliveryKey")
          expect(waiting.has(threadId)).toBe(false)
          await role.close()
        } finally {
          stopping.abort()
          await delivery.stop()
          await session.shutdown()
        }
      } finally {
        await delivery.stop()
        await store?.close()
      }
    } finally {
      await role.kill()
    }
  } finally {
    releaseDeclaration.resolve()
    releaseReplacement.resolve()
    releaseFirstRelayReport.resolve()
    rejectFirstHookReport.resolve()
    await daemon.stop(true)
  }
}
