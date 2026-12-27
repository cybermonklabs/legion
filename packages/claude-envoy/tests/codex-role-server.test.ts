import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { chmod, mkdir, readFile, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import {
  SUBJECT_TOKEN_TYPE_KUBERNETES,
  SUBJECT_TOKEN_TYPE_PANE,
  TOKEN_PATH,
} from "@legion/cipher-client/wire"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LegionWaitNewsRequest, LegionWaitRequest } from "@legion/contracts/legion-api"
import { createEnvoyClient, type SetRoleInput } from "@legion/envoy-client/transport"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { settled, until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import type { z } from "zod"
import hookContextWire from "../../contracts/fixtures/codex-phase/hook-context.json"
import observedConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption-zero.json"
import relayConsumptionWire from "../../contracts/fixtures/codex-phase/relay-consumption.json"
import pkg from "../package.json" with { type: "json" }
import { readRecoverableCodexRelayDeliveries } from "../src/codex/codex-cli"
import { codexInboxDirectory, putInbox, takeInbox } from "../src/codex/codex-inbox"
import {
  codexHookContextDigest,
  codexPhaseNewsDirectory,
  completeCodexHookOutput,
  hasConfirmedCodexHookTake,
  prepareCodexHookNews,
  writeCodexObservedWait,
} from "../src/legion/codex-phase-news"
import { attachCodexEnvoyRole } from "../src/legion/codex-role-binding"
import {
  bootToken,
  childId,
  codexRoleFixture,
  dispatchMessageId,
  entry,
  registration,
  startPhaseFixture,
  threadId,
  waitNewsControls,
} from "./codex-role-fixture"
import { recordedTakes } from "./recorded-takes"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const { scratch, socketScratch, checkNativePhaseWait } = codexRoleFixture()
const head = "a".repeat(40)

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
  const legion = join(root, "legion")
  await writeFile(
    legion,
    `#!/bin/sh
[ "$#" = 9 ] && [ "$1" = codex-workspace-jj ] && [ "$2" = "$LEGION_WORKSPACE" ] && [ "$3" = -- ] || exit 2
[ "$4" = log ] && [ "$5" = -r ] && [ "$7" = --no-graph ] && [ "$8" = -T ] && [ "$9" = commit_id ] || exit 2
[ -z "\${LEGION_BOOT_TOKEN_FILE-}" ] && [ -z "\${LEGION_CODEX_CLAIM_FILE-}" ] || exit 2
case "$6" in
  '@-'|*'remote_bookmarks('*' & ${head}::') printf '%s\\n' '${head}' ;;
  *) exit 2 ;;
esac
`,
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
    PATH: process.env["PATH"] ?? "",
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
    LEGION_CODEX_LEGION_BINARY: legion,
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

test.each(["pod", "pane"] as const)(
  "Codex submits a bound task report only as the native parent (%s)",
  async (kind) => {
    const root = scratch()
    const launch = 3
    const marker = join(root, `thread-${launch}.json`)
    const tokenFile = join(root, "boot-token")
    const projectedFile = join(root, "projected-token")
    const paneReceipt = join(root, "pane-receipt.json")
    const configFile = join(root, "envoy.json")
    const legion = join(root, "legion")
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
    const subject = kind === "pod" ? fixtureSecret("proj") : "fixture-pane-registrar"
    const subjectType = kind === "pod" ? SUBJECT_TOKEN_TYPE_KUBERNETES : SUBJECT_TOKEN_TYPE_PANE
    const brokerToken = fixtureSecret("dsp")
    await writeFile(join(root, ROLE_KEY_FILE), privateKey.export({ type: "pkcs8", format: "pem" }), {
      mode: 0o600,
    })
    await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
    await writeFile(
      marker,
      JSON.stringify({ threadId, transcriptPath: join(root, "sessions", `${threadId}.jsonl`) }),
      { mode: 0o600 },
    )
    await writeFile(legion, `#!/bin/sh\nprintf '%s\\n' '${head}'\n`, { mode: 0o700 })
    if (kind === "pod") {
      await writeFile(projectedFile, `${subject}\n`, { mode: 0o600 })
    } else {
      await writeFile(
        paneReceipt,
        JSON.stringify({ session: threadId, generation: launch, registrar: subject }),
        { mode: 0o600 },
      )
    }

    const run = "00000000-0000-4000-8000-000000000101"
    const binding = "00000000-0000-4000-8000-000000000102"
    const afterReceipt = "00000000-0000-4000-8000-000000000103"
    const body = JSON.stringify({ head, note: "The change is ready for testing." })
    const receipt = {
      id: "00000000-0000-4000-8000-000000000104",
      issue: "LEGION-208",
      run,
      launch,
      session: threadId,
      summary: "Implemented and pushed the change",
      commit: head,
      body,
      status: "accepted",
    }
    const reportPath = `/api/v2/issues/LEGION-208/runs/${run}/report`
    const calls: string[] = []
    let submitted: unknown
    const server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      async fetch(request) {
        const call = `${request.method} ${new URL(request.url).pathname}`
        calls.push(call)
        switch (call) {
          case "POST /legion/v1/claims/register":
            return Response.json(registration)
          case "POST /legion/v1/claims/ready":
            return new Response(null, { status: 204 })
          case `POST ${TOKEN_PATH}`: {
            const trade = new URLSearchParams(await request.text())
            if (
              trade.get("session") !== threadId ||
              trade.get("subject_token") !== subject ||
              trade.get("subject_token_type") !== subjectType ||
              trade.has("actor_token")
            ) {
              return Response.json({ error: "invalid_grant" }, { status: 400 })
            }
            return Response.json({
              access_token: brokerToken,
              issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
              token_type: "DPoP",
              expires_in: 600,
              credential_id: "fixture-broker-credential",
            })
          }
          case `PUT ${reportPath}`:
            if (
              request.headers.get("Authorization") !== `DPoP ${brokerToken}` ||
              !request.headers.has("DPoP")
            ) {
              return new Response(null, { status: 403 })
            }
            submitted = await request.json()
            return Response.json(receipt)
          default:
            return new Response(null, { status: 404 })
        }
      },
    })
    const env = {
      ...NO_TRANSPILER_CACHE,
      HOME: root,
      CODEX_HOME: root,
      LEGION_CODEX_THREAD_FILE: marker,
      LEGION_CODEX_CLAIM_FILE: join(root, "claim.json"),
      LEGION_BOOT_TOKEN_FILE: tokenFile,
      LEGION_DAEMON_URL: server.url.origin,
      LEGION_GENERATION: String(launch),
      LEGION_ISSUE: registration.issue,
      LEGION_ROLE: registration.role,
      LEGION_WORKSPACE: root,
      LEGION_CODEX_LEGION_BINARY: legion,
      DISPATCH_STATE_DIR: join(root, "dispatch-state"),
      DISPATCH_TOKEN_BROKER: "1",
      DISPATCH_TOKEN: fixtureSecret("unused"),
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_KEY_DIR: root,
      AGENT_SECRETS_SESSION: childId,
      ...(kind === "pod"
        ? {
            DISPATCH_URL: server.url.origin,
            AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
            AGENT_SECRETS_MACHINE_TOKEN_FILE: projectedFile,
          }
        : {
            ENVOY_CONFIG_FILE: configFile,
            AGENT_SECRETS_MACHINE_IDENTITY: "pane",
            LEGION_CODEX_PANE_RECEIPT: paneReceipt,
          }),
    }
    const client = new Client({ name: "codex-app-server-fixture", version: "0" })
    const commandArgs = ["--no-env-file", "--config=/dev/null", entry]
    try {
      if (kind === "pane") {
        await writeFile(configFile, JSON.stringify({ dispatch: { serverUrl: server.url.origin } }))
      }
      const register = Bun.spawn([process.execPath, ...commandArgs, "register"], {
        cwd: root,
        env,
        stderr: "pipe",
      })
      const [code, stderr] = await Promise.all([
        register.exited,
        new Response(register.stderr).text(),
      ])
      expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
      expect(calls).toEqual(["POST /legion/v1/claims/register", "POST /legion/v1/claims/ready"])
      calls.length = 0
      await client.connect(
        new StdioClientTransport({ command: process.execPath, args: commandArgs, cwd: root, env }),
      )
      const args = {
        op: "handoff_complete",
        summary: receipt.summary,
        report: body,
        task_report: {
          run,
          launch,
          binding_id: binding,
          after_receipt: afterReceipt,
          phase: "implementing",
        },
      }
      await expect(
        client.callTool({
          name: "legion",
          arguments: { ...args, threadId },
          _meta: { threadId: childId },
        }),
      ).rejects.toThrow("native parent thread")
      expect(calls).toEqual([])
      const answer = await client.callTool({
        name: "legion",
        arguments: args,
        _meta: { threadId },
      })
      const content = answer.content
      expect(content).toEqual([{ type: "text", text: expect.any(String) }])
      const reply = Array.isArray(content) ? content[0] : undefined
      if (typeof reply?.text !== "string") throw new Error("Expected a task report receipt")
      expect(JSON.parse(reply.text)).toEqual(receipt)
      expect(calls).toEqual([`POST ${TOKEN_PATH}`, `PUT ${reportPath}`])
      expect(submitted).toEqual({
        launch,
        binding_id: binding,
        after_receipt: afterReceipt,
        summary: receipt.summary,
        commit: head,
        body,
      })
    } finally {
      await client.close()
      await server.stop(true)
    }
  },
)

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
  const sharedObservation = await readFile(new URL("../../contracts/fixtures/codex-phase/observed-wait-7", import.meta.url))
  const source = { home, sessionID: threadId, claimToken: registration.claimToken, generation: 7 }
  const previous = { ...source, generation: 6 }
  writeCodexObservedWait(previous, "previous-generation-wait")
  writeCodexObservedWait(source, observedWaitId)
  const publishedObservation = join(directory, "observed-wait-7")
  expect(await readFile(publishedObservation)).toEqual(sharedObservation)
  expect((await stat(publishedObservation)).mode & 0o777).toBe(0o600)
  writeCodexObservedWait(source, undefined)
  expect(await readFile(publishedObservation, "utf8")).toBe("")
  expect(await readFile(join(directory, "observed-wait-6"), "utf8")).toBe("previous-generation-wait")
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

for (const control of waitNewsControls) {
  test(`the managed native queue preserves the pod update exemption with ${control}`, () =>
    checkNativePhaseWait(control),
  )
}
