import { expect, test } from "bun:test"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { legionRoleStaysText } from "@legion/envoy-client/tool-contract"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import pkg from "../package.json" with { type: "json" }
import type { ChannelSession } from "../src/envoy-channel-server"
import { attachCodexEnvoyRole, codexRoleBindingPath } from "../src/legion/codex-role-binding"
import { startLegionClaim } from "../src/legion-claim"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { roleListener } from "./role-listener"

isolatePaneEnvironment()

const scratchState = useScratchState()

const SESSION = "019bff36-a138-7711-84e7-8179c908062e"
const INSTANCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90"

const REGISTER = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json")
const registered: Record<string, unknown> = JSON.parse(await readFile(REGISTER, "utf8"))
const GIVEN = String(registered["claimToken"])

type LegionClaims = (client: EnvoyClient, session: ChannelSession) => Promise<void>

const claimsInClaudeCode: LegionClaims = async (client, session) => {
  const configDir = scratchState()
  const project = join(configDir, "projects", "-work")
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), "{}\n")
  const answer = (async (input) => {
    const { pathname } = new URL(input.toString())
    if (pathname.endsWith("/claims/register")) return Response.json(registered)
    return new Response(null, { status: 204 })
  }) as typeof fetch
  const { claimed } = startLegionClaim({
    pane: {
      daemonUrl: "http://daemon.test",
      bootToken: fixtureSecret("boot"),
      configDir,
      launcherSaves: false,
    },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: daemonContract(pkg, import.meta.dir),
      fetch: answer,
    }),
    client,
    clientInstanceID: INSTANCE,
    session,
    signal: new AbortController().signal,
    log: () => undefined,
    stop: () => undefined,
    onFirstTurn: (claim) => claim(),
    env: {},
    pollMs: 5,
  })
  await claimed
}

const claimsInCodex: LegionClaims = async (client, session) => {
  const marker = join(scratchState(), "thread.json")
  const writePrivate = (file: string, content: object): Promise<void> =>
    writeFile(file, JSON.stringify(content), { mode: 0o600 })
  await writePrivate(marker, { threadId: SESSION, transcriptPath: `${marker}l` })
  await writePrivate(codexRoleBindingPath(marker), { threadId: SESSION, claimToken: GIVEN })
  await attachCodexEnvoyRole({
    marker,
    sessionID: () => SESSION,
    ended: () => false,
    client,
    clientInstanceID: INSTANCE,
    session,
    signal: new AbortController().signal,
    timeoutMs: 5_000,
    log: () => undefined,
  })
}

test.each([
  ["Claude Code", claimsInClaudeCode],
  ["Codex", claimsInCodex],
] as const)(
  "the role that Legion gives a %s agent replaces the agent's own, and no request for another role is sent",
  async (_, legionClaims) => {
    const listener = roleListener(SESSION)
    const { session, take } = await listener.start(scratchState(), INSTANCE)
    try {
      await take("architect")
      await legionClaims(listener.client, session)
      const moved = ["ask architect", `ask ${GIVEN}`, `give back architect of ${INSTANCE}`]
      expect(listener.calls).toEqual(moved)

      await expect(take("reviewer")).rejects.toThrow(legionRoleStaysText(GIVEN))
      expect(listener.calls).toEqual(moved)
      expect(listener.holders()).toEqual({ [GIVEN]: INSTANCE })
      expect(session.role()).toBe("held")

      expect(await take(GIVEN)).not.toHaveProperty("released")
      expect(listener.calls).toEqual([...moved, `ask ${GIVEN}`])
    } finally {
      await session.shutdown()
    }
  },
)
