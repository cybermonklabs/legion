import { afterEach, beforeEach, expect, jest, setDefaultTimeout, spyOn, test } from "bun:test"
import { mkdir, mkdtemp, readFile, rm, stat, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { SESSION_HEARTBEAT_MS, SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher"
import {
  createEnvoyClient,
  type SetRoleInput,
  type SetRoleResult,
} from "@legion/envoy-client/transport"
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import { settled } from "@legion/test-fixtures/wait"
import pkg from "../package.json" with { type: "json" }
import type { RoleRegainHook } from "../src/envoy-channel-server"
import {
  type Delay,
  endPane,
  type LegionClaim,
  legionPane,
  logLegion,
  paneDaemonClient,
  SAVED_MARKER_SUFFIX,
  startLegionClaim,
  stopPane,
  waitForTranscript,
} from "../src/legion-claim"
import { ROLE_CLAIM_RETRY_MS, ROLE_CLAIM_WAIT_MS } from "../src/legion-role-claim"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

setDefaultTimeout(HANG_GUARD_MS)
beforeEach(() => useRowGuard(HANG_GUARD_MS))

const SESSION = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"
const INSTANCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
const firstTurnNow = (started: () => void): void => {
  started()
}
const scratch: string[] = []
afterEach(async () => {
  jest.useRealTimers()
  for (const dir of scratch.splice(0)) await rm(dir, { recursive: true, force: true })
})

async function tempDir(): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "claude-envoy-legion-claim-"))
  scratch.push(dir)
  return dir
}

async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

const registeredClaim = await daemonFixture("register.json")
const registeredController = await daemonFixture("register-controller.json")

interface Posted {
  readonly path: string
  readonly body: Record<string, unknown>
}

function daemonAnswering(answer: (path: string) => Response): {
  readonly posted: Posted[]
  readonly fetch: typeof fetch
} {
  const posted: Posted[] = []
  const stub = (async (input, init) => {
    const path = new URL(input.toString()).pathname
    posted.push({ path, body: JSON.parse(String(init?.body)) })
    return answer(path)
  }) as typeof fetch
  return { posted, fetch: stub }
}

test("a session with no boot token is no Legion pane", async () => {
  expect(await legionPane({ LEGION_DAEMON_URL: "http://daemon.test" })).toBeUndefined()
  expect(await legionPane({ LEGION_BOOT_TOKEN: " " })).toBeUndefined()
})

// If this test fails because it is brittle, delete it.
test("a Legion pane reads its boot token from the file the daemon named, and needs its address and directory", async () => {
  const dir = await tempDir()
  const tokenFile = join(dir, "boot")
  const bootToken = fixtureSecret("boot")
  await writeFile(tokenFile, `${bootToken}\n`)
  expect(
    await legionPane({
      LEGION_BOOT_TOKEN_FILE: tokenFile,
      LEGION_BOOT_TOKEN: "ignored",
      LEGION_DAEMON_URL: "http://daemon.test",
      CLAUDE_CONFIG_DIR: dir,
    }),
  ).toEqual({
    daemonUrl: "http://daemon.test",
    bootToken,
    configDir: dir,
    launcherSaves: false,
  })
  await expect(legionPane({ LEGION_BOOT_TOKEN: "t", CLAUDE_CONFIG_DIR: dir })).rejects.toThrow(
    "LEGION_DAEMON_URL is required for Legion",
  )
  await expect(
    legionPane({ LEGION_BOOT_TOKEN: "t", LEGION_DAEMON_URL: "http://daemon.test" }),
  ).rejects.toThrow("CLAUDE_CONFIG_DIR is required for Legion")
  await expect(
    legionPane({
      LEGION_BOOT_TOKEN_FILE: join(dir, "missing"),
      LEGION_DAEMON_URL: "http://daemon.test",
      CLAUDE_CONFIG_DIR: dir,
    }),
  ).rejects.toThrow("LEGION_BOOT_TOKEN_FILE")
})

test("the transcript wait answers the file Claude Code wrote under any project, and stops when aborted", async () => {
  const configDir = await tempDir()
  const aborted = new AbortController()
  const waiting = waitForTranscript(configDir, SESSION, aborted.signal, 5)
  aborted.abort()
  await expect(waiting).rejects.toThrow()
  const file = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
  await mkdir(join(configDir, "projects", "-work"), { recursive: true })
  await writeFile(file, "{}\n")
  await mkdir(join(configDir, "projects", "-other"), { recursive: true })
  await expect(waitForTranscript(configDir, SESSION, new AbortController().signal)).resolves.toBe(
    file,
  )
})

