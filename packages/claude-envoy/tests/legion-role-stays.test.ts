import { expect, spyOn, test } from "bun:test"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { heldRoleText, legionRoleStaysText } from "@legion/envoy-client/tool-contract"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import pkg from "../package.json" with { type: "json" }
import type { ChannelSession } from "../src/envoy-channel-server"
import {
  attachCodexEnvoyRole,
  type CodexRoleAttachmentDeps,
  codexRoleAttachment,
  codexRoleBindingPath,
} from "../src/legion/codex-role-binding"
import { startLegionClaim } from "../src/legion-claim"
import { useScratchState, waitFor } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { roleListener } from "./role-listener"

isolatePaneEnvironment()

const scratchState = useScratchState()

const SESSION = "019bff36-a138-7711-84e7-8179c908062e"
const INSTANCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
const SUCCESSOR = "0f9e8d7c6b5a49382716a5b4c3d2e1f0"

const REGISTER = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json")
const registered: Record<string, unknown> = JSON.parse(await readFile(REGISTER, "utf8"))
const GIVEN = String(registered["claimToken"])

type LegionClaims = (
  client: EnvoyClient,
  session: ChannelSession,
  ended?: () => boolean,
) => Promise<void>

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

const codexAttachment = async (
  client: EnvoyClient,
  session: ChannelSession,
  ended: () => boolean,
): Promise<CodexRoleAttachmentDeps> => {
  const marker = join(scratchState(), "thread.json")
  const writePrivate = (file: string, content: object): Promise<void> =>
    writeFile(file, JSON.stringify(content), { mode: 0o600 })
  await writePrivate(marker, { threadId: SESSION, transcriptPath: `${marker}l` })
  await writePrivate(codexRoleBindingPath(marker), { threadId: SESSION, claimToken: GIVEN })
  return {
    marker,
    sessionID: () => SESSION,
    ended,
    client,
    clientInstanceID: INSTANCE,
    session,
    signal: new AbortController().signal,
    timeoutMs: 5_000,
    log: () => undefined,
  }
}

const claimsInCodex: LegionClaims = async (client, session, ended = () => false) => {
  await attachCodexEnvoyRole(await codexAttachment(client, session, ended))
}

const HOSTS = [
  ["Claude Code", claimsInClaudeCode],
  ["Codex", claimsInCodex],
] as const

