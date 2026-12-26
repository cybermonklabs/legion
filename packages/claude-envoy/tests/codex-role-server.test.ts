import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { appendFile, chmod, mkdir, open, readFile, rename, rmdir, stat, unlink, writeFile } from "node:fs/promises"
import { basename, delimiter, join, resolve } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { SUBJECT_TOKEN_TYPE_KUBERNETES, TOKEN_PATH } from "@legion/cipher-client/wire"
import { legacyAgentSubject, roleTopic } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LegionWaitNewsRequest, LegionWaitRequest } from "@legion/contracts/legion-api"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { createEnvoyClient, type SetRoleInput } from "@legion/envoy-client/transport"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import hookContextWire from "../../contracts/fixtures/codex-phase/hook-context.json"
import observedConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption-zero.json"
import relayConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption.json"
import pkg from "../package.json" with { type: "json" }
import {
  codexRelayDeliveryWasHandled,
  prepareCodexRelayDelivery,
  queueCodexRelayDelivery,
  readCodexRelayDelivery,
  readRecoverableCodexRelayDeliveries,
} from "../src/codex/codex-cli"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import {
  codexInboxDirectory,
  putInbox,
  takeInbox,
  takenBy,
  withdrawWaiting,
} from "../src/codex/codex-inbox"
import { codexCardNotifier } from "../src/codex/codex-server"
import { codexTakes } from "../src/codex/codex-takes"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { startChannelSession } from "../src/envoy-channel-server"
import {
  codexHookContextDigest,
  codexPhaseNewsDirectory,
  completeCodexHookOutput,
  hasConfirmedCodexHookTake,
  prepareCodexHookNews,
  readCodexPhaseNews,
  releaseCodexHookTake,
} from "../src/legion/codex-phase-news"
import { attachCodexEnvoyRole } from "../src/legion/codex-role-binding"
import { SessionIdentity } from "../src/session-identity"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { markVersionedUpdateAnswered, readUpdateAnsweredMark } from "../src/update-answered-marker"
import { FakeNats, sessionOptions } from "./channel-session-harness"
import { recordedTakes } from "./recorded-takes"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
const scratch = temporaryDirectories("codex-role-server-")
const socketScratch = temporaryDirectories("codex-phase-", {
  root: socketRoot("the native queue socket", (parent) =>
    socketPathRefusal(join(parent, "codex-phase-XXXXXX", "launch-3", "queue.sock")),
  ),
})
const threadId = "019bff36-a138-7711-84e7-8179c908062e"
const childId = "019bff36-a138-7711-84e7-8179c908062f"
const head = "a".repeat(40)
const bootToken = fixtureSecret("boot")
const registration = {
  claimToken: "legion-legion-legion-208-implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  generation: 3,
  secret: fixtureSecret("claim"),
  promptAgents: [],
}