test.each(["project folder", "transcript"] as const)(
  "the transcript wait follows a linked %s to the file Claude Code wrote",
  async (linked) => {
    const configDir = await tempDir()
    const elsewhere = join(configDir, "elsewhere")
    const written = join(elsewhere, `${SESSION}.jsonl`)
    await mkdir(elsewhere, { recursive: true })
    await writeFile(written, "{}\n")
    const project = join(configDir, "projects", "-work")
    if (linked === "project folder") {
      await mkdir(join(configDir, "projects"), { recursive: true })
      await symlink(elsewhere, project)
    } else {
      await mkdir(project, { recursive: true })
      await symlink(written, join(project, `${SESSION}.jsonl`))
    }
    const stop = new AbortController()
    try {
      expect(
        await settled(
          `the wait for the transcript behind the linked ${linked}`,
          waitForTranscript(configDir, SESSION, stop.signal, 5),
        ),
      ).toBe(join(project, `${SESSION}.jsonl`))
    } finally {
      stop.abort()
    }
  },
)

// If this test fails because it is brittle, delete it.
test("registers once the transcript exists, claims the claim token's role soft, says ready, and says it again on a regain", async () => {
  const configDir = await tempDir()
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const setRoles: SetRoleInput[] = []
  const remembered: string[] = []
  let regain: RoleRegainHook | undefined
  const lines: string[] = []
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input): Promise<SetRoleResult> => {
        setRoles.push(input)
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async (role) => {
        remembered.push(role)
      },
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: (hook) => {
        regain = hook
      },
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: firstTurnNow,
    pollMs: 5,
  })

  expect(claim.capability()).toBeUndefined()
  const transcript = join(configDir, "projects", "-work-legion-208", `${SESSION}.jsonl`)
  await mkdir(join(configDir, "projects", "-work-legion-208"), { recursive: true })
  await writeFile(transcript, "{}\n")
  await claim.claimed

  const ready = {
    claimToken: registered["claimToken"],
    sessionId: SESSION,
    secret: registered["secret"],
    generation: registered["generation"],
  }
  expect(posted).toEqual([
    {
      path: "/legion/v1/claims/register",
      body: {
        bootToken: "boot-1",
        sessionId: SESSION,
        ompSessionFile: transcript,
        agentId: SESSION,
        pluginContract: PLUGIN_CONTRACT,
      },
    },
    { path: "/legion/v1/claims/ready", body: ready },
  ])
  expect(setRoles).toEqual([
    {
      sessionID: SESSION,
      role: String(registered["claimToken"]),
      soft: true,
      retryUnansweredConditionally: true,
      retryState: { conditioned: false, legacy: false },
      clientInstanceID: INSTANCE,
      signal: expect.any(AbortSignal),
    },
  ])
  expect(remembered).toEqual([String(registered["claimToken"])])
  expect(claim.capability()).toEqual({
    sessionID: SESSION,
    tree: String(registered["tree"]),
    issue: String(registered["issue"]),
    role: registered["role"] as never,
    secret: String(registered["secret"]),
    claimToken: String(registered["claimToken"]),
    generation: Number(registered["generation"]),
    promptAgents: registered["promptAgents"] as never,
  })
  expect(stops).toBe(0)
  expect(lines).toEqual([])

  await regain?.("some-other-role", "reclaimed")
  expect(posted).toHaveLength(2)
  await regain?.(String(registered["claimToken"]), "reregistered")
  expect(posted.at(-1)).toEqual({ path: "/legion/v1/claims/ready", body: ready })
  expect(lines).toEqual([
    `re-ran claims/ready after role ${registered["claimToken"]} was reregistered`,
  ])
})

