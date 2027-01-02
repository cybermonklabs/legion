import { afterEach, beforeEach, describe, expect, setDefaultTimeout, test } from "bun:test"
import { randomBytes } from "node:crypto"
import { writeFileSync } from "node:fs"
import * as path from "node:path"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { collected, exitBeforeTheGuard, ROW_GUARD_MS, rowStarted } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"
import { unresolvedNames } from "./unresolved-names"

const servers: { stop: (closeActive?: boolean) => void }[] = []
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true)
})
const tempDir = temporaryDirectories("envoy-send-url")
const preloadDir = temporaryDirectories("envoy-send-url-preload", { root: bunModuleRoot() })
const command = path.join(import.meta.dir, "..", "bin", "envoy-send.ts")

beforeEach(rowStarted)
setDefaultTimeout(ROW_GUARD_MS)

async function send(
  url: string,
  preload?: string,
): Promise<{ ended: string; exitCode: number; stderr: string; stdout: string }> {
  const home = tempDir()
  const config = path.join(home, "envoy.json")
  writeFileSync(
    config,
    JSON.stringify({ envoy: { enabled: true, url }, dispatch: { enabled: false } }),
  )
  const preloading = preload === undefined ? [] : ["--preload", preload]
  const child = Bun.spawn([process.execPath, ...preloading, command, "ses_target", "hello"], {
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: home,
      TMPDIR: home,
      ENVOY_CONFIG_FILE: config,
      ENVOY_SEND_WAIT_MS: "0",
      ...NO_TRANSPILER_CACHE,
    },
    stdout: "pipe",
    stderr: "pipe",
  })
  const stdout = collected(child.stdout)
  const stderr = collected(child.stderr)
  const exitCode = await exitBeforeTheGuard(
    child,
    "envoy-send",
    () =>
      `it wrote ${JSON.stringify(stdout.text())} to stdout, ${JSON.stringify(stderr.text())} to stderr`,
  )
  const ended = child.signalCode === null ? `exit ${exitCode}` : `signal ${child.signalCode}`
  return { ended, exitCode, stderr: await stderr.ended, stdout: await stdout.ended }
}

describe("envoy-send's failure line names no part of the listener URL's user info", () => {
  test("a listener that answers 401", async () => {
    const user = `u${randomBytes(6).toString("hex")}`
    const password = `p${randomBytes(8).toString("hex")}`
    const seen: string[] = []
    const server = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      fetch: (request) => {
        seen.push(request.headers.get("authorization") ?? "")
        return new Response("unauthorized", { status: 401 })
      },
    })
    servers.push(server)
    const { ended, exitCode, stderr } = await send(`http://${user}:${password}@${server.url.host}`)
    expect(
      seen.length,
      `the send ended (${ended}) without reaching the listener: ${stderr}`,
    ).toBeGreaterThan(0)
    expect(exitCode).toBe(1)
    expect(stderr).toContain("Claude Envoy send failed")
    expect(stderr).not.toContain(user)
    expect(stderr).not.toContain(password)
  })

  test("a password with an `@` in it", async () => {
    const secret = `s${randomBytes(8).toString("hex")}`
    const names = await unresolvedNames(preloadDir())
    const { exitCode, stderr } = await send(`http://user:p@ss${secret}.invalid`, names.preload)
    const asked = await names.asked()
    expect(asked.length).toBeGreaterThan(0)
    expect(asked.filter((name) => name !== `ss${secret}.invalid`)).toEqual([])
    expect(exitCode).toBe(1)
    expect(stderr).toContain("Claude Envoy send failed")
    expect(stderr).not.toContain(secret)
  })
})
