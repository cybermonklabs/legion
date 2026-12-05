// The Codex plugin under Codex's shared app server: what its review found it must refuse.

import { afterEach, describe, expect, spyOn, test } from "bun:test"
import type { ChildProcess } from "node:child_process"
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import * as sessionSettings from "@legion/envoy-client/session-settings"
import * as envoyTransport from "@legion/envoy-client/transport"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { cleanEndedSharedRegistrations, sharedToolCall } from "../src/codex/codex-server"
import {
  markSharedCodexThreadEnded,
  readCodexSessionRecord,
  readSharedCodexState,
  recordSharedCodexRegistration,
  sharedCodexRecordFile,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { codexStandbyLogFile, spawnCodexEnvoyStandby } from "../src/codex/codex-standby"
import { ThreadStartBackoff } from "../src/codex/codex-start-backoff"
import { callSharedCodexTool, serveSharedCodexTools } from "../src/codex/codex-tool-link"
import { isolatePaneEnvironment } from "./pane-environment"

const root = temporaryDirectory("codex-shared-faults")
/** Whether this process can read a file whatever its mode (root can), so a refused read cannot be
 *  made here. */
const readsAnything = process.getuid?.() === 0

describe("a thread's record that cannot be read", () => {
  test("is no record when it is missing or not JSON, and an error otherwise", async () => {
    const directory = join(root, "record")
    mkdirSync(directory, { recursive: true })
    expect(await readCodexSessionRecord(join(directory, "missing.json"))).toBeUndefined()
    const garbled = join(directory, "garbled.json")
    writeFileSync(garbled, "{not json")
    expect(await readCodexSessionRecord(garbled)).toBeUndefined()
    if (readsAnything) return
    const unreadable = join(directory, "unreadable.json")
    writeFileSync(unreadable, "{}")
    chmodSync(unreadable, 0o000)
    // Read as "no record", it would end that thread's live session.
    await expect(readCodexSessionRecord(unreadable)).rejects.toThrow()
  })

  test("fails the shared app server's whole read, so the owner keeps every runtime for that look", async () => {
    if (readsAnything) return
    const state = join(root, "state")
    const pid = 424242
    const threads = join(state, "codex-sessions", String(pid))
    mkdirSync(threads, { recursive: true })
    const file = join(threads, "01a1-thread.json")
    writeFileSync(file, "{}")
    chmodSync(file, 0o000)
    await expect(readSharedCodexState(state, pid, "start")).rejects.toThrow()
  })
})

describe("an Envoy tool call under the shared app server", () => {
  test("is refused when Codex names no calling thread", () => {
    expect(() => sharedToolCall(undefined, "envoy_send", {})).toThrow(
      "Codex did not identify the calling thread",
    )
    expect(sharedToolCall("01a1-thread", "envoy_send", { a: 1 })).toEqual({
      args: { a: 1 },
      name: "envoy_send",
      thread: "01a1-thread",
    })
  })

  test("is refused at the owner's socket when it names no thread or a malformed one", async () => {
    const directory = join(root, "servers")
    mkdirSync(directory, { recursive: true })
    const owner = { pid: process.pid, seq: 1, started: null }
    writeFileSync(join(directory, "1.json"), JSON.stringify(owner))
    const handled: unknown[] = []
    const close = await serveSharedCodexTools(directory, owner, async (call) => {
      handled.push(call)
      return "ok"
    })
    try {
      const signal = AbortSignal.timeout(5_000)
      expect(
        await callSharedCodexTool(
          directory,
          { args: {}, name: "envoy_send", thread: "01a1-t" },
          signal,
        ),
      ).toBe("ok")
      // The socket checks every call itself, whatever the server forwarding it checked.
      for (const thread of [undefined, "", "../escape"]) {
        await expect(
          callSharedCodexTool(directory, { args: {}, name: "envoy_send", thread } as never, signal),
        ).rejects.toThrow()
      }
      expect(handled).toEqual([{ args: {}, name: "envoy_send", thread: "01a1-t" }])
    } finally {
      await close()
    }
  })
})

describe("the standby a shared app server's owner or hook starts", () => {
  /** A stand-in bundle that writes what it was started with, and one line to its stderr. */
  function fakeBundle(name: string): { bundle: string; out: string; log: string } {
    const directory = join(root, name)
    mkdirSync(join(directory, "dist"), { recursive: true })
    const out = join(directory, "started.json")
    const bundle = join(directory, "dist", "envoy-channel.js")
    writeFileSync(
      bundle,
      `require("node:fs").writeFileSync(${JSON.stringify(out)}, JSON.stringify({ argv: process.argv.slice(2), cwd: process.cwd(), env: process.env }))\nprocess.stderr.write("standby failed: the reason\\n")\nprocess.exit(3)\n`,
    )
    return { bundle, log: codexStandbyLogFile(join(directory, "servers")), out }
  }

  async function started(child: ChildProcess, out: string) {
    await new Promise((done) => child.once("exit", done))
    return JSON.parse(readFileSync(out, "utf8")) as {
      argv: string[]
      cwd: string
      env: Record<string, string>
    }
  }

  test("is started from the hook with the plugin's state and environment alone, and writes its stderr to its log", async () => {
    const { bundle, out, log } = fakeBundle("from-hook")
    process.env["CODEX_ENVOY_TEST_UNRELATED"] = "kept out"
    try {
      const child = spawnCodexEnvoyStandby(bundle, 4242, "start-time", log, "/state/of/plugin")
      const seen = await started(child, out)
      expect(seen.argv).toEqual(["--codex-standby", "4242", "start-time", "--from-hook"])
      expect(seen.cwd).toBe(join(root, "from-hook"))
      expect(seen.env["PLUGIN_DATA"]).toBe("/state/of/plugin")
      expect(seen.env["CODEX_ENVOY_TEST_UNRELATED"]).toBeUndefined()
      expect(readFileSync(log, "utf8")).toBe("standby failed: the reason\n")
    } finally {
      delete process.env["CODEX_ENVOY_TEST_UNRELATED"]
    }
  })

  test("started by the owner inherits its environment, and a log at its limit starts again", async () => {
    const { bundle, out, log } = fakeBundle("from-owner")
    mkdirSync(dirname(log), { recursive: true })
    writeFileSync(log, "x".repeat(1024 * 1024))
    process.env["CODEX_ENVOY_TEST_INHERITED"] = "inherited"
    try {
      const seen = await started(spawnCodexEnvoyStandby(bundle, 4242, "start-time", log), out)
      expect(seen.argv).toEqual(["--codex-standby", "4242", "start-time"])
      expect(seen.env["CODEX_ENVOY_TEST_INHERITED"]).toBe("inherited")
      expect(readFileSync(log, "utf8")).toBe("standby failed: the reason\n")
      // Under the limit, the next standby's lines follow it.
      await started(spawnCodexEnvoyStandby(bundle, 4242, "start-time", log), out)
      expect(readFileSync(log, "utf8")).toBe("standby failed: the reason\n".repeat(2))
    } finally {
      delete process.env["CODEX_ENVOY_TEST_INHERITED"]
    }
  })
})

describe("a thread whose runtime ended in failure", () => {
  test("starts again after 1 s, then 2, 4 and so on to a minute, and afresh at a new load or after a long run", () => {
    let now = 0
    const backoff = new ThreadStartBackoff(() => now)
    const live = (generation: string) => new Map([["t", { generation }]])
    expect(backoff.mayStart("t")).toBe(true)
    const waits = [1, 2, 3, 4, 5, 6, 7, 8].map(() => {
      const wait = backoff.failed("t", "g1", now)
      expect(backoff.mayStart("t")).toBe(false)
      now += wait - 1
      expect(backoff.mayStart("t")).toBe(false)
      now += 1
      expect(backoff.mayStart("t")).toBe(true)
      return wait
    })
    expect(waits).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000])
    // The same load keeps its count; a new load starts it again.
    backoff.forgetChanged(live("g1"))
    expect(backoff.failed("t", "g1", now)).toBe(60_000)
    backoff.forgetChanged(live("g2"))
    expect(backoff.mayStart("t")).toBe(true)
    expect(backoff.failed("t", "g2", now)).toBe(1_000)
    // A runtime that ran past the longest wait failed afresh.
    const startedAt = now
    now += 60_001
    expect(backoff.failed("t", "g2", startedAt)).toBe(1_000)
    // One that ended without failing clears the count.
    backoff.ended("t")
    expect(backoff.mayStart("t")).toBe(true)
    expect(backoff.failed("t", "g2", now)).toBe(1_000)
  })
})