test.each([
  "recover",
  "takeover",
  "self-then-takeover",
  "not-sent",
  "conditional-503",
  "not-written",
] as const)("a lost Claude worker claim keeps its holder condition: %s", async (scenario) => {
  const configDir = await tempDir()
  const dir = join(configDir, "projects", "-work")
  await mkdir(dir, { recursive: true })
  await writeFile(join(dir, `${SESSION}.jsonl`), "{}\n")
  const registered = await daemonFixture("register.json")
  const daemon = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(
          scenario === "not-written" ? { ...registered, replaces: "ses_predecessor" } : registered,
        )
      : new Response(null, { status: 204 }),
  )
  let holder = scenario === "not-written" ? "ses_predecessor" : ""
  let stops = 0
  const paths: string[] = []
  const remembered: string[] = []
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async (input, init) => {
      paths.push(new URL(input.toString()).pathname)
      const body = JSON.parse(String(init?.body)) as {
        session_id: string
        role: string
        previous_session_id?: string
      }
      if (paths.length === 1) {
        if (scenario === "not-written") {
          expect(body.previous_session_id).toBe("ses_predecessor")
          return Response.json(
            { error: "takeover record not stored", code: "role_claim_not_written" },
            { status: 503 },
          )
        }
        if (scenario === "not-sent") {
          throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" })
        }
        holder = scenario === "takeover" ? "ses_other" : body.session_id
        throw new Error("connection reset")
      }
      if (scenario === "conditional-503" && paths.length === 2) {
        return Response.json({ error: "service starting" }, { status: 503 })
      }
      if (scenario === "self-then-takeover" && paths.length === 2) {
        return Response.json(
          { error: "held by another process", role: body.role, holder: SESSION },
          { status: 409 },
        )
      }
      if (scenario === "self-then-takeover" && paths.length === 3) holder = "ses_other"
      if (paths.at(-1) === "/v1/roles/set-if-holder" && holder !== body.session_id) {
        return Response.json({ error: "held", role: body.role, holder }, { status: 409 })
      }
      holder = body.session_id
      return Response.json({ session_id: holder, machine_id: "m", dir: "/w", topics: [] })
    },
  })
  const claim = startLegionClaim({
    pane: {
      daemonUrl: "http://daemon.test",
      bootToken: "boot-1",
      configDir,
      launcherSaves: false,
    },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch: daemon.fetch,
    }),
    clientInstanceID: INSTANCE,
    client,
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async (role) => {
        remembered.push(role)
      },
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: () => undefined,
    stop: () => {
      stops++
    },
    onFirstTurn: firstTurnNow,
    pollMs: 5,
    roleRetryMs: 5,
  })
  await claim.claimed
  const recovered =
    scenario === "recover" ||
    scenario === "not-sent" ||
    scenario === "conditional-503" ||
    scenario === "not-written"
  expect(holder).toBe(recovered ? SESSION : "ses_other")
  expect(stops).toBe(recovered ? 0 : 1)
  expect(remembered).toEqual(recovered ? [String(registered["claimToken"])] : [])
  expect(paths).toEqual(
    scenario === "self-then-takeover" || scenario === "conditional-503"
      ? ["/v1/roles/set", "/v1/roles/set-if-holder", "/v1/roles/set-if-holder"]
      : [
          "/v1/roles/set",
          scenario === "not-sent" || scenario === "not-written"
            ? "/v1/roles/set"
            : "/v1/roles/set-if-holder",
        ],
  )
})

// If this test fails because it is brittle, delete it.
test("a claim that landed logs each of the listener's warnings about it on the pane's log", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const handover =
    "no message of ses_old is handed over to this session: the claim's credential and ses_old's last registration name different principals"
  const lines: string[] = []
  const remembered: string[] = []
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (): Promise<SetRoleResult> => ({
        claimed: true,
        interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
        warnings: [handover],
      }),
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async (role) => {
        remembered.push(role)
      },
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      throw new Error("a claim that landed stops no pane")
    },
    onFirstTurn: firstTurnNow,
    pollMs: 5,
  })
  await claim.claimed

  const role = String(registered["claimToken"])
  expect(lines).toEqual([
    `the Envoy listener warned about the claim of role ${role} for session ${SESSION}: ${handover}`,
  ])
  expect(remembered).toEqual([role])
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
})

test("a registration the daemon refuses logs the refusal, stops the pane, and claims no role", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const refusal = await daemonFixture("error.json")
  const { fetch } = daemonAnswering(() => Response.json(refusal, { status: 409 }))
  const lines: string[] = []
  let stops = 0
  const setRoles: SetRoleInput[] = []
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "spent", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input) => {
        setRoles.push(input)
        return { claimed: false, holder: "x" }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed
  expect(lines).toEqual([`claims/register registration failed (409): ${refusal["error"]}`])
  expect(stops).toBe(1)
  expect(setRoles).toEqual([])
  expect(claim.capability()).toBeUndefined()
})

// If this test fails because it is brittle, delete it.
test("a role another live session holds stops the pane after it has said it is ready, logging why", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const lines: string[] = []
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: { setRole: async () => ({ claimed: false, holder: "ses_other" }) },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(lines).toEqual([
    `claim boot failed after claims/register registered ${registered["claimToken"]}; stopping the pane so the daemon launches it again: Envoy role ${registered["claimToken"]} is held by live session ses_other`,
  ])
  expect(stops).toBe(1)
})

// If this test fails because it is brittle, delete it.
test("a claim refused by a standing claim under this session's own id is asked again, not thrown on", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const setRoles: SetRoleInput[] = []
  const remembered: string[] = []
  const lines: string[] = []
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input): Promise<SetRoleResult> => {
        setRoles.push(input)
        if (setRoles.length < 3) return { claimed: false, holder: SESSION }
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async (role) => {
        remembered.push(role)
      },
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    pollMs: 5,
    roleRetryMs: 5,
    roleWaitMs: 5_000,
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed

  const token = String(registered["claimToken"])
  expect(setRoles).toEqual(
    setRoles.map(() => ({
      sessionID: SESSION,
      role: token,
      soft: true,
      retryUnansweredConditionally: true,
      retryState: { conditioned: false, legacy: false },
      clientInstanceID: INSTANCE,
      signal: expect.any(AbortSignal),
    })),
  )
  expect(setRoles).toHaveLength(3)
  expect(remembered).toEqual([token])
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(stops).toBe(0)
  expect(lines).toEqual([
    `Envoy role ${token} is claimed under this session by the process this pane replaced; asking again every 5 ms for up to 5000 ms, until nobody has answered for that claim inside the listener's live window`,
  ])
})

