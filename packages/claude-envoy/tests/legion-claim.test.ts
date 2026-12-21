import { afterEach, beforeEach, expect, jest, setDefaultTimeout, spyOn, test } from "bun:test"
import { mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { SESSION_HEARTBEAT_MS, SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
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
  type LegionClaim,
  legionPane,
  logLegion,
  paneDaemonClient,
  ROLE_CLAIM_RETRY_MS,
  ROLE_CLAIM_WAIT_MS,
  SAVED_MARKER_SUFFIX,
  startLegionClaim,
  stopPane,
  waitForTranscript,
} from "../src/legion-claim"
import { createPhaseHookEndpoint, paneReminderLog, phaseStallFile } from "../src/legion-phase-hook"

/** The contract this build speaks, as `legion-claim.ts` reads it (`daemonContract`): this
 * checkout's. */
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own, and
// each row's waits end by it (`useRowGuard`), naming what they waited for.
setDefaultTimeout(HANG_GUARD_MS)
beforeEach(() => useRowGuard(HANG_GUARD_MS))

const SESSION = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"
/** The channel server's client instance, which the pane's claim names as its process. */
const INSTANCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
/** The first-turn signal a case whose subject is the claim itself passes: the turn is reported
 * the moment the boot registers the signal, so the name is taken as soon as `claims/ready` has
 * answered. It is not the channel server's own wiring, which reports a prompt submitted after
 * that registration and nothing before it (`registeredPane` below). */
const firstTurnNow = (started: () => void): void => {
  started()
}
const scratch: string[] = []
afterEach(async () => {
  jest.useRealTimers()
  for (const dir of scratch.splice(0)) await rm(dir, { recursive: true, force: true })
})
afterEach(() => jest.useRealTimers())

async function tempDir(): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "claude-envoy-legion-claim-"))
  scratch.push(dir)
  return dir
}

/** A response the daemon's own golden test wrote (`packages/daemon/internal/api`). */
async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

/** The registration the cases below share, for the token and secret they assert against. */
const registeredClaim = await daemonFixture("register.json")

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

// A project folder or a transcript can be a link, and the transcript wait reads them as the
// history reader and the live event follower do (`findClaudeTranscript`), so all three name the
// same file.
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
      rememberRole: async (role) => {
        remembered.push(role)
      },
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

  // The claim is polling: the bridge's seed writes the transcript only after the server started.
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
  // Soft, and naming this process: the listener holds the claim for this channel server alone,
  // so a second `claude` on the same session id neither takes nor releases it.
  expect(setRoles).toEqual([
    {
      sessionID: SESSION,
      role: String(registered["claimToken"]),
      soft: true,
      retryUnansweredConditionally: true,
      retryState: { conditioned: false, legacy: false },
      clientInstanceID: INSTANCE,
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
      rememberRole: async (role) => {
        remembered.push(role)
      },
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

// The pane's claim can land and still hand over none of the messages of the session it replaces;
// the listener says so in the answer's warnings, and the pane's log holds each, naming the role and
// the session, while the claim goes on as a claim that landed.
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
      rememberRole: async (role) => {
        remembered.push(role)
      },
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
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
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
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: firstTurnNow,
  })
  await claim.claimed
  // The role is claimed after `claims/ready`, so the daemon has already been told this pane is
  // ready when the refusal stops it: the relaunch re-sends a delivery that is pending and
  // unconfirmed, the path a death inside a turn already takes.
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(lines).toEqual([
    `claim boot failed after claims/register registered ${registered["claimToken"]}; stopping the pane so the daemon launches it again: Envoy role ${registered["claimToken"]} is held by live session ses_other`,
  ])
  expect(stops).toBe(1)
})

test("a claim refused by a standing claim under this session's own id is asked again, not thrown on", async () => {
  // The pane the daemon relaunched with `--resume`: the process it replaced renewed the claim at
  // its last heartbeat, so the listener refuses this one 409 naming this very session until
  // nobody has answered for that claim inside its live window. Throwing stops the pane, the
  // daemon launches it again, and it meets the same claim — a window of relaunches for every
  // relaunch (dispatch://INFRA-783).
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
        // Two refusals naming this session, then the grant the live window buys.
        if (setRoles.length < 3) return { claimed: false, holder: SESSION }
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      rememberRole: async (role) => {
        remembered.push(role)
      },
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
    })),
  )
  expect(setRoles).toHaveLength(3)
  expect(remembered).toEqual([token])
  expect(posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(stops).toBe(0)
  // Said once, however many times the claim is pressed: the state is normal and self-resolving.
  expect(lines).toEqual([
    `Envoy role ${token} is claimed under this session by the process this pane replaced; asking again every 5 ms for up to 5000 ms, until nobody has answered for that claim inside the listener's live window`,
  ])
})

