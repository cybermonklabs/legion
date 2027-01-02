import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { readInboundCard } from "@legion/envoy-client/inbound-card"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { ListToolsResultSchema } from "@modelcontextprotocol/sdk/types.js"
import type { Server } from "bun"
import codexPkg from "../codex/package.json" with { type: "json" }
import pkg from "../package.json" with { type: "json" }
import { claudeMailHarness } from "../src/claude-mail-harness"
import type { CodexInboxItem } from "../src/codex/codex-inbox"
import {
  CODEX_ENVOY_USER_AGENT,
  codexCardNotifier,
  codexDispatchClient,
} from "../src/codex/codex-server"
import {
  CLAUDE_ENVOY_USER_AGENT,
  postDispatchReply,
  sessionCapabilities,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  directSubject,
  noMod,
  sessionOptions,
  settledWithState,
  useScratchState,
} from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { FakeNatsServer } from "./fake-nats-server"
import { startNative } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { collected } from "./row-deadline"
import { StandInEnvoy } from "./stand-in-envoy"
import { SESSION } from "./stopped-session"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

isolatePaneEnvironment()

const scratchState = useScratchState()
const temporaryHome = temporaryDirectories("claude-envoy-home")
const DISPATCH_TOKEN = fixtureSecret("dsp")

const INBOX_SENDERS: [what: string, fields: Record<string, unknown>, from: string][] = [
  ["a daemon stamp", { sender: { session_id: "legion-daemon:CORE" } }, "legion-daemon:CORE"],
  [
    "a titled daemon stamp",
    { sender: { session_id: "legion-daemon:CORE", title: "Coordinator (primary)" } },
    "legion-daemon:CORE (Coordinator (primary))",
  ],
  [
    "a source session before a conflicting stamp",
    {
      source_session: "ses_sender",
      sender: { session_id: "legion-daemon:CORE", title: "Coordinator" },
    },
    "ses_sender (Coordinator)",
  ],
  ["an agent without a sender", {}, "agent"],
  ["an outside source without a sender", { source: "github" }, "github"],
]

test.each(INBOX_SENDERS)("lists %s in the inbox as on its delivered card", async (_, fields, from) => {
  const { envoy, machine, process } = await startNative()
  const raw = JSON.stringify({
    event_id: "evt-sender",
    source: "agent",
    topic: legacyAgentSubject(SESSION),
    issued_at: 1_760_000_000_000,
    payload_summary: "The work is ready",
    ...fields,
  })
  expect(await envoy.library.give("evt-sender", raw)).toBe("handled")
  expect(process.session.delivery.inbox()).toEqual([
    {
      event_id: "evt-sender",
      at: "2025-10-09T08:53:20Z",
      from,
      summary: "The work is ready",
    },
  ])
  const [card = ""] = await machine.texts()
  expect(readInboundCard(card)?.from).toBe(from)
  if (fields["source_session"] === undefined) expect(card).not.toContain("reply_with:")
})

const POST = "44444444-4444-4444-8444-444444444444"
const ROLE_POST = "55555555-5555-4555-8555-555555555555"

test.each([1, 2])("the card of a targeted issue comment shows its attempt: %d", async (attempt) => {
  const { envoy, machine } = await startNative()
  for (const [postId, target] of [
    [POST, undefined],
    [ROLE_POST, "role:reviewer"],
  ] as const) {
    const eventId = `evt-${postId}`
    const raw = personPostFrame({
      session: SESSION,
      eventId,
      postId,
      body: "Look at the build.",
      attempt,
      owner: { direct_session_id: null, issue_key: "CORE-1", artifact_id: null },
      ...(target === undefined ? {} : { target }),
    })
    machine.dispatch.stores(raw)
    expect(await envoy.library.give(eventId, raw)).toBe("handled")
  }
  const shown = (await machine.texts()).map((card) => /^ {4}attempt: (\d+)$/m.exec(card)?.[1])
  expect(shown).toEqual([String(attempt), String(attempt)])
})

