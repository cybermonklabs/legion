import { Database } from "bun:sqlite"
import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { existsSync } from "node:fs"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { LegionWaitRequest } from "@legion/contracts/legion-api"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { readCodexPhaseNews } from "../src/legion/codex-phase-news"
import {
  databaseIn,
  endsBeforeMoreTries,
  type HeldLock,
  lockFromAnotherProgram,
  markThread,
  recordRefusals,
  sourceIn,
} from "./codex-lifecycle-fixture"
import { bootToken, codexRoleFixture, entry, registration, threadId } from "./codex-role-fixture"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const { scratch } = codexRoleFixture()

async function claimedThread(home: string, daemon: string) {
  const threadFile = await markThread(home)
  const launch = join(home, "launch")
  const tokenFile = join(launch, "boot")
  const claimFile = join(launch, "claim.json")
  const claim = {
    marker: JSON.parse(await readFile(threadFile, "utf8")),
    bootTokenHash: createHash("sha256").update(bootToken).digest("hex"),
    registration,
  }
  await mkdir(launch, { mode: 0o700 })
  await writeFile(tokenFile, bootToken, { mode: 0o600 })
  await writeFile(claimFile, JSON.stringify(claim), { mode: 0o600 })
  return {
    ...NO_TRANSPILER_CACHE,
    HOME: home,
    CODEX_HOME: home,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_CODEX_CLAIM_FILE: claimFile,
    LEGION_CODEX_THREAD_FILE: threadFile,
    LEGION_DAEMON_URL: daemon,
    LEGION_GENERATION: String(registration.generation),
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
  }
}

