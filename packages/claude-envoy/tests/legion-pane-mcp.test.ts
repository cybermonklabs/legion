import { beforeEach, describe, expect, setDefaultTimeout, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { span } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { resolveModSocketPath } from "../hooks/mod-protocol"
import pkg from "../package.json" with { type: "json" }
import { waitFor } from "./channel-session-harness"
import { type FakeMod, type ModAnswers, startFakeMod } from "./fake-mod"
import { FakeNatsServer } from "./fake-nats-server"
import { connectedToServer } from "./mcp-connect"
import { sessionModSocket } from "./mod-socket-scratch"
import { ROW_GUARD_MS, rowStarted, untilTheGuard } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)
const architect = "legion-legion-legion-208-architect"
const WORK_ID = "implementing-work-208"

beforeEach(rowStarted, 150_000)
setDefaultTimeout(60_000)
beforeEach(() => useRowGuard(ROW_GUARD_MS), 120_000)

const rootPrefix = "ce-pane"
const rootParent = socketRoot("legion-pane-mcp.test.ts's sockets", (parent) => {
  const root = join(parent, `${rootPrefix}-XXXXXX`)
  return (
    socketPathRefusal(join(root, "inbox.sock")) ??
    resolveModSocketPath(SESSION, { XDG_RUNTIME_DIR: root }).refusal
  )
})
const paneDirectories = temporaryDirectories(rootPrefix, { root: rootParent })

async function daemonFixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

interface LegionPane {
  readonly client: Client
  readonly broker: FakeNatsServer
  readonly daemonCalls: readonly { path: string; body: unknown }[]
  readonly inboxLines: readonly { id: string; content: string }[]
  readonly notices: readonly unknown[]
  readonly stderr: () => string
  readonly transcript: string
  readonly mod: FakeMod | undefined
}