test.each([
  ["whose body Dispatch gives", "The whole stored body past the cut."],
  ["whose read fails", undefined],
] as const)("a cut comment %s is a card of what the agent can read", async (_, stored) => {
  const { envoy, machine } = await startNative()
  const post = {
    session: SESSION,
    eventId: "evt-cut",
    postId: POST,
    owner: { direct_session_id: null, issue_key: "CORE-1", artifact_id: null },
  }
  if (stored !== undefined) machine.dispatch.stores(personPostFrame({ ...post, body: stored }))
  const raw = personPostFrame({ ...post, body: "The whole", isCut: true })
  expect(await envoy.library.give("evt-cut", raw)).toBe("handled")
  const [card = ""] = await machine.texts()
  expect(card).toContain(`body: ${stored ?? "The whole"}`)
  expect(card.includes(`read it whole with GET /api/v1/comments/${POST}`)).toBe(
    stored === undefined,
  )
})

test("a Codex status line reaches the thread's inbox as a status line", async () => {
  const inbox: CodexInboxItem[] = []
  const line = "envoy:\n  notice: Envoy inbound unavailable"
  const notifier = codexCardNotifier(async (item) => void inbox.push(item))
  await notifier.notification({ content: line, status: true })
  expect(inbox).toEqual([{ content: line, status: true }])
})

const rejectedFrameRaw = JSON.stringify({
  event_id: "dispatch-malformed",
  source: "dispatch",
  source_event_id: "1",
  topic: directSubject,
  dedupe_key: "dispatch-malformed",
  issued_at: 1,
  payload_summary: "Can this ship?",
  payload: JSON.stringify({
    event: {
      actor: { id: "alice", kind: "user" },
      issue_key: "CORE-1",
      payload: { body: "Can this ship?", id: POST },
      type: "message.created",
    },
    delivery: { attempt: 1, mode: "aside" },
  }),
  trace_id: "dispatch-malformed",
})

test.each([
  ["codex-envoy", CODEX_ENVOY_USER_AGENT, `codex-envoy/${codexPkg.version}`],
  ["claude-envoy", undefined, `claude-envoy/${pkg.version}`],
] as const)(
  "a session answers a targeted message that it cannot read on Dispatch, under the User-Agent it was started with: %s",
  async (_, userAgent, want) => {
    const sent: Record<string, unknown>[] = []
    const server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: keyedLayer(async (request: Request) => {
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        sent.push({
          path: new URL(request.url).pathname,
          userAgent: request.headers.get("user-agent"),
          auth: request.headers.get("authorization"),
          body,
        })
        return Response.json({})
      }),
    })
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const envoy = new StandInEnvoy()
    const shown: string[] = []
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity("ses_claude", process.cwd()), scratchState(), {
        native: envoy.options(claudeMailHarness(noMod())),
        notifier: { notification: async ({ content }) => void shown.push(content) },
        ...(userAgent === undefined ? {} : { userAgent }),
      }),
    )
    try {
      await until("the path to Envoy", () => envoy.libraries.length > 0)
      expect(await envoy.library.give("dispatch-malformed", rejectedFrameRaw)).toBe("never")
      await until("the answer", () => sent.some(({ path }) => String(path).endsWith("/reply")))
      expect(sent.filter(({ path }) => String(path).endsWith("/reply"))).toEqual([
        {
          path: `/api/v1/messages/${POST}/reply`,
          userAgent: want,
          auth: `Bearer ${DISPATCH_TOKEN}`,
          body: {
            actor: { kind: "session", id: "ses_claude" },
            attempt: 1,
            error: "Invalid Dispatch targeted delivery frame",
          },
        },
      ])
      expect(shown).toEqual([])
    } finally {
      await session.shutdown()
      await server.stop(true)
    }
  },
)

