import { afterEach, expect, jest, test } from "bun:test"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http"
import { keyedLayer, keyInFlight } from "@legion/envoy-client/test/keyed-layer"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { codexDispatchClient } from "../src/codex/codex-server"

afterEach(() => jest.useRealTimers(), 150_000)

// The Codex accept client names its budget as its own deadline: a write Dispatch is still running
// at its end is then answered as still running, naming its key, rather than as a failure or held
// for Dispatch's whole run window.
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