describe("cleanup of ended shared registrations", () => {
  isolatePaneEnvironment()
  restoreEnvironment(["ENVOY_URL", "ENVOY_NATS_URL", "ENVOY_INBOUND"])
  const stops: (() => void)[] = []
  afterEach(() => {
    for (const stop of stops.splice(0).reverse()) stop()
  })

  async function cleanupFixture(name: string) {
    const directory = join(root, name)
    const stateDirectory = join(directory, "state")
    const pid = 424242
    const started = "cleanup-start"
    const thread = "01a1-cleanup"
    const threadFile = sharedCodexRecordFile(stateDirectory, pid, thread)
    mkdirSync(dirname(threadFile), { recursive: true })
    const record = {
      codex_executable: null,
      codex_home: directory,
      codex_started: started,
      cwd: directory,
      generation: "g1",
      session_id: thread,
      source: "startup",
      transcript_path: null,
    }
    await writeSharedCodexRecord(threadFile, record)
    await markSharedCodexThreadEnded(threadFile, record.generation)
    let now = 0
    const clock = spyOn(performance, "now").mockImplementation(() => now)
    stops.push(() => clock.mockRestore())
    const realSettings = sessionSettings.sessionSettings
    const settingsReads = spyOn(sessionSettings, "sessionSettings").mockImplementation(realSettings)
    stops.push(() => settingsReads.mockRestore())
    const realCreateClient = envoyTransport.createEnvoyClient
    const clients = spyOn(envoyTransport, "createEnvoyClient").mockImplementation(realCreateClient)
    stops.push(() => clients.mockRestore())
    let failing = true
    const attempts: { time: number; instance: string | null }[] = []
    const warnings: string[] = []
    const listener = Bun.serve({
      port: 0,
      fetch: async (request) => {
        const url = new URL(request.url)
        if (request.method !== "DELETE" || !url.pathname.startsWith("/v1/sessions/"))
          return new Response(null, { status: 404 })
        const instance = url.searchParams.get("client_instance_id")
        attempts.push({
          instance,
          time: now,
        })
        if (failing) return Response.json({ error: "listener unavailable" }, { status: 503 })
        return new Response(null, { status: 200 })
      },
    })
    stops.push(() => listener.stop(true))
    process.env["ENVOY_URL"] = listener.url.toString()
    process.env["ENVOY_NATS_URL"] = ""
    process.env["ENVOY_INBOUND"] = "nats"
    const config = join(directory, "envoy.json")
    writeFileSync(
      config,
      JSON.stringify({
        dispatch: { enabled: false },
        envoy: {
          enabled: true,
          token: fixtureSecret("cleanup"),
          url: listener.url.toString(),
        },
      }),
    )
    const options = {
      configFile: { error: null, path: config },
      warn: (text: string) => warnings.push(text),
    }
    const backoff = new ThreadStartBackoff()
    return {
      attempts,
      clients: () => clients.mock.calls.length,
      leave: async (instance: string) => {
        await recordSharedCodexRegistration(threadFile, record.generation, instance)
        return `${threadFile}.${instance}.registration`
      },
      recover: () => {
        failing = false
      },
      scan: async () => {
        const state = await readSharedCodexState(stateDirectory, pid, started)
        await cleanEndedSharedRegistrations(state.endedRegistrations, options, backoff)
      },
      settingsReads: () => settingsReads.mock.calls.length,
      time: (time: number) => {
        now = time
      },
      warnings,
    }
  }

  test("backs off failed DELETEs through repeated scans, caps the delay, and recovers when the listener returns", async () => {
    const run = await cleanupFixture("cleanup-pressure")
    const instance = "a".repeat(32)
    const file = await run.leave(instance)
    // Drive the owner's 250 ms scans without waiting through a real listener outage.
    for (let now = 0; now <= 250_000; now += 250) {
      run.time(now)
      await run.scan()
    }
    expect(run.attempts.length).toBeGreaterThan(3)
    expect(run.attempts[0]?.time).toBe(0)
    expect(run.attempts[1]?.time).toBeLessThan(60_000)
    let previousWait = 0
    for (let index = 1; index < run.attempts.length; index += 1) {
      const wait = (run.attempts[index]?.time ?? 0) - (run.attempts[index - 1]?.time ?? 0)
      expect(wait).toBeGreaterThanOrEqual(1_000)
      expect(wait).toBeLessThanOrEqual(60_000)
      if (previousWait < 60_000) expect(wait).toBeGreaterThan(previousWait)
      else expect(wait).toBe(previousWait)
      previousWait = wait
    }
    expect(previousWait).toBe(60_000)
    expect(run.attempts.every((attempt) => attempt.instance === instance)).toBe(true)
    expect(run.settingsReads()).toBe(run.attempts.length)
    expect(run.clients()).toBe(run.attempts.length)
    expect(run.warnings.length).toBe(run.attempts.length)
    expect(existsSync(file)).toBe(true)

    const failures = run.attempts.length
    run.recover()
    for (let now = 250_250; now <= 310_000 && existsSync(file); now += 250) {
      run.time(now)
      await run.scan()
    }
    expect(existsSync(file)).toBe(false)
    expect(run.attempts.length).toBe(failures + 1)
    expect(run.settingsReads()).toBe(run.attempts.length)
    expect(run.clients()).toBe(run.attempts.length)
    expect(run.warnings.length).toBe(failures)
    await run.scan()
    expect(run.attempts.length).toBe(failures + 1)
  })

  test("tries a new client instance immediately and forgets successful or missing registrations", async () => {
    const run = await cleanupFixture("cleanup-instances")
    const oldInstance = "b".repeat(32)
    const newInstance = "c".repeat(32)
    const oldFile = await run.leave(oldInstance)
    await run.scan()
    await run.scan()
    expect(run.attempts.map(({ instance }) => instance)).toEqual([oldInstance])

    await run.leave(newInstance)
    await run.scan()
    expect(run.attempts.map(({ instance }) => instance)).toEqual([oldInstance, newInstance])
    rmSync(oldFile)
    await run.scan()
    await run.leave(oldInstance)
    await run.scan()
    expect(run.attempts.map(({ instance }) => instance)).toEqual([
      oldInstance,
      newInstance,
      oldInstance,
    ])

    run.recover()
    run.time(60_000)
    await run.scan()
    const recovered = run.attempts.length
    expect(recovered).toBe(5)
    await run.leave(newInstance)
    await run.scan()
    expect(run.attempts.length).toBe(recovered + 1)
    expect(run.attempts.at(-1)?.instance).toBe(newInstance)
    expect(run.settingsReads()).toBe(run.attempts.length)
    expect(run.warnings.length).toBe(3)
  })
})
