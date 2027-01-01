import { expect, spyOn, test } from "bun:test"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http"
import { keyedLayer, keyInFlight } from "@legion/envoy-client/test/keyed-layer"
import { codexDispatchClient } from "../src/codex/codex-server"

test("the Codex accept client names its own deadline and reports a write still running", async () => {
  const keys: string[] = []
  const fetchImpl = keyedLayer(async (_input, init) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "")
    return keyInFlight()
  }) as typeof fetch
  const active = {
    enabled: true,
    url: "http://dispatch.test",
    credential: bearerCredential("secret"),
  } as const
  const timeout = spyOn(AbortSignal, "timeout")
  try {
    codexDispatchClient(active, DISPATCH_IN_PROCESS_DEADLINE_MS, fetchImpl)
    expect(timeout.mock.calls).toEqual([[DISPATCH_IN_PROCESS_DEADLINE_MS]])
    const client = codexDispatchClient(active, 1_000, fetchImpl)
    const deadline = timeout.mock.results.at(-1)?.value as AbortSignal
    expect(timeout.mock.calls.at(-1)).toEqual([1_000])
    expect(deadline.aborted).toBe(false)

    const error: unknown = await client
      .comment("DSP-1", {
        body: "Shipped.",
        actor: { kind: "session", id: "session-1" },
      })
      .catch((error: unknown) => error)

    expect(deadline.aborted).toBe(true)
    expect(deadline.reason).toHaveProperty("name", "TimeoutError")
    expect(new Set(keys).size).toBe(1)
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError)
    expect(error).toMatchObject({ key: keys[0], running: { told: true } })
  } finally {
    timeout.mockRestore()
  }
})
