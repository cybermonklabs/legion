import { expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { once } from "node:events"
import { chmod, readdir, readFile, rename, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { SUBJECT_TOKEN_TYPE_KUBERNETES, TOKEN_PATH } from "@legion/cipher-client/wire"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { isCodexReminder } from "../src/legion/codex-phase-news"
import {
  childId,
  codexRoleFixture,
  entry,
  registration,
  startPhaseFixture,
  threadId,
} from "./codex-role-fixture"

const { scratch } = codexRoleFixture()

async function checkPhaseNotice(activity: "probe" | "tool-call"): Promise<void> {
  const home = scratch()
  const configFile = join(home, "envoy.json")
  const tokenFile = join(home, "projected-token")
  const projectedToken = fixtureSecret("proj")
  const listenerToken = fixtureSecret("envoy")
  const trades: URLSearchParams[] = []
  const published: { authorization: string | null; body: Record<string, unknown> }[] = []
  let taskReads = 0
  const secondTask = Promise.withResolvers<void>()
  const broker = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== TOKEN_PATH)
        return new Response(null, { status: 404 })
      trades.push(new URLSearchParams(await request.text()))
      return Response.json({
        access_token: listenerToken,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        credential_id: "fixture-broker-credential",
      })
    },
  })
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      if (new URL(request.url).pathname !== "/v1/messages/publish")
        return new Response(null, { status: 404 })
      const body = (await request.json()) as Record<string, unknown>
      published.push({ authorization: request.headers.get("Authorization"), body })
      return Response.json({
        event_id: "fixture-notice",
        source_event_id: "fixture-notice",
        dedupe_key: body["idempotency_key"],
        payload_summary: body["message"],
        trace_id: "fixture-trace",
        source: "agent",
        source_session: threadId,
        topic: body["topic"],
        issued_at: Date.now(),
        holder: "architect-session",
      })
    },
  })
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed":
          return Response.json({
            owes: true,
            work: "the implementation",
            architect: "legion-fixture-root-architect",
          })
        case "/legion/v1/claims/task":
          taskReads += 1
          if (taskReads === 2) await secondTask.promise
          return Response.json({ task: "" })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  try {
    await writeFile(configFile, JSON.stringify({ envoy: { url: listener.url.origin } }))
    await writeFile(tokenFile, `${projectedToken}\n`, { mode: 0o600 })
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
    await writeFile(
      join(home, ROLE_KEY_FILE),
      privateKey.export({ type: "pkcs8", format: "pem" }),
      {
        mode: 0o600,
      },
    )
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
      ...(activity === "tool-call" && { holdQueue: "answer" }),
      env: {
        AGENT_SECRETS_KEY_DIR: home,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
        AGENT_SECRETS_URL: broker.url.origin,
        DISPATCH_TOKEN_BROKER: "1",
        ENVOY_CONFIG_FILE: configFile,
        ENVOY_TOKEN: fixtureSecret("unused"),
        LEGION_STALL_ARCHITECT_AFTER: "2",
        LEGION_STALL_REMINDER_MS: "25",
      },
    })
    try {
      await role.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
      )
      const reminder = await until(
        "the phase reminder to reach the native queue",
        () => role.queued[0],
      )
      expect(reminder.text).toContain("the implementation still owed")
      if (activity === "tool-call") {
        await role.send({ event: "turn-started" }, { event: "turn-input", ...reminder })
        await role.handled()
        const phase = Bun.file(join(home, `phase-${threadId}.json`))
        expect(await phase.json()).toMatchObject({ count: 1 })
        role.releaseQueue()
        await role.send({ event: "tool-call" })
        const exit = await role.finish()
        expect(await phase.json()).toMatchObject({ count: 0 })
        expect(exit).toEqual({ code: 0, stderr: "" })
        expect(taskReads).toBe(1)
        expect(published).toEqual([])
        expect(trades).toEqual([])
        return
      }
      await role.send({ event: "probe" })
      await role.handled()
      secondTask.resolve()
      await until("the daemon to receive two phase reminder task reads", () => taskReads >= 2)
      await until("the broker to receive the phase notice credential exchange", () => trades.length)
      await until("the configured listener to receive the architect notice", () => published.length)
      expect(published).toEqual([
        {
          authorization: `DPoP ${listenerToken}`,
          body: expect.objectContaining({
            source_session: threadId,
            topic: "notifications.role.legion-fixture-root-architect",
            message: expect.stringContaining("has let 2 reminders go unanswered"),
          }),
        },
      ])
      expect(trades.map((trade) => trade.get("session"))).toEqual([threadId])
      expect(trades[0]?.get("subject_token")).toBe(projectedToken)
      expect(trades[0]?.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_KUBERNETES)
      await role.close()
    } finally {
      secondTask.resolve()
      await role.kill()
    }
  } finally {
    await Promise.all([daemon.stop(true), listener.stop(true), broker.stop(true)])
  }
}

test("Codex phase notices use the configured listener and the parent thread's broker credential", () =>
  checkPhaseNotice("probe"))

test("Codex joint phase ordering resets the unanswered reminder count on a matched tool call", () =>
  checkPhaseNotice("tool-call"))