test("the Codex parent alone can register and complete through the daemon", async () => {
  const root = scratch()
  const workspace = join(root, "workspaces", "acme", "widgets", "legion-208")
  await mkdir(workspace, { recursive: true })
  const codexHome = join(root, "codex")
  await mkdir(codexHome, { mode: 0o700 })
  const marker = join(codexHome, "thread.json")
  const transcriptPath = join(codexHome, "sessions", `rollout-example-${threadId}.jsonl`)
  const tokenFile = join(root, "boot-token")
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  const privateDir = join(root, "launch-private")
  await mkdir(privateDir, { mode: 0o700 })
  const claimFile = join(privateDir, "claim.json")
  const bin = join(root, "bin")
  await mkdir(bin)
  await writeFile(
    join(bin, "jj"),
    `#!/bin/sh\n[ "$1" = -R ] && [ "$2" = "$LEGION_WORKSPACE" ] && [ "$3" = log ] || exit 2\ncase "$5" in\n  '@-'|*'remote_bookmarks('*' & ${head}::') printf '%s\\n' '${head}' ;;\n  *) exit 2 ;;\nesac\n`,
    { mode: 0o700 },
  )

  const state = stateAtPhase("implementing", { completionPhase: "implementing" }) as {
    issues: Record<string, unknown>
  }
  const calls: { path: string; body?: unknown }[] = []
  const readinessReceived = Promise.withResolvers<void>()
  const refuseReadiness = Promise.withResolvers<void>()
  let rejectReady = true
  let activeRegistration = registration
  let stale = false
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const path = new URL(request.url).pathname
      calls.push({ path, ...(request.method === "POST" ? { body: await request.json() } : {}) })
      switch (path) {
        case "/legion/v1/claims/register":
          return Response.json(activeRegistration)
        case "/legion/v1/claims/ready":
          if (!rejectReady) return new Response(null, { status: 204 })
          readinessReceived.resolve()
          await refuseReadiness.promise
          return new Response(null, { status: 409 })
        case "/legion/v1/issues/LEGION-208/record":
          return stale ||
            request.headers.get("Authorization") !== `Bearer ${activeRegistration.secret}`
            ? Response.json(
                { code: "INVALID_SECRET", error: `claim is stale: ${activeRegistration.secret}` },
                { status: 403 },
              )
            : Response.json(state.issues["LEGION-208"])
        case "/legion/v1/grants":
          return Response.json({
            grantId: "grant-for-this-claim",
            expiresAt: "2026-09-23T12:01:00Z",
          })
        case "/legion/v1/handoff/complete":
          return Response.json({})
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const env = {
    ...NO_TRANSPILER_CACHE,
    PATH: [bin, process.env["PATH"] ?? ""].join(delimiter),
    HOME: root,
    CODEX_HOME: codexHome,
    LEGION_CODEX_THREAD_FILE: marker,
    LEGION_CODEX_CLAIM_FILE: claimFile,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
    LEGION_GENERATION: "3",
    LEGION_WORKSPACE: workspace,
  }
  const register = async (override: Record<string, string> = {}) => {
    const run = Bun.spawn([process.execPath, entry, "register"], {
      cwd: root,
      env: { ...env, ...override },
      stdout: "pipe",
      stderr: "pipe",
    })
    const [code, stdout, stderr] = await Promise.all([
      run.exited,
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
    ])
    expect(stdout).toBe("")
    expect(stderr).not.toContain(bootToken)
    expect(stderr).not.toContain(registration.secret)
    return { code, stderr }
  }
  const client = new Client({ name: "codex-app-server-fixture", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [entry],
    cwd: root,
    env,
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer) => {
    stderr += chunk.toString()
  })
  const call = (args: Record<string, unknown>, thread?: string) =>
    client.callTool({
      name: "legion",
      arguments: args,
      ...(thread === undefined ? {} : { _meta: { threadId: thread } }),
    })
  const complete = {
    op: "handoff_complete",
    summary: "Implemented and pushed the change",
    report: JSON.stringify({ head, note: "Changes are ready for testing" }),
  }

  try {
    const missing = await register()
    expect(missing.code).not.toBe(0)
    expect(missing.stderr).toContain("thread marker")
    expect(calls).toEqual([])

    await client.connect(transport)
    const { tools } = await client.listTools()
    expect(tools.map(({ name }) => name)).toEqual(["legion"])
    expect(tools[0]?.inputSchema).toMatchObject({
      properties: {
        op: {
          enum: [
            "read_record",
            "prepare_working_copy",
            "handoff_complete",
            "request_backward_move",
            "ready_for_update",
            "declare_wait",
            "read_build",
            "report_defect",
          ],
        },
      },
    })

    await writeFile(marker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o644 })
    expect((await register()).code).not.toBe(0)
    expect(calls).toEqual([])
    await chmod(marker, 0o600)
    const registering = register()
    try {
      await Promise.race([
        readinessReceived.promise,
        registering.then(() => {
          throw new Error("Codex registration exited before sending claims/ready")
        }),
      ])
      expect((await stat(claimFile)).mode & 0o777).toBe(0o600)
      expect(await Bun.file(`${marker}.role`).exists()).toBe(false)
      await expect(call(complete, threadId)).rejects.toThrow("no ready Legion claim")
    } finally {
      refuseReadiness.resolve()
      expect((await registering).code).not.toBe(0)
    }
    expect(await Bun.file(`${marker}.role`).exists()).toBe(false)
    expect(await Bun.file(claimFile).exists()).toBe(false)
    expect(calls.map(({ path }) => path)).toEqual([
      "/legion/v1/claims/register",
      "/legion/v1/claims/ready",
    ])

    rejectReady = false
    calls.length = 0
    expect(await register()).toEqual({ code: 0, stderr: "" })
    expect(calls).toEqual([
      {
        path: "/legion/v1/claims/register",
        body: {
          bootToken,
          sessionId: threadId,
          ompSessionFile: transcriptPath,
          agentId: threadId,
          pluginContract: daemonContract(pkg, import.meta.dir),
        },
      },
      {
        path: "/legion/v1/claims/ready",
        body: {
          claimToken: registration.claimToken,
          sessionId: threadId,
          secret: registration.secret,
          generation: 3,
        },
      },
    ])
    expect((await stat(claimFile)).mode & 0o777).toBe(0o600)
    expect(JSON.parse(await readFile(`${marker}.role`, "utf8"))).toEqual({
      threadId,
      claimToken: registration.claimToken,
    })

    calls.length = 0
    for (const other of [undefined, childId]) {
      await expect(call({ op: "read_record" }, other)).rejects.toThrow("thread")
      await expect(call(complete, other)).rejects.toThrow("thread")
    }
    await expect(call({ ...complete, threadId }, childId)).rejects.toThrow("parent thread")
    await expect(call({ op: "read_record", _meta: { threadId } })).rejects.toThrow("parent thread")
    await expect(call({ op: "submit_review", event: "approve" }, threadId)).rejects.toThrow()
    await expect(call({ ...complete, issue: "LEGION-209" }, threadId)).rejects.toThrow()
    expect(calls).toEqual([])

    const replacedBootToken = fixtureSecret("newboot")
    await writeFile(tokenFile, `${replacedBootToken}\n`)
    await expect(call(complete, threadId)).rejects.toThrow()
    expect(calls).toEqual([])
    await writeFile(tokenFile, `${bootToken}\n`)
    await writeFile(marker, JSON.stringify({ threadId: childId, transcriptPath }))
    await expect(call(complete, childId)).rejects.toThrow()
    expect(calls).toEqual([])
    await writeFile(marker, JSON.stringify({ threadId, transcriptPath }))

    stale = true
    await expect(call(complete, threadId)).rejects.toThrow("claim is stale: <withheld>")
    expect(calls.map(({ path }) => path)).toEqual(["/legion/v1/issues/LEGION-208/record"])
    stale = false
    calls.length = 0
    await expect(call({ op: "handoff_complete", summary: "No report" }, threadId)).rejects.toThrow(
      "carries its implement report",
    )
    expect(calls.map(({ path }) => path)).toEqual(["/legion/v1/issues/LEGION-208/record"])
    calls.length = 0
    const completed = await call(complete, threadId)
    expect(completed.content).toEqual([{ type: "text", text: "{}" }])
    expect(calls).toEqual([
      { path: "/legion/v1/issues/LEGION-208/record" },
      {
        path: "/legion/v1/grants",
        body: {
          sessionId: threadId,
          secret: registration.secret,
          tree: registration.tree,
          issue: registration.issue,
        },
      },
      {
        path: "/legion/v1/handoff/complete",
        body: {
          grantId: "grant-for-this-claim",
          summary: complete.summary,
          verdict: "",
          commit: head,
          report: complete.report,
        },
      },
    ])

    const nextMarker = join(codexHome, "thread-4.json")
    const nextPrivate = join(root, "next-launch-private")
    await mkdir(nextPrivate, { mode: 0o700 })
    await writeFile(nextMarker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
    await writeFile(tokenFile, `${replacedBootToken}\n`)
    activeRegistration = { ...registration, generation: 4, secret: fixtureSecret("newclaim") }
    const replacementEnv = {
      LEGION_GENERATION: "4",
      LEGION_CODEX_THREAD_FILE: nextMarker,
      LEGION_CODEX_CLAIM_FILE: join(nextPrivate, "claim.json"),
    }
    expect(await register(replacementEnv)).toEqual({ code: 0, stderr: "" })
    calls.length = 0
    await expect(call(complete, threadId)).rejects.toThrow("different thread or launch")
    expect(calls).toEqual([])
    const replacement = new Client({ name: "codex-app-server-replacement", version: "0" })
    try {
      await replacement.connect(
        new StdioClientTransport({
          command: process.execPath,
          args: [entry],
          cwd: root,
          env: { ...env, ...replacementEnv },
        }),
      )
      const answer = await replacement.callTool({
        name: "legion",
        arguments: { op: "read_record" },
        _meta: { threadId },
      })
      expect(answer.content).toEqual([
        {
          type: "text",
          text: expect.stringContaining('"completionPhase":"implementing"'),
        },
      ])
      expect(calls).toEqual([{ path: "/legion/v1/issues/LEGION-208/record" }])
    } finally {
      await replacement.close()
    }
    expect(stderr).not.toContain(bootToken)
    expect(stderr).not.toContain(registration.secret)
  } finally {
    await client.close()
    await daemon.stop(true)
  }
})

test("the marked parent attaches its Envoy role when the bridge publishes the receipt late", async () => {
  const home = scratch()
  const marker = join(home, "thread.json")
  const previous = "019bff36-a138-7711-84e7-8179c908062d"
  const claimToken = registration.claimToken
  const requests: SetRoleInput[] = []
  const held: string[] = []
  let sessionID = childId
  const waitingForMarker = Promise.withResolvers<void>()
  const waitingForReceipt = Promise.withResolvers<void>()
  const deps: Parameters<typeof attachCodexEnvoyRole>[0] = {
    marker,
    sessionID: () => sessionID,
    client: {
      async setRole(input) {
        requests.push(input)
        return {
          claimed: true,
          interest: { session_id: sessionID, machine_id: "fixture", dir: home, topics: [] },
          warnings: [],
        }
      },
    },
    clientInstanceID: "active-envoy-instance",
    session: {
      async rememberRole(role) {
        held.push(role)
      },
      stopping: () => false,
    },
    signal: new AbortController().signal,
    timeoutMs: 5_000,
    log(line) {
      if (line.includes("waiting for the Codex thread marker")) waitingForMarker.resolve()
      if (line.includes("waiting for the Codex role receipt")) waitingForReceipt.resolve()
    },
  }
  const transcriptPath = join(home, "sessions", `rollout-example-${threadId}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  await attachCodexEnvoyRole(deps)
  expect(requests).toEqual([])
  expect(held).toEqual([])

  const unpublished = join(home, "thread-2.json")
  sessionID = threadId
  const attaching = attachCodexEnvoyRole({ ...deps, marker: unpublished })
  const gaveUp = attaching.then(() => {
    throw new Error("Envoy stopped looking before the bridge registered the role")
  })
  void gaveUp.catch(() => undefined)
  await Promise.race([waitingForMarker.promise, gaveUp])
  await writeFile(unpublished, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  await Promise.race([waitingForReceipt.promise, gaveUp])
  expect(requests).toEqual([])
  await writeFile(
    `${unpublished}.role`,
    JSON.stringify({ threadId, claimToken, replaces: previous }),
    { mode: 0o600 },
  )
  await attaching
  expect(requests).toEqual([
    expect.objectContaining({
      sessionID: threadId,
      role: claimToken,
      soft: true,
      clientInstanceID: "active-envoy-instance",
      retryUnansweredConditionally: true,
      retryState: { conditioned: false, legacy: false },
      previousSessionID: previous,
    }),
  ])
  expect(held).toEqual([claimToken])
})

test("the Codex attachment deadline cancels an outstanding Envoy role request", async () => {
  const home = scratch()
  const marker = join(home, "thread.json")
  const transcriptPath = join(home, "sessions", `rollout-example-${threadId}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  await writeFile(
    `${marker}.role`,
    JSON.stringify({ threadId, claimToken: registration.claimToken }),
    { mode: 0o600 },
  )
  const requests: string[] = []
  let aborted = false
  const client = createEnvoyClient({
    baseUrl: "http://envoy.fixture",
    async fetch(url, init) {
      requests.push(String(url))
      const signal = init?.signal
      if (signal === undefined || signal === null) throw new Error("role request has no signal")
      const { promise, reject } = Promise.withResolvers<Response>()
      signal.addEventListener(
        "abort",
        () => {
          aborted = true
          reject(signal.reason)
        },
        { once: true },
      )
      return promise
    },
  })
  const held: string[] = []
  await expect(
    attachCodexEnvoyRole({
      marker,
      sessionID: () => threadId,
      client,
      clientInstanceID: "active-envoy-instance",
      session: {
        async rememberRole(role) {
          held.push(role)
        },
        stopping: () => false,
      },
      signal: new AbortController().signal,
      timeoutMs: 500,
      log: () => undefined,
    }),
  ).rejects.toThrow("Timed out attaching the Codex Envoy role")
  expect(requests).toEqual(["http://envoy.fixture/v1/roles/set"])
  expect(aborted).toBe(true)
  expect(held).toEqual([])
})

async function checkQueuedOutcome(response: "accepted" | "retry" | "permanent"): Promise<void> {
  useRowGuard(10_000)
  const home = scratch()
  const marker = join(home, "thread.json")
  const transcriptPath = join(home, "sessions", `rollout-example-${threadId}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  const tokenFile = join(home, "boot-token")
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  const privateDir = join(home, "launch-private")
  await mkdir(privateDir, { mode: 0o700 })
  const codex = join(home, "codex")
  const queued = join(home, "queued")
  await writeFile(
    codex,
    `#!/bin/sh
[ -z "$LEGION_BOOT_TOKEN_FILE" ] && [ -z "$LEGION_CODEX_CLAIM_FILE" ] || exit 2
[ "$1" = queue ] && [ "$2" = --remote ] && [ "$3" = "unix://$CODEX_HOME/queue.sock" ] || exit 2
[ "$4" = --thread ] && [ "$5" = '${threadId}' ] || exit 2
printf '%s' "$6" > "$CODEX_HOME/queued"
`,
    { mode: 0o700 },
  )
  let wakeAt: string | undefined
  const owed = { owes: true, work: "the implementation of LEGION-208" }
  const tasks: unknown[] = []
  const outcomes: unknown[] = []
  const replyToRetry = Promise.withResolvers<void>()
  let readWait = false
  let prematureTask = false
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed":
          wakeAt ??= new Date(Date.now() + 750).toISOString()
          if (Date.now() >= Date.parse(wakeAt)) return Response.json(owed)
          readWait = true
          return Response.json({ ...owed, wait: { id: "wait-1", waitingOn: "CI", wakeAt } })
        case "/legion/v1/claims/task":
          if (wakeAt === undefined || Date.now() < Date.parse(wakeAt)) prematureTask = true
          tasks.push(await request.json())
          return Response.json({ task: "Check the implementation run.", deliveryId: "outbox:42" })
        case "/legion/v1/claims/turn-outcome":
          outcomes.push(await request.json())
          if (response === "permanent" || (response === "retry" && outcomes.length === 1)) {
            return Response.json(
              { code: "UNAVAILABLE", error: "fixture refused the report" },
              { status: 500 },
            )
          }
          if (response === "retry" && outcomes.length === 2) await replyToRetry.promise
          return Response.json({ refusedRun: 0, failed: false })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const env = {
    ...NO_TRANSPILER_CACHE,
    HOME: home,
    CODEX_HOME: home,
    LEGION_CODEX_THREAD_FILE: marker,
    LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
    LEGION_CODEX_QUEUE_REMOTE: `unix://${join(home, "queue.sock")}`,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
    LEGION_GENERATION: "3",
    LEGION_STALL_RESUME_MS: "60000",
    LEGION_STALL_REMINDER_MS: "50",
  }
  const child = {
    cwd: home,
    env,
    stdout: "pipe",
    stderr: "pipe",
  } as const
  try {
    const register = Bun.spawn([process.execPath, entry, "register"], child)
    expect(await register.exited).toBe(0)
    const lifecycle = Bun.spawn([process.execPath, entry, "lifecycle", codex], {
      ...child,
      stdin: "pipe",
    })
    const progress = collected(lifecycle.stdout)
    const errors = new Response(lifecycle.stderr).text()
    try {
      lifecycle.stdin.write(
        `${JSON.stringify({ event: "turn-started", text: "Work on LEGION-208" })}\n` +
          `${JSON.stringify({ event: "turn-ended", lastAssistantText: "Waiting for CI." })}\n`,
      )
      await lifecycle.stdin.flush()
      await until("the lifecycle to read the declared wait", () => readWait)
      const sent = await until("the native queue to take the owed task", async () =>
        (await Bun.file(queued).exists()) ? Bun.file(queued).text() : "",
      )
      expect(sent).toContain("Check the implementation run.")
      expect(prematureTask).toBe(false)
      lifecycle.stdin.write(
        `${JSON.stringify({ event: "turn-started" })}\n` +
          `${JSON.stringify({ event: "turn-input", text: sent.slice("--message=".length) })}\n`,
      )
      await lifecycle.stdin.flush()
      await until("the daemon to receive the carried delivery", () =>
        tasks.some((task) => typeof task === "object" && task !== null && "carried" in task),
      )
      expect(tasks).toContainEqual({
        claimToken: registration.claimToken,
        secret: registration.secret,
        sessionId: threadId,
        carried: "outbox:42",
      })
      const failed = {
        event: "turn-ended",
        refused: true,
        outcome: {
          sequence: 2,
          providerError: { message: "Codex reported a provider error (HTTP 429)", httpStatus: 429 },
        },
      }
      const capability = {
        claimToken: registration.claimToken,
        secret: registration.secret,
        sessionId: threadId,
        generation: 3,
      }
      const refusal = {
        ...capability,
        sequence: 2,
        outcome: "refused",
        message: "Codex reported a provider error (HTTP 429)",
        httpStatus: 429,
        unprompted: true,
        carried: "outbox:42",
      }
      if (response !== "accepted") {
        const priorEvents = `ready\n${"handled\n".repeat(4)}`
        await until("the lifecycle to acknowledge inputs before the outcome", () =>
          progress.text() === priorEvents || lifecycle.exitCode !== null,
        )
        expect(progress.text()).toBe(priorEvents)
        lifecycle.stdin.write(`${JSON.stringify(failed)}\n`)
        await lifecycle.stdin.flush()
        if (response === "permanent") {
          await until("the lifecycle to exit or acknowledge the rejected outcome", () =>
            lifecycle.exitCode !== null || progress.text() !== priorEvents,
          )
          expect(outcomes).toEqual([refusal, refusal, refusal])
          expect(progress.text()).toBe(priorEvents)
          expect(await settled("the lifecycle to exit after retry exhaustion", lifecycle.exited)).not.toBe(0)
          expect(await progress.ended).toBe(priorEvents)
          return
        }
        await until("the lifecycle to retry the carried outcome or finish handling it", () =>
          outcomes.length >= 2 || progress.text() !== priorEvents || lifecycle.exitCode !== null,
        )
        expect(outcomes).toEqual([refusal, refusal])
        expect(progress.text()).toBe(priorEvents)
        replyToRetry.resolve()
        await lifecycle.stdin.end()
        expect(await settled("the lifecycle to exit after the accepted retry", lifecycle.exited)).toBe(0)
        expect(await progress.ended).toBe(`${priorEvents}handled\n`)
        expect(outcomes).toEqual([refusal, refusal])
        return
      }
      const events = [
        { event: "probe" },
        failed,
        failed,
        { event: "turn-started" },
        { event: "turn-ended", refused: true },
        { event: "turn-started" },
        {
          event: "turn-ended",
          refused: true,
          outcome: { sequence: 4, providerError: { message: "Invalid status", httpStatus: 700 } },
        },
        { event: "turn-started", text: "Direct daemon prompt" },
        { event: "turn-ended", lastAssistantText: "The prompt succeeded." },
        { event: "turn-started" },
        { event: "turn-ended", outcome: { sequence: 6 } },
        { event: "probe" },
      ]
      lifecycle.stdin.write(events.map((event) => `${JSON.stringify(event)}\n`).join(""))
      await lifecycle.stdin.flush()
      await until(
        "the lifecycle to report the queued outcomes",
        () => outcomes.length >= 2 || lifecycle.exitCode !== null,
      )
      expect(outcomes).toEqual([
        refusal,
        { ...capability, sequence: 6, outcome: "clean", unprompted: true },
      ])
      await lifecycle.stdin.end()
      expect(await lifecycle.exited).toBe(0)
      expect(await progress.ended).toBe(
        `ready\n${"handled\n".repeat(4 + events.length)}`,
      )
      expect(await errors).toContain("the Codex bridge sent an invalid turn outcome")
    } finally {
      replyToRetry.resolve()
      if (lifecycle.exitCode === null) lifecycle.kill()
      await lifecycle.exited
    }
  } finally {
    await daemon.stop(true)
  }
}

test("the native lifecycle reports a failed queued task with its carried delivery", () =>
  checkQueuedOutcome("accepted"),
)

test("Codex queued outcome retries the same carried refusal before acknowledging the event", () =>
  checkQueuedOutcome("retry"),
)

test("Codex queued outcome exits without acknowledging a carried refusal after three rejected attempts", () =>
  checkQueuedOutcome("permanent"),
)

async function startPhaseFixture(options: {
  readonly home: string
  readonly daemon: string
  readonly generation: number
  readonly thread?: string
  readonly env?: Readonly<Record<string, string>>
  readonly initialWait?: { readonly waitingOn: string; readonly id: string }
  readonly lifecyclePreload?: string
}) {
  const { home, generation } = options
  const thread = options.thread ?? threadId
  const marker = join(home, `thread-${generation}.json`)
  const launch = join(home, `launch-${generation}`)
  const token = join(launch, "boot")
  const codex = join(launch, "codex")
  const queueSocket = join(launch, "queue.sock")
  const transcripts = join(home, "sessions")
  const transcriptPath = join(transcripts, `${thread}.jsonl`)
  await mkdir(transcripts, { mode: 0o700, recursive: true })
  await appendFile(transcriptPath, "", { mode: 0o600 })
  await mkdir(launch, { mode: 0o700 })
  await writeFile(token, `${bootToken}\n`, { mode: 0o600 })
  await writeFile(
    marker,
    JSON.stringify({ threadId: thread, transcriptPath }),
    { mode: 0o600 },
  )
  await writeFile(codex, '#!/bin/sh\nprintf "%s" "$6" > "$0.queued"\n', { mode: 0o700 })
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
  const [code, stderr] = await Promise.all([
    binding.exited,
    new Response(binding.stderr).text(),
  ])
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
  const preload = options.lifecyclePreload === undefined ? [] : ["--preload", options.lifecyclePreload]
  const role = Bun.spawn([process.execPath, ...preload, entry, "lifecycle", codex], {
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
    return { code, stderr }
  }
  return {
    queueSocket,
    queuedReminder: `${codex}.queued`,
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
    async handled() {
      const expected = `ready\n${"handled\n".repeat(sent)}`
      await until("the Codex lifecycle to acknowledge its events", () =>
        progress.text() === expected || role.exitCode !== null,
      )
      expect(progress.text()).toBe(expected)
    },
    finish,
    async close() {
      const { code, stderr } = await finish()
      expect(code).toBe(0)
      return stderr
    },
    async kill(signal?: "SIGKILL") {
      if (role.exitCode === null && role.signalCode === null) role.kill(signal)
      await role.exited
      return role.signalCode
    },
  }
}

async function checkPhaseNotice(activity: "probe" | "tool-call"): Promise<void> {
  useRowGuard(7_000)
  const home = scratch()
  const configFile = join(home, "envoy.json")
  const tokenFile = join(home, "projected-token")
  const projectedToken = fixtureSecret("proj")
  const listenerToken = fixtureSecret("envoy")
  const trades: URLSearchParams[] = []
  const published: { authorization: string | null; body: Record<string, unknown> }[] = []
  let taskReads = 0
  const secondTask = Promise.withResolvers<void>()
  const broker = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== TOKEN_PATH)
        return new Response(null, { status: 404 })
      trades.push(new URLSearchParams(await request.text()))
      return Response.json({
        access_token: listenerToken,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        credential_id: "fixture-broker-credential",
      })
    },
  })
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      if (new URL(request.url).pathname !== "/v1/messages/publish")
        return new Response(null, { status: 404 })
      const body = (await request.json()) as Record<string, unknown>
      published.push({ authorization: request.headers.get("Authorization"), body })
      return Response.json({
        event_id: "fixture-notice",
        source_event_id: "fixture-notice",
        dedupe_key: body["idempotency_key"],
        payload_summary: body["message"],
        trace_id: "fixture-trace",
        source: "agent",
        source_session: threadId,
        topic: body["topic"],
        issued_at: Date.now(),
        holder: "architect-session",
      })
    },
  })
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed":
          return Response.json({
            owes: true,
            work: "the implementation",
            architect: "legion-fixture-root-architect",
          })
        case "/legion/v1/claims/task":
          taskReads += 1
          if (taskReads === 2) await secondTask.promise
          return Response.json({ task: "" })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  try {
    await writeFile(configFile, JSON.stringify({ envoy: { url: listener.url.origin } }))
    await writeFile(tokenFile, `${projectedToken}\n`, { mode: 0o600 })
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
    await writeFile(join(home, ROLE_KEY_FILE), privateKey.export({ type: "pkcs8", format: "pem" }), {
      mode: 0o600,
    })
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
      env: {
        AGENT_SECRETS_KEY_DIR: home,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
        AGENT_SECRETS_URL: broker.url.origin,
        DISPATCH_TOKEN_BROKER: "1",
        ENVOY_CONFIG_FILE: configFile,
        ENVOY_TOKEN: fixtureSecret("unused"),
        LEGION_STALL_ARCHITECT_AFTER: "2",
        LEGION_STALL_REMINDER_MS: "25",
      },
    })
    try {
      await role.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
      )
      const reminder = await until("the phase reminder to reach the native queue", async () => {
        const queued = Bun.file(role.queuedReminder)
        return (await queued.exists()) && queued.text()
      })
      expect(reminder).toContain("the implementation still owed")
      if (activity === "tool-call") {
        await role.send(
          { event: "turn-started" },
          { event: "turn-input", text: reminder.slice("--message=".length) },
        )
        await role.handled()
        const phase = Bun.file(join(home, `phase-${threadId}.json`))
        expect(await phase.json()).toMatchObject({ count: 1 })
        await role.send({ event: "tool-call" })
        const exit = await role.finish()
        expect(await phase.json()).toMatchObject({ count: 0 })
        expect(exit).toEqual({ code: 0, stderr: "" })
        expect(published).toEqual([])
        expect(trades).toEqual([])
        return
      }
      await role.send({ event: "probe" })
      await role.handled()
      secondTask.resolve()
      await until("the daemon to receive two phase reminder task reads", () => taskReads >= 2)
      await until("the broker to receive the phase notice credential exchange", () => trades.length)
      await until("the configured listener to receive the architect notice", () => published.length)
      expect(published).toEqual([
        {
          authorization: `DPoP ${listenerToken}`,
          body: expect.objectContaining({
            source_session: threadId,
            topic: "notifications.role.legion-fixture-root-architect",
            message: expect.stringContaining("has let 2 reminders go unanswered"),
          }),
        },
      ])
      expect(trades.map((trade) => trade.get("session"))).toEqual([threadId])
      expect(trades[0]?.get("subject_token")).toBe(projectedToken)
      expect(trades[0]?.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_KUBERNETES)
      await role.close()
    } finally {
      secondTask.resolve()
      await role.kill()
    }
  } finally {
    await Promise.all([daemon.stop(true), listener.stop(true), broker.stop(true)])
  }
}