test("the Codex server names itself to Dispatch as codex-envoy and its release", async () => {
  let server: Server<undefined> | undefined
  try {
    const sent: Array<{ readonly path: string; readonly userAgent: string | null }> = []
    server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: keyedLayer((request: Request) => {
        sent.push({
          path: new URL(request.url).pathname,
          userAgent: request.headers.get("user-agent"),
        })
        return Response.json({ kind: "user", login: "alice", scopes: [] })
      }),
    })
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const configFile = sessionConfigFile("codex", process.env)
    const active = activeDispatchSettings(
      (await sessionDispatchSettings(configFile, process.env, { cwd: process.cwd() })).dispatch,
    )
    if (active === null) throw new Error("Dispatch is off for the test's settings")

    await codexDispatchClient(active, 5_000).whoami()
    await postDispatchReply(
      new SessionIdentity("ses_codex", process.cwd()),
      configFile,
      {
        resource: "message",
        id: "44444444-4444-4444-8444-444444444444",
        attempt: 1,
        mode: "btw",
        replyFields: {},
        issueKey: null,
        body: "A message Codex was not handed.",
      },
      { error: "not handed to Codex" },
      CODEX_ENVOY_USER_AGENT,
    )

    expect(CODEX_ENVOY_USER_AGENT).toBe(`codex-envoy/${codexPkg.version}`)
    expect(sent).toEqual([
      { path: "/api/v1/whoami", userAgent: `codex-envoy/${codexPkg.version}` },
      {
        path: "/api/v1/messages/44444444-4444-4444-8444-444444444444/reply",
        userAgent: `codex-envoy/${codexPkg.version}`,
      },
    ])
  } finally {
    server?.stop(true)
  }
})

test("a replacement Claude session keeps the command outcome in the original session's reply", async () => {
  const sent: { readonly url: string; readonly body: unknown }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(async (request: Request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const { pathname, search } = new URL(request.url)
      sent.push({ url: pathname + search, body })
      return Response.json({})
    }),
  })
  try {
    process.env["DISPATCH_URL"] = server.url.origin
    process.env["DISPATCH_TOKEN"] = DISPATCH_TOKEN
    const identity = new SessionIdentity("ses_claude", process.cwd())
    const acceptingSessionId = identity.id
    identity.set("ses_after_clear")
    const id = "66666666-6666-4666-8666-666666666666"

    await postDispatchReply(
      identity,
      sessionConfigFile("claude", process.env),
      {
        resource: "message",
        id,
        attempt: 1,
        mode: "steer",
        replyFields: {},
        issueKey: null,
        body: "/context",
      },
      { body: "Original output.", command_outcome: "ran", followUp: true },
      CLAUDE_ENVOY_USER_AGENT,
      acceptingSessionId,
    )

    expect(sent).toEqual([
      {
        url: `/api/v1/messages/${id}/reply?follow_up=true`,
        body: {
          actor: { kind: "session", id: "ses_claude" },
          attempt: 1,
          body: "Original output.",
          command_outcome: "ran",
        },
      },
    ])
  } finally {
    server.stop(true)
  }
})

test("the user-turn router's Dispatch client trades under the session's id", async () => {
  const servers: Server<undefined>[] = []
  try {
    const trades: string[] = []
    servers.push(
      Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch: async (request) => {
          const form = new URLSearchParams(await request.text())
          trades.push(form.get("session") ?? "no session")
          return Response.json({
            access_token: fixtureSecret("access"),
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: 600,
            credential_id: "cred-1",
          })
        },
      }),
    )
    const schemes: string[] = []
    servers.push(
      Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch: (request) => {
          schemes.push((request.headers.get("authorization") ?? "").split(" ")[0] ?? "")
          return Response.json({ kind: "agent", owner: null, service: null })
        },
      }),
    )
    const [broker, dispatch] = servers
    const home = temporaryHome("router-dispatch")
    const projected = join(home, "token")
    await writeFile(projected, "projected.service.account.token\n")
    process.env["DISPATCH_URL"] = dispatch?.url.origin
    process.env["DISPATCH_TOKEN_BROKER"] = "1"
    process.env["AGENT_SECRETS_URL"] = broker?.url.origin
    process.env["AGENT_SECRETS_MACHINE_IDENTITY"] = "kubernetes"
    process.env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = projected
    process.env["AGENT_SECRETS_SIGNIN_DIR"] = join(home, "signins")

    const client = await userTurnDispatchClient(
      new SessionIdentity("ses_claude", home),
      sessionConfigFile("claude", process.env),
      5_000,
    )
    if (client === undefined) throw new Error("Dispatch is off for the router")
    await client.whoami()

    expect(trades).toEqual(["ses_claude"])
    expect(schemes).toEqual(["DPoP"])
  } finally {
    forgetBrokerClients()
    for (const server of servers) server.stop(true)
  }
})

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

