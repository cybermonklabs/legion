import { afterEach, beforeEach, expect, jest, setDefaultTimeout, spyOn, test } from "bun:test"
import { mkdir, mkdtemp, readFile, rm, stat, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher"
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import { settled } from "@legion/test-fixtures/wait"
import pkg from "../package.json" with { type: "json" }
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
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

setDefaultTimeout(HANG_GUARD_MS)
beforeEach(() => useRowGuard(HANG_GUARD_MS))

const SESSION = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"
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

const leavesRole = ({ claimToken }: Record<string, unknown>): string =>
  `this plugin claims no role at Envoy, so ${claimToken} is for envoy-agent to claim`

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
test("registers once the transcript exists, says ready, and leaves the role of its claim to envoy-agent", async () => {
  const configDir = await tempDir()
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
  expect(lines).toEqual([leavesRole(registered)])
})

test("a registration the daemon refuses logs the refusal and stops the pane", async () => {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const refusal = await daemonFixture("error.json")
  const { fetch } = daemonAnswering(() => Response.json(refusal, { status: 409 }))
  const lines: string[] = []
  let stops = 0
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "spent", configDir, launcherSaves: false },
    sessionID: SESSION,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch,
    }),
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
  expect(claim.capability()).toBeUndefined()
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
    await expect(stat(pane.transcript)).rejects.toMatchObject({ code: "ENOENT" })
    jest.advanceTimersByTime(24)
    await turn()
    expect(pane.lines).toEqual([])
    jest.advanceTimersByTime(1)
    await pane.claim.claimed
    await expect(stat(pane.transcript)).rejects.toMatchObject({ code: "ENOENT" })
    expect(pane.stopped()).toBe(false)
    expect(pane.lines).toEqual([leavesRole(registeredClaim)])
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

test("a controller registers, though it works for no issue", async () => {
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
    expect(pane.stopped()).toBe(false)
    expect(pane.lines).toEqual([leavesRole(registeredController)])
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
}): Promise<{
  readonly submitPrompt: () => void
  readonly claim: LegionClaim
  readonly posted: Posted[]
  readonly lines: string[]
  readonly stops: () => number
}> {
  const configDir = await tempDir()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${SESSION}.jsonl`), "{}\n")
  const { posted, fetch } = daemonAnswering((path) =>
    path.endsWith("/claims/register")
      ? Response.json(registeredClaim)
      : new Response(null, { status: 204 }),
  )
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
    signal: new AbortController().signal,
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
  return { submitPrompt, claim, posted, lines, stops: () => stops }
}

test("the claim of the role is due at the turn the server signals, not at the boot, and two turns make it due once", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "600000" } })

  expect(pane.posted.map(({ path }) => path)).toEqual([
    "/legion/v1/claims/register",
    "/legion/v1/claims/ready",
  ])
  expect(pane.lines).toEqual([])

  pane.submitPrompt()
  pane.submitPrompt()
  await pane.claim.claimed

  expect(pane.stops()).toBe(0)
  expect(pane.lines).toEqual([leavesRole(registeredClaim)])
})

test("a prompt submitted before the boot registered its step makes no claim due, the next one does", async () => {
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
  expect(pane.lines).toEqual([])

  pane.submitPrompt()
  await pane.claim.claimed
  expect(pane.lines).toEqual([leavesRole(registeredClaim)])
  expect(pane.stops()).toBe(0)
})

test("the claim of a pane that submits no prompt is due at the bound its environment sets", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "5" } })
  await pane.claim.claimed
  expect(pane.lines).toEqual([leavesRole(registeredClaim)])
  expect(pane.stops()).toBe(0)
})

// If this test fails because it is brittle, delete it.
test("a bound this pane's environment states badly is warned about on the pane's own log line", async () => {
  const pane = await registeredPane({ env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: "soon" } })
  pane.submitPrompt()
  await pane.claim.claimed
  expect(pane.lines).toEqual([
    'warn: legion: LEGION_CLAIM_FIRST_TURN_BOUND_MS is not an integer of 0 or more; using 30000 {"value":"soon"}',
    leavesRole(registeredClaim),
  ])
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