test("Codex phase notices use the configured listener and the parent thread's broker credential", () =>
  checkPhaseNotice("probe"),
)

test("Codex joint phase ordering resets the unanswered reminder count on a matched tool call", () =>
  checkPhaseNotice("tool-call"),
)

test("an unsent wait report follows the same Codex thread across launch markers", async () => {
  useRowGuard(7_000)
  const home = scratch()
  const reports: Record<string, unknown>[] = []
  const wait = { id: "wait-before-relaunch", waitingOn: "CI" }
  const owedBy: string[] = []
  let active = registration
  let refuse = true
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(active)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed": {
          const requestBody: unknown = await request.json()
          if (
            typeof requestBody === "object" &&
            requestBody !== null &&
            "sessionId" in requestBody &&
            typeof requestBody.sessionId === "string"
          ) {
            owedBy.push(requestBody.sessionId)
          }
          return Response.json({ owes: true, work: "the implementation", wait })
        }
        case "/legion/v1/claims/wait-news":
          reports.push((await request.json()) as Record<string, unknown>)
          return refuse
            ? Response.json({ error: "fixture refused the report" }, { status: 500 })
            : Response.json({ ended: true })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const launch = (thread?: string) =>
    startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: active.generation,
      ...(thread === undefined ? {} : { thread }),
    })
  try {
    const first = await launch()
    try {
      await first.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "Waiting for CI." },
      )
      await until("the first thread to read its declared wait", () => owedBy.includes(threadId))
      await first.send({ event: "turn-started", text: "CI is ready." })
      await until("the original launch to report news", () => reports.length)
      expect(await first.close()).toContain("the wait news report is kept")
    } finally {
      await first.kill()
    }

    active = { ...registration, generation: 4, secret: fixtureSecret("fresh") }
    const fresh = await launch(childId)
    try {
      await fresh.send(
        { event: "turn-started", text: "Start fresh work." },
        { event: "turn-ended", lastAssistantText: "I have started a new turn." },
      )
      await until("the fresh thread to read what it owes", () => owedBy.includes(childId))
      await fresh.close()
      expect(reports).toEqual([
        {
          claimToken: registration.claimToken,
          secret: registration.secret,
          sessionId: threadId,
          waitId: wait.id,
        },
      ])
    } finally {
      await fresh.kill()
    }

    refuse = false
    active = { ...registration, generation: 5, secret: fixtureSecret("resumed") }
    const resumed = await launch()
    try {
      await until("the resumed thread to retry its stored report", () => reports.length === 2)
      expect(reports[1]).toEqual({
        claimToken: registration.claimToken,
        secret: active.secret,
        sessionId: threadId,
        waitId: wait.id,
      })
      await resumed.close()
    } finally {
      await resumed.kill()
    }
  } finally {
    await daemon.stop(true)
  }
})