async function runChannelServer(
  env: Readonly<Record<string, string>> & { readonly HOME: string },
  calls: readonly { readonly name: string; readonly arguments: object }[] = [],
  host: "claude" | "codex" = "claude",
): Promise<{
  readonly exitCode: number
  readonly responses: ReadonlyMap<number, Record<string, unknown>>
  readonly stderr: string
}> {
  const hostArguments = host === "codex" ? ["--host", host] : []
  const server = Bun.spawn([process.execPath, channelEntry, ...hostArguments], {
    cwd: env.HOME,
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  })
  const stderr = collected(server.stderr)
  const responses = new Map<number, Record<string, unknown>>()
  const state = () =>
    `it answered requests [${[...responses.keys()].join(", ")}] and wrote to stderr: ${stderr.text()}`
  const waiters = new Map<number, () => void>()
  const answered = (id: number): Promise<void> => {
    if (responses.has(id)) return Promise.resolve()
    const waiting = Promise.withResolvers<void>()
    waiters.set(id, waiting.resolve)
    return Promise.race([
      waiting.promise,
      server.exited.then((code) => {
        throw new Error(`the channel server exited ${code} before answering request ${id}`)
      }),
    ])
  }
  const reading = (async () => {
    let buffered = ""
    for await (const chunk of server.stdout.pipeThrough(new TextDecoderStream())) {
      buffered += chunk
      for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
        const message = JSON.parse(buffered.slice(0, newline)) as Record<string, unknown>
        buffered = buffered.slice(newline + 1)
        const id = message["id"]
        if (typeof id !== "number") continue
        responses.set(id, message)
        waiters.get(id)?.()
      }
    }
  })()
  const send = (message: object) => server.stdin.write(`${JSON.stringify(message)}\n`)
  try {
    send({
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: {
        protocolVersion: "2025-06-18",
        capabilities: {},
        clientInfo: { name: "test", version: "0" },
      },
    })
    await settledWithState("the channel server's answer to initialize", answered(1), state)
    send({ jsonrpc: "2.0", method: "notifications/initialized" })
    send({ jsonrpc: "2.0", id: 2, method: "tools/list", params: {} })
    send({
      jsonrpc: "2.0",
      id: 3,
      method: "tools/call",
      params: { name: "envoy_whoami", arguments: {} },
    })
    for (const [index, call] of calls.entries()) {
      send({ jsonrpc: "2.0", id: 4 + index, method: "tools/call", params: call })
    }
    await settledWithState(
      "the channel server's answers to requests 2 and on",
      Promise.all([answered(2), answered(3), ...calls.map((_, index) => answered(4 + index))]),
      state,
    )
    await server.stdin.end()
    const [exitCode] = await settledWithState(
      "the channel server's exit once stdin ended",
      Promise.all([server.exited, stderr.ended, reading]),
      state,
    )
    return { exitCode, responses, stderr: stderr.text() }
  } finally {
    server.kill("SIGKILL")
  }
}

test("Codex sees the local identity lookup as read-only and a direct message as a write", async () => {
  const home = temporaryHome("codex-tools")
  const { exitCode, responses, stderr } = await runChannelServer(
    { HOME: home, CODEX_HOME: join(home, "codex"), PLUGIN_DATA: join(home, "data") },
    [],
    "codex",
  )
  expect(exitCode, stderr).toBe(0)
  const { tools } = ListToolsResultSchema.parse(responses.get(2)?.["result"])
  expect(tools.filter((tool) => tool.annotations?.readOnlyHint).map((tool) => tool.name)).toEqual([
    "envoy_whoami",
  ])
  const send = tools.find((tool) => tool.name === "envoy_send")
  expect(send?.description).toContain("approval policy is never")
  expect(send?.description).toContain("unsent")
})