test.each(HOSTS)(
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

test.each(HOSTS)(
  "a %s agent that is killed before its record names Legion's role has that role alone in the next process",
  async (_, legionClaims) => {
    const stateDirectory = scratchState()
    const listener = roleListener(SESSION)
    const killed = await listener.start(stateDirectory, INSTANCE)
    await killed.take("architect")
    const granted = listener.cutAt("answer", GIVEN)
    const claiming = Promise.allSettled([legionClaims(listener.client, killed.session)])
    await Promise.race([granted, claiming])
    expect(listener.holders()).toEqual({ architect: INSTANCE, [GIVEN]: INSTANCE })

    const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
    try {
      expect(listener.holders()).toEqual({ [GIVEN]: INSTANCE })
      listener.lapse(INSTANCE)
      await waitFor(async () => next.session.role() === "held", "the next process to hold a role")
      expect(listener.holders()).toEqual({ [GIVEN]: SUCCESSOR })
      const told = () => next.notices.filter((notice) => notice.includes("architect"))
      await waitFor(async () => told().length > 0, "a line on the roles")
      expect(told()).toEqual([expect.stringContaining(heldRoleText(GIVEN, "architect"))])
    } finally {
      await next.session.shutdown()
      listener.endCuts()
      await claiming
      await killed.session.shutdown()
    }
  },
)

test.each(HOSTS)(
  "a role that a %s agent gets after Legion set its own is given back, and the agent hears that Legion's stays",
  async (_, legionClaims) => {
    const listener = roleListener(SESSION)
    const { session, take } = await listener.start(scratchState(), INSTANCE, { heartbeatMs: 25 })
    const registering = spyOn(session, "ensureRegistered")
    try {
      await take("architect")
      const granted = listener.cutAt("answer", "reviewer")
      const asked = take("reviewer")
      asked.catch(() => undefined)
      await Promise.race([granted, asked])
      const claiming = Promise.allSettled([legionClaims(listener.client, session)])
      await waitFor(async () => registering.mock.calls.length > 0, "Legion's claim to begin")
      await listener.heartbeats()
      listener.resume()
      await Promise.allSettled([asked, claiming])
      expect(listener.holders()).toEqual({ [GIVEN]: INSTANCE })
      expect(session.role()).toBe("held")
      await expect(asked).rejects.toThrow(legionRoleStaysText(GIVEN))
    } finally {
      listener.endCuts()
      await session.shutdown()
    }
  },
)

test("a role of Legion that the listener grants once the Codex thread has ended is given back, and the agent keeps its own", async () => {
  const listener = roleListener(SESSION)
  const { session, take } = await listener.start(scratchState(), INSTANCE)
  try {
    await take("architect")
    let hasEnded = false
    const granted = listener.cutAt("answer", GIVEN)
    const claiming = Promise.allSettled([claimsInCodex(listener.client, session, () => hasEnded)])
    await Promise.race([granted, claiming])
    hasEnded = true
    listener.resume()
    await claiming
    expect(listener.holders()).toEqual({ architect: INSTANCE })
    expect(session.role()).toBe("held")
  } finally {
    listener.endCuts()
    await session.shutdown()
  }
})

test("a Codex thread that is resumed while Legion's role, granted after its end, is given back claims it once more", async () => {
  const listener = roleListener(SESSION)
  const { session, take } = await listener.start(scratchState(), INSTANCE)
  try {
    await take("architect")
    let hasEnded = false
    const attach = codexRoleAttachment(
      await codexAttachment(listener.client, session, () => hasEnded),
    )
    const granted = listener.cutAt("answer", GIVEN)
    const first = attach()
    await Promise.race([granted, first])
    hasEnded = true
    const givingBack = listener.cutAt("give back", GIVEN)
    listener.resume()
    await Promise.race([givingBack, first])
    hasEnded = false
    const resumed = [attach(), attach()]
    listener.resume()
    await Promise.all([first, ...resumed])
    expect(listener.holders()).toEqual({ [GIVEN]: INSTANCE })
    expect(session.role()).toBe("held")
    expect(listener.calls.filter((call) => call === `ask ${GIVEN}`)).toHaveLength(2)
  } finally {
    listener.endCuts()
    await session.shutdown()
  }
})

test.each(HOSTS)(
  "a role that a %s agent asked for without an answer is not given back once Legion claims it",
  async (_, legionClaims) => {
    const listener = roleListener(SESSION)
    const { session, take } = await listener.start(scratchState(), INSTANCE, { heartbeatMs: 25 })
    await take("architect")
    listener.silence(GIVEN, "answer lost")
    await expect(take(GIVEN)).rejects.toThrow("the listener did not answer")
    listener.answerAgain()
    const granted = listener.cutAt("answer", GIVEN)
    const claiming = Promise.allSettled([legionClaims(listener.client, session)])
    try {
      await Promise.race([granted, claiming])
      await listener.heartbeats()
      expect(listener.holders()).toEqual({ architect: INSTANCE, [GIVEN]: INSTANCE })
    } finally {
      listener.endCuts()
      await claiming
      await session.shutdown()
    }
  },
)

test.each(HOSTS)(
  "a %s agent that Legion's role is refused keeps its own, and the next process asks for that one alone",
  async (_, legionClaims) => {
    const stateDirectory = scratchState()
    const listener = roleListener(SESSION)
    const first = await listener.start(stateDirectory, INSTANCE)
    await first.take("architect")
    listener.give(GIVEN, { session: "ses_other", instance: "other-process" })
    await Promise.allSettled([legionClaims(listener.client, first.session)])
    expect(listener.calls).toEqual(["ask architect", `ask ${GIVEN}`])

    listener.lapse(INSTANCE)
    const next = await listener.start(stateDirectory, SUCCESSOR)
    try {
      expect(listener.calls.slice(2)).toEqual(["ask architect"])
      expect(listener.holders()).toEqual({ architect: SUCCESSOR, [GIVEN]: "other-process" })
    } finally {
      await next.session.shutdown()
      await first.session.shutdown()
    }
  },
)