test("the wait asks on its own interval until the live window passes, and the grant lands one interval after it", async () => {
  // The worst relaunch: the process this pane replaced renewed its claim at the moment this pane
  // first asked, so the listener holds the claim for a whole live window. `claims/ready` is
  // answered before the first attempt goes out — the role is claimed last, at the session's
  // first turn — so the daemon's registration deadline is already met and nothing outside this
  // pane is counting the wait. What the interval buys is how soon a session that is ready, and
  // may already have been given a task, becomes addressable once the window passes.
  //
  // The attempts run here 5 ms apart so the test is instant; each is answered as the listener
  // would answer the attempt at that point of the shipped schedule — `ROLE_CLAIM_RETRY_MS`
  // apart, the first at the claim — and the times asserted below are that schedule's.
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
  /** What the pane had posted to the daemon when it first asked for its role. */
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
        // The listener refuses while the claim stands, naming this very session — the id the
        // predecessor holds it under — and grants it to the first attempt that falls after the
        // live window its last renewal bought it.
        if (at < SESSION_LIVE_WINDOW_MS) return { claimed: false, holder: SESSION }
        grantedAt ??= at
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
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

  // Ready was said before the asking began, and the schedule says when the grant came: the first
  // attempt past the live window, 31 attempts in, 300,000 ms after the first.
  expect(postedWhenAsked).toEqual(["/legion/v1/claims/register", "/legion/v1/claims/ready"])
  expect(stops).toBe(0)
  expect(setRoles).toHaveLength(SESSION_LIVE_WINDOW_MS / ROLE_CLAIM_RETRY_MS + 1)
  expect(grantedAt).toBe(SESSION_LIVE_WINDOW_MS)
  // Inside the wait, so the pane never gives up on a claim that is about to be granted.
  expect(grantedAt).toBeLessThan(ROLE_CLAIM_WAIT_MS)
  // And that is what the interval buys: at the session heartbeat's cadence, the cadence this
  // wait ran at before, the first attempt past the window falls a minute later, a minute of a
  // ready session no task of the daemon's can reach.
  const atHeartbeatCadence =
    Math.ceil(SESSION_LIVE_WINDOW_MS / SESSION_HEARTBEAT_MS) * SESSION_HEARTBEAT_MS
  expect(atHeartbeatCadence - (grantedAt ?? Number.NaN)).toBe(60_000)
  // One attempt more than the window is the whole wait: the window is all that can explain a
  // refusal naming this session, so the pane gives up a single interval past it rather than
  // asking into a deadline nothing is counting.
  expect(ROLE_CLAIM_WAIT_MS).toBe(SESSION_LIVE_WINDOW_MS + ROLE_CLAIM_RETRY_MS)
})

test("a claim under this session's own id that is never granted stops the pane once the wait is out", async () => {
  // The wait is `ROLE_CLAIM_WAIT_MS` (`src/legion-claim.ts`), the listener's live window and one
  // retry more: past it, nothing explains a claim that still stands under this id, and the pane
  // is stopped as any other failed boot is.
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
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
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

test("R1 a terminal registration 500 returns stopped without ending the pane", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const { fetch } = daemonAnswering(() =>
    Response.json({ error: "register failed" }, { status: 500 }),
  )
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
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
    signal: new AbortController().signal,
    log: () => undefined,
    stop: () => {
      stops += 1
    },
    onFirstTurn: firstTurnNow,
  })
  // A boot that failed before a registration claims nothing, and says so at once rather than
  // leaving a caller waiting for a step that is never coming.
  await claim.claimed
  expect(await claim.booted).toEqual({ kind: "stopped" })
  expect(stops).toBe(0)
})

async function bootOn(
  env: Record<string, string>,
  delay?: Delay,
): Promise<{
  readonly posted: Posted[]
  readonly transcript: string
  readonly booted: LegionClaim["booted"]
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
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
    signal: new AbortController().signal,
    log: () => undefined,
    stop: () => undefined,
    onFirstTurn: firstTurnNow,
    pollMs: 5,
    ...(delay === undefined ? {} : { delay }),
  })
  return { posted, transcript, booted: claim.booted }
}

