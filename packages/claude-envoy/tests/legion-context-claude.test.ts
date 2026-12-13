import { expect, spyOn, test } from "bun:test"
import { createHash, randomUUID } from "node:crypto"
import { access, cp, mkdir, open, readFile, realpath, rm, writeFile } from "node:fs/promises"
import { constants } from "node:fs"
import { dirname, isAbsolute, join, resolve } from "node:path"
import { startWakeContextConsumer, type WakeContext } from "@legion/pi-shared/wake-context"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, span, until } from "@legion/test-fixtures/wait"
import { sessionContextText, type ModEvent, type ModSessionContext } from "../hooks/mod-protocol"
import { findClaudeTranscript } from "../src/claude-session"
import { paneDaemonClient } from "../src/legion-claim"
import { createPhaseHookEndpoint, paneReminderLog, phaseStallFile } from "../src/legion-phase-hook"
import { startModLink, type ModLink } from "../src/mod-link"
import { modSession, type ModSession } from "../src/mod-session"
import { createSessionContextWriter, readSessionContextJournal } from "../src/session-context"
import { modSocketScratch } from "./mod-socket-scratch"
import { providerTexts } from "./real-answers-harness"

const makeDirectory = temporaryDirectories("claude-wake-context")
const PACKAGE = resolve(import.meta.dir, "..")
const ROOT = resolve(PACKAGE, "../..")

interface NativeContextSession {
  readonly link: ModLink
  readonly child: Bun.Subprocess<"pipe", "pipe", "pipe">
  readonly send: (text: string) => Promise<void>
  readonly save: (context: ModSessionContext) => Promise<void>
  readonly delivery: ModSession
  readonly events: ModEvent[]
  readonly turnCount: () => number
  readonly resultCount: () => number
  readonly waitTurn: (before: number) => Promise<void>
  readonly end: () => Promise<void>
}

function stream(id: string, text = "The independent event is complete."): string {
  const events = [
    { type: "message_start", message: { id, type: "message", role: "assistant", model: "standin-model", content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 5, output_tokens: 1 } } },
    { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } },
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 1 } },
    { type: "message_stop" },
  ]
  return events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join("")
}

async function executableVersion(path: string): Promise<string> {
  const child = Bun.spawn([path, "--version"], { stdout: "pipe", stderr: "pipe" })
  try {
    const [code, stdout, stderr] = await settled("Claude executable version", Promise.all([child.exited, new Response(child.stdout).text(), new Response(child.stderr).text()]))
    if (code !== 0) throw new Error(`${path} --version exited ${code}: ${stderr}`)
    return stdout.trim()
  } finally {
    if (child.exitCode === null) child.kill()
  }
}

async function prerequisites() {
  const named = process.env["LEGION_TEST_CLAUDE"]
  if (named === undefined || named.trim() === "" || !isAbsolute(named)) {
    throw new Error("LEGION_TEST_CLAUDE must name the absolute executable installed by .github/actions/install-claude-code")
  }
  const pin = (await readFile(join(ROOT, ".claude-code-pin"), "utf8")).trim()
  if (!/^\d+\.\d+\.\d+$/.test(pin)) throw new Error(".claude-code-pin is empty or malformed")
  const lock = JSON.parse(await readFile(join(ROOT, "packages/daemon/docker/claude-code/package-lock.json"), "utf8")) as { packages: Record<string, { version?: string; dependencies?: Record<string, string> }> }
  expect(lock.packages[""]?.dependencies?.["@anthropic-ai/claude-code"]).toBe(pin)
  expect(lock.packages["node_modules/@anthropic-ai/claude-code"]?.version).toBe(pin)
  const candidates = [named, resolve(dirname(named), "..", "@anthropic-ai", `claude-code-${process.platform}-${process.arch}`, "claude")]
  let binary: string | undefined
  let version: string | undefined
  const failures: string[] = []
  for (const path of candidates) {
    try {
      await access(path, constants.X_OK)
      const found = await executableVersion(path)
      if (!found.startsWith(`${pin} `) && found !== pin) throw new Error(`expected ${pin}, got ${found}`)
      binary = await realpath(path)
      version = found
      break
    } catch (error) {
      failures.push(`${path}: ${String(error)}`)
    }
  }
  if (binary === undefined) throw new Error(`LEGION_TEST_CLAUDE is unusable: ${failures.join("; ")}`)
  return { binary, version, sha256: createHash("sha256").update(await readFile(binary)).digest("hex"), pin }
}