function owingDaemon(beforeTask?: () => Promise<void>, claim = () => registration) {
  return Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(claim())
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed":
          return Response.json({ owes: true, work: "the implementation" })
        case "/legion/v1/claims/task":
          await beforeTask?.()
          return Response.json({ task: "" })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
}

test.each([
  {
    fault: "is gone",
    recorded: false,
    cause: (root: string) => rename(root, `${root}.aside`),
  },
  {
    fault: "takes no file",
    recorded: false,
    async cause(root: string) {
      await rename(join(root, threadId), join(root, "aside"))
      await writeFile(join(root, threadId), "")
    },
  },
  {
    fault: "is open to others",
    recorded: true,
    cause: (root: string) => chmod(root, 0o755),
  },
])(
  "a phase reminder reaches Codex when the directory of its record $fault",
  async ({ cause, recorded }) => {
    const home = scratch()
    let caused: Promise<void> | undefined
    const daemon = owingDaemon(() => {
      caused ??= cause(join(home, ".legion-phase-news"))
      return caused
    })
    try {
      const role = await startPhaseFixture({
        home,
        daemon: daemon.url.origin,
        generation: registration.generation,
        env: { LEGION_STALL_REMINDER_MS: "25" },
      })
      try {
        await role.send(
          { event: "turn-started", text: "Implement the change." },
          { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
        )
        const reminder = await until("the phase reminder to reach the native queue", () => {
          expect(role.stderr()).not.toContain("did not reach this worker")
          return role.queued[0]
        })
        expect(reminder.text).toContain("the implementation still owed")
        expect(isCodexReminder(home, threadId, reminder.clientId)).toBe(recorded)
        if (!recorded) {
          await until("the warning that the reminder has no record", () =>
            role.stderr().includes("legion: a Codex phase reminder is sent with no record: "),
          )
        }
      } finally {
        await role.kill()
      }
    } finally {
      await daemon.stop(true)
    }
  },
)

test("a phase reminder that Codex took without an answer still says that it has no record", async () => {
  const home = scratch()
  let caused: Promise<void> | undefined
  const daemon = owingDaemon(() => {
    caused ??= rename(join(home, ".legion-phase-news"), join(home, "aside"))
    return caused
  })
  try {
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
      queueLeaves: true,
      env: { LEGION_STALL_REMINDER_MS: "25" },
    })
    try {
      await role.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
      )
      await until("the failed send to be reported", () =>
        role.stderr().includes("did not reach this worker"),
      )
      expect(role.queued[0]?.text).toContain("the implementation still owed")
      expect(role.stderr()).toContain("legion: a Codex phase reminder is sent with no record: ")
      expect(role.stderr()).toContain("legion: The private Codex queue closed before replying")
    } finally {
      await role.kill()
    }
  } finally {
    await daemon.stop(true)
  }
})

test("a phase reminder that a stop finds on its way to Codex still arrives", async () => {
  const home = scratch()
  const ended = "the lifecycle input ended"
  const preload = join(home, "tell-input-end.ts")
  await writeFile(
    preload,
    `process.stdin.once("end", () => process.stderr.write(${JSON.stringify(`${ended}\n`)}))
`,
  )
  const daemon = owingDaemon()
  try {
    const role = await startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: registration.generation,
      holdQueue: "greeting",
      lifecyclePreload: preload,
      env: { LEGION_STALL_REMINDER_MS: "25" },
    })
    try {
      await role.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
      )
      await role.handled()
      await until("the reminder to dial the native queue", () =>
        role.queueMethods.includes("initialize"),
      )
      const finished = role.finish()
      await until("the lifecycle to see its input end", () => role.stderr().includes(ended))
      role.releaseQueue()
      expect(await finished).toEqual({
        code: 0,
        stderr: `${ended}
`,
      })
      expect(role.queued.map(({ text }) => text)).toEqual([
        expect.stringContaining("the implementation still owed"),
      ])
    } finally {
      await role.kill()
    }
  } finally {
    await daemon.stop(true)
  }
})

async function childOf(parent: number) {
  for (const pid of await readdir("/proc")) {
    const status = await readFile(`/proc/${pid}/status`, "utf8").catch(() => "")
    if (!status.includes(`\nPPid:\t${parent}\n`)) continue
    const parts = async (file: string) =>
      (await readFile(`/proc/${pid}/${file}`, "utf8")).split("\0")
    const variables = (await parts("environ")).map((entry) => entry.split("=")[0])
    return { command: await parts("cmdline"), variables }
  }
  return undefined
}