test("in a pod whose launcher keeps the transcript, the registration waits for the launcher's first save", async () => {
  const polls: PromiseWithResolvers<void>[] = []
  const { posted, transcript, booted } = await bootOn({ LEGION_CLAUDE_SESSION_ID: SESSION }, () => {
    const poll = Promise.withResolvers<void>()
    polls.push(poll)
    return poll.promise
  })
  // The row holds each of the boot's polls itself: twelve polls with the transcript there and no
  // marker register nothing, and the one after the marker lands registers.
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

/** A registered pane whose claim step the case drives itself: `submitPrompt` is the phase hook's
 * `UserPromptSubmit` as the channel server answers it — it runs the step the boot put in the
 * server's slot, and nothing at all before the boot has put one there — `env` is the
 * environment the bound is read from, and the boot is awaited before this answers.
 * `beforeRegistration` runs the moment the claim starts, before its boot has registered: the
 * bridge's seeding `/rename` turn arrives there. `registration` is the daemon's answer to
 * `claims/register`, the golden one unless a case gives its own. */
async function registeredPane(options: {
  readonly env: Record<string, string>
  readonly beforeRegistration?: (submitPrompt: () => void) => void
  readonly registration?: Record<string, unknown>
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
        return {
          claimed: true,
          interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
          warnings: [],
        }
      },
    },
    session: {
      rememberRole: async (role) => {
        remembered.push(role)
      },
      onRoleRegained: () => undefined,
    },
    signal: new AbortController().signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    // The server's own wiring: the signal goes in a slot the phase hook's `UserPromptSubmit`
    // calls, and a prompt that finds it empty reports nothing (`onFirstTurn` in
    // `src/envoy-channel-server.ts`).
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
  // Ten minutes: nothing but the signal can claim the name inside this case.
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" } })

  // Ready has answered and the pane is still nameless, so a message the listener kept for this
  // role is handed over inside a turn rather than ahead of the daemon's task.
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
    },
  ])
  expect(pane.remembered).toEqual([token])
  expect(pane.stops()).toBe(0)
  expect(pane.lines).toEqual([])
})

// Contract entry 20261125170509: a registration that names the session this one replaces (the claim's session
// the daemon forgot) has the claim name it as its predecessor, which the listener reads as the
// session whose unread messages it hands to this one. The case above is the control: the golden
// registration replaces no session, and its claim names none.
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
      previousSessionID: "ses_replaced",
    },
  ])
  expect(pane.stops()).toBe(0)
})

test("a prompt submitted before the boot registered its step takes no name, the next one does", async () => {
  // The bridge's seeding `/rename`, which every fresh pane's Claude Code submits before any
  // claim exists: it is what writes the transcript the boot waits for. The server keeps no
  // signal from before its step is registered, or the name would be taken one microtask after
  // `claims/ready` answers — ahead of the daemon's task, the order this change exists to end.
  // The first-turn bound runs on the fake clock; the file's afterEach puts the real clock back.
  jest.useFakeTimers()
  const pane = await registeredPane({
    env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" },
    beforeRegistration: (submitPrompt) => submitPrompt(),
  })

  // The assertion below is that nothing happened: the clock moves to a millisecond short of the
  // ten-minute bound, the only other way the name could be taken inside this case, and a turn of
  // the event loop lets the claim step run had the prompt before the registration been kept.
  jest.advanceTimersByTime(599_999)
  await turn()
  expect(pane.posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(pane.setRoles).toEqual([])

  // The daemon's own task, which reaches Claude Code as a `UserPromptSubmit` of its own: that
  // turn is already running when the name is taken.
  pane.submitPrompt()
  await pane.claim.claimed
  expect(pane.remembered).toEqual([String(registeredClaim["claimToken"])])
  expect(pane.stops()).toBe(0)
})

test("a pane that submits no prompt takes its name at the bound its environment sets", async () => {
  // A role the daemon brought back with no task of its own starts no turn, and the bound is what
  // keeps it from staying unaddressable: it claims anyway, and the lane kept for it is handed
  // over then. This case submits no prompt at all.
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "5" } })
  await pane.claim.claimed
  expect(pane.remembered).toEqual([String(registeredClaim["claimToken"])])
  expect(pane.stops()).toBe(0)
})