test("daemon context appends durably without a prompt or unread-row wake", async () => {
  const identity = await prerequisites()
  const directory = makeDirectory()
  const plugin = join(directory, "plugin")
  const supplied = process.env["LEGION_TEST_CLAUDE_PLUGIN_DIR"]
  if (supplied !== undefined) {
    await cp(supplied, plugin, { recursive: true })
  } else {
    const build = Bun.spawn([process.execPath, "scripts/build.ts", "--out", plugin], { cwd: PACKAGE, stdout: "pipe", stderr: "pipe" })
    const [code, stdout, stderr] = await settled("context proof plugin build", Promise.all([build.exited, new Response(build.stdout).text(), new Response(build.stderr).text()]))
    if (code !== 0) throw new Error(`context proof plugin build exited ${code}: ${stdout}\n${stderr}`)
  }
  // This harness owns the real mod's socket. No second MCP server may bind it.
  await writeFile(join(plugin, ".mcp.json"), JSON.stringify({ mcpServers: {} }))
  const configDir = join(directory, "claude")
  const workspace = join(directory, "work")
  await mkdir(configDir)
  await mkdir(workspace)
  const sessionID = randomUUID()
  const secret = fixtureSecret("context-registration")
  const capability = { claimToken: "context-claim", sessionID, secret }
  const requests: Record<string, unknown>[] = []
  const acknowledged: string[] = []
  const pending = new Map<string, WakeContext>()
  let compacting = false
  const compactionRequests: number[] = []
  const gates: PromiseWithResolvers<void>[] = []
  const readIds: string[][] = []
  let hold: PromiseWithResolvers<void> | undefined
  const server = Bun.serve({
    hostname: loopbackHost(), port: 0,
    async fetch(request) {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const path = new URL(request.url).pathname
      if (path === "/v1/messages") {
        requests.push(body)
        if (compacting) compactionRequests.push(requests.length - 1)
        const gate = hold
        hold = undefined
        const bytes = new TextEncoder().encode(compacting
          ? stream(`msg_compact_${requests.length}`, "<analysis>Short.</analysis><summary>SUMMARY-OMITS-WAKE-CONTEXT</summary>")
          : stream(`msg_context_${requests.length}`))
        return new Response(new ReadableStream<Uint8Array>({
          async start(controller) {
            const boundary = new TextDecoder().decode(bytes).indexOf("event: content_block_start")
            controller.enqueue(bytes.slice(0, boundary))
            await gate?.promise
            controller.enqueue(bytes.slice(boundary))
            controller.close()
          },
        }), { headers: { "content-type": "text/event-stream" } })
      }
      if (path === "/legion/v1/claims/context") {
        if (body["claimToken"] !== capability.claimToken || body["sessionId"] !== sessionID || body["secret"] !== secret) return new Response(null, { status: 403 })
        const saved = body["saved"]
        if (Array.isArray(saved)) for (const id of saved) {
          if (typeof id !== "string") return new Response(null, { status: 400 })
          acknowledged.push(id)
          pending.delete(id)
        }
        const contexts = [...pending.values()]
        readIds.push(contexts.map((context) => context.id))
        return Response.json({ contexts })
      }
      return new Response(null, { status: 404 })
    },
  })
  const daemon = paneDaemonClient(server.url.origin)
  const records: Record<string, unknown>[] = []
  const journalWrites: string[] = []
  const failures: string[] = []
  let failedId: string | undefined
  let stopped = new AbortController()
  let consumer: Promise<void> | undefined
  let native: NativeContextSession | undefined
  const cleanups: (() => Promise<void>)[] = []
  const evidence = async () => {
    const transcript = await findClaudeTranscript(configDir, sessionID, true)
    const text = transcript === undefined ? "" : await readFile(transcript, "utf8")
    const output = { identity, pluginSha256: createHash("sha256").update(await readFile(join(plugin, "hooks/mod-writer.ts"))).digest("hex"), records, requests, journalWrites, acknowledged, readIds, failures, journal: text }
    await writeFile(join(directory, "evidence.json"), JSON.stringify(output, null, 2))
    const artifacts = process.env["LEGION_TEST_WAKE_CONTEXT_ARTIFACT_DIR"]
    if (artifacts !== undefined) {
      await mkdir(artifacts, { recursive: true })
      await writeFile(join(artifacts, "claude-context.json"), JSON.stringify(output, null, 2))
    }
    console.log(JSON.stringify({ host: "claude", identity, records, journalWrites, acknowledged, failures }))
  }
  async function startNative(resume: boolean): Promise<NativeContextSession> {
    const sockets = await modSocketScratch("cectx-")
    const link = await startModLink({ sessionId: sessionID, env: { XDG_RUNTIME_DIR: sockets } })
    const events: ModEvent[] = []
    const reading = (async () => { for await (const event of link.events) events.push(event) })()
    const child = Bun.spawn([identity.binary, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--permission-mode", "bypassPermissions", "--strict-mcp-config", "--mcp-config", "{\"mcpServers\":{}}", "--plugin-dir", plugin, ...(resume ? ["--resume", sessionID] : ["--session-id", sessionID])], {
      cwd: workspace,
      env: { PATH: process.env["PATH"] ?? "", HOME: directory, TMPDIR: process.env["TMPDIR"], CLAUDE_CONFIG_DIR: configDir, XDG_RUNTIME_DIR: sockets, ANTHROPIC_BASE_URL: server.url.origin, ANTHROPIC_API_KEY: fixtureSecret("context-model"), ANTHROPIC_MODEL: "standin-model", CLAUDE_CODE_DISABLE_CRON: "1", DISABLE_AUTOUPDATER: "1", DISABLE_TELEMETRY: "1", DISABLE_ERROR_REPORTING: "1", DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1", BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
      stdin: "pipe", stdout: "pipe", stderr: "pipe",
    })
    cleanups.push(async () => {
      if (child.exitCode === null) child.kill()
      await child.exited
      await link.close()
      await reading
      await rm(sockets, { recursive: true, force: true })
    })
    const output: Record<string, unknown>[] = []
    const stdout = (async () => {
      let buffered = ""
      const decoder = new TextDecoder()
      for await (const chunk of child.stdout) {
        buffered += decoder.decode(chunk, { stream: true })
        let end = buffered.indexOf("\n")
        while (end !== -1) {
          const line = buffered.slice(0, end)
          buffered = buffered.slice(end + 1)
          if (line.trim() !== "") output.push(JSON.parse(line) as Record<string, unknown>)
          end = buffered.indexOf("\n")
        }
      }
    })()
    const stderr = new Response(child.stderr).text()
    const send = async (text: string) => {
      child.stdin.write(`${JSON.stringify({ type: "user", message: { role: "user", content: [{ type: "text", text }] } })}\n`)
      await child.stdin.flush()
    }
    const save = createSessionContextWriter({ configDir, sessionID, append: async (context) => {
      if (context.id === failedId) {
        failures.push("deliberately refused native journal write")
        throw new Error("deliberately refused native journal write")
      }
      const result = await link.request("session.context", context)
      journalWrites.push(context.id)
      return result
    } })
    const delivery = modSession({ link, warn: (line) => failures.push(line) })
    const end = async () => {
      child.stdin.end()
      const code = await settled("Claude context proof process exit", child.exited)
      await link.close()
      await reading
      await rm(sockets, { recursive: true, force: true })
      const err = await stderr
      await stdout
      if (code !== 0) throw new Error(`Claude exited ${code}: ${JSON.stringify(output)}\n${err}`)
    }
    const turnCount = () => events.filter((event) => event.kind === "turn-complete").length
    const waitTurn = async (before: number) => {
      await until("the independent native event turn to end", () => {
        if (child.exitCode !== null) throw new Error(`Claude exited early with ${child.exitCode}`)
        return turnCount() > before
      })
    }
    return { link, child, send, save, delivery, events, turnCount,
      resultCount: () => output.filter((event) => event["type"] === "result").length,
      waitTurn, end }
  }
  const beginConsumer = (save: (context: WakeContext) => Promise<void>) => {
    stopped = new AbortController()
    consumer = startWakeContextConsumer({ daemon, capability, save, signal: stopped.signal, log: (line) => failures.push(line) })
  }
  const stopConsumer = async () => { stopped.abort(); await consumer }
  const queueContext = async (row: WakeContext) => {
    if (native === undefined) throw new Error("native session not started")
    await stopConsumer()
    pending.set(row.id, row)
    beginConsumer(native.save)
  }
  const independent = async (text: string) => {
    if (native === undefined) throw new Error("native session not started")
    const before = native.turnCount()
    const resultsBefore = native.resultCount()
    await native.send(text)
    await native.waitTurn(before)
    await until("the native result for the independent input", () => native !== undefined && native.resultCount() > resultsBefore)
  }
  let id = 0
  const context = (wakeKind: string, eventId?: string): WakeContext => ({
    id: String(++id), wakeKind,
    content: `Wake context ${id}: unavailable messages remain unavailable. Review round entry: review-entry-7.`,
    ...(eventId === undefined ? {} : { eventId }),
  })
  try {
    native = await startNative(false)
    await independent("SEED-INDEPENDENT")
    await until("the native Claude mod to connect", () => native?.link.connected())
    await expect(native.save({ id: "", content: "invalid context" })).rejects.toThrow("nonempty")
    beginConsumer(native.save)
    for (const wakeKind of ["role_message", "agent_message", "followed_topic"]) {
      for (const arrival of ["idle", "streaming", "ended"] as const) {
        const eventId = randomUUID()
        const original = `ORIGINAL-EVENT ${eventId}`
        const row = context(wakeKind, eventId)
        const startRequests = requests.length
        const beforeTurns = native.turnCount()
        const eventOffset = native.events.length
        if (arrival === "idle") {
          await queueContext(row)
          await until("idle context acknowledgement", () => acknowledged.includes(row.id))
          expect(requests.length).toBe(startRequests)
        }
        const gate = arrival === "streaming" ? Promise.withResolvers<void>() : undefined
        if (gate !== undefined) gates.push(gate)
        hold = gate
        await native.delivery.show({ text: original, content: [{ type: "text", text: original }], eventId })
        await until("the original-event-owned model request", () => requests.length === startRequests + 1)
        if (arrival === "streaming") {
          await queueContext(row)
          await until("streaming context acknowledgement", () => acknowledged.includes(row.id))
          expect(requests.length).toBe(startRequests + 1)
          gate?.resolve()
        }
        await native.waitTurn(beforeTurns)
        if (arrival === "ended") {
          await queueContext(row)
          await until("ended-turn context acknowledgement", () => acknowledged.includes(row.id))
        }
        await span(750, "three native mod poll periods expose an unread-row pointer prompt")
        expect(requests.length).toBe(startRequests + 1)
        const owned = requests.slice(startRequests).filter((request) => providerTexts(request).some((text) => text.includes(original)))
        expect(owned.length).toBe(1)
        const eventTurns = native.events.slice(eventOffset).flatMap((event) => event.kind === "turn-start" ? [event.turnId] : [])
        expect(eventTurns).toHaveLength(1)
        records.push({ wakeKind, arrival, eventId, eventOwnedTurnIds: eventTurns, eventOwnedRequests: owned.length, explanationRequests: requests.length - startRequests - owned.length, contextId: row.id })
        await queueContext(row)
        await until("duplicate context acknowledgement", () => acknowledged.filter((saved) => saved === row.id).length === 2)
        expect(journalWrites.filter((saved) => saved === row.id)).toHaveLength(1)
      }
    }
    for (const unavailable of ["absent", "skipped", "expired", "not-retained", "legacy-report"]) {
      const before = requests.length
      const row = { ...context("role_message"), content: `The ${unavailable} original is unavailable. Review entry: review-entry-7.` }
      await queueContext(row)
      await until("unavailable-original context acknowledgement", () => acknowledged.includes(row.id))
      await span(500, "an unavailable original must not become an explanation prompt")
      expect(requests.length).toBe(before)
      records.push({ unavailable, contextId: row.id, originalDelivered: false, eventOwnedRequests: 0, explanationRequests: 0 })
    }
    const resendId = randomUUID()
    const beforeResend = requests.length
    await independent(`ORIGINAL-RESEND ${resendId}`)
    expect(requests.length).toBe(beforeResend + 1)
    records.push({ laterResend: resendId, eventOwnedRequests: 1 })

    const broken = context("agent_message", randomUUID())
    failedId = broken.id
    await queueContext(broken)
    await until("a rejected context journal write", () => failures.some((line) => line.includes("deliberately refused")))
    expect(acknowledged).not.toContain(broken.id)
    expect(pending.has(broken.id)).toBe(true)
    await stopConsumer()
    failedId = undefined
    beginConsumer(native.save)
    await until("journal retry acknowledgement", () => acknowledged.includes(broken.id))
    expect(journalWrites.filter((saved) => saved === broken.id)).toHaveLength(1)

    await stopConsumer()
    const fileToFail = await findClaudeTranscript(configDir, sessionID, true)
    if (fileToFail === undefined) throw new Error("the fsync fault requires the real native transcript")
    const handle = await open(fileToFail, "r+")
    const failedSync = spyOn(Object.getPrototypeOf(handle), "sync").mockRejectedValue(new Error("deliberately refused transcript fsync"))
    const unsynced = context("followed_topic", randomUUID())
    try {
      await queueContext(unsynced)
      await until("the failed native journal fsync", () => failures.some((line) => line.includes("deliberately refused transcript fsync")))
      expect(acknowledged).not.toContain(unsynced.id)
      expect(pending.has(unsynced.id)).toBe(true)
      await stopConsumer()
    } finally {
      failedSync.mockRestore()
      await handle.close()
    }
    beginConsumer(native.save)
    await until("the same journal row to sync before acknowledgement", () => acknowledged.includes(unsynced.id))
    expect(journalWrites.filter((saved) => saved === unsynced.id)).toHaveLength(1)
    records.push({ failedAppend: broken.id, failedFsync: unsynced.id, replayedOnce: true })

    const recreated = createPhaseHookEndpoint({
      stateFile: phaseStallFile(configDir, sessionID),
      claim: () => ({ ...capability, tree: "PROOF-1", issue: "PROOF-1", role: "reviewer", generation: 1 }),
      booted: Promise.resolve(), firstTurnStarted: () => {}, sessionStateDirectory: () => directory,
      readOwed: async () => ({ owes: false, work: "" }), reportActivity: async () => {},
      inbox: async (text) => { await native?.delivery.show({ text, content: [{ type: "text", text }] }) },
      saveContext: native.save, publish: undefined,
      env: { LEGION_PROJECT: "proof", LEGION_WORKSPACE_RECREATED: "true", LEGION_STALL_RESUME_MS: "600000" },
      log: paneReminderLog((line) => failures.push(line)),
    })
    const beforeRecreation = requests.length
    await until("inert workspace recreation journal", async () => (await readFile(phaseStallFile(configDir, sessionID), "utf8").catch(() => "")).includes('"recreatedNoticeSent":true'))
    recreated.stop()
    await span(500, "workspace disclosure must not submit an active inbox prompt")
    expect(requests.length).toBe(beforeRecreation)
    await stopConsumer()
    await native.end()
    native = undefined
    const transcript = await findClaudeTranscript(configDir, sessionID, true)
    if (transcript === undefined) throw new Error("native proof produced no transcript")
    const journal = readSessionContextJournal(await readFile(transcript, "utf8"), sessionID)
    expect(journal.contexts).toHaveLength(id + 1)
    records.push({ restartJournalIds: journal.contexts.map((row) => row.id) })
    native = await startNative(true)
    const replayed = journal.contexts.find((row) => row.id === "1")
    if (replayed === undefined) throw new Error("the native restart lost context 1")
    const appendCount = journalWrites.length
    await native.save(replayed)
    expect(journalWrites).toHaveLength(appendCount)
    const restartBefore = requests.length
    await independent("INDEPENDENT-AFTER-RESTART")
    expect(requests.length).toBe(restartBefore + 1)
    const restored = providerTexts(requests.at(-1) ?? {}).join("\n")
    for (const row of journal.contexts) expect(restored).toContain(sessionContextText(row))
    const resultsBeforeCompact = native.resultCount()
    const requestsBeforeCompact = requests.length
    compacting = true
    await native.send("/compact")
    await until("the real native compaction result", () => native !== undefined && native.resultCount() > resultsBeforeCompact)
    compacting = false
    expect(compactionRequests.length).toBeGreaterThan(0)
    expect(requests.length).toBeGreaterThan(requestsBeforeCompact)
    const recoveryBefore = requests.length
    await independent("INDEPENDENT-PROMPT-RECOVERY")
    expect(requests.length).toBe(recoveryBefore + 1)
    const recovery = providerTexts(requests.at(-1) ?? {}).join("\n")
    expect(recovery).toContain("SUMMARY-OMITS-WAKE-CONTEXT")
    for (const row of journal.contexts) expect(recovery.split(sessionContextText(row)).length - 1).toBe(1)
    records.push({ promptRecovery: recovery, compactionRequests })
    await native.end()
    native = undefined
  } finally {
    hold?.resolve()
    for (const gate of gates) gate.resolve()
    await stopConsumer()
    for (const cleanup of cleanups.reverse()) await cleanup()
    await evidence()
    await server.stop(true)
  }
})
