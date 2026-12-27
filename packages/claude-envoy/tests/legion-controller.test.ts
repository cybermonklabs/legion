import { beforeEach, expect, setDefaultTimeout, test } from "bun:test"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { setImmediate as nextTurn } from "node:timers/promises"
import { legionControllerNoticeSubject } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import {
  EnvoyApiError,
  type SetRoleInput,
  type SetRoleResult,
} from "@legion/envoy-client/transport"
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { defaultCallBoundMs } from "@legion/pi-shared/stall-limits"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import pkg from "../package.json" with { type: "json" }
import type { FollowResult } from "../src/envoy-channel-server"
import { SAVED_MARKER_SUFFIX } from "../src/legion-claim"
import {
  type ControllerClaim,
  controllerCallBoundMs,
  startControllerClaim,
} from "../src/legion-controller"

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

setDefaultTimeout(HANG_GUARD_MS)
beforeEach(() => useRowGuard(HANG_GUARD_MS))

const SESSION = "4c1d2e3f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"
const NEXT_SESSION = "7d2e3f4a-6b5c-4d7e-8f9a-1b2c3d4e5f60"
const INSTANCE = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
const BOOT_TOKEN = fixtureSecret("boot")
const LAUNCH = { LEGION_PROJECT: "legion" }

const temporaryDirectory = temporaryDirectories("claude-envoy-controller-")

async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

const registration = await daemonFixture("register-controller.json")
const CLAIM_TOKEN = String(registration["claimToken"])

async function writeTranscript(configDir: string, sessionID: string): Promise<string> {
  const project = join(configDir, "projects", "-work")
  await mkdir(project, { recursive: true })
  const file = join(project, `${sessionID}.jsonl`)
  await writeFile(file, "{}\n")
  return file
}

interface DaemonCall {
  readonly path: string
  readonly body: unknown
}

interface RigOptions {
  readonly env?: NodeJS.ProcessEnv
  readonly launcherSaves?: boolean
  readonly answer?: (path: string) => Response | undefined
  readonly setRole?: (input: SetRoleInput) => Promise<SetRoleResult | undefined>
  readonly follow?: () => FollowResult
}

interface ControllerRig extends AsyncDisposable {
  readonly claim: ControllerClaim
  readonly configDir: string
  readonly calls: DaemonCall[]
  readonly setRoles: SetRoleInput[]
  readonly steps: string[]
  readonly followed: (readonly string[])[]
  readonly lines: string[]
  readonly stops: () => number
  readonly moveTo: (sessionID: string) => void
  readonly pausedAgain: (times: number) => Promise<void>
}

function controllerRig(options: RigOptions = {}): ControllerRig {
  const configDir = temporaryDirectory()
  const calls: DaemonCall[] = []
  const setRoles: SetRoleInput[] = []
  const steps: string[] = []
  const followed: (readonly string[])[] = []
  const lines: string[] = []
  const stopping = new AbortController()
  const pauses: { left: number; readonly passed: () => void }[] = []
  let session = SESSION
  let stops = 0
  const daemonFetch = (async (input, init) => {
    const { pathname: path } = new URL(input.toString())
    calls.push({ path, body: init?.body === undefined ? undefined : JSON.parse(String(init.body)) })
    steps.push(path)
    const answered = options.answer?.(path)
    if (answered !== undefined) return answered
    if (path === "/healthz") return Response.json({ project: "legion" })
    if (path === "/legion/v1/claims/register") return Response.json(registration)
    if (path === "/legion/v1/claims/ready") return new Response(null, { status: 204 })
    return Response.json({ code: "INTERNAL", error: "unexpected route" }, { status: 500 })
  }) as typeof fetch
  const claim = startControllerClaim({
    pane: {
      daemonUrl: "http://daemon.test",
      bootToken: BOOT_TOKEN,
      configDir,
      launcherSaves: options.launcherSaves ?? false,
    },
    env: options.env ?? LAUNCH,
    sessionID: () => session,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: PLUGIN_CONTRACT,
      fetch: daemonFetch,
    }),
    client: {
      setRole: async (input) => {
        setRoles.push(input)
        steps.push(`role ${input.sessionID}`)
        return (
          (await options.setRole?.(input)) ?? {
            claimed: true,
            interest: { session_id: input.sessionID, machine_id: "m", dir: "/w", topics: [] },
            warnings: [],
          }
        )
      },
    },
    clientInstanceID: INSTANCE,
    session: {
      rememberRole: async (role) => {
        steps.push(`remember ${role}`)
      },
      follow: async (topics) => {
        followed.push(topics)
        steps.push("follow")
        return options.follow?.() ?? { added: topics, warnings: [] }
      },
    },
    signal: stopping.signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    roleRetryFirstDelayMs: 1,
    delay: async (_ms, signal) => {
      for (const waiting of pauses) {
        waiting.left -= 1
        if (waiting.left === 0) waiting.passed()
      }
      await nextTurn()
      signal.throwIfAborted()
    },
  })
  return {
    claim,
    configDir,
    calls,
    setRoles,
    steps,
    followed,
    lines,
    stops: () => stops,
    moveTo: (next) => {
      session = next
    },
    pausedAgain: (times) => {
      const { promise, resolve } = Promise.withResolvers<void>()
      pauses.push({ left: times, passed: resolve })
      return promise
    },
    [Symbol.asyncDispose]: async () => {
      stopping.abort()
      await claim.claimed
    },
  }
}