// If this test fails because it is brittle, delete it.
test("with CLAUDE_CONFIG_DIR holding no envoy.json the server names the unread old file, lists no tool, and exits 0 when stdin ends", async () => {
  const home = temporaryHome("off")
  const configDirectory = join(home, "claude-config")
  const old = join(home, ".config", "opencode", "envoy.json")
  await mkdir(configDirectory)
  await mkdir(dirname(old), { recursive: true })
  await writeFile(
    old,
    JSON.stringify({
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: "old-token",
      },
    }),
  )

  const { exitCode, responses, stderr } = await runChannelServer({
    HOME: home,
    CLAUDE_CONFIG_DIR: configDirectory,
    CLAUDE_CODE_SESSION_ID: "ses_off",
    CLAUDE_PLUGIN_DATA: home,
  })
  const file = join(configDirectory, "envoy.json")
  const notice = `${old} is not read for this profile; copy or link it to ${file}, or write that file`

  expect(responses.get(2)?.["result"]).toEqual({ tools: [] })
  expect(responses.get(3)?.["error"]).toMatchObject({
    message: expect.stringContaining(
      `Envoy is off for this session: no envoy.json at ${file}: Envoy is off; ${notice}`,
    ),
  })
  expect(stderr).toContain(
    `envoy-channel: no envoy.json at ${file}: Dispatch and Envoy are off; ${notice}`,
  )
  expect(exitCode).toBe(0)
})

test("an envoy.json that turns Envoy off opens no NATS connection and calls no listener, whatever the variables name", async () => {
  let stopBroker: (() => Promise<void>) | undefined
  let listener: Server<undefined> | undefined
  try {
    const home = temporaryHome("off-file")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { enabled: false } }),
    )
    const broker = new FakeNatsServer({ host: "127.86.0.2" })
    stopBroker = () => broker.stop()
    const listenerCalls: string[] = []
    listener = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: (request) => {
        listenerCalls.push(`${request.method} ${new URL(request.url).pathname}`)
        return Response.json({ error: "no call belongs here" }, { status: 500 })
      },
    })
    const { exitCode, responses } = await runChannelServer({
      HOME: home,
      CLAUDE_CONFIG_DIR: configDirectory,
      CLAUDE_CODE_SESSION_ID: "ses_off_file",
      CLAUDE_PLUGIN_DATA: home,
      ENVOY_URL: listener.url.origin,
      ENVOY_NATS_URL: broker.url,
    })

    expect(responses.get(2)?.["result"]).toEqual({ tools: [] })
    expect(exitCode).toBe(0)
    expect(broker.connections).toBe(0)
    expect(listenerCalls).toEqual([])
  } finally {
    listener?.stop(true)
    await stopBroker?.()
  }
})

function recordingListener(calls: string[], authorizations: (string | null)[] = []) {
  return Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      const path = new URL(request.url).pathname
      calls.push(`${request.method} ${path}`)
      authorizations.push(request.headers.get("authorization"))
      if (request.method === "GET" && path === "/v1/sessions") return Response.json([])
      return Response.json({ error: "no call belongs here" }, { status: 500 })
    },
  })
}

test("with Envoy on and no server for the native path the server serves its listener tools under the file's envoy.token with inbound off, and says so", async () => {
  let listener: Server<undefined> | undefined
  try {
    const home = temporaryHome("no-nats")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const calls: string[] = []
    const authorizations: (string | null)[] = []
    const listenerToken = fixtureSecret("listener")
    listener = recordingListener(calls, authorizations)
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { url: listener.url.origin, token: listenerToken } }),
    )
    const { exitCode, responses, stderr } = await runChannelServer(
      {
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_no_nats",
        CLAUDE_PLUGIN_DATA: home,
      },
      [
        { name: "envoy_sessions", arguments: {} },
        { name: "envoy_subscribe", arguments: { topics: ["notifications.role.reviewer"] } },
      ],
    )

    const listed = responses.get(2)?.["result"] as { tools: { name: string }[] } | undefined
    expect(listed?.tools.map((tool) => tool.name)).toContain("envoy_send")
    expect(JSON.stringify(responses.get(3)?.["result"])).toContain("ses_no_nats")
    expect(responses.get(4)?.["result"]).toEqual({ content: [{ type: "text", text: "[]" }] })
    expect(responses.get(5)?.["error"]).toBeUndefined()
    expect(responses.get(5)?.["result"]).toEqual({
      content: [
        {
          type: "text",
          text: expect.stringContaining(
            "inbound messages are off for this session: this session has no server for Envoy's native path (envoy.nativeNatsUrls, ENVOY_NATIVE_NATS_URL)",
          ),
        },
      ],
      isError: true,
    })
    expect(stderr).toContain(
      "envoy-channel: Envoy's inbound messages are off: this session has no server for Envoy's native path (envoy.nativeNatsUrls, ENVOY_NATIVE_NATS_URL), the only path on which this version receives messages; the Envoy tools still work",
    )
    expect(calls).toEqual(["GET /v1/sessions"])
    expect(authorizations).toEqual([`Bearer ${listenerToken}`])
    expect(exitCode).toBe(0)
  } finally {
    listener?.stop(true)
  }
})

