import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { chmod, mkdir, readFile, stat, writeFile } from "node:fs/promises"
import { delimiter, join, resolve } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { SUBJECT_TOKEN_TYPE_KUBERNETES, TOKEN_PATH } from "@legion/cipher-client/wire"
import { legacyAgentSubject, roleTopic } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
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
import pkg from "../package.json" with { type: "json" }
import { codexCardNotifier } from "../src/codex/codex-server"
import { codexTakes } from "../src/codex/codex-takes"
import { startChannelSession } from "../src/envoy-channel-server"
import { attachCodexEnvoyRole } from "../src/legion/codex-role-binding"
import { SessionIdentity } from "../src/session-identity"
import { FakeNats, sessionOptions } from "./channel-session-harness"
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

test("the native lifecycle reports a failed queued task with its carried delivery", async () => {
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
          if (outcomes.length === 1) {
            return Response.json(
              { code: "UNAVAILABLE", error: "fixture refused the report" },
              { status: 500 },
            )
          }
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
      const capability = {
        claimToken: registration.claimToken,
        secret: registration.secret,
        sessionId: threadId,
        generation: 3,
      }
      await until(
        "the lifecycle to report the next outcomes after the rejected request",
        () => outcomes.length >= 2 || lifecycle.exitCode !== null,
      )
      expect(outcomes).toEqual([
        {
          ...capability,
          sequence: 2,
          outcome: "refused",
          message: "Codex reported a provider error (HTTP 429)",
          httpStatus: 429,
          unprompted: true,
          carried: "outbox:42",
        },
        { ...capability, sequence: 6, outcome: "clean", unprompted: true },
      ])
      await lifecycle.stdin.end()
      expect(await lifecycle.exited).toBe(0)
      expect(await new Response(lifecycle.stdout).text()).toBe(
        `ready\n${"handled\n".repeat(4 + events.length)}`,
      )
      const stderr = await new Response(lifecycle.stderr).text()
      expect(stderr).toContain("the Codex turn outcome did not reach the daemon")
      expect(stderr).toContain("the Codex bridge sent an invalid turn outcome")
    } finally {
      if (lifecycle.exitCode === null) lifecycle.kill()
      await lifecycle.exited
    }
  } finally {
    await daemon.stop(true)
  }
})

async function startPhaseFixture(options: {
  readonly home: string
  readonly daemon: string
  readonly generation: number
  readonly thread?: string
  readonly env?: Readonly<Record<string, string>>
}) {
  const { home, generation } = options
  const thread = options.thread ?? threadId
  const marker = join(home, `thread-${generation}.json`)
  const launch = join(home, `launch-${generation}`)
  const token = join(launch, "boot")
  const codex = join(launch, "codex")
  const queueSocket = join(launch, "queue.sock")
  await mkdir(launch, { mode: 0o700 })
  await writeFile(token, `${bootToken}\n`, { mode: 0o600 })
  await writeFile(
    marker,
    JSON.stringify({ threadId: thread, transcriptPath: join(home, "sessions", `${thread}.jsonl`) }),
    { mode: 0o600 },
  )
  await writeFile(codex, "#!/bin/sh\nexit 0\n", { mode: 0o700 })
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
  const role = Bun.spawn([process.execPath, entry, "lifecycle", codex], {
    ...child,
    stdin: "pipe",
  })
  const errors = new Response(role.stderr).text()
  return {
    queueSocket,
    async send(...events: readonly object[]) {
      role.stdin.write(events.map((event) => `${JSON.stringify(event)}\n`).join(""))
      await role.stdin.flush()
    },
    async close() {
      await role.stdin.end()
      const [code, stderr] = await Promise.all([role.exited, errors])
      expect(code).toBe(0)
      return stderr
    },
    async kill() {
      if (role.exitCode === null) role.kill()
      await role.exited
    },
  }
}

test("Codex phase notices use the configured listener and the parent thread's broker credential", async () => {
  useRowGuard(7_000)
  const home = scratch()
  const configFile = join(home, "envoy.json")
  const tokenFile = join(home, "projected-token")
  const projectedToken = fixtureSecret("proj")
  const listenerToken = fixtureSecret("envoy")
  const trades: URLSearchParams[] = []
  const published: { authorization: string | null; body: Record<string, unknown> }[] = []
  let taskReads = 0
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
    fetch(request) {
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
      await role.kill()
    }
  } finally {
    await Promise.all([daemon.stop(true), listener.stop(true), broker.stop(true)])
  }
})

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

async function checkNativePhaseWait(control: (typeof waitNewsControls)[number]): Promise<void> {
  useRowGuard(7_000)
  const home = socketScratch()
  const reports: Record<string, unknown>[] = []
  const waitId = "wait-for-ci"
  const issuedAt = Date.now()
  const key = `envoy.role.forward.legion-update-ask:${registration.claimToken}:42:${issuedAt * 1_000}`
  const topic = roleTopic(registration.claimToken)
  const text = "The issue pod needs an update. Push your work and call ready_for_update."
  const owedBy = new Set<string>()
  const waiting = new Set([threadId, childId])
  let active = registration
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
          const { sessionId } = PhaseRequest.parse(await request.json())
          owedBy.add(sessionId)
          return Response.json({
            owes: true,
            work: "the implementation",
            ...(waiting.has(sessionId) ? { wait: { id: waitId, waitingOn: "CI" } } : {}),
          })
        }
        case "/legion/v1/claims/wait-news": {
          const report = PhaseRequest.extend({
            waitId: z.string(),
            deliveryKey: z.string().optional(),
          }).parse(await request.json())
          reports.push(report)
          if (report.deliveryKey === key) return Response.json({ ended: false, updateAsk: true })
          waiting.delete(report.sessionId)
          return Response.json({ ended: true })
        }
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const launch = (thread: string) =>
    startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: active.generation,
      thread,
    })
  try {
    await mkdir(join(home, ".legion-phase-news"), { mode: 0o700 })
    let role = await launch(threadId)
    try {
      const methods: string[] = []
      const queued: { readonly text: string; readonly clientId: string }[] = []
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
      const notifier = codexCardNotifier(
        async () => {
          throw new Error("the fixture's managed card used the standalone queue")
        },
        (item, deliveryKey) =>
          takes.queue(
            {
              executable: "/unused-codex-cli",
              codexHome: home,
              env: { LEGION_CODEX_QUEUE_REMOTE: `unix://${role.queueSocket}` },
            },
            threadId,
            item,
            null,
            { deliveryKey, signal: stopping.signal },
          ),
      )
      try {
        const session = await settled(
          "the Codex relay session to register",
          startChannelSession(
            sessionOptions(new SessionIdentity(threadId, home), home, { connection: nats, notifier }),
          ),
        )
        try {
          await role.send(
            { event: "turn-started", text: "Implement the change." },
            { event: "turn-ended", lastAssistantText: "Waiting for CI." },
          )
          await until("the native role to learn its standing wait", () => owedBy.has(threadId))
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
          const ordinaryKey = "envoy.role.forward.publish.fixture-ordinary-notice"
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
          await session.shutdown()
        }
      } finally {
        await native.stop(true)
      }
    } finally {
      await role.kill()
    }
  } finally {
    await daemon.stop(true)
  }
}

for (const control of waitNewsControls) {
  test(`the managed native queue preserves the pod update exemption with ${control}`, () =>
    checkNativePhaseWait(control),
  )
}