const REFUSED = (): Response =>
  Response.json({ code: "INTERNAL", error: "the store is down" }, { status: 500 })

test("a controller's session registers and holds a claim with no issue and no tree", async () => {
  await using rig = controllerRig()
  expect(rig.claim.capability()).toBeUndefined()
  const transcript = await writeTranscript(rig.configDir, SESSION)
  await rig.claim.claimed

  expect(rig.calls).toEqual([
    { path: "/healthz", body: undefined },
    {
      path: "/legion/v1/claims/register",
      body: {
        bootToken: BOOT_TOKEN,
        sessionId: SESSION,
        ompSessionFile: transcript,
        agentId: SESSION,
        pluginContract: PLUGIN_CONTRACT,
      },
    },
    {
      path: "/legion/v1/claims/ready",
      body: {
        claimToken: CLAIM_TOKEN,
        sessionId: SESSION,
        secret: registration["secret"],
        generation: registration["generation"],
      },
    },
  ])
  const capability = rig.claim.capability()
  expect(capability).toStrictEqual({
    sessionID: SESSION,
    role: "controller",
    claimToken: CLAIM_TOKEN,
    secret: String(registration["secret"]),
    generation: Number(registration["generation"]),
  })
  expect(rig.lines).toEqual([])
  expect(rig.stops()).toBe(0)
})

test("a controller holds its role and its topics before it says it is ready", async () => {
  await using rig = controllerRig()
  await writeTranscript(rig.configDir, SESSION)
  await rig.claim.claimed

  expect(rig.steps).toEqual([
    "/healthz",
    "/legion/v1/claims/register",
    `role ${SESSION}`,
    `remember ${CLAIM_TOKEN}`,
    "follow",
    "/legion/v1/claims/ready",
  ])
  expect(rig.setRoles[0]).toMatchObject({
    role: CLAIM_TOKEN,
    soft: true,
    clientInstanceID: INSTANCE,
  })
  expect(rig.followed).toEqual([[legionControllerNoticeSubject("legion")]])
})

test("a controller is claimed again under the session id a /clear moved it to", async () => {
  await using rig = controllerRig()
  await writeTranscript(rig.configDir, SESSION)
  await rig.claim.claimed
  const transcript = await writeTranscript(rig.configDir, NEXT_SESSION)
  rig.moveTo(NEXT_SESSION)
  await rig.claim.sessionChanged()

  const registrations = rig.calls.filter(({ path }) => path === "/legion/v1/claims/register")
  expect(registrations).toHaveLength(2)
  expect(registrations[1]?.body).toMatchObject({
    bootToken: BOOT_TOKEN,
    sessionId: NEXT_SESSION,
    ompSessionFile: transcript,
  })
  expect(rig.claim.capability()?.sessionID).toBe(NEXT_SESSION)
  expect(rig.setRoles.map(({ sessionID }) => sessionID)).toEqual([SESSION, NEXT_SESSION])
  expect(rig.followed).toHaveLength(2)
  expect(rig.calls.at(-1)).toMatchObject({
    path: "/legion/v1/claims/ready",
    body: { sessionId: NEXT_SESSION },
  })

  await rig.claim.sessionChanged()
  expect(rig.calls.filter(({ path }) => path === "/legion/v1/claims/register")).toHaveLength(2)
})