async function withLegionPane(
  run: (pane: LegionPane) => Promise<void>,
  work?: "open" | "reported" | "waiting",
  modAnswers: ModAnswers = {},
): Promise<void> {
  const root = paneDirectories()
  const configDir = join(root, "claude")
  const registered = await daemonFixture("register.json")
  if (work !== undefined) {
    Object.assign(registered, {
      role: "implementer",
      tree: "LEGION-207",
      claimToken: "legion-legion-legion-208-implementer",
      promptAgents: [],
    })
  }
  const claimToken = String(registered["claimToken"])
  const daemonCalls: { path: string; body: unknown }[] = []
  let wait: { id: string; waitingOn: unknown; wakeAt: unknown } | undefined
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const path = new URL(request.url).pathname
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      daemonCalls.push({ path, body: request.method === "GET" ? undefined : body })
      if (path === "/legion/v1/claims/register") return Response.json(registered)
      if (path === "/legion/v1/claims/ready") return new Response(null, { status: 204 })
      if (path === "/legion/v1/claims/owed") {
        return Response.json({
          owes: work !== "reported",
          wait,
          work: work === "reported" ? "" : "the implementing phase of LEGION-208",
          ...(work === "reported" ? {} : { workId: WORK_ID }),
          architect,
        })
      }
      if (path === "/legion/v1/claims/wait") {
        wait = { id: "wait-for-ci", waitingOn: body["waitingOn"], wakeAt: body["wakeAt"] }
        return Response.json({ wait })
      }
      if (path === "/legion/v1/claims/activity") return new Response(null, { status: 204 })
      if (path === "/legion/v1/claims/task") return Response.json({ task: "" })
      if (path === "/legion/v1/state") return Response.json(await daemonFixture("state.json"))
      if (path === "/legion/v1/issues/LEGION-208/record") {
        const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
        return Response.json(state.issues["LEGION-208"])
      }
      return Response.json({ error: "unexpected" }, { status: 500 })
    },
  })
  const roles: unknown[] = []
  const advertised: unknown[] = []
  const instances: Array<string | undefined> = []
  const holders = new Map<string, string>()
  const notices: unknown[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const url = new URL(request.url)
      const interest = { session_id: SESSION, machine_id: "test", dir: root, topics: [] }
      if (
        request.method === "POST" &&
        (url.pathname === "/v1/messages/publish" || url.pathname === "/v1/messages/send")
      ) {
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        notices.push(body)
        return Response.json({
          event_id: "worker-turn-end-notice",
          source_event_id: "agent.worker-turn-end-notice",
          source: "agent",
          source_session: body["source_session"],
          topic: body["topic"] ?? "notifications.agent.test-recipient",
          dedupe_key: "worker-turn-end-notice",
          issued_at: 1,
          payload_summary: body["message"],
          trace_id: "worker-turn-end-notice",
        })
      }
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const registration = read.body as {
          readonly capabilities?: unknown
          readonly client_instance_id?: string
        }
        advertised.push(registration.capabilities)
        instances.push(registration.client_instance_id)
        return Response.json({
          ...interest,
          delivery: consumerDelivery(SESSION),
        })
      }
      if (request.method === "POST" && url.pathname === "/v1/roles/set") {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const claim = read.body as { session_id: string; role: string }
        roles.push(claim)
        holders.set(claim.role, claim.session_id)
        return Response.json(interest)
      }
      const role = /^\/v1\/roles\/(.+)$/.exec(url.pathname)?.[1]
      const holder = role === undefined ? undefined : holders.get(decodeURIComponent(role))
      if (request.method === "GET" && role !== undefined && holder !== undefined) {
        return Response.json({ role: decodeURIComponent(role), holder, last_seen: 1 })
      }
      if (request.method === "DELETE") return new Response(null, { status: 200 })
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  const broker = new FakeNatsServer()
  const inboxLines: { id: string; content: string }[] = []
  const inboxPath = join(root, "inbox.sock")
  const inbox = createServer((socket: Socket) => {
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as { id: string; content: string }
        buffered = buffered.slice(end + 1)
        inboxLines.push(line)
        socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
      }
    })
  })
  await new Promise<void>((listening) => inbox.listen(inboxPath, listening))
  await mkdir(configDir, { recursive: true })
  const tokenFile = join(root, "boot-token")
  const bootToken = fixtureSecret("boot")
  await writeFile(tokenFile, `${bootToken}\n`)

  const client = new Client({ name: "test", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [entry],
    cwd: root,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: root,
      XDG_RUNTIME_DIR: root,
      ENVOY_NATS_URL: broker.url,
      ENVOY_URL: listener.url.origin,
      CLAUDE_CODE_SESSION_ID: SESSION,
      CLAUDE_CONFIG_DIR: configDir,
      CLAUDE_PLUGIN_DATA: join(root, "plugin-data"),
      LEGION_BOOT_TOKEN_FILE: tokenFile,
      LEGION_DAEMON_URL: daemon.url.origin,
      LEGION_CLAUDE_INBOX: inboxPath,
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  let stderr = ""
  const modLifetime = new AbortController()
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })

  try {
    await connectedToServer(client, transport, () => stderr)
    const { tools } = await client.listTools(undefined, { timeout: untilTheGuard() })
    expect(tools.map(({ name }) => name)).toEqual(
      expect.arrayContaining(["envoy_publish", "legion", "legion_phase_hook"]),
    )
    await expect(
      client.callTool(
        { name: "legion", arguments: { op: "read_record", issue: "LEGION-208" } },
        undefined,
        { timeout: untilTheGuard() },
      ),
    ).rejects.toThrow()
    expect(daemonCalls).toEqual([])

    const seed = await client.callTool(
      {
        name: "legion_phase_hook",
        arguments: { event: "UserPromptSubmit", prompt: "/rename legion" },
      },
      undefined,
      { timeout: untilTheGuard() },
    )
    expect(seed.content).toEqual([{ type: "text", text: "{}" }])
    const transcript = join(configDir, "projects", "-work", `${SESSION}.jsonl`)
    await mkdir(join(configDir, "projects", "-work"), { recursive: true })
    await writeFile(transcript, "{}\n")
    const bootCalls = [
      {
        path: "/legion/v1/claims/register",
        body: {
          bootToken,
          sessionId: SESSION,
          ompSessionFile: transcript,
          agentId: SESSION,
          pluginContract: PLUGIN_CONTRACT,
        },
      },
      {
        path: "/legion/v1/claims/ready",
        body: {
          claimToken,
          sessionId: SESSION,
          secret: registered["secret"],
          generation: registered["generation"],
        },
      },
    ] as const
    await waitFor(
      async () =>
        bootCalls.every((expected) => daemonCalls.some((call) => Bun.deepEquals(call, expected))),
      "the pane to register and say it is ready under its claim",
      () => stderr,
    )
    if (work === undefined) {
      const [registration, ready] = bootCalls
      expect(daemonCalls[0]).toEqual(registration)
      for (const call of daemonCalls.slice(1)) {
        if (call.path === "/legion/v1/claims/activity") {
          expect(call.body).toMatchObject({
            claimToken,
            sessionId: SESSION,
            secret: registered["secret"],
            activity: { at: expect.any(String) },
          })
        } else {
          expect(call).toEqual(ready)
        }
      }
    }
    await waitFor(
      async () => roles.length > 0,
      "the pane to claim its role after ready without another prompt",
      () => stderr,
    )
    const instance = instances[0]
    expect(instance).toMatch(/^[0-9a-f]{32}$/)
    expect([...new Set(instances)]).toEqual([instance])
    expect(roles).toEqual([
      { session_id: SESSION, role: claimToken, soft: true, client_instance_id: instance },
    ])
    expect(advertised.length).toBeGreaterThan(0)
    for (const modes of advertised) expect(modes).toEqual(["aside", "steer"])
    const mod =
      work === undefined
        ? undefined
        : await startFakeMod(sessionModSocket(SESSION, { XDG_RUNTIME_DIR: root }), {
            sessionId: SESSION,
            signal: modLifetime.signal,
            wrote: () => stderr,
            answers: {
              ...modAnswers,
              "session.state": () => {
                throw new Error("turn-end counting must not read session state")
              },
            },
          })

    await run({
      client,
      broker,
      daemonCalls,
      inboxLines,
      notices,
      stderr: () => stderr,
      transcript,
      mod,
    })
  } finally {
    modLifetime.abort()
    await client.close().catch(() => undefined)
    inbox.close()
    daemon.stop(true)
    listener.stop(true)
    await broker.stop()
  }
}