test("a tool call the listener refused because its sender is rate limited answers a result with isError that holds the listener's sentence, and no JSON-RPC error", async () => {
  const sentence =
    "Your sending is rate limited. This message was not sent. This listener lets one session send " +
    "4 messages a minute and 2 at once. You can send it again after 15 seconds."
  let listener: Server<undefined> | undefined
  try {
    const home = temporaryHome("rate-limited")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const calls: string[] = []
    listener = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      fetch: (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`)
        return Response.json(
          {
            error: sentence,
            reason: "sender_rate_limited",
            retry_after_seconds: 15,
            messages_per_minute: 4,
            burst: 2,
          },
          { status: 429, headers: { "Retry-After": "15" } },
        )
      },
    })
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { url: listener.url.origin } }),
    )
    const { exitCode, responses } = await runChannelServer(
      {
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_rate_limited",
        CLAUDE_PLUGIN_DATA: home,
      },
      [
        { name: "envoy_send", arguments: { session_id: "ses_target", message: "hello" } },
        { name: "envoy_publish", arguments: { topic: "notifications.team.x", message: "hello" } },
      ],
    )

    for (const id of [4, 5]) {
      expect(responses.get(id)?.["error"]).toBeUndefined()
      expect(responses.get(id)?.["result"]).toEqual({
        content: [{ type: "text", text: `${sentence} (reason: sender_rate_limited)` }],
        isError: true,
      })
    }
    expect([...calls].sort()).toEqual(["POST /v1/messages/publish", "POST /v1/messages/send"])
    expect(exitCode).toBe(0)
  } finally {
    listener?.stop(true)
  }
})

test("a NATS seed without a server for the native path leaves the listener tools on, opens no NATS connection, and is said to be unread", async () => {
  let listener: Server<undefined> | undefined
  let stopBroker: (() => Promise<void>) | undefined
  try {
    const home = temporaryHome("seed-refused")
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    const calls: string[] = []
    listener = recordingListener(calls)
    const broker = new FakeNatsServer({ host: "127.86.0.3" })
    stopBroker = () => broker.stop()
    const file = join(configDirectory, "envoy.json")
    await writeFile(
      file,
      JSON.stringify({
        envoy: {
          url: listener.url.origin,
          natsUrls: ["nats://file.internal.example:4222"],
          natsSeed: "SUFILESEED",
        },
      }),
    )
    const { exitCode, responses, stderr } = await runChannelServer(
      {
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: "ses_seed_refused",
        CLAUDE_PLUGIN_DATA: home,
        ENVOY_NATS_URL: broker.url,
      },
      [{ name: "envoy_sessions", arguments: {} }],
    )

    expect(responses.get(4)?.["result"]).toEqual({ content: [{ type: "text", text: "[]" }] })
    expect(stderr).toContain(
      `${file}: envoy.natsSeed signs in to no server of that path, so it is not read; the Envoy tools still work`,
    )
    expect(broker.connections).toBe(0)
    expect(calls).toEqual(["GET /v1/sessions"])
    expect(exitCode).toBe(0)
  } finally {
    listener?.stop(true)
    await stopBroker?.()
  }
})

// If this test fails because it is brittle, delete it.
test("a Legion pane takes Aside and Send from the start and gains BTW when its mod connects", () => {
  expect(sessionCapabilities({ pane: true, mod: false })).toEqual(["aside", "steer"])
  expect(sessionCapabilities({ pane: true, mod: true })).toEqual(["aside", "steer", "btw"])
})
