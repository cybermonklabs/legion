import { afterEach, expect, jest, test } from "bun:test"
import { join } from "node:path"
import { ASK_COMPARISON_WAIT_MS } from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http"
import { keyedLayer, keyInFlight } from "@legion/envoy-client/test/keyed-layer"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { codexDispatchClient, runDispatchCommand } from "../src/codex/codex-server"

const directory = temporaryDirectory("codex-dispatch-comparison")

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

test("a command that waited for a comparison keeps all its other time in the Codex tool", async () => {
  const script = join(directory, "created-when-told.ts")
  const told = join(directory, "told")
  await Bun.write(
    script,
    `while (!(await Bun.file(${JSON.stringify(told)}).exists())) await Bun.sleep(5)
console.log("Asked")
`,
  )
  const otherTime =
    2 * DISPATCH_TOOL_DEADLINE_MS +
    DISPATCH_WRITE_RETRY.runWithinMs +
    DISPATCH_WRITE_RETRY.silenceMs
  jest.useFakeTimers()
  const run = runDispatchCommand(script, [], "", { cwd: directory, env: {} })
  jest.advanceTimersByTime(ASK_COMPARISON_WAIT_MS + otherTime - 1)
  jest.useRealTimers()
  await Bun.write(told, "")

  expect(await run).toEqual({ code: 0, output: "Asked\n" })
})

test("a long answer of a command keeps every character in the Codex tool", async () => {
  const script = join(directory, "long-answer.ts")
  const characters = 200_000
  await Bun.write(script, `process.stdout.write("\u2026".repeat(${characters}))\n`)
  const { code, output } = await runDispatchCommand(script, [], "", { cwd: directory, env: {} })
  expect({
    code,
    length: output.length,
    broken: output.split("\uFFFD").length - 1,
  }).toEqual({ code: 0, length: characters, broken: 0 })
})
