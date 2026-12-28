import { expect, test } from "bun:test"
import { join } from "node:path"
import { until } from "@legion/test-fixtures/wait"
import plugin from "../codex/.codex-plugin/plugin.json" with { type: "json" }
import { dispatchCommandEnv } from "../src/codex/codex-server"
import { codexTurnAsk } from "../src/legion/codex-role-binding"
import { paneDaemonClient } from "../src/legion-claim"
import { startLifecycle } from "./codex-lifecycle-fixture"
import { codexRoleFixture, registration, threadId } from "./codex-role-fixture"

const { scratch } = codexRoleFixture()

function turnAsks() {
  const bodies: Record<string, unknown>[] = []
  let start = false
  return {
    bodies,
    allow: () => {
      start = true
    },
    route: (body: unknown) => {
      bodies.push(body as Record<string, unknown>)
      return Response.json({ start })
    },
  }
}

const claimed = {
  claimToken: registration.claimToken,
  sessionId: threadId,
  secret: registration.secret,
}

test("a claimed Codex worker's phase reminder asks the daemon first: none is queued while the daemon holds the turn, and one is queued when it answers start", async () => {
  const daemon = turnAsks()
  let queuedAtSecondAsk: boolean | undefined
  const home = scratch()
  await using role = await startLifecycle(
    home,
    {
      "turn-ask": async (body) => {
        if (daemon.bodies.length === 1) {
          queuedAtSecondAsk = await Bun.file(role.queuedReminder).exists()
          daemon.allow()
        }
        return daemon.route(body)
      },
    },
    { env: { LEGION_STALL_REMINDER_MS: "25" } },
  )
  await role.send(
    { event: "turn-started", text: "Implement the change." },
    { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
  )
  const reminder = await until("the phase reminder to reach the native queue", async () => {
    const queued = Bun.file(role.queuedReminder)
    return (await queued.exists()) && queued.text()
  })
  expect(reminder).toContain("the implementation still owed")
  expect(queuedAtSecondAsk).toBe(false)
  expect(daemon.bodies).toEqual([
    { ...claimed, ask: expect.stringMatching(/^reminder:/) },
    { ...claimed, ask: daemon.bodies[0]?.["ask"] },
  ])
}, 60_000)

test("the Codex envoy server's turn ask reads the worker's claim with the role's checks: it posts the claim's token and secret, asks nothing without a claim file, and refuses a claim of another launch", async () => {
  const daemon = turnAsks()
  await using role = await startLifecycle(scratch(), { "turn-ask": daemon.route })
  await role.handled()
  const gate = (env: Readonly<Record<string, string | undefined>>) =>
    codexTurnAsk({ env, session: threadId, thread: threadId, daemon: paneDaemonClient })

  expect(gate({ ...role.env, LEGION_DAEMON_URL: undefined })).toBeUndefined()
  const claimedGate = gate(role.env)
  if (claimedGate === undefined) throw new Error("a claimed Codex worker's env built no turn ask")
  expect(claimedGate.session).toBe(threadId)
  expect(await claimedGate.askTurn("evt-held")).toBe(false)
  await claimedGate.forgetTurn("evt-held")
  expect(daemon.bodies).toEqual([
    { ...claimed, ask: "evt-held" },
    { ...claimed, ask: "evt-held", forget: true },
  ])

  const claimFile = role.env.LEGION_CODEX_CLAIM_FILE
  const unclaimed = gate({
    ...role.env,
    LEGION_CODEX_CLAIM_FILE: join(claimFile, "..", "none.json"),
  })
  expect(await unclaimed?.askTurn("evt-unclaimed")).toBe(true)
  const otherLaunch = gate({ ...role.env, LEGION_GENERATION: String(registration.generation + 1) })
  await expect(otherLaunch?.askTurn("evt-other")).rejects.toThrow(
    "The ready Codex claim belongs to a different thread or launch",
  )
  expect(daemon.bodies).toHaveLength(2)
}, 60_000)

test("the Codex envoy server receives the daemon URL and the claim's files, and the dispatch tool's commands receive no claim file", () => {
  expect(plugin.mcpServers.envoy.env_vars).toEqual(
    expect.arrayContaining([
      "LEGION_BOOT_TOKEN_FILE",
      "LEGION_CODEX_CLAIM_FILE",
      "LEGION_DAEMON_URL",
      "LEGION_GENERATION",
      "LEGION_ISSUE",
    ]),
  )
  const env = dispatchCommandEnv(
    {
      PATH: "/usr/bin",
      LEGION_BOOT_TOKEN_FILE: "/private/boot",
      LEGION_CODEX_CLAIM_FILE: "/private/claim.json",
      LEGION_DAEMON_URL: "http://127.0.0.1:1",
    },
    { home: "/codex-home", sessionId: threadId, configFilePath: null },
  )
  expect(env["LEGION_BOOT_TOKEN_FILE"]).toBeUndefined()
  expect(env["LEGION_CODEX_CLAIM_FILE"]).toBeUndefined()
  expect(env["LEGION_DAEMON_URL"]).toBe("http://127.0.0.1:1")
})