// If this test fails because it is brittle, delete it.
test("the wait asks on its own interval until the live window passes, and the grant lands one interval after it", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const setRoles: SetRoleInput[] = []
  let grantedAt: number | undefined
  let postedWhenAsked: string[] | undefined
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input): Promise<SetRoleResult> => {
        setRoles.push(input)
        postedWhenAsked ??= posted.map(({ path }) => path)
        const at = (setRoles.length - 1) * ROLE_CLAIM_RETRY_MS
        if (at < SESSION_LIVE_WINDOW_MS) return { claimed: false, holder: SESSION }
        grantedAt ??= at
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: () => undefined,
    stop: () => {
      stops += 1
    },
    pollMs: 5,
    roleRetryMs: 5,
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed

  expect(postedWhenAsked).toEqual(["/legion/v1/claims/register", "/legion/v1/claims/ready"])
  expect(stops).toBe(0)
  expect(setRoles).toHaveLength(SESSION_LIVE_WINDOW_MS / ROLE_CLAIM_RETRY_MS + 1)
  expect(grantedAt).toBe(SESSION_LIVE_WINDOW_MS)
  expect(grantedAt).toBeLessThan(ROLE_CLAIM_WAIT_MS)
  const atHeartbeatCadence =
    Math.ceil(SESSION_LIVE_WINDOW_MS / SESSION_HEARTBEAT_MS) * SESSION_HEARTBEAT_MS
  expect(atHeartbeatCadence - (grantedAt ?? Number.NaN)).toBe(60_000)
  expect(ROLE_CLAIM_WAIT_MS).toBe(SESSION_LIVE_WINDOW_MS + ROLE_CLAIM_RETRY_MS)
})

// If this test fails because it is brittle, delete it.
test("a claim under this session's own id that is never granted stops the pane once the wait is out", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const setRoles: SetRoleInput[] = []
  const lines: string[] = []
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input) => {
        setRoles.push(input)
        return { claimed: false, holder: SESSION }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    pollMs: 5,
    roleRetryMs: 5,
    roleWaitMs: 40,
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed

  const token = String(registered["claimToken"])
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(setRoles.length).toBeGreaterThan(1)
  expect(lines.at(-1)).toBe(
    `claim boot failed after claims/register registered ${token}; stopping the pane so the daemon launches it again: Envoy role ${token} is still claimed under this session by another process after 40 ms of asking`,
  )
  expect(stops).toBe(1)
})

// If this test fails because it is brittle, delete it.
test("a registration the daemon failed (5xx) stops the pane without replaying", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const { fetch, posted } = daemonAnswering(() =>
    Response.json({ error: "register failed" }, { status: 503 }),
  )
  const lines: string[] = []
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: { setRole: async () => ({ claimed: false, holder: "x" }) },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed
  expect(lines).toEqual(["claims/register registration failed (503): register failed"])
  expect(posted.map(({ path }) => path)).toEqual(["/legion/v1/claims/register"])
  expect(claim.capability()).toBeUndefined()
  expect(stops).toBe(1)
})

async function bootOn(
  env: Record<string, string>,
  delay?: Delay,
): Promise<{
  readonly posted: Posted[]
  readonly transcript: string
  readonly booted: Promise<void>
}> {
  const configDir = await tempDir()
  const pane = await legionPane({
    LEGION_BOOT_TOKEN: "boot-1",
    LEGION_DAEMON_URL: "http://daemon.test",
    CLAUDE_CONFIG_DIR: configDir,
    ...env,
  })
  if (pane === undefined) throw new Error("no Legion pane")
  const transcript = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
  await mkdir(join(configDir, "projects", "-work"), { recursive: true })
  await writeFile(transcript, "{}\n")
  const registered = await daemonFixture("register.json")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 }),
  )
  const claim = startLegionClaim({
    pane,
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (): Promise<SetRoleResult> => ({
        claimed: true,
        interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
        warnings: [],
      }),
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: () => undefined,
    stop: () => undefined,
    onFirstTurn: firstTurnNow,
    pollMs: 5,
    ...(delay === undefined ? {} : { delay }),
  })
  return { posted, transcript, booted: claim.booted }
}