test("a controller waits for the launcher's save of the session it launched, and for none after a /clear", async () => {
  await using rig = controllerRig({ launcherSaves: true })
  const transcript = await writeTranscript(rig.configDir, SESSION)
  await rig.pausedAgain(3)
  expect(rig.calls).toEqual([])
  await writeFile(`${transcript}${SAVED_MARKER_SUFFIX}`, "")
  await rig.claim.claimed
  expect(rig.claim.capability()?.sessionID).toBe(SESSION)

  await writeTranscript(rig.configDir, NEXT_SESSION)
  rig.moveTo(NEXT_SESSION)
  await settled("the claim of a session the launcher saves nothing of", rig.claim.sessionChanged())
  expect(rig.claim.capability()?.sessionID).toBe(NEXT_SESSION)
})

test("a controller claims its role again while the listener answers 503", async () => {
  let refusals = 2
  await using rig = controllerRig({
    setRole: async () => {
      if (refusals === 0) return undefined
      refusals -= 1
      throw new EnvoyApiError({
        method: "POST",
        url: "http://envoy.test/v1/roles/set",
        status: 503,
        responseBody: JSON.stringify({ error: "the role store is busy" }),
      })
    },
  })
  await writeTranscript(rig.configDir, SESSION)
  await rig.claim.claimed

  expect(rig.setRoles).toHaveLength(3)
  expect(rig.calls.at(-1)?.path).toBe("/legion/v1/claims/ready")
  expect(rig.stops()).toBe(0)
})

const CLAIM_FAILURES: readonly (readonly [string, RigOptions, string])[] = [
  [
    "the daemon serves another project",
    { answer: (path) => (path === "/healthz" ? Response.json({ project: "other" }) : undefined) },
    "legion-other-controller",
  ],
  [
    "the daemon refuses the registration",
    { answer: (path) => (path === "/legion/v1/claims/register" ? REFUSED() : undefined) },
    "the store is down",
  ],
  [
    "the daemon registers another role",
    {
      answer: (path) =>
        path === "/legion/v1/claims/register"
          ? Response.json({ ...registration, claimToken: "legion-other-controller" })
          : undefined,
    },
    "legion-other-controller",
  ],
  [
    "another live session holds the role",
    { setRole: async () => ({ claimed: false, holder: "ses_other" }) as SetRoleResult },
    "held by live session ses_other",
  ],
  [
    "the listener does not register its topics",
    { follow: () => ({ added: [], warnings: [], registrationError: "the listener is down" }) },
    "the listener is down",
  ],
  ["its launch names no project", { env: {} }, "LEGION_PROJECT"],
]

test.each(CLAIM_FAILURES)(
  "a controller's pane stops, and says it is ready to nobody, when %s",
  async (_, options, why) => {
    await using rig = controllerRig(options)
    await writeTranscript(rig.configDir, SESSION)
    await rig.claim.claimed

    expect(rig.stops()).toBe(1)
    expect(rig.lines.join("\n")).toContain(why)
    expect(rig.calls.map(({ path }) => path)).not.toContain("/legion/v1/claims/ready")
  },
)

test("a controller whose claim fails again after a /clear stops its pane", async () => {
  let down = false
  await using rig = controllerRig({ answer: () => (down ? REFUSED() : undefined) })
  await writeTranscript(rig.configDir, SESSION)
  await rig.claim.claimed
  await writeTranscript(rig.configDir, NEXT_SESSION)
  down = true
  rig.moveTo(NEXT_SESSION)
  await rig.claim.sessionChanged()

  expect(rig.stops()).toBe(1)
  expect(rig.lines.join("\n")).toContain("the store is down")
})

test("a controller says which of the daemon's answer it does not load", async () => {
  const repositorySkills = [{ path: ".claude/skills/widgets/SKILL.md", content: "d2lkZ2V0cw==" }]
  await using rig = controllerRig({
    answer: (path) =>
      path === "/legion/v1/claims/register"
        ? Response.json({ ...registration, repositorySkills })
        : undefined,
  })
  await writeTranscript(rig.configDir, SESSION)
  await rig.claim.claimed

  expect(rig.lines).toHaveLength(1)
  expect(rig.lines[0]).toContain("default repository's skills")
  expect(rig.stops()).toBe(0)
})

test("only a controller's tool call is bound, at the bound its role's limits name", () => {
  const log = { warn: () => undefined }
  expect(controllerCallBoundMs({}, log, "controller")).toBe(defaultCallBoundMs("controller"))
  expect(controllerCallBoundMs({}, log, "implementer")).toBe(0)
  expect(controllerCallBoundMs({}, log, undefined)).toBe(0)
  expect(controllerCallBoundMs({ LEGION_STALL_CALL_BOUND_MS: "250" }, log, "controller")).toBe(250)
})