test("a bound this pane's environment states badly is warned about on the pane's own log line", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "soon" } })
  pane.submitPrompt()
  await pane.claim.claimed
  expect(pane.lines).toEqual([
    'warn: legion: LEGION_CLAIM_FIRST_TURN_BOUND_MS is not an integer of 0 or more; using 30000 {"value":"soon"}',
  ])
  expect(pane.remembered).toEqual([String(registeredClaim["claimToken"])])
})

// dispatch://INFRA-2694: the daemon serves each caller the shape that caller's own contract
// describes, and reads that contract from a request header. The client the channel server makes
// for a Legion pane (`paneDaemonClient`) states this build's own manifest number on every
// request it makes, a GET included.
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

// A Legion pane whose inbound messages are off cannot get its task: the server says why on the
// pane's log and ends the pane, `claude`, its parent.
test("stopPane says why on the pane's log and ends the pane", () => {
  const pane = paneServer()
  try {
    stopPane(INBOUND_OFF, pane.server)

    expect(pane.written.mock.calls.map(([line]) => line)).toEqual([
      `[legion] ${INBOUND_OFF}; stopping the pane so the daemon launches it again\n`,
    ])
    expect(pane.kills.mock.calls).toEqual([[process.ppid, "SIGTERM"]])
  } finally {
    pane.restore()
  }
})

// The server's stop has begun before the server reached that point (R24 of
// dispatch://INFRA-3589): the pane writes nothing on stderr, and the stop, which ends the pane
// already, sends `claude` no SIGTERM of its own.
test("stopPane once the server's stop has begun writes nothing and ends nothing", () => {
  const pane = paneServer()
  try {
    pane.stop()
    stopPane(INBOUND_OFF, pane.server)

    expect(pane.written).not.toHaveBeenCalled()
    expect(pane.kills).not.toHaveBeenCalled()
  } finally {
    pane.restore()
  }
})

test.each(["register", "ready"] as const)(
  "R1 Claude late %s keeps an early turn and returns genuine ready",
  async (stage) => {
    const configDir = await tempDir()
    await mkdir(join(configDir, "projects", "p"), { recursive: true })
    await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
    const asked = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let attempts = 0
    let time = 0
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        const route = new URL(request.url).pathname
        if (route.endsWith(`/claims/${stage}`)) {
          if (++attempts === 1) return new Response("proxy restarting", { status: 503 })
          asked.resolve()
          await release.promise
        }
        return route.endsWith("/claims/register")
          ? Response.json(registeredClaim)
          : new Response(null, { status: 204 })
      },
    })
    const abort = new AbortController()
    const roles: string[] = []
    const turn: { started?: () => void } = {}
    const claim = startLegionClaim({
      pane: {
        daemonUrl: String(server.url),
        bootToken: fixtureSecret("boot"),
        configDir,
        launcherSaves: false,
      },
      sessionID: SESSION,
      daemon: createLegionDaemonClient(String(server.url), { pluginContract: PLUGIN_CONTRACT }),
      clientInstanceID: INSTANCE,
      client: {
        setRole: async ({ role }) => {
          roles.push(role)
          return {
            claimed: true,
            interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
            warnings: [],
          }
        },
      },
      session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
      signal: abort.signal,
      log: () => undefined,
      stop: () => {
        throw new Error("no stop expected")
      },
      onFirstTurn: (started) => {
        turn.started = started
      },
      env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" },
      restart: {
        now: () => time,
        sleep: async () => {
          time += 61 * 60_000
        },
      },
    })
    try {
      await asked.promise
      turn.started?.()
      expect(roles).toEqual([])
      expect(time).toBe(61 * 60_000)
      release.resolve()
      expect((await claim.booted).kind).toBe("ready")
      await claim.claimed
      expect(roles).toEqual([registeredClaim["claimToken"] as string])
    } finally {
      abort.abort()
      release.resolve()
      server.stop(true)
    }
  },
)

test("R1 Claude host stop cancels an unanswered register and returns stopped", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const asked = Promise.withResolvers<void>()
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () => {
      asked.resolve()
      return new Promise<Response>(() => undefined)
    },
  })
  const abort = new AbortController()
  const lines: string[] = []
  const claim = startLegionClaim({
    pane: {
      daemonUrl: String(server.url),
      bootToken: fixtureSecret("boot"),
      configDir,
      launcherSaves: false,
    },
    sessionID: SESSION,
    daemon: createLegionDaemonClient(String(server.url), { pluginContract: PLUGIN_CONTRACT }),
    clientInstanceID: INSTANCE,
    client: {
      setRole: async () => {
        throw new Error("no role expected")
      },
    },
    session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
    signal: abort.signal,
    log: (line) => lines.push(line),
    stop: () => {
      throw new Error("no extra stop expected")
    },
    onFirstTurn: firstTurnNow,
  })
  try {
    await asked.promise
    abort.abort()
    expect(await claim.booted).toEqual({ kind: "stopped" })
    await claim.claimed
    expect(lines).toEqual([])
  } finally {
    abort.abort()
    server.stop(true)
  }
})

