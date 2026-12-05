// The Codex plugin under Codex's shared app server: what its review found it must refuse.

import { afterEach, describe, expect, spyOn, test } from "bun:test"
import type { ChildProcess } from "node:child_process"
import { once } from "node:events"
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { createServer, type Socket } from "node:net"
import { dirname, join, resolve } from "node:path"
import * as sessionSettings from "@legion/envoy-client/session-settings"
import * as envoyTransport from "@legion/envoy-client/transport"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { z } from "zod"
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
  test("is no record when it is missing or not JSON", async () => {
    const directory = join(root, "record")
    mkdirSync(directory, { recursive: true })
    expect(await readCodexSessionRecord(join(directory, "missing.json"))).toBeUndefined()
    const garbled = join(directory, "garbled.json")
    writeFileSync(garbled, "{not json")
    expect(await readCodexSessionRecord(garbled)).toBeUndefined()
  })

  test.skipIf(readsAnything)("throws when a record exists but cannot be read", async () => {
    const unreadable = join(root, "unreadable.json")
    writeFileSync(unreadable, "{}")
    chmodSync(unreadable, 0o000)
    // Read as "no record", it would end that thread's live session.
    await expect(readCodexSessionRecord(unreadable)).rejects.toThrow()
  })

  test.skipIf(readsAnything)(
    "fails the shared app server's whole read, so the owner keeps every runtime for that look",
    async () => {
      const state = join(root, "state")
      const pid = 424242
      const threads = join(state, "codex-sessions", String(pid))
      mkdirSync(threads, { recursive: true })
      const file = join(threads, "01a1-thread.json")
      writeFileSync(file, "{}")
      chmodSync(file, 0o000)
      await expect(readSharedCodexState(state, pid, "start")).rejects.toThrow()
    },
  )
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
  /** A stand-in bundle with real stderr writes, or a row's own child program. */
  function fakeBundle(
    name: string,
    program?: string,
  ): { bundle: string; out: string; log: string } {
    const directory = join(root, name)
    mkdirSync(join(directory, "dist"), { recursive: true })
    const out = join(directory, "started.json")
    const bundle = join(directory, "dist", "envoy-channel.js")
    writeFileSync(
      bundle,
      program ??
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

  test("bounds small and oversized writes for a detached child's lifetime after its spawning process exits", async () => {
    const directory = join(root, "lifetime")
    const controlFile = join(directory, "control.sock")
    const pidFile = join(directory, "child.pid")
    const out = join(directory, "observed.json")
    const log = codexStandbyLogFile(join(directory, "servers"))
    const standbyModule = resolve(import.meta.dir, "../src/codex/codex-standby.ts")
    const secretsModule = resolve(import.meta.dir, "../../contracts/src/held-secrets.ts")
    const secret = fixtureSecret("standby")
    const { bundle } = fakeBundle(
      "lifetime",
      `
        import { once } from "node:events"
        import { readFileSync, statSync, writeFileSync } from "node:fs"
        import { createConnection } from "node:net"
        import { installCodexStandbyLog } from ${JSON.stringify(standbyModule)}
        import { holdSecret, scrubProcessStreams } from ${JSON.stringify(secretsModule)}
        installCodexStandbyLog()
        scrubProcessStreams()
        holdSecret(${JSON.stringify(secret)})
        const control = createConnection(${JSON.stringify(controlFile)})
        await once(control, "connect")
        await once(control, "data")
        const log = ${JSON.stringify(log)}
        let largest = 0
        const measure = () => { largest = Math.max(largest, statSync(log).size) }
        const block = "x".repeat(4096)
        for (let i = 0; i < 255; i++) { process.stderr.write(block); measure() }
        process.stderr.write("recent diagnostic before rotation\\n".padEnd(4096, "x"))
        measure()
        const atLimit = statSync(log).size
        process.stderr.write("warning at the boundary\\n")
        measure()
        const rotated = readFileSync(log, "utf8")
        for (let i = 0; i < 600; i++) { process.stderr.write(block); measure() }
        process.stderr.write("é".repeat(1024 * 1024) + "\\noversized recent diagnostic\\n")
        measure()
        const oversized = readFileSync(log, "utf8").slice(-80)
        const oversizedBuffer = Buffer.from("b".repeat(2 * 1024 * 1024) + "\\noversized buffer diagnostic\\n")
        process.stderr.write(oversizedBuffer)
        measure()
        const bufferTail = readFileSync(log, "utf8").slice(-80)
        const oversizedView = new Uint8Array(oversizedBuffer.buffer, oversizedBuffer.byteOffset + 1, oversizedBuffer.length - 1)
        process.stderr.write(oversizedView)
        measure()
        const viewTail = readFileSync(log, "utf8").slice(-80)
        process.stderr.write("n".repeat(2 * 1024 * 1024), "utf8", null)
        measure()
        let callbacks = 0
        let asynchronous = true
        async function checked(chunk, encoding) {
          let returned = false
          const { promise, resolve, reject } = Promise.withResolvers()
          const done = (error) => {
            callbacks++
            asynchronous &&= returned
            if (error) reject(error)
            else resolve()
          }
          if (encoding === undefined) process.stderr.write(chunk, done)
          else process.stderr.write(chunk, encoding, done)
          returned = true
          await promise
          measure()
        }
        await checked("\\nstring diagnostic\\n")
        await checked("encoded diagnostic\\n", "utf8")
        await checked(Buffer.from("buffer diagnostic\\n"))
        const view = Buffer.from("xxview diagnostic\\nyy")
        await checked(new Uint8Array(view.buffer, view.byteOffset + 2, view.length - 4))
        await checked(new DataView(view.buffer, view.byteOffset + 2, view.length - 4))
        await checked(Buffer.from("hex diagnostic\\n").toString("hex"), "hex")
        await checked(Buffer.from("third-argument callback\\n"), "utf8")
        await checked("")
        await checked("default encoding\\n", "")
        await checked("null encoding\\n", null)
        await checked(${JSON.stringify(`held secret: ${secret}\n`)})
        writeFileSync(${JSON.stringify(out)}, JSON.stringify({
          largest, atLimit, rotated, oversized, bufferTail, viewTail, callbacks, asynchronous,
          final: readFileSync(log, "utf8").slice(-8192),
        }))
        control.write("observed")
        // Keep the child alive until the test reads its still-open log, without a timer.
        await once(control, "end")
        control.end()
      `,
    )
    const connected = Promise.withResolvers<Socket>()
    let control: Socket | undefined
    const server = createServer((socket) => {
      control = socket
      connected.resolve(socket)
    })
    server.listen(controlFile)
    await once(server, "listening")
    // This launcher must exit naturally, without an explicit process.exit or a logging supervisor.
    const launcher = Bun.spawn(
      [
        process.execPath,
        "-e",
        `
          import { writeFileSync } from "node:fs"
          import { spawnCodexEnvoyStandby } from ${JSON.stringify(standbyModule)}
          const child = spawnCodexEnvoyStandby(${JSON.stringify(bundle)}, 4242, "start-time", ${JSON.stringify(log)})
          writeFileSync(${JSON.stringify(pidFile)}, String(child.pid))
        `,
      ],
      { stdout: "ignore", stderr: "pipe" },
    )
    let pid: number | undefined
    try {
      const code = await launcher.exited
      const error = await new Response(launcher.stderr).text()
      expect({ code, error }).toEqual({ code: 0, error: "" })
      pid = Number(readFileSync(pidFile, "utf8"))
      // Only now may the detached child write: its parent no longer exists.
      const socket = await connected.promise
      const observed = once(socket, "data")
      socket.write("go")
      await observed
      const seen = z
        .object({
          largest: z.number(),
          atLimit: z.number(),
          rotated: z.string(),
          oversized: z.string(),
          bufferTail: z.string(),
          viewTail: z.string(),
          callbacks: z.number(),
          asynchronous: z.boolean(),
          final: z.string(),
        })
        .parse(JSON.parse(readFileSync(out, "utf8")))
      expect(seen.atLimit).toBe(1024 * 1024)
      expect(seen.largest).toBeLessThanOrEqual(1024 * 1024)
      expect(seen.rotated).toContain("older diagnostics removed")
      expect(seen.rotated).toContain("recent diagnostic before rotation")
      expect(seen.rotated).toEndWith("warning at the boundary\n")
      expect(seen.oversized).toEndWith("\noversized recent diagnostic\n")
      expect(seen.bufferTail).toEndWith("\noversized buffer diagnostic\n")
      expect(seen.viewTail).toEndWith("\noversized buffer diagnostic\n")
      expect(seen.final).toContain("string diagnostic\nencoded diagnostic\nbuffer diagnostic\n")
      expect(seen.final).toContain(
        "view diagnostic\nview diagnostic\nhex diagnostic\nthird-argument callback\n",
      )
      expect(seen.final).toContain("default encoding\nnull encoding\n")
      expect(seen.final).toEndWith("held secret: <withheld>\n")
      expect(seen.final).not.toContain(secret)
      expect(seen.callbacks).toBe(11)
      expect(seen.asynchronous).toBe(true)
      expect(statSync(log).mode & 0o777).toBe(0o600)
    } finally {
      control?.destroy()
      const closed = once(server, "close")
      server.close()
      await closed
      if (pid === undefined && existsSync(pidFile)) pid = Number(readFileSync(pidFile, "utf8"))
      if (pid !== undefined) {
        try {
          process.kill(pid, "SIGKILL")
        } catch (error) {
          expect(error instanceof Error && "code" in error && error.code === "ESRCH").toBe(true)
        }
      }
      launcher.kill()
      await launcher.exited
    }
  }, 30_000)

  test("keeps a reopened oversized log bounded after its next overflow", async () => {
    const standbyModule = resolve(import.meta.dir, "../src/codex/codex-standby.ts")
    const { bundle, log } = fakeBundle(
      "reopened-log",
      `
        import { installCodexStandbyLog } from ${JSON.stringify(standbyModule)}
        installCodexStandbyLog()
        process.stderr.write("x".repeat(1024 * 1024))
        process.stderr.write("\\nrecent diagnostic after reopening\\n")
      `,
    )
    mkdirSync(dirname(log), { recursive: true })
    writeFileSync(log, Buffer.alloc(2 * 1024 * 1024))
    const child = spawnCodexEnvoyStandby(bundle, 4242, "start-time", log)
    try {
      const [code] = await once(child, "exit")
      expect(code).toBe(0)
      expect(statSync(log).size).toBeLessThanOrEqual(1024 * 1024)
      expect(readFileSync(log, "utf8")).toEndWith("\nrecent diagnostic after reopening\n")
    } finally {
      child.kill()
    }
  })

  test("leaves stdout and a directly launched standby's stderr pipe uncapped", async () => {
    const standbyModule = resolve(import.meta.dir, "../src/codex/codex-standby.ts")
    const { bundle } = fakeBundle(
      "pipes",
      `
        import { installCodexStandbyLog } from ${JSON.stringify(standbyModule)}
        installCodexStandbyLog()
        process.stdout.write("o".repeat(1024 * 1024 + 1))
        process.stderr.write("e".repeat(1024 * 1024 + 1))
      `,
    )
    const child = Bun.spawn([process.execPath, bundle], { stdout: "pipe", stderr: "pipe" })
    try {
      const [stdout, stderr, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
      expect(code).toBe(0)
      expect(stdout).toBe("o".repeat(1024 * 1024 + 1))
      expect(stderr).toBe("e".repeat(1024 * 1024 + 1))
    } finally {
      child.kill()
      await child.exited
    }
  })

  test("reports a failed standby log write once to its callback and stderr error listener", async () => {
    const standbyModule = resolve(import.meta.dir, "../src/codex/codex-standby.ts")
    const out = join(root, "log-failure", "observed.json")
    const { bundle, log } = fakeBundle(
      "log-failure",
      `
        import { closeSync, writeFileSync } from "node:fs"
        import { installCodexStandbyLog } from ${JSON.stringify(standbyModule)}
        installCodexStandbyLog()
        let returned = false
        const observed = { callbacks: 0, errors: 0, callbackCode: null, errorCode: null, asynchronous: false }
        process.stderr.on("error", (error) => {
          observed.errors++
          observed.errorCode = error.code
          writeFileSync(${JSON.stringify(out)}, JSON.stringify(observed))
        })
        closeSync(process.stderr.fd)
        process.stderr.write("cannot write to the closed log\\n", (error) => {
          observed.callbacks++
          observed.callbackCode = error?.code
          observed.asynchronous = returned
        })
        returned = true
      `,
    )
    const child = spawnCodexEnvoyStandby(bundle, 4242, "start-time", log)
    try {
      const [code] = await once(child, "exit")
      expect(code).toBe(0)
      expect(JSON.parse(readFileSync(out, "utf8"))).toEqual({
        callbacks: 1,
        errors: 1,
        callbackCode: "EBADF",
        errorCode: "EBADF",
        asynchronous: true,
      })
    } finally {
      child.kill()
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