test.each([
  { records: "arrives once under its own id", recorded: true },
  { records: "arrives once also when it cannot be recorded", recorded: false },
])(
  "a phase reminder on its way to Codex outlives a killed lifecycle while the queue lives, and $records",
  async ({ recorded }) => {
    const home = scratch()
    const daemon = owingDaemon()
    try {
      const role = await startPhaseFixture({
        home,
        daemon: daemon.url.origin,
        generation: registration.generation,
        holdQueue: "greeting",
        env: { LEGION_STALL_REMINDER_MS: "25" },
      })
      try {
        await role.send(
          { event: "turn-started", text: "Implement the change." },
          { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
        )
        await role.handled()
        await until("the reminder to dial the native queue", () =>
          role.queueMethods.includes("initialize"),
        )
        const sender = await childOf(role.pid)
        expect(sender?.command.slice(1, 3)).toEqual(["--no-env-file", "--config=/dev/null"])
        expect(sender?.variables).toContain("LEGION_CODEX_QUEUE_REMOTE")
        expect(sender?.variables).not.toContain("LEGION_BOOT_TOKEN_FILE")
        expect(sender?.variables).not.toContain("LEGION_CODEX_CLAIM_FILE")
        await role.killAlone()
        if (!recorded) await rename(join(home, ".legion-phase-news"), join(home, "aside"))
        role.releaseQueue()
        const reminder = await until(
          "the reminder to reach the native queue without its lifecycle",
          () => role.queued[0],
        )
        expect(reminder.text).toContain("the implementation still owed")
        expect(isCodexReminder(home, threadId, reminder.clientId)).toBe(recorded)
        expect(role.queued).toHaveLength(1)
      } finally {
        await role.kill()
      }
    } finally {
      await daemon.stop(true)
    }
  },
)

test("a phase reminder that a killed lifecycle had not sent reaches Codex after the next start", async () => {
  const home = scratch()
  let active = registration
  const daemon = owingDaemon(undefined, () => active)
  const launch = (holdQueue?: "greeting") =>
    startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: active.generation,
      ...(holdQueue !== undefined && { holdQueue }),
      env: { LEGION_STALL_REMINDER_MS: "25", LEGION_STALL_RESUME_MS: "25" },
    })
  try {
    const first = await launch("greeting")
    try {
      await first.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "The implementation still needs work." },
      )
      await first.handled()
      await until("the reminder to dial the native queue", () =>
        first.queueMethods.includes("initialize"),
      )
    } finally {
      await first.kill("SIGKILL")
    }
    expect(first.queued).toEqual([])
    active = { ...registration, generation: registration.generation + 1 }
    const next = await launch()
    try {
      const reminder = await until(
        "the reminder to reach the native queue after the start",
        () => next.queued[0],
      )
      expect(reminder.text).toContain("the implementation still owed")
      expect(isCodexReminder(home, threadId, reminder.clientId)).toBe(true)
    } finally {
      await next.kill()
    }
  } finally {
    await daemon.stop(true)
  }
})

test("an unsent wait report follows the same Codex thread across launch markers", async () => {
  const home = scratch()
  const reports: Record<string, unknown>[] = []
  const wait = { id: "wait-before-relaunch", waitingOn: "CI" }
  const owedBy: string[] = []
  let active = registration
  let refuse = true
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(active)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed": {
          const requestBody: unknown = await request.json()
          if (
            typeof requestBody === "object" &&
            requestBody !== null &&
            "sessionId" in requestBody &&
            typeof requestBody.sessionId === "string"
          ) {
            owedBy.push(requestBody.sessionId)
          }
          return Response.json({ owes: true, work: "the implementation", wait })
        }
        case "/legion/v1/claims/wait-news":
          reports.push((await request.json()) as Record<string, unknown>)
          return refuse
            ? Response.json({ error: "fixture refused the report" }, { status: 500 })
            : Response.json({ ended: true })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const launch = (thread?: string) =>
    startPhaseFixture({
      home,
      daemon: daemon.url.origin,
      generation: active.generation,
      ...(thread === undefined ? {} : { thread }),
    })
  try {
    const first = await launch()
    try {
      await first.send(
        { event: "turn-started", text: "Implement the change." },
        { event: "turn-ended", lastAssistantText: "Waiting for CI." },
      )
      await until("the first thread to read its declared wait", () => owedBy.includes(threadId))
      await first.send({ event: "turn-started", text: "CI is ready." })
      await until("the original launch to report news", () => reports.length)
      expect(await first.close()).toContain("the wait news report is kept")
    } finally {
      await first.kill()
    }

    active = { ...registration, generation: 4, secret: fixtureSecret("fresh") }
    const fresh = await launch(childId)
    try {
      await fresh.send(
        { event: "turn-started", text: "Start fresh work." },
        { event: "turn-ended", lastAssistantText: "I have started a new turn." },
      )
      await until("the fresh thread to read what it owes", () => owedBy.includes(childId))
      await fresh.close()
      expect(reports).toEqual([
        {
          claimToken: registration.claimToken,
          secret: registration.secret,
          sessionId: threadId,
          waitId: wait.id,
        },
      ])
    } finally {
      await fresh.kill()
    }

    refuse = false
    active = { ...registration, generation: 5, secret: fixtureSecret("resumed") }
    const resumed = await launch()
    try {
      await until("the resumed thread to retry its stored report", () => reports.length === 2)
      expect(reports[1]).toEqual({
        claimToken: registration.claimToken,
        secret: active.secret,
        sessionId: threadId,
        waitId: wait.id,
      })
      await resumed.close()
    } finally {
      await resumed.kill()
    }
  } finally {
    await daemon.stop(true)
  }
})