test.each(["ready", "refused"] as const)(
  "P2 Claude contact cadence waits for successful boot: %s",
  async (outcome) => {
    useRowGuard(5_000)
    const configDir = await tempDir()
    await mkdir(join(configDir, "projects", "p"), { recursive: true })
    await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
    const register = Promise.withResolvers<Response>()
    const ready = Promise.withResolvers<Response>()
    let registering = false
    let readyPending = false
    const requests: {
      readonly path: string
      readonly body: Record<string, unknown>
      readonly at: number
    }[] = []
    const work = "the implementing phase of LEGION-208"
    // The golden registration is an architect's, and the phase hook reminds no architect.
    const implementer: Record<string, unknown> & {
      readonly role: string
      readonly claimToken: string
    } = {
      ...registeredClaim,
      role: "implementer",
      claimToken: "legion-legion-legion-208-implementer",
    }
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        const path = new URL(request.url).pathname
        const body = (await request.json()) as Record<string, unknown>
        requests.push({ path, body, at: Date.now() })
        if (path === "/legion/v1/claims/register") {
          registering = true
          return register.promise
        }
        if (path === "/legion/v1/claims/ready") {
          readyPending = true
          return ready.promise
        }
        if (path === "/legion/v1/claims/owed") return Response.json({ owes: true, work })
        if (path === "/legion/v1/claims/activity") return new Response(null, { status: 204 })
        return Response.json({ error: "unexpected route" }, { status: 404 })
      },
    })
    const abort = new AbortController()
    const rawDaemon = createLegionDaemonClient(String(server.url), {
      pluginContract: PLUGIN_CONTRACT,
    })
    let settledOwed = 0
    const daemon = {
      ...rawDaemon,
      owed: (...args: Parameters<typeof rawDaemon.owed>) =>
        rawDaemon.owed(...args).finally(() => {
          settledOwed += 1
        }),
    }
    const roles: string[] = []
    const inbox: string[] = []
    const lines: string[] = []
    let reportTurn: (() => void) | undefined
    let turnStarted = false
    let stops = 0
    jest.useFakeTimers()
    const claim = startLegionClaim({
      pane: {
        daemonUrl: String(server.url),
        bootToken: fixtureSecret("boot"),
        configDir,
        launcherSaves: false,
      },
      sessionID: SESSION,
      daemon,
      clientInstanceID: INSTANCE,
      client: {
        setRole: async ({ role }) => {
          roles.push(role)
          return {
            claimed: true,
            interest: { session_id: SESSION, machine_id: "m", dir: "/w", topics: [] },
            warnings: [],
          }
        },
      },
      session: { rememberRole: async () => undefined, onRoleRegained: () => undefined },
      signal: abort.signal,
      log: (line) => {
        lines.push(line)
      },
      stop: () => {
        stops += 1
      },
      onFirstTurn: (started) => {
        reportTurn = started
        if (turnStarted) started()
      },
      env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" },
    })
    let bootDone = false
    let bootError: unknown
    void claim.booted.then(
      () => {
        bootDone = true
      },
      (error: unknown) => {
        bootError = error
        bootDone = true
      },
    )
    const endpoint = createPhaseHookEndpoint({
      stateFile: phaseStallFile(configDir, SESSION),
      claim: claim.capability,
      booted: claim.booted,
      firstTurnStarted: () => {
        turnStarted = true
        reportTurn?.()
      },
      sessionStateDirectory: () => join(configDir, "dispatch-state", SESSION),
      readOwed: (question, signal) => daemon.owed(question, { signal }),
      reportNews: (input, signal) => daemon.waitNews(input, { signal }),
      reportActivity: (activity, signal) => daemon.activity(activity, { signal }),
      inbox: async (text) => {
        inbox.push(text)
      },
      publish: async () => ({}),
      env: {
        LEGION_PROJECT: "legion",
        LEGION_STALL_REMINDER_MS: "1000",
        LEGION_STALL_WAITING_MS: "2000",
        LEGION_STALL_RESUME_MS: "1000",
        LEGION_STALL_ARCHITECT_AFTER: "99",
      },
      log: paneReminderLog((line) => {
        lines.push(line)
      }),
    })
    const reads = () => requests.filter(({ path }) => path === "/legion/v1/claims/owed")
    const marked = () => reads().filter(({ body }) => body["lease"] === true)
    try {
      await turnsUntil("Claude's registration request", () => registering || bootDone)
      if (bootError !== undefined) throw bootError
      expect(registering).toBe(true)
      expect(claim.capability()).toBeUndefined()
      await endpoint.handle({ event: "UserPromptSubmit", prompt: "Start implementing." })
      jest.advanceTimersByTime(60_000)
      await turn()
      expect(reads()).toEqual([])
      expect(bootDone).toBe(false)

      register.resolve(Response.json(implementer))
      await turnsUntil("Claude's pending ready request", () => readyPending || bootDone)
      if (bootError !== undefined) throw bootError
      expect(readyPending).toBe(true)
      expect(claim.capability()).toBeDefined()
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." }),
      ).toMatchObject({
        decision: "block",
        reason: expect.stringContaining(work),
      })
      expect(reads().map(({ body }) => body)).toEqual([
        {
          claimToken: implementer.claimToken,
          sessionId: SESSION,
          secret: implementer["secret"],
        },
      ])
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still working." }),
      ).toEqual({})
      jest.advanceTimersByTime(1000)
      await turnsUntil("Claude's pre-ready reminder timer to read owed", () => reads().length > 1)
      await turnsUntil("Claude's pre-ready reminder to reach the inbox", () => inbox.length > 0)
      expect(
        reads().every(({ body }) => body["lease"] === undefined || body["lease"] === false),
      ).toBe(true)
      expect(inbox).toHaveLength(1)
      await endpoint.handle({ event: "UserPromptSubmit", prompt: inbox[0] ?? "" })
      jest.advanceTimersByTime(60_000)
      await turn()
      expect(marked()).toEqual([])
      expect(bootDone).toBe(false)

      ready.resolve(
        outcome === "ready"
          ? new Response(null, { status: 204 })
          : Response.json({ error: "this claim's process was retired" }, { status: 409 }),
      )
      await turnsUntil("Claude's boot to return", () => bootDone)
      if (bootError !== undefined) throw bootError
      expect((await claim.booted).kind).toBe(outcome === "ready" ? "ready" : "stopped")
      expect(stops).toBe(outcome === "ready" ? 0 : 1)
      const returnedAt = Date.now()
      const delivered = inbox.length
      expect(marked()).toEqual([])
      jest.advanceTimersByTime(29_999)
      await turn()
      expect(marked()).toEqual([])
      jest.advanceTimersByTime(1)
      if (outcome === "refused") {
        jest.advanceTimersByTime(60_000)
        await turn()
        expect(marked()).toEqual([])
        expect(roles).toEqual([])
        return
      }
      await claim.claimed
      expect(roles).toEqual([implementer.claimToken])
      await turnsUntil(
        "Claude's first post-ready lease-marked owed request",
        () => marked().length > 0,
        {
          state: () => JSON.stringify(requests),
        },
      )
      expect(marked()).toEqual([
        {
          path: "/legion/v1/claims/owed",
          at: returnedAt + 30_000,
          body: {
            claimToken: implementer.claimToken,
            sessionId: SESSION,
            secret: implementer["secret"],
            lease: true,
          },
        },
      ])
      await turnsUntil(
        "Claude's first post-ready lease-marked owed read to settle",
        () => settledOwed >= reads().length,
      )
      await turn()
      jest.advanceTimersByTime(30_000)
      await turnsUntil(
        "Claude's second post-ready lease-marked owed request",
        () => marked().length > 1,
      )
      expect(marked().map(({ at }) => at - returnedAt)).toEqual([30_000, 60_000])
      expect(inbox).toHaveLength(delivered)
      abort.abort()
      jest.advanceTimersByTime(60_000)
      await turn()
      expect(marked()).toHaveLength(2)
    } finally {
      abort.abort()
      endpoint.stop()
      register.resolve(Response.json(implementer))
      ready.resolve(new Response(null, { status: 204 }))
      await claim.booted
      jest.useRealTimers()
      server.stop(true)
    }
  },
  5_000,
)