async function coldClaim(
  env: NodeJS.ProcessEnv,
  registration = registeredClaim,
  refusedPath?: string,
) {
  const configDir = await tempDir()
  const pane = await legionPane({
    LEGION_BOOT_TOKEN: "boot-1",
    LEGION_DAEMON_URL: "http://daemon.test",
    CLAUDE_CONFIG_DIR: configDir,
    ...env,
  })
  if (pane === undefined) throw new Error("no Legion pane")
  const { posted, fetch } = daemonAnswering((path) => {
    if (path === refusedPath) return Response.json({ error: "refused" }, { status: 409 })
    return path.endsWith("/claims/register")
      ? Response.json(registration)
      : new Response(null, { status: 204 })
  })
  const polls: PromiseWithResolvers<void>[] = []
  const roles: SetRoleInput[] = []
  const stop = new AbortController()
  const lines: string[] = []
  let stopped = false
  let firstTurn: (() => void) | undefined
  const claim = startLegionClaim({
    pane,
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input): Promise<SetRoleResult> => {
        roles.push(input)
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async () => undefined,
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: stop.signal,
    log: (line) => lines.push(line),
    stop: () => {
      stopped = true
    },
    onFirstTurn: (started) => {
      firstTurn = started
    },
    env,
    delay: async () => {
      const poll = Promise.withResolvers<void>()
      polls.push(poll)
      await poll.promise
    },
  })
  const transcript = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
  return {
    claim,
    posted,
    polls,
    roles,
    lines,
    transcript,
    stopped: () => stopped,
    submit: () => firstTurn?.(),
    close: async () => {
      stop.abort()
      for (const poll of polls) poll.resolve()
      await claim.booted
    },
  }
}

test("a launcher socket registers and readies a cold session without a transcript or a first turn", async () => {
  jest.useFakeTimers()
  const pane = await coldClaim({
    [LAUNCHER_SOCKET_VARIABLE]: "/tmp/launcher.sock",
    LEGION_CLAUDE_SESSION_ID: "an-old-launcher-id",
    LEGION_CLAIM_FIRST_TURN_BOUND_MS: "25",
  })
  try {
    await turnsUntil(
      "registration or a transcript wait",
      () => pane.posted.length > 0 || pane.polls.length > 0,
    )
    expect(pane.posted[0]).toEqual({
      path: "/legion/v1/claims/register",
      body: {
        bootToken: "boot-1",
        sessionId: SESSION,
        agentId: SESSION,
        pluginContract: PLUGIN_CONTRACT,
      },
    })
    await pane.claim.booted
    expect(pane.posted[1]).toEqual({
      path: "/legion/v1/claims/ready",
      body: {
        claimToken: registeredClaim["claimToken"],
        sessionId: SESSION,
        secret: registeredClaim["secret"],
        generation: registeredClaim["generation"],
      },
    })
    expect(pane.roles).toEqual([])
    await expect(stat(pane.transcript)).rejects.toMatchObject({ code: "ENOENT" })
    jest.advanceTimersByTime(24)
    await turn()
    expect(pane.roles).toEqual([])
    jest.advanceTimersByTime(1)
    await pane.claim.claimed
    expect(pane.roles.map(({ role, sessionID }) => ({ role, sessionID }))).toEqual([
      { role: String(registeredClaim["claimToken"]), sessionID: SESSION },
    ])
    await expect(stat(pane.transcript)).rejects.toMatchObject({ code: "ENOENT" })
    expect(pane.stopped()).toBe(false)
    expect(pane.lines).toEqual([])
  } finally {
    await pane.close()
  }
})

test.each([
  ["registration", "/legion/v1/claims/register", "claims/register registration failed (409)"],
  ["ready report", "/legion/v1/claims/ready", "the agent goes on, because its launcher decides"],
] as const)(
  "behind the launcher a refused %s is logged and stops nothing; without it the pane stops",
  async (_name, refusedPath, line) => {
    const behind = await coldClaim(
      { [LAUNCHER_SOCKET_VARIABLE]: "/tmp/launcher.sock" },
      registeredClaim,
      refusedPath,
    )
    const pane = await coldClaim({}, registeredClaim, refusedPath)
    try {
      await behind.claim.claimed
      expect(behind.posted.at(-1)?.path).toBe(refusedPath)
      expect(behind.stopped()).toBe(false)
      expect(behind.lines).toEqual([expect.stringContaining(line)])
      expect(behind.roles).toEqual([])

      await turnsUntil("the missing transcript wait", () => pane.polls.length === 1)
      await mkdir(join(pane.transcript, ".."), { recursive: true })
      await writeFile(pane.transcript, "{}\n")
      pane.polls[0]?.resolve()
      await pane.claim.claimed
      expect(pane.posted.at(-1)?.path).toBe(refusedPath)
      expect(pane.stopped()).toBe(true)
    } finally {
      await behind.close()
      await pane.close()
    }
  },
)