const waitNewsControls = [
  "ordinary native input",
  "ordinary Envoy delivery",
  "native input replayed on a fresh thread before the parent resumes",
] as const
const PhaseRequest = z.object({ sessionId: z.string() })
const dispatchMessageId = "33333333-3333-4333-8333-333333333333"
const dispatchAcceptedBody = "The check succeeded and the log is ready."
const hookTurnId = "019bff36-a138-7711-84e7-8179c9080630"

async function runCodexPostToolUse(
  env: Readonly<Record<string, string>>,
  output: "pipe" | number = "pipe",
  preload?: string,
  killSignal?: AbortSignal,
): Promise<string> {
  const args = preload === undefined ? [] : ["--preload", preload]
  const child = Bun.spawn([process.execPath, ...args, join(import.meta.dir, "../hooks/codex-tool-hook.ts")], {
    env,
    stdin: new TextEncoder().encode(
      JSON.stringify({
        session_id: threadId,
        turn_id: hookTurnId,
        hook_event_name: "PostToolUse",
        tool_name: "Bash",
        tool_input: { command: "true" },
        tool_response: {},
      }),
    ),
    stdout: output,
    stderr: "pipe",
  })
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

test("the shared native consumption receipt recovers an unbound ordinary input", async () => {
  const home = scratch()
  const { threadId, clientId, updateMark, declarationSequence } = relayConsumptionWire
  const directory = codexPhaseNewsDirectory(home, threadId)
  await mkdir(directory, { recursive: true, mode: 0o700 })
  await writeFile(join(directory, `${clientId}.json`), JSON.stringify({ threadId }), { mode: 0o600 })
  expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([])
  await writeFile(
    join(directory, `${clientId}.consumed.json`),
    JSON.stringify(relayConsumptionWire),
    { mode: 0o600 },
  )
  expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([
    expect.objectContaining({
      consumed: true,
      declarationSequence,
      updateMark,
      deliveryKey: undefined,
      prepared: undefined,
      binding: undefined,
    }),
  ])
})

test("the shared zero-fence receipt preserves the host's exact observed wait", async () => {
  const home = scratch()
  const { threadId, clientId, declarationSequence, observedWaitId } = observedConsumptionWire
  const directory = codexPhaseNewsDirectory(home, threadId)
  await mkdir(directory, { recursive: true, mode: 0o700 })
  await writeFile(join(directory, `${clientId}.json`), JSON.stringify({ threadId }), { mode: 0o600 })
  await writeFile(
    join(directory, `${clientId}.consumed.json`),
    JSON.stringify(observedConsumptionWire),
    { mode: 0o600 },
  )
  expect(await readRecoverableCodexRelayDeliveries(home, threadId)).toEqual([
    expect.objectContaining({ consumed: true, declarationSequence, observedWaitId }),
  ])
})

test("Codex lifecycle confirms only the matching shared host-hook event", async () => {
  useRowGuard(7_000)
  const home = socketScratch()
  const waitId = "wait-before-hook"
  const state: {
    wait: { id: string; waitingOn: string; wakeAt: string } | undefined
    owedObservedWait: boolean
  } = { wait: undefined, owedObservedWait: false }
  const reports: z.output<typeof LegionWaitNewsRequest>[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/wait": {
          const { waitingOn, wakeAt } = LegionWaitRequest.parse(await request.json())
          state.wait = { id: waitId, waitingOn, wakeAt }
          return Response.json({ wait: state.wait })
        }
        case "/legion/v1/claims/owed":
          state.owedObservedWait ||= state.wait !== undefined
          return Response.json({ owes: true, work: "the implementation", wait: state.wait })
        case "/legion/v1/claims/wait-news": {
          const report = LegionWaitNewsRequest.parse(await request.json())
          reports.push(report)
          const ended = report.waitId === state.wait?.id
          if (ended) state.wait = undefined
          return Response.json({ ended })
        }
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  try {
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
    })
    try {
      await role.send({ event: "turn-started" })
      await role.handled()
      const declared = await role.declareWait("the build")
      expect(declared.content).toEqual([
        { type: "text", text: expect.stringContaining(`"id":"${waitId}"`) },
      ])

      const { matching, conflicting } = hookContextWire
      const inbox = codexInboxDirectory(home, threadId)
      const source = {
        home,
        sessionID: threadId,
        claimToken: registration.claimToken,
        generation: registration.generation,
      }
      const item = {
        content: "Example delivery",
        dispatchMessageId,
        take: { sessionId: threadId, messageId: dispatchMessageId },
      }
      const inboxEntry = await putInbox(inbox, item)
      const reservation = Bun.randomUUIDv7()
      expect(
        await prepareCodexHookNews(source, inbox, inboxEntry, {
          messageId: dispatchMessageId,
          turnId: matching.event.turnId,
          reservation,
        }),
      ).toBe(true)
      expect(await takeInbox(inbox, "hook")).toEqual([{ name: inboxEntry, item }])
      await completeCodexHookOutput(
        source,
        inbox,
        [inboxEntry],
        codexHookContextDigest(matching.context),
        reservation,
      )

      for (const excluded of [{ ...matching.event, turnId: childId }, conflicting.event]) {
        await role.send(excluded)
        await role.handled()
        expect(await hasConfirmedCodexHookTake(home, threadId, inbox, inboxEntry)).toBe(false)
        expect(await recordedTakes(home, threadId)).toEqual(new Set())
        expect(reports).toEqual([])
        expect(state.wait?.id).toBe(waitId)
      }

      await role.send(matching.event)
      await role.handled()
      expect(await hasConfirmedCodexHookTake(home, threadId, inbox, inboxEntry)).toBe(true)
      expect(await recordedTakes(home, threadId)).toEqual(new Set([dispatchMessageId]))
      expect(reports).toEqual([
        {
          claimToken: registration.claimToken,
          secret: registration.secret,
          sessionId: threadId,
          waitId,
        },
      ])
      expect(state.owedObservedWait).toBe(false)
      expect(state.wait).toBeUndefined()
      await role.close()
    } finally {
      await role.kill()
    }
  } finally {
    await daemon.stop(true)
  }
})