async function startLegionTool(
  home: string,
  env: Readonly<Record<string, string>>,
  preload: string,
) {
  const tool = Bun.spawn([process.execPath, "--preload", preload, entry], {
    cwd: home,
    env,
    stdin: "pipe",
    stdout: "pipe",
    stderr: "inherit",
  })
  const said = collected(tool.stdout)
  let requests = 0
  const send = async (message: object): Promise<void> => {
    tool.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`)
    await tool.stdin.flush()
  }
  const request = async (method: string, params: object): Promise<number> => {
    requests += 1
    await send({ id: requests, method, params })
    return requests
  }
  const answer = (id: number) =>
    until("the Legion tool to answer", () => {
      const text = said.text()
      const lines = text.slice(0, text.lastIndexOf("\n") + 1).split("\n")
      return lines
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as { readonly id?: number; readonly result?: unknown })
        .find((message) => message.id === id)
    })
  await answer(
    await request("initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "codex-app-server-fixture", version: "0" },
    }),
  )
  await send({ method: "notifications/initialized" })
  const callTool = (args: object): Promise<number> =>
    request("tools/call", { name: "legion", arguments: args, _meta: { threadId } })
  const sendCancel = (requestId: number): Promise<void> =>
    send({ method: "notifications/cancelled", params: { requestId } })
  const readsOn = async (): Promise<void> => {
    await answer(await request("tools/list", {}))
  }
  return {
    answer,
    callTool,
    declareWait: (waitingOn: string, wakeAt = new Date(Date.now() + 60_000).toISOString()) =>
      callTool({ op: "declare_wait", waiting_on: waitingOn, wake_at: wakeAt }),
    sendCancel,
    readsOn,
    async cancel(requestId: number) {
      await sendCancel(requestId)
      await readsOn()
    },
    closeInput: async () => void (await tool.stdin.end()),
    exited: tool.exited,
    async [Symbol.asyncDispose]() {
      tool.kill()
      await tool.exited
    },
  }
}

async function startWaitDaemon(home: string, locksOnceItHas: string) {
  await readCodexPhaseNews(sourceIn(home), false)
  const taken: string[] = []
  const locks: HeldLock[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    routes: {
      "/legion/v1/claims/wait": async (request) => {
        const { waitingOn, wakeAt } = LegionWaitRequest.parse(await request.json())
        taken.push(waitingOn)
        if (waitingOn === locksOnceItHas) locks.push(await lockFromAnotherProgram(home))
        return Response.json({ wait: { id: `the wait for ${waitingOn}`, waitingOn, wakeAt } })
      },
    },
  })
  return {
    env: await claimedThread(home, daemon.url.origin),
    taken,
    async lock() {
      locks.push(await lockFromAnotherProgram(home))
    },
    unlock: async () => locks.pop()?.release(),
    async [Symbol.asyncDispose]() {
      for (const lock of locks) await lock[Symbol.asyncDispose]()
      await daemon.stop(true)
    },
  }
}

test("a cancelled declare_wait reaches no daemon, and a wait that the daemon has is still recorded", async () => {
  const home = scratch()
  const refused = await recordRefusals(home)
  await using daemon = await startWaitDaemon(home, "the build")
  await using tool = await startLegionTool(home, daemon.env, refused.preload)

  await daemon.lock()
  const atTheLock = await tool.declareWait("a check cancelled at the lock")
  await until("the tool to meet the lock", refused.count)
  await tool.cancel(atTheLock)
  const malformed = await tool.declareWait(
    "a call whose turn comes after the cancelled one",
    "soon",
  )
  expect(await tool.answer(malformed)).toMatchObject({
    error: { message: expect.stringContaining("wake_at must be an RFC 3339 time") },
  })
  await daemon.unlock()

  const before = await refused.count()
  const build = await tool.declareWait("the build")
  await until("the daemon to have the wait", () => daemon.taken.length > 0)
  const inTheQueue = await tool.declareWait("a check cancelled in the queue")
  await until(
    "the tool to meet a lock after the daemon's answer",
    async () => (await refused.count()) > before,
  )
  await tool.cancel(build)
  await tool.cancel(inTheQueue)
  await daemon.unlock()

  expect(await tool.answer(await tool.declareWait("the review"))).toMatchObject({
    result: { content: [{ text: expect.stringContaining("the wait for the review") }] },
  })
  expect(daemon.taken).toEqual(["the build", "the review"])
  using journal = new Database(databaseIn(home), { readonly: true })
  expect(
    journal.query("SELECT waiting_on, wait_id, settled FROM phase_input ORDER BY sequence").all(),
  ).toEqual([
    { waiting_on: "the build", wait_id: "the wait for the build", settled: 0 },
    { waiting_on: "a check cancelled in the queue", wait_id: null, settled: 1 },
    { waiting_on: "the review", wait_id: "the wait for the review", settled: 0 },
  ])
})

for (const { when, locksOnceItHas, taken } of [
  { when: "before the daemon has the wait", locksOnceItHas: "", taken: [] },
  { when: "once the daemon has the wait", locksOnceItHas: "CI", taken: ["CI"] },
]) {
  test(`the Legion tool ends with its input at a lock ${when}`, async () => {
    const home = scratch()
    const refused = await recordRefusals(home)
    await using daemon = await startWaitDaemon(home, locksOnceItHas)
    await using tool = await startLegionTool(home, daemon.env, refused.preload)
    if (locksOnceItHas === "") await daemon.lock()
    await tool.declareWait("CI")
    await until("the tool to meet the lock", refused.count)
    await tool.closeInput()
    expect(await endsBeforeMoreTries(tool.exited, refused)).toBe(true)
    await daemon.unlock()
    expect(daemon.taken).toEqual(taken)
  })
}

for (const end of ["a cancel", "a closed input"] as const) {
  test(`${end} that comes while SQLite itself waits for the last lock keeps a declare_wait from the daemon`, async () => {
    const home = scratch()
    const waits = join(home, "sqlite-waits")
    const locked = join(home, "sqlite-has-the-lock")
    const preload = join(home, "wait-in-sqlite.ts")
    await writeFile(
      preload,
      `
import { Database } from "bun:sqlite"
import { existsSync, writeFileSync } from "node:fs"
const { exec } = Database.prototype
let transactions = 0
Database.prototype.exec = function (...args) {
  if (args[0] === "BEGIN IMMEDIATE" && ++transactions === 2) {
    writeFileSync(${JSON.stringify(waits)}, "")
    while (!existsSync(${JSON.stringify(locked)})) Bun.sleepSync(5)
  }
  return exec.apply(this, args)
}
`,
    )
    await using daemon = await startWaitDaemon(home, "")
    await using tool = await startLegionTool(home, daemon.env, preload)
    const declared = await tool.declareWait("CI")
    await until("SQLite to wait for the last lock", () => existsSync(waits))
    if (end === "a cancel") await tool.sendCancel(declared)
    else await tool.closeInput()
    await writeFile(locked, "")
    if (end === "a cancel") {
      await tool.readsOn()
      await tool.closeInput()
    }
    expect(await tool.exited).toBe(0)
    expect(daemon.taken).toEqual([])
    using journal = new Database(databaseIn(home), { readonly: true })
    expect(journal.query("SELECT waiting_on, wait_id, settled FROM phase_input").all()).toEqual([
      { waiting_on: "CI", wait_id: null, settled: 1 },
    ])
  })
}

test("a handoff_complete whose input closes while it reads the working copy still reaches the daemon, and the Legion tool then ends", async () => {
  const home = scratch()
  const reading = join(home, "reading-the-working-copy")
  const closed = join(home, "input-closed")
  const legion = join(home, "legion")
  const workspace = join(home, "workspaces", "acme", "widgets", "legion-208")
  await mkdir(workspace, { recursive: true })
  const head = "a".repeat(40)
  await writeFile(
    legion,
    `#!/bin/sh
: > '${reading}'
until [ -e '${closed}' ]; do sleep 0.02; done
printf '%s\\n' '${head}'
`,
    { mode: 0o700 },
  )
  const preload = join(home, "record-the-close.ts")
  await writeFile(
    preload,
    `
import { writeFileSync } from "node:fs"
process.stdin.once("end", () => setImmediate(() => writeFileSync(${JSON.stringify(closed)}, "")))
`,
  )
  const state = stateAtPhase("implementing", { completionPhase: "implementing" }) as {
    issues: Record<string, unknown>
  }
  const calls: string[] = []
  const answered = (path: string, answer: unknown) => () => {
    calls.push(path)
    return Response.json(answer)
  }
  using daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    routes: {
      "/legion/v1/issues/LEGION-208/record": answered("record", state.issues["LEGION-208"]),
      "/legion/v1/grants": answered("grants", {
        grantId: "grant-for-this-claim",
        expiresAt: "2026-09-23T12:01:00Z",
      }),
      "/legion/v1/handoff/complete": answered("handoff/complete", {}),
    },
  })
  const env = {
    ...(await claimedThread(home, daemon.url.origin)),
    PATH: process.env["PATH"] ?? "",
    LEGION_CODEX_LEGION_BINARY: legion,
    LEGION_WORKSPACE: workspace,
  }
  await using tool = await startLegionTool(home, env, preload)
  await tool.callTool({
    op: "handoff_complete",
    summary: "Implemented and pushed the change",
    report: JSON.stringify({ head, note: "Changes are ready for testing" }),
  })
  await until("the tool to read the working copy", () => existsSync(reading))
  await tool.closeInput()
  expect(await tool.exited).toBe(0)
  expect(calls).toEqual(["record", "grants", "handoff/complete"])
})