test("a controller registers and takes its role, though it works for no issue", async () => {
  const pane = await coldClaim(
    { [LAUNCHER_SOCKET_VARIABLE]: "/tmp/launcher.sock", LEGION_CONTROLLER: "1" },
    registeredController,
  )
  try {
    await pane.claim.booted
    expect(pane.posted.map(({ path }) => path)).toEqual([
      "/legion/v1/claims/register",
      "/legion/v1/claims/ready",
    ])
    const claimToken = String(registeredController["claimToken"])
    expect(pane.claim.capability()).toMatchObject({
      claimToken,
      role: "controller",
      issue: "",
      tree: "",
      secret: String(registeredController["secret"]),
    })
    pane.submit()
    await pane.claim.claimed
    expect(pane.roles.map(({ role }) => role)).toEqual([claimToken])
    expect(pane.stopped()).toBe(false)
    expect(pane.lines).toEqual([])
  } finally {
    await pane.close()
  }
})

test.each([undefined, "", " "] as const)(
  "without a configured launcher socket (%s), registration waits for both the transcript and its saved marker",
  async (socket) => {
    const pane = await coldClaim({
      [LAUNCHER_SOCKET_VARIABLE]: socket,
      LEGION_CLAUDE_SESSION_ID: SESSION,
    })
    try {
      await turnsUntil("the missing transcript wait", () => pane.polls.length === 1)
      expect(pane.posted).toEqual([])
      await mkdir(join(pane.transcript, ".."), { recursive: true })
      await writeFile(pane.transcript, "{}\n")
      pane.polls[0]?.resolve()
      await turnsUntil(
        "the saved marker wait",
        () => pane.polls.length === 2 || pane.posted.length > 0,
      )
      expect(pane.posted).toEqual([])
      await writeFile(`${pane.transcript}${SAVED_MARKER_SUFFIX}`, "")
      pane.polls[1]?.resolve()
      await pane.claim.booted
      expect(pane.posted.map(({ path }) => path)).toEqual([
        "/legion/v1/claims/register",
        "/legion/v1/claims/ready",
      ])
      expect(pane.posted[0]?.body["ompSessionFile"]).toBe(pane.transcript)
      pane.submit()
      await pane.claim.claimed
    } finally {
      await pane.close()
    }
  },
)

test("in a pod whose launcher keeps the transcript, the registration waits for the launcher's first save", async () => {
  const polls: PromiseWithResolvers<void>[] = []
  const { posted, transcript, booted } = await bootOn({ LEGION_CLAUDE_SESSION_ID: SESSION }, () => {
    const poll = Promise.withResolvers<void>()
    polls.push(poll)
    return poll.promise
  })
  for (let n = 1; n <= 12; n += 1) {
    await turnsUntil(`poll ${n} for the marker`, () => polls.length === n || posted.length > 0)
    expect(posted).toEqual([])
    polls[n - 1]?.resolve()
  }
  await turnsUntil("poll 13 for the marker", () => polls.length === 13 || posted.length > 0)
  expect(posted).toEqual([])
  await writeFile(`${transcript}${SAVED_MARKER_SUFFIX}`, "")
  polls[12]?.resolve()
  await booted
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(posted[0]?.body["ompSessionFile"]).toBe(transcript)
})

test("a pane no launcher keeps registers once the transcript exists, waiting for no save", async () => {
  const { posted, transcript, booted } = await bootOn({})
  await booted
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(posted[0]?.body["ompSessionFile"]).toBe(transcript)
})

async function registeredPane(options: {
  readonly env: Record<string, string>
  readonly beforeRegistration?: (submitPrompt: () => void) => void
  readonly registration?: Record<string, unknown>
  readonly signal?: AbortSignal
  readonly setRole?: (input: SetRoleInput) => Promise<SetRoleResult>
}): Promise<{
  readonly submitPrompt: () => void
  readonly claim: LegionClaim
  readonly posted: Posted[]
  readonly setRoles: SetRoleInput[]
  readonly remembered: string[]
  readonly lines: string[]
  readonly stops: () => number
}> {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(options.registration ?? registeredClaim)
      : new Response(null, { status: 204 }),
  )
  const setRoles: SetRoleInput[] = []
  const remembered: string[] = []
  const lines: string[] = []
  let stops = 0
  let reportFirstTurn: (() => void) | undefined
  const submitPrompt = (): void => reportFirstTurn?.()
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async (input): Promise<SetRoleResult> => {
        setRoles.push(input)
        if (options.setRole !== undefined) return await options.setRole(input)
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      ensureRegistered: async () => undefined,
      rememberRole: async (role) => {
        remembered.push(role)
      },
      whileClaiming: (_role, claim) => claim(),
      onRoleRegained: () => undefined,
    },
    signal: options.signal ?? new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: (started) => {
      reportFirstTurn = started
    },
    env: options.env,
    pollMs: 5,
  })
  options.beforeRegistration?.(submitPrompt)
  await claim.booted
  return { submitPrompt, claim, posted, setRoles, remembered, lines, stops: () => stops }
}

