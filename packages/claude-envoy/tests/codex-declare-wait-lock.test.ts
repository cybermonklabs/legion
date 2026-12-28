import { Database } from "bun:sqlite"
import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { LegionWaitRequest } from "@legion/contracts/legion-api"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { readCodexPhaseNews } from "../src/legion/codex-phase-news"
import {
  databaseIn,
  endsBeforeMoreTries,
  type HeldLock,
  lockFromAnotherProgram,
  markThread,
  type Refusals,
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
  refused: Refusals,
) {
  const tool = Bun.spawn([process.execPath, "--preload", refused.preload, entry], {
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
  return {
    answer,
    declareWait: (waitingOn: string, wakeAt = new Date(Date.now() + 60_000).toISOString()) =>
      request("tools/call", {
        name: "legion",
        arguments: { op: "declare_wait", waiting_on: waitingOn, wake_at: wakeAt },
        _meta: { threadId },
      }),
    async cancel(requestId: number) {
      await send({ method: "notifications/cancelled", params: { requestId } })
      await answer(await request("tools/list", {}))
    },
    async closeInput() {
      await tool.stdin.end()
      return tool.exited
    },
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
  await using tool = await startLegionTool(home, daemon.env, refused)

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
    await using tool = await startLegionTool(home, daemon.env, refused)
    if (locksOnceItHas === "") await daemon.lock()
    await tool.declareWait("CI")
    await until("the tool to meet the lock", refused.count)
    expect(await endsBeforeMoreTries(tool.closeInput(), refused)).toBe(true)
    await daemon.unlock()
    expect(daemon.taken).toEqual(taken)
  })
}
