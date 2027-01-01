import { afterEach, expect, jest, test } from "bun:test"
import { existsSync } from "node:fs"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http"
import { keyedLayer, keyInFlight } from "@legion/envoy-client/test/keyed-layer"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { codexDispatchClient, runDispatchCommand } from "../src/codex/codex-server"

const cwd = temporaryDirectory("codex-dispatch-limit")

afterEach(() => jest.useRealTimers(), 150_000)

test("the Codex accept client names its own deadline and reports a write still running", async () => {
  jest.useFakeTimers()
  const started = performance.now()
  const keys: string[] = []
  const fetchImpl = keyedLayer(async (_input, init) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "")
    return keyInFlight()
  }) as typeof fetch
  const client = codexDispatchClient(
    { enabled: true, url: "http://dispatch.test", credential: bearerCredential("secret") },
    DISPATCH_IN_PROCESS_DEADLINE_MS,
    fetchImpl,
  )
  let ended: { at: number; error?: unknown } | undefined
  const request = client
    .comment("DSP-1", {
      body: "Shipped.",
      actor: { kind: "session", id: "session-1" },
    })
    .then(
      () => {
        ended = { at: performance.now() - started }
      },
      (error: unknown) => {
        ended = { at: performance.now() - started, error }
      },
    )
  await turnsUntil("the write to end at the client's own deadline", () => ended !== undefined, {
    each: () => jest.advanceTimersByTime(1_000),
  })
  await request

  expect(ended?.at).toBe(DISPATCH_IN_PROCESS_DEADLINE_MS)
  expect(new Set(keys).size).toBe(1)
  expect(ended?.error).toBeInstanceOf(DispatchWriteUnsettledError)
  expect(ended?.error).toMatchObject({ key: keys[0], running: { told: true } })
})

test("the dispatch tool ends a command 13 min 20 s after its last output, not after its start", async () => {
  const script = join(cwd, "command.ts")
  await writeFile(
    script,
    `import { watch, writeFileSync } from "node:fs"
     const asked = Promise.withResolvers()
     watch(".", (_event, name) => name === "speak" && asked.resolve())
     writeFileSync("started", "")
     await asked.promise
     console.error("still uploading")
     setInterval(() => {}, 1_000)`,
  )
  jest.useFakeTimers()
  const limits = jest.spyOn(globalThis, "setTimeout")
  const started = performance.now()
  let ended: { at: number; output: string } | undefined
  void runDispatchCommand(script, [], "", { cwd, env: { PATH: "" } }).then(({ output }) => {
    ended = { at: performance.now() - started, output }
  })
  await turnsUntil("the command to start", () => existsSync(join(cwd, "started")))
  jest.advanceTimersByTime(13 * 60_000)
  const armed = limits.mock.calls.length
  await writeFile(join(cwd, "speak"), "")
  await turnsUntil("its output to start the limit again", () => limits.mock.calls.length > armed)
  jest.advanceTimersByTime(13 * 60_000)
  expect(ended).toBeUndefined()

  await turnsUntil("the tool to end the command", () => ended !== undefined, {
    each: () => jest.advanceTimersByTime(1_000),
  })
  expect(ended?.output).toBe("still uploading\ndispatch: stopped by SIGKILL\n")
  expect(ended?.at).toBeGreaterThanOrEqual(13 * 60_000 + 800_000)
})