test("a Legion pane's server registers on its transcript, claims its role, serves the legion tool and delivers through the inbox", async () => {
  await withLegionPane(async ({ client, broker, daemonCalls, inboxLines, stderr }) => {
    const record = await client.callTool(
      {
        name: "legion",
        arguments: { op: "read_record", issue: "LEGION-208" },
      },
      undefined,
      { timeout: untilTheGuard() },
    )
    const state = (await daemonFixture("state.json")) as { issues: Record<string, unknown> }
    expect(record.content).toEqual([
      { type: "text", text: JSON.stringify({ record: state.issues["LEGION-208"] }) },
    ])
    const own = await client.callTool(
      { name: "legion", arguments: { op: "read_record" } },
      undefined,
      { timeout: untilTheGuard() },
    )
    expect(own.content).toEqual(record.content)

    expect(daemonCalls.map(({ path }) => path)).toContain("/legion/v1/issues/LEGION-208/record")
    expect(daemonCalls.map(({ path }) => path)).not.toContain("/legion/v1/state")

    broker.deliverRelay(SESSION, {
      subject: `notifications.agent.${SESSION}`,
      seq: 1,
      reply: "_INBOX.legion-1",
      payload: JSON.stringify({
        event_id: "evt-legion-1",
        dedupe_key: "legion-1",
        source: "agent",
        source_session: "ses_architect",
        topic: `notifications.agent.${SESSION}`,
        issued_at: 1_760_000_000_000,
        payload_summary: "Start implementing",
      }),
    })
    await waitFor(async () => inboxLines.length > 0, "the delivery to reach the inbox", stderr)
    expect(inboxLines[0]?.id).toBe("evt-legion-1")
    expect(inboxLines[0]?.content).toContain("Start implementing")
  })
})