async function checkNativePhaseWait(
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
    | "refused replacement",
): Promise<void> {
  const competingReplacement =
    control === "uncommitted replacement" || control === "committed replacement"
  const crashedHookConfirmation = control === "crashed hook confirmation"
  useRowGuard(competingReplacement || crashedHookConfirmation ? 10_000 : 7_000)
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
  const beforeOwed =
    control === "update" || control === "ordinary" || interruptedDeclaration ||
    interruptedRelay || consumedRelay || refusedReplacement || relayUpdateMark
  const interruptedHook = control === "interrupted hook"
  const crashedHook = control === "crashed hook"
  const hook = control === "hook" || interruptedHook || crashedHook || crashedHookConfirmation
  const declare = beforeOwed || hook
  const waitId = beforeOwed ? "issued-wait-before-owed" : "wait-for-ci"
  const replacementWaitId = "replacement-wait-after-restart"
  const replacementWaitingOn = "the competing CI check"
  const otherWaitId = interruptedDeclaration ? "wait-before-interrupted-declaration" : replacementWaitId
  const issuedAt = Date.now()
  const key = `envoy.role.forward.legion-update-ask:${registration.claimToken}:42:${issuedAt * 1_000}`
  const topic = roleTopic(registration.claimToken)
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
  const declarationRecorded = Promise.withResolvers<{ id: string; waitingOn: string; wakeAt: string }>()
  const releaseDeclaration = Promise.withResolvers<void>()
  const replacementRequested = Promise.withResolvers<{
    id: string
    waitingOn: string
    wakeAt: string
  }>()
  const releaseReplacement = Promise.withResolvers<void>()
  const releaseFirstRelayReport = Promise.withResolvers<void>()
  const waitRefusal = { code: "WAIT_NOT_OPEN_PHASE", error: "The fixture refused the replacement wait" }
  const refusedWaits: z.output<typeof LegionWaitRequest>[] = []
  let declaredParentWait: { id: string; waitingOn: string; wakeAt: string } | undefined = legacyRelay && !zeroFence
    ? { id: waitId, waitingOn: "pre-existing CI", wakeAt: new Date(issuedAt + 60_000).toISOString() }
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
          const isReplacement = competingReplacement && requestBody.waitingOn === replacementWaitingOn
          const id =
            requestBody.waitingOn === "CI" ? waitId : isReplacement ? replacementWaitId : otherWaitId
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
          if (waiting.get(report.sessionId) !== report.waitId) return Response.json({ ended: false })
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
      await writeFile(confirmationPreload, `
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
`)
    }
    let role = await launch(threadId, undefined, confirmationPreload)
    try {
      if (zeroFence) {
        const response = await fetch(new URL("/legion/v1/claims/wait", daemon.url), {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({
            claimToken: active.claimToken, sessionId: threadId, secret: active.secret,
            waitingOn: "CI", wakeAt: new Date(issuedAt + 60_000).toISOString(),
          }),
        })
        expect(response.status).toBe(200)
        expect(await response.json()).toMatchObject({ wait: { id: waitId } })
      }
      const methods: string[] = []
      const queued: { readonly text: string; readonly clientId: string }[] = []
      const nativeQueue = new Set<string>()
      const native = Bun.serve({
        unix: role.queueSocket,
        fetch(request, server) {
          return server.upgrade(request) ? undefined : new Response(null, { status: 400 })
        },
        websocket: {
          message(socket, bytes) {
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
              socket.send(JSON.stringify({ id, result: { userAgent: "codex-fixture" } }))
            } else if (method === "thread/queue/add" && methods.at(-2) === "initialized") {
              const input = params?.input?.[0]
              const clientId = params?.clientUserMessageId
              if (
                id === undefined ||
                params?.threadId !== threadId ||
                input?.type !== "text" ||
                !clientId
              ) {
                throw new Error("the fixture received an invalid native queue request")
              }
              queued.push({ text: input.text, clientId })
              nativeQueue.add(clientId)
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
      const nats = new FakeNats()
      const takes = codexTakes(home, () => undefined)
      const stopping = new AbortController()
      const inbox = codexInboxDirectory(home, threadId)
      await mkdir(inbox, { recursive: true })
      const nativeWithoutKey: string[] = []
      const hookConfirmations: { entry: string; confirmed: boolean }[] = []
      const delivery = createCodexDelivery({
        inboxDirectory: (sessionId) => codexInboxDirectory(home, sessionId),
        sessionId: () => threadId,
        async managedHookTaken(sessionId, directory, entry) {
          const confirmed = await hasConfirmedCodexHookTake(home, sessionId, directory, entry)
          hookConfirmations.push({ entry, confirmed })
          return confirmed
        },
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
          await takes.queue(
            {
              executable: "/unused-codex-cli",
              codexHome: home,
              env: { LEGION_CODEX_QUEUE_REMOTE: `unix://${role.queueSocket}` },
            },
            threadId,
            item,
            null,
            { deliveryKey, signal: stopping.signal },
          )
        },
      })
      const notifier = codexCardNotifier(delivery.deliver)
      const dispatchClient = new DispatchClient(daemon.url.origin, bearerCredential(dispatchToken))
      const dispatch = async () => dispatchClient
      try {
        const session = await settled(
          "the Codex relay session to register",
          startChannelSession(
            sessionOptions(new SessionIdentity(threadId, home), home, {
              connection: nats,
              dispatch,
              notifier,
              pluginName: "@sjawhar/codex-envoy",
              router: (state, reply, taken) =>
                createCodexUserTurnRouter({
                  ask: async () => {
                    throw new Error("the fixture received a side question")
                  },
                  deliver: delivery.deliver,
                  dispatch,
                  reply,
                  sessionId: () => threadId,
                  state,
                  taken,
                  warn: () => undefined,
                }),
            }),
          ),
        )
        try {
          if (beforeOwed) {
            const reminder = await until(
              "the initial reminder to reach the native queue",
              async () => {
                const queuedReminder = Bun.file(role.queuedReminder)
                return (await queuedReminder.exists()) && queuedReminder.text()
              },
            )
            expect(reminder).toContain("the implementation still owed")
            await role.send(
              { event: "turn-started" },
              { event: "turn-input", text: reminder.slice("--message=".length) },
            )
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
                }
                const first = (await readCodexPhaseNews(source, false)).wait
                if (first === null) throw new Error("the first wait was not recorded")
                expect(first).toMatchObject({ id: waitId, waitingOn: "CI" })
                expect(waiting.get(threadId)).toBe(waitId)

                const wakeAt = new Date(Date.parse(first.wakeAt) + 60_000).toISOString()
                await expect(role.declareWait(replacementWaitingOn, undefined, wakeAt)).rejects.toThrow(
                  waitRefusal.error,
                )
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
            else await until("the native role to learn its standing wait", () => owedBy.has(threadId))
          }
          const deliver = async (seq: number, deliveryKey: string, words: string) => {
            const reply = `_INBOX.notice${seq}`
            nats.emitRelay(threadId, {
              subject: legacyAgentSubject(threadId),
              seq,
              reply,
              raw: JSON.stringify({
                event_id: `fixture-notice${seq}`,
                source_event_id: `fixture-source${seq}`,
                source: "agent",
                topic,
                dedupe_key: deliveryKey,
                issued_at: issuedAt,
                payload_summary: words,
                payload: JSON.stringify(words),
                trace_id: `fixture-trace${seq}`,
              }),
            })
            const receipt = await settled(`the relay to settle notice ${seq}`, nats.settled(reply))
            expect(receipt).toBe("done")
            expect(queued).toHaveLength(seq)
            const queuedInput = queued.at(-1)
            if (queuedInput === undefined) throw new Error("the fixture's native queue is empty")
            return queuedInput
          }
          const markRelayConsumed = async (clientId: string, updateMark?: string) => {
            expect(nativeQueue.delete(clientId)).toBe(true)
            const path = join(codexPhaseNewsDirectory(home, threadId), `${clientId}.consumed.json`)
            const marker = {
              threadId, clientId, ...(updateMark === undefined ? {} : { updateMark }),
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
          const expectHookAcknowledged = async (entry: string, reply: string) => {
            expect(await takenBy(inbox, entry)).toBe("hook")
            expect(await hasConfirmedCodexHookTake(home, threadId, inbox, entry)).toBe(true)
            expect(await recordedTakes(home, threadId)).toEqual(new Set([dispatchMessageId]))
            const receipt = await settled("the accepted Dispatch handoff to settle", nats.settled(reply))
            expect(receipt).toBe("done")
          }
          const withHookStdoutHeld = async (
            output: "pipe" | number,
            check: () => Promise<void>,
            killSignal?: AbortSignal,
          ) => {
            const preload = join(home, "hold-hook-stdout.ts")
            await writeFile(preload, `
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
`)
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
                      expect(phase.hooks).toEqual([
                        expect.objectContaining(reservation),
                      ])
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
            expect(completed.hooks).toEqual([
              expect.objectContaining(reservation),
            ])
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
            await role.send(hookContextEvent(output.hookSpecificOutput.additionalContext))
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
                },
                false,
              )
              expect(journal.wait).toBeNull()
              if (zeroFence) {
                expect(await Bun.file(join(codexPhaseNewsDirectory(home, threadId), "wait-declaration-sequence")).exists()).toBe(false)
              }
            }
            const deliveryKey = control === "update" ? key : ordinaryKey
            const words = control === "update" ? text : `${text}\nA copied delivery key: ${key}`
            const input = await deliver(1, deliveryKey, words)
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
                if (mark === undefined) throw new Error("the fixture did not write an update marker")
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
              const deleted = await deliver(2, deletedKey, "This queued message is deleted before use.")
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
              expect(nativeQueue.delete(deleted.clientId)).toBe(true)
              expect(nativeQueue.size).toBe(0)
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
              await until("the resumed sidecar to recover the consumed relay before ingress", () =>
                reports.length > 0,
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
              expect(await codexRelayDeliveryWasHandled(home, threadId, deleted.clientId)).toBe(false)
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
                  expect(await readCodexRelayDelivery(home, threadId, input.clientId)).toMatchObject({
                    consumed: true, declarationSequence: 0,
                  })
                }
                await role.send({ event: "turn-input", ...input })
                await until("the daemon to receive the original relay report", () =>
                  reports.length > 0,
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
              await until("the relaunched sidecar to report the original relay wait", () =>
                reports.length >= 2,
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
                expect(await codexRelayDeliveryWasHandled(home, threadId, unbound.clientId)).toBe(true)
              }
              await role.close()
              return
            }
            if (refusedReplacement) await role.send({ event: "turn-input", ...input })
            else await role.send(...nextTurn, { event: "turn-input", ...input })
            await role.handled()
            expect(reports[0]).toEqual(report)
            if (interruptedDeclaration || refusedReplacement) {
              expect(owedBeforeFirstParentReport).toBe(interruptedDeclaration)
              if (refusedReplacement) expect(owedBy.get(threadId) ?? 0).toBe(owedReadsBeforeDeclaration)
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
            await until("the resumed parent to complete the original wait news", () =>
              !waiting.has(threadId),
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

            const recoverUnconfirmedHook = async () => {
              active = { ...registration, generation: 4, secret: fixtureSecret("resumed") }
              const preload = join(home, "check-hook-recovery-at-ready.ts")
              const waitingPath = join(inbox, "waiting", entry)
              const takenPath = join(inbox, "taken", entry)
              await writeFile(preload, `
import { existsSync } from "node:fs"
const write = process.stdout.write.bind(process.stdout)
process.stdout.write = (chunk, ...args) => {
  if (chunk === "ready\\n" && (!existsSync(${JSON.stringify(waitingPath)}) || existsSync(${JSON.stringify(takenPath)}))) {
    throw new Error("The interrupted hook handoff was not restored before lifecycle readiness")
  }
  return write(chunk, ...args)
}
`)
              role = await launch(threadId, undefined, preload)
              await role.handled()
              expect(await Bun.file(waitingPath).json()).toMatchObject({
                dispatchMessageId,
                content: dispatchAcceptedBody,
                take: { sessionId: threadId, messageId: dispatchMessageId },
              })
              expect(await takenBy(inbox, entry)).toBeUndefined()
              expect(await hasConfirmedCodexHookTake(home, threadId, inbox, entry)).toBe(false)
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
              await recoverUnconfirmedHook()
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
                  await recordTakenMessage(home, { sessionId: threadId, messageId: dispatchMessageId })
                  try {
                    expect(await recordedTakes(home, threadId)).toEqual(new Set([dispatchMessageId]))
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
              if (version === undefined) throw new Error("the fixture did not write an update marker")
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
                await role.send(hookContextEvent(additionalContext))
                await until("the lifecycle to reach the private hook confirmation write", () =>
                  Bun.file(confirmationStarted).exists(),
                )
                expect(await takenBy(inbox, entry)).toBe("hook")
                expect(await hasConfirmedCodexHookTake(home, threadId, inbox, entry)).toBe(false)
                await expectHookUnacknowledged(reply)
                expect(reports).toEqual([updateReport])
              } finally {
                expect(await role.kill("SIGKILL")).toBe("SIGKILL")
              }
              expect(await hasConfirmedCodexHookTake(home, threadId, inbox, entry)).toBe(false)
              await recoverUnconfirmedHook()
              return
            }

            let laterUpdateMark: string | undefined
            if (originalUpdateMark !== undefined) {
              laterUpdateMark = await createUpdateMark()
              expect(laterUpdateMark).not.toBe(originalUpdateMark)
            }
            refuseNews = interruptedHook
            await role.send(hookContextEvent(additionalContext))
            if (interruptedHook) {
              await until("the daemon to receive the original hook report before refusing it", () =>
                reports.length >= 2,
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
              await until("the resumed parent to retry the original hook report", () =>
                reports.length >= 3,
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
        await native.stop(true)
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

for (const control of waitNewsControls) {
  test(`the managed native queue preserves the pod update exemption with ${control}`, () =>
    checkNativePhaseWait(control),
  )
}

test("Codex joint phase ordering reports an authenticated native update before the next owed read", () =>
  checkNativePhaseWait("update"),
)

test("Codex joint phase ordering retries pre-read ordinary native news on the resumed thread", () =>
  checkNativePhaseWait("ordinary"),
)

test("Codex joint phase ordering reports an accepted Dispatch message taken through PostToolUse as ordinary wait news", () =>
  checkNativePhaseWait("hook"),
)

test("Codex interrupted PostToolUse preserves the original wait through retry", () =>
  checkNativePhaseWait("interrupted hook"),
)

test("Codex reconciles a wait committed before the declaring role process was killed", () =>
  checkNativePhaseWait("interrupted declaration"),
)

test("Codex recovers the original relay wait after a phase-state write failure and restart", () =>
  checkNativePhaseWait("interrupted relay"),
)

test("Codex reports the reserved hook news for the original wait when the pending replacement never commits", () =>
  checkNativePhaseWait("uncommitted replacement"),
)

test("Codex preserves a committed replacement when earlier reserved hook news cannot resolve its wait", () =>
  checkNativePhaseWait("committed replacement"),
)

test("Codex restores an unacknowledged hook handoff before the resumed lifecycle is ready", () =>
  checkNativePhaseWait("crashed hook"),
)

test("Codex keeps the first confirmed wait active after a structured refusal of its replacement", () =>
  checkNativePhaseWait("refused replacement"),
)

test("Codex restores hook delivery after a crash before private host confirmation", () =>
  checkNativePhaseWait("crashed hook confirmation"),
)

test("Codex recovers consumed native relay news across restart without reporting a deleted queue item", () =>
  checkNativePhaseWait("consumed relay"),
)

test("Codex retains the live relay target of a legacy wait learned through owed across restart", () =>
  checkNativePhaseWait("legacy relay"),
)

test("Codex keeps the live wait when Go sends a zero declaration sequence", () =>
  checkNativePhaseWait("relay with zero declaration sequence"),
)

test("Codex ignores the consumed relay update marker even when a probe handles it before duplicate ingress", () =>
  checkNativePhaseWait("relay update mark"),
)

test("Codex honors a newer update marker when a probe handles the consumed relay before duplicate ingress", () =>
  checkNativePhaseWait("newer relay update mark"),
)
