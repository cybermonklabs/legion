import { expect, test } from "bun:test"
import { createHash, randomUUID } from "node:crypto"
import { quiet, settled, until } from "@legion/test-fixtures/wait"
import {
  bridgeBinary,
  goalHarness,
  ISSUE,
  OBJECTIVE,
  pinnedClaude,
  STALE_ASK,
} from "./goal-claude-harness"

const claude = pinnedClaude()
const setup = goalHarness(claude)
const SILENCE_MS = 600_000
const REMINDER = "Before you end this turn, check the old asks"

test("c-box-turns stale-ask control: the same bridge wake continues a non-architect's turn", async () => {
  const f = await setup({ bridge: bridgeBinary() })
  const host = f.launch(["--session-id", f.session])
  await host.prompt("Establish a non-architect bridge session.")
  await f.ready()
  f.data.staleAsk = true
  const beforeTurn = host.completed()
  const beforeRequest = f.turns.length
  await f.wake("non-architect-control-wake", 1)
  await host.after(beforeTurn)
  const requests = f.turns.slice(beforeRequest)
  expect(requests).toHaveLength(2)
  expect(requests[0]?.join("\n")).toContain("non-architect-control-wake")
  expect(requests[1]?.some((text) => text.includes(REMINDER) && text.includes(STALE_ASK))).toBe(
    true,
  )
  await host.stop()
})

test("the pinned Claude architect reads the launch issue and does not turn a goal stop into a turn", async () => {
  const f = await setup({ bridge: bridgeBinary(), architect: true })
  f.data.holdClaim = true
  const host = f.launch(["--session-id", f.session])
  try {
    await f.ready({ beforeClaim: true })
    await until("the startup read of the still-missing launch goal", () =>
      f.goalReads.includes(`/api/v2/issues/${ISSUE}/goal`),
    )
    await f.goalEvent("goal.stopped", {
      stopped_by: { kind: "user", id: "owner@example.test" },
      open_item_ids: ["item-first-item"],
      at: new Date().toISOString(),
    })
    expect(f.turns).toHaveLength(0)
    expect(host.started()).toBe(0)
  } finally {
    f.releaseClaim()
  }
  await f.ready()
  await host.prompt("Read the architect's goal created after startup.")
  expect(f.turns[0]?.join("\n")).toContain(OBJECTIVE)
  f.data.staleAsk = true
  const beforeWake = f.turns.length
  const beforeWakeEnd = host.completed()
  await f.wake("architect-role-forwarded-wake", 2)
  await host.after(beforeWakeEnd)
  expect(f.turns).toHaveLength(beforeWake + 1)
  expect(
    f.turns[beforeWake]?.some(
      (text) => text.includes("architect-role-forwarded-wake") && text.includes(OBJECTIVE),
    ),
  ).toBe(true)
  f.data.staleAsk = false

  const before = f.turns.length
  await f.goalEvent("goal.stopped", {
    stopped_by: { kind: "user", id: "owner@example.test" },
    open_item_ids: ["item-first-item"],
    at: new Date().toISOString(),
  })
  const marker = randomUUID()
  await host.prompt(`A deliberate prompt after goal stop ${marker}.`)
  expect(f.turns).toHaveLength(before + 1)
  expect(f.turns[before]?.join("\n")).toContain(marker)
  await host.stop()
})