test("the name is taken at the turn the server signals, not at the boot, and two turns take it once", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" } })

  expect(pane.posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(pane.setRoles).toEqual([])

  pane.submitPrompt()
  pane.submitPrompt()
  await pane.claim.claimed

  const token = String(registeredClaim["claimToken"])
  expect(pane.setRoles).toEqual([
    {
      sessionID: SESSION,
      role: token,
      soft: true,
      retryUnansweredConditionally: true,
      retryState: { conditioned: false, legacy: false },
      clientInstanceID: INSTANCE,
      signal: expect.any(AbortSignal),
    },
  ])
  expect(pane.remembered).toEqual([token])
  expect(pane.stops()).toBe(0)
  expect(pane.lines).toEqual([])
})

test("a registration that replaces a session has the claim name that session as its predecessor", async () => {
  const pane = await registeredPane({
    env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" },
    registration: { ...registeredClaim, replaces: "ses_replaced" },
  })
  pane.submitPrompt()
  await pane.claim.claimed

  expect(pane.setRoles).toEqual([
    {
      sessionID: SESSION,
      role: String(registeredClaim["claimToken"]),
      soft: true,
      retryUnansweredConditionally: true,
      retryState: { conditioned: false, legacy: false },
      clientInstanceID: INSTANCE,
      signal: expect.any(AbortSignal),
      previousSessionID: "ses_replaced",
    },
  ])
  expect(pane.stops()).toBe(0)
})

test("the server's stop cancels a role claim that is still on its way, and does not stop the pane again", async () => {
  const stopping = new AbortController()
  const asked = Promise.withResolvers<AbortSignal | undefined>()
  const pane = await registeredPane({
    env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" },
    signal: stopping.signal,
    setRole: async ({ signal }) => {
      const cancelled = Promise.withResolvers<never>()
      signal?.addEventListener("abort", () => cancelled.reject(signal.reason), { once: true })
      asked.resolve(signal)
      return await cancelled.promise
    },
  })
  pane.submitPrompt()
  const signal = await settled("the claim to reach the listener", asked.promise)
  stopping.abort()
  expect(signal?.aborted).toBe(true)
  await settled("the claim to end", pane.claim.claimed)
  expect(pane.setRoles).toHaveLength(1)
  expect(pane.remembered).toEqual([])
  expect(pane.lines).toEqual([])
  expect(pane.stops()).toBe(0)
})

test("a prompt submitted before the boot registered its step takes no name, the next one does", async () => {
  jest.useFakeTimers()
  const pane = await registeredPane({
    env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" },
    beforeRegistration: (submitPrompt) => submitPrompt(),
  })

  jest.advanceTimersByTime(599_999)
  await turn()
  expect(pane.posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(pane.setRoles).toEqual([])

  pane.submitPrompt()
  await pane.claim.claimed
  expect(pane.remembered).toEqual([String(registeredClaim["claimToken"])])
  expect(pane.stops()).toBe(0)
})

test("a pane that submits no prompt takes its name at the bound its environment sets", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "5" } })
  await pane.claim.claimed
  expect(pane.remembered).toEqual([String(registeredClaim["claimToken"])])
  expect(pane.stops()).toBe(0)
})

// If this test fails because it is brittle, delete it.
test("a bound this pane's environment states badly is warned about on the pane's own log line", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "soon" } })
  pane.submitPrompt()
  await pane.claim.claimed
  expect(pane.lines).toEqual([
    'warn: legion: LEGION_CLAIM_FIRST_TURN_BOUND_MS is not an integer of 0 or more; using 30000 {"value":"soon"}',
  ])
  expect(pane.remembered).toEqual([String(registeredClaim["claimToken"])])
})

// If this test fails because it is brittle, delete it.
test("the pane's daemon client states this build's own daemon API contract on every request", async () => {
  const stated: (string | null)[] = []
  const live = globalThis.fetch
  globalThis.fetch = (async (_input, init) => {
    stated.push(new Headers(init?.headers).get("Legion-Plugin-Contract"))
    return Response.json({ status: "ok", project: "legion" })
  }) as typeof fetch
  try {
    const client = paneDaemonClient("http://daemon.test")
    await client.health()
    await client.daemonContract()
  } finally {
    globalThis.fetch = live
  }

  expect(stated).toEqual([String(PLUGIN_CONTRACT), String(PLUGIN_CONTRACT)])
})

function paneServer() {
  let stopping = false
  const kills = spyOn(process, "kill").mockImplementation(() => true)
  const written = spyOn(process.stderr, "write").mockImplementation(() => true)
  return {
    server: {
      stopping: () => stopping,
      log: (line: string) => {
        if (!stopping) logLegion(line)
      },
    },
    stop: () => {
      stopping = true
    },
    kills,
    written,
    restore: () => {
      kills.mockRestore()
      written.mockRestore()
    },
  }
}