describe("a Legion worker's turn end", () => {
  async function reply(transcript: string, id: string, text: string) {
    await appendFile(
      transcript,
      `${JSON.stringify({
        type: "assistant",
        uuid: id,
        message: { id, role: "assistant", content: [{ type: "text", text }] },
      })}\n`,
    )
  }

  async function call(client: Client, name: string, args: Record<string, unknown>) {
    const answer = await client.callTool({ name, arguments: args }, undefined, {
      timeout: untilTheGuard(),
    })
    expect(answer.isError).not.toBe(true)
    const content = answer.content
    if (!Array.isArray(content) || content.length !== 1 || content[0].type !== "text") {
      throw new Error(`expected one text result from ${name}, received ${JSON.stringify(content)}`)
    }
    return JSON.parse(content[0].text) as Record<string, unknown>
  }

  test("an earlier Stop replay cannot count a newer accepted response", async () => {
    await withLegionPane(async ({ client, daemonCalls, notices, mod, stderr }) => {
      if (mod === undefined) throw new Error("the native hook did not connect")
      const workId = await mod.workAtStepStart()
      if (workId !== WORK_ID) throw new Error(`the step read returned ${workId}`)
      const first = {
        kind: "turn-complete",
        turnId: "turn-a",
        stopReason: "answer",
        response: { id: "msg_first", text: "I pushed the branch.", workId },
      } as const
      const stop = { event: "Stop", lastAssistantMessage: first.response.text }
      expect(await call(client, "legion_phase_hook", stop)).toEqual({})
      const beforeCompletion = daemonCalls.length
      await mod.send(first)
      await waitFor(
        async () => mod.madeOf("session.message").length === 1,
        "the continuation of the identified reply",
        stderr,
      )
      expect(daemonCalls.slice(beforeCompletion)).toContainEqual({
        path: "/legion/v1/claims/owed",
        body: {
          claimToken: "legion-legion-legion-208-implementer",
          sessionId: SESSION,
          secret: (await daemonFixture("register.json"))["secret"],
        },
      })
      expect(notices).toEqual([])
      await mod.send({ kind: "turn-start", turnId: "turn-b" })
      await mod.send({
        kind: "append",
        uuid: "msg_second",
        door: "response",
        origin: { kind: "model" },
        message: {
          type: "assistant",
          content: [{ type: "text", text: "I still owe the report." }],
        },
      })
      expect(await call(client, "legion_phase_hook", { ...stop })).toEqual({})
      await mod.send(first)
      expect(notices).toEqual([])
      expect(
        await call(client, "legion_phase_hook", {
          event: "Stop",
          lastAssistantMessage: "I still owe the report.",
        }),
      ).toEqual({})
      await mod.send({
        kind: "turn-complete",
        turnId: "turn-b",
        stopReason: "answer",
        response: { id: "msg_second", text: "I still owe the report.", workId },
      })
      await waitFor(async () => notices.length === 1, "the notice for the second reply", stderr)
      expect(mod.madeOf("session.message")).toHaveLength(1)
      expect(mod.madeOf("session.state")).toEqual([])
      expect(notices).toEqual([
        expect.objectContaining({
          topic: "notifications.role.legion-legion-legion-208-architect",
          source_session: SESSION,
          payload: expect.stringContaining("I still owe the report."),
          message: expect.stringMatching(/\S/),
        }),
      ])
    }, "open")
  })

  test("taking a delayed task card preserves the continuation counted for that work", async () => {
    await withLegionPane(async ({ broker, inboxLines, mod, notices, stderr }) => {
      if (mod === undefined) throw new Error("the native hook did not connect")
      const workId = await mod.workAtStepStart()
      if (workId === undefined) throw new Error("the daemon did not name the work")
      await mod.send({
        kind: "turn-complete",
        turnId: "first",
        stopReason: "answer",
        response: { id: "first-reply", text: "I started the work.", workId },
      })
      await waitFor(
        async () => mod.madeOf("session.message").length === 1,
        "the first reply to earn a continuation",
        stderr,
      )
      expect(notices).toEqual([])

      const claim = "legion-legion-legion-208-implementer"
      const topic = `notifications.role.${claim}`
      const receipt = "_INBOX.delayed-task"
      broker.deliverRelay(SESSION, {
        subject: `notifications.agent.${SESSION}`,
        seq: 1,
        reply: receipt,
        payload: JSON.stringify({
          event_id: "delayed-task",
          dedupe_key: "envoy.role.forward.legion-task:row:208",
          source: "legion-task",
          source_session: "legion-daemon:legion",
          topic,
          issued_at: 1_760_000_000_000,
          payload_summary: "Implement the change",
          payload: JSON.stringify({
            delivery_id: "row:208",
            claim,
            generation: 1,
            task: "Implement the change",
          }),
        }),
      })
      await waitFor(
        async () =>
          broker.published.some(
            ({ subject, payload }) => subject === receipt && payload === "done",
          ),
        "Claude Code to take the delayed task card",
        stderr,
      )
      expect(inboxLines.map(({ id }) => id)).toContain("delayed-task")

      await mod.send({
        kind: "turn-complete",
        turnId: "second",
        stopReason: "answer",
        response: { id: "second-reply", text: "The report is still outstanding.", workId },
      })
      await waitFor(
        async () => notices.length > 0 || mod.madeOf("session.message").length > 1,
        "the second reply's turn-end action",
        stderr,
      )
      expect(mod.madeOf("session.message")).toHaveLength(1)
      expect(notices).toEqual([
        expect.objectContaining({
          payload: expect.stringContaining("The report is still outstanding."),
        }),
      ])
    }, "open")
  })

  test.each(["accepted", "refused", "accepted after the deadline"] as const)(
    "a second completion waits for the first continuation to be %s",
    async (result) => {
      const acknowledgement = Promise.withResolvers<void>()
      await withLegionPane(
        async ({ client, daemonCalls, mod, notices, stderr }) => {
          if (mod === undefined) throw new Error("the native hook did not connect")
          const stop = { event: "Stop" }
          try {
            expect(await call(client, "legion_phase_hook", stop)).toEqual({})
            await mod.send({
              kind: "turn-complete",
              turnId: "first",
              stopReason: "answer",
              response: { id: "first-reply", text: "First unreported reply.", workId: WORK_ID },
            })
            await waitFor(
              async () => mod.madeOf("session.message").length === 1,
              "the native host to receive the first continuation",
              stderr,
            )
            const beforeSecond = daemonCalls.length
            await mod.send({
              kind: "turn-complete",
              turnId: "second",
              stopReason: "answer",
              response: { id: "second-reply", text: "Second unreported reply.", workId: WORK_ID },
            })
            expect(await call(client, "legion_phase_hook", stop)).toEqual({})
            expect(notices).toEqual([])
            const turnCalls = daemonCalls
              .slice(beforeSecond)
              .map(({ path }) => path)
              .filter(
                (path) =>
                  path === "/legion/v1/claims/activity" || path === "/legion/v1/claims/owed",
              )
            expect(turnCalls).toEqual(["/legion/v1/claims/activity"])
            if (result === "accepted after the deadline") {
              await span(31_000, "hold the native result past the existing caller deadline")
              expect(notices).toEqual([])
            }
          } finally {
            acknowledgement.resolve()
          }

          await waitFor(async () => notices.length === 1, "the notice for the second reply", stderr)
          expect(notices[0]).toMatchObject({
            payload: expect.stringContaining("Second unreported reply."),
          })
          expect(mod.madeOf("session.message")).toHaveLength(1)
          if (result === "refused") {
            await waitFor(
              async () => stderr().includes("fixture withheld the continuation"),
              "the submission refusal to be logged",
              stderr,
            )
          }
        },
        "open",
        {
          async "session.message"() {
            await acknowledgement.promise
            return result === "refused"
              ? { as: "prompt", deny: "fixture withheld the continuation" }
              : { as: "prompt" }
          },
        },
      )
    },
  )

  test("replaying an unidentified Stop across its transcript flush sends no prompt or notice", async () => {
    await withLegionPane(async ({ client, daemonCalls, notices, transcript }) => {
      const stop = {
        event: "Stop",
        lastAssistantMessage: "Current reply.",
        stopHookActive: "false",
      }
      await reply(transcript, "msg_older", "An earlier reply with no observed Stop.")
      const requestStart = daemonCalls.length
      const first = await call(client, "legion_phase_hook", stop)
      expect(notices).toHaveLength(0)
      await reply(transcript, "msg_current", "Current reply.")
      const replay = await call(client, "legion_phase_hook", { ...stop })
      expect(notices).toHaveLength(0)
      expect([first, replay]).toEqual([{}, {}])
      const reports = daemonCalls
        .slice(requestStart)
        .filter(({ path }) => path === "/legion/v1/claims/activity")
      expect(reports).toHaveLength(2)
    }, "open")
  })

  test("an unidentified completion reports activity without advancing an open turn sequence", async () => {
    await withLegionPane(async ({ client, daemonCalls, notices, mod, stderr }) => {
      if (mod === undefined) throw new Error("the native hook did not connect")
      const stop = { event: "Stop", lastAssistantMessage: "Awaiting the report." }
      expect(await call(client, "legion_phase_hook", stop)).toEqual({})
      await mod.send({
        kind: "turn-complete",
        turnId: "first",
        stopReason: "answer",
        response: {
          id: "identified-first-reply",
          text: stop.lastAssistantMessage,
          workId: WORK_ID,
        },
      })
      await waitFor(
        async () => mod.madeOf("session.message").length === 1,
        "the continuation of the identified reply",
        stderr,
      )
      const requestStart = daemonCalls.length
      expect(await call(client, "legion_phase_hook", stop)).toEqual({})
      await mod.send({
        kind: "turn-complete",
        turnId: "unidentified",
        stopReason: "answer",
        response: { id: "unidentified-step", text: stop.lastAssistantMessage },
      })
      expect(await call(client, "legion_phase_hook", { ...stop })).toEqual({})
      expect(notices).toEqual([])
      const reports = daemonCalls
        .slice(requestStart)
        .filter(({ path }) => path === "/legion/v1/claims/activity")
      expect(reports).toHaveLength(2)
      await mod.send({
        kind: "turn-complete",
        turnId: "second",
        stopReason: "answer",
        response: {
          id: "identified-second-reply",
          text: "The second identified reply.",
          workId: WORK_ID,
        },
      })
      await waitFor(async () => notices.length === 1, "the notice for the second reply", stderr)
      expect(notices[0]).toMatchObject({
        payload: expect.stringContaining("The second identified reply."),
      })
      expect(mod.madeOf("session.message")).toHaveLength(1)
    }, "open")
  })

  for (const state of ["reported", "waiting"] as const) {
    test(`a worker whose current work is ${state} ends without a prompt or notice`, async () => {
      await withLegionPane(async ({ client, daemonCalls, mod, notices, stderr }) => {
        if (mod === undefined) throw new Error("the native hook did not connect")
        await call(client, "legion_phase_hook", {
          event: "UserPromptSubmit",
          prompt: "Implement LEGION-208.",
        })
        if (state === "waiting") {
          const result = await call(client, "legion", {
            op: "declare_wait",
            waiting_on: "CI on the pull request",
            wake_at: new Date(Date.now() + 60 * 60 * 1_000).toISOString(),
          })
          expect(result).toMatchObject({ wait: { id: "wait-for-ci" } })
        }

        expect(
          await call(client, "legion_phase_hook", {
            event: "Stop",
            lastAssistantMessage: "I pushed the branch.",
            stopHookActive: "false",
          }),
        ).toEqual({})
        await mod.send({
          kind: "turn-complete",
          turnId: `turn-${state}`,
          stopReason: "answer",
          response: { id: `msg_${state}`, text: "I pushed the branch.", workId: WORK_ID },
        })
        await waitFor(
          async () => daemonCalls.some(({ path }) => path === "/legion/v1/claims/owed"),
          "the completed reply to read what the worker owes",
          stderr,
        )
        expect(mod.madeOf("session.message")).toEqual([])
        expect(notices).toEqual([])
      }, state)
    })
  }
})