function nativeWakeUuid(session: string, wake: string): string {
  const urlNamespace = Buffer.from("6ba7b8119dad11d180b400c04fd430c8", "hex")
  const wireWakeId = `goal.wake:${JSON.stringify([session, wake])}`
  const bytes = createHash("sha1")
    .update(urlNamespace)
    .update(`legion:dispatch:goal.wake:${session}:${wireWakeId}`)
    .digest()
    .subarray(0, 16)
  bytes.writeUInt8((bytes.readUInt8(6) & 0x0f) | 0x50, 6)
  bytes.writeUInt8((bytes.readUInt8(8) & 0x3f) | 0x80, 8)
  const hex = bytes.toString("hex")
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

test("a native Claude bridge wake retains its accepted UUID and dedupes after resume without the Envoy ledger", async () => {
  const f = await setup({ bridge: bridgeBinary() })
  const original = f.launch(["--session-id", f.session])
  await original.prompt("Establish the wake recipient.")
  await f.ready()
  const wake = "bridge-wake-before-restart"
  const before = original.completed()
  await f.wake(wake, 1)
  await original.after(before)
  const uuid = await f.wakeTranscript(wake)
  expect(uuid).toBe(nativeWakeUuid(f.session, wake))
  await original.stop()
  f.resetReplay()

  const resumed = f.launch(["--resume", f.session])
  await f.ready()
  await resumed.prompt("Verify this is the resumed native session.")
  const beforeReplay = resumed.started()
  const beforeRequest = f.turns.length
  await f.wake(wake, 1)
  expect(resumed.started()).toBe(beforeReplay)
  expect(f.turns).toHaveLength(beforeRequest)

  const next = "a-distinct-bridge-wake"
  const beforeDistinct = resumed.completed()
  await f.wake(next, 2)
  await resumed.after(beforeDistinct)
  expect(resumed.started()).toBe(beforeReplay + 1)
  expect(f.turns).toHaveLength(beforeRequest + 1)
  expect(f.turns[beforeRequest]?.join("\n")).toContain(next)
  expect(await f.wakeTranscript(next)).toBe(nativeWakeUuid(f.session, next))
  await resumed.stop()
})

test("a wake in a busy terminal starts a separate Claude provider request", async () => {
  const f = await setup()
  const host = f.launch(["--session-id", f.session])
  await host.prompt("Establish the terminal.")
  await f.ready()
  const first = f.turns.length
  const beforeTurn = host.completed()
  const release = f.holdModelReply()
  const busy = host.prompt("Hold this model request open.")
  const reads = f.goalReads.length
  let wake: Promise<void> | undefined
  try {
    await settled("the running terminal provider request", f.nextRequestAfter(first))
    wake = f.wake("wake-while-terminal-busy", 2)
    void wake.catch(() => undefined)
    await until("the busy terminal's goal items read", () => f.goalReads.length > reads + 1)
  } finally {
    release()
  }
  await Promise.all([busy, wake])
  await host.after(beforeTurn + 1)
  expect(f.turns).toHaveLength(first + 2)
  expect(
    f.turns[first + 1]?.some(
      (text) => text.includes("wake-while-terminal-busy") && text.includes(OBJECTIVE),
    ),
  ).toBe(true)
  await f.wakeTranscript("wake-while-terminal-busy")
  await host.stop()
})

test("a terminal wake is taken once after resume with only its native transcript", async () => {
  const f = await setup()
  const wake = "terminal-wake-before-receipt"
  const next = "a-distinct-terminal-wake"
  const original = f.launch(["--session-id", f.session])
  await original.prompt("Establish a terminal conversation.")
  await f.ready()
  const before = original.completed()
  await f.wake(wake, 1)
  await original.after(before)
  await f.wakeTranscript(wake)
  await original.stop()
  // Copy the accepted row, not the mod's store or Envoy's delivery ledger.
  await f.resumeTranscriptOnly()

  const resumed = f.launch(["--resume", f.session])
  await resumed.prompt("Confirm the native terminal resumed.")
  await f.ready()
  const beforeReplay = resumed.completed()
  const beforeRequest = f.turns.length
  await f.wake(wake, 1)
  await f.wake(next, 2)
  await resumed.after(beforeReplay)
  expect(f.turns).toHaveLength(beforeRequest + 1)
  expect(f.turns[beforeRequest]?.join("\n")).toContain(next)
  expect(resumed.completed()).toBe(beforeReplay + 1)
  await resumed.stop()
})

test("c-box-turns: the Claude architect takes one real bridge wake and starts no turn for ten minutes", async () => {
  const f = await setup({ bridge: bridgeBinary(), architect: true })
  const host = f.launch(["--session-id", f.session])
  await host.prompt("Establish the architect claim before the wake.")
  await f.ready()
  f.data.staleAsk = true
  const beforeTurn = host.completed()
  const beforeRequest = f.turns.length
  const beforeAsk = f.askReads.length
  const beforeStart = host.started()
  await f.wake("architect-one-wake", 1)
  await host.after(beforeTurn)
  const turn = f.turns[beforeRequest]
  expect(
    turn?.some((text) => text.includes("architect-one-wake") && text.includes(OBJECTIVE)),
  ).toBe(true)
  expect(f.turns).toHaveLength(beforeRequest + 1)
  expect(f.askReads).toHaveLength(beforeAsk)
  await f.wake("architect-one-wake", 1)

  const began = performance.now()
  const unsolicited = {
    async *[Symbol.asyncIterator]() {
      const first = await Promise.race([
        host.exited.then((code) => ({ exitCode: code })),
        f.nextRequestAfter(beforeRequest + 1),
      ])
      yield first
    },
  }
  await quiet(
    "a Claude provider request or bridge exit",
    unsolicited,
    SILENCE_MS,
    "Dispatch sends no new wake after the repeated copy of the one wake",
  )
  host.live()
  expect(host.completed()).toBe(beforeTurn + 1)
  expect(host.started()).toBe(beforeStart + 1)
  expect(f.turns).toHaveLength(beforeRequest + 1)
  console.log(
    `One Claude architect wake and no further model request in ${Math.round(performance.now() - began)} ms`,
  )
  await host.stop()
})