const INBOUND_OFF =
  "a Legion pane's task reaches it over NATS, and inbound messages are off: no NATS server"
const ENVOY_OFF =
  "a Legion pane needs Envoy for its task; Envoy is off for this session: no Envoy address"

// If this test fails because it is brittle, delete it.
test.each([INBOUND_OFF, ENVOY_OFF])(
  "stopPane says why and ends the pane, and behind the launcher it ends nothing: %s",
  (why) => {
    const pane = paneServer()
    try {
      stopPane(why, pane.server, { [LAUNCHER_SOCKET_VARIABLE]: "/tmp/launcher.sock" })

      expect(pane.written.mock.calls.map(([line]) => line)).toEqual([
        `[legion] ${why}; the agent goes on, because its launcher decides when it ends\n`,
      ])
      expect(pane.kills).not.toHaveBeenCalled()

      pane.written.mockClear()
      stopPane(why, pane.server, {})

      expect(pane.written.mock.calls.map(([line]) => line)).toEqual([
        `[legion] ${why}; stopping the pane so the daemon launches it again\n`,
      ])
      expect(pane.kills.mock.calls).toEqual([[process.ppid, "SIGTERM"]])
    } finally {
      pane.restore()
    }
  },
)

test("stopPane once the server's stop has begun writes nothing and ends nothing", () => {
  const pane = paneServer()
  try {
    pane.stop()
    stopPane(INBOUND_OFF, pane.server, {})

    expect(pane.written).not.toHaveBeenCalled()
    expect(pane.kills).not.toHaveBeenCalled()
  } finally {
    pane.restore()
  }
})

const notSent = (recorded: number, current: number): string =>
  `[legion] not sending SIGTERM: the pane's parent was process ${recorded} at this server's start and is process ${current} now, and only an unchanged parent above process 1 is the pane; this server stops when its input closes\n`

test("endPane sends one SIGTERM to the parent this server started under while it is still the parent", () => {
  const pane = paneServer()
  try {
    endPane()

    expect(pane.kills.mock.calls).toEqual([[process.ppid, "SIGTERM"]])
    expect(pane.written).not.toHaveBeenCalled()
  } finally {
    pane.restore()
  }
})

test("endPane signals nothing once this server's parent is not the one it started under, says both, and returns", () => {
  const pane = paneServer()
  const exits = spyOn(process, "exit").mockImplementation(() => {
    throw new Error("endPane exited the process")
  })
  const started = process.ppid + 1
  try {
    endPane(pane.server.log, { recorded: started, current: process.ppid })

    expect(pane.kills).not.toHaveBeenCalled()
    expect(exits).not.toHaveBeenCalled()
    expect(pane.written.mock.calls.map(([line]) => line)).toEqual([notSent(started, process.ppid)])
  } finally {
    exits.mockRestore()
    pane.restore()
  }
})

test("endPane signals no parent that is process 1, or process 0 outside this namespace", () => {
  const pane = paneServer()
  try {
    endPane(pane.server.log, { recorded: 4242, current: 1 })
    endPane(pane.server.log, { recorded: 1, current: 1 })
    endPane(pane.server.log, { recorded: 0, current: 0 })

    expect(pane.kills).not.toHaveBeenCalled()
    expect(pane.written.mock.calls.map(([line]) => line)).toEqual([
      notSent(4242, 1),
      notSent(1, 1),
      notSent(0, 0),
    ])
  } finally {
    pane.restore()
  }
})

test.skipIf(process.platform !== "linux")(
  "a pane whose parent has exited sends no SIGTERM to the subreaper that adopted it",
  async () => {
    const observer = Bun.spawn(
      [process.execPath, join(import.meta.dir, "end-pane-orphan.ts"), "observer"],
      {
        env: { ...process.env, ...NO_TRANSPILER_CACHE },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    try {
      const [report, stderr] = await settled(
        "the observer, the pane's first parent and the orphaned pane to end",
        Promise.all([
          new Response(observer.stdout).text(),
          new Response(observer.stderr).text(),
          observer.exited,
        ]),
      )
      expect({
        exitCode: observer.exitCode,
        signalCode: observer.signalCode,
        stderr,
      }).toMatchObject({ exitCode: 0, signalCode: null })
      const {
        observer: adopter,
        parent,
        pane,
      } = JSON.parse(report) as {
        readonly observer: number
        readonly parent: number
        readonly pane: readonly unknown[]
      }
      expect(pane).toEqual([
        { ready: true, parent },
        { ended: true, parent: adopter },
      ])
      expect(stderr.split("\n").filter((line) => line.startsWith("[legion]"))).toEqual([
        notSent(parent, adopter).trimEnd(),
      ])
    } finally {
      observer.kill("SIGKILL")
    }
  },
)
