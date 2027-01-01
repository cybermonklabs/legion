import { expect, test } from "bun:test"
import { clockDelay } from "@legion/envoy-client/native/clock"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import { settled, until } from "@legion/test-fixtures/wait"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { claudeTurnStopParts } from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"

test("without records, a silent terminal's unread-message read keeps the bound that its caller gives", async () => {
  const clock = manualClock({ start: 0 })
  const bounds: (number | undefined)[] = []
  const terminal = modSession({
    link: {
      connected: () => true,
      async request<N extends ModCallName>(
        call: N,
        _args: ModCallArguments[N],
        options?: { readonly timeoutMs?: number },
      ): Promise<ModCallResults[N]> {
        if (call !== "session.state") throw new Error(`unexpected mod call: ${call}`)
        bounds.push(options?.timeoutMs)
        await clockDelay(clock, options?.timeoutMs ?? 0, {
          name: "unanswered state request",
          owner: "state-read",
        })
        throw new Error("the mod did not answer")
      },
    },
    warn: () => undefined,
  })
  const input = claudeTurnStopParts.stopInput({
    options: {
      claudeStop: {
        inboxSocket: undefined,
        stopSocket: undefined,
        tmux: {
          mod: terminal,
          pane: { verify: async () => undefined, key: async () => false },
        },
      },
    },
    terminalMod: terminal,
  })
  expect(input.bridgeQueue).toBe(false)
  const read = input.unreadPersonMessages
  if (read === undefined) throw new Error("the terminal has no unread-message reader")
  let refusal: unknown
  const waiting = read(2_000).catch((error: unknown) => {
    refusal = error
  })
  await until("the terminal state request", () => bounds.length > 0)
  expect(bounds).toEqual([2_000])
  await clock.advance(1_999)
  expect(refusal).toBeUndefined()
  await clock.advance(2_000)
  await settled("the unread-message read refusing at its caller's bound", waiting)
  expect(refusal).toEqual(new Error("the mod did not answer"))
})
