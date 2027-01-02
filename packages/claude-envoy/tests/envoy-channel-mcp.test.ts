import { afterEach, expect, test } from "bun:test"
import { existsSync, readFileSync } from "node:fs"
import { rm, stat, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { envoyToolSpecs } from "@legion/envoy-client/tool-contract"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import type { NativeEvent } from "./codex-native-build"
import { startFakeMod } from "./fake-mod"
import { connectedBeforeTheDeadline, pastTheDeadline, toolAnswer, toolList } from "./mcp-connect"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { nativeEnvironment } from "./native-server"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const nativeEntry = resolve(import.meta.dir, "codex-native-entry.ts")

let rowEnd = new AbortController()
afterEach(() => {
  rowEnd.abort(new Error("the row ended"))
  rowEnd = new AbortController()
})

function observeServer(client: Client, transport: StdioClientTransport) {
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  const closed = new AbortController()
  client.onclose = () => {
    closed.abort(new Error(`the channel server's MCP transport closed; its stderr: ${stderr}`))
  }
  const untilServed = (what: string, probe: () => boolean | Promise<boolean>): Promise<void> =>
    until(what, () => {
      closed.signal.throwIfAborted()
      return probe()
    }).then(
      () => undefined,
      (error: unknown) => {
        if (error === closed.signal.reason) throw error
        throw new Error(`${String(error)}; its stderr: ${stderr}`, { cause: error })
      },
    )
  const untilStarted = (): Promise<void> =>
    untilServed("the channel session to start", () =>
      client
        .callTool({ name: "envoy_whoami", arguments: {} }, undefined, {
          timeout: pastTheDeadline(),
        })
        .then(
          () => true,
          (error: unknown) => {
            closed.signal.throwIfAborted()
            if (String(error).includes("still starting")) return false
            throw error
          },
        ),
    )
  return { stderr: () => stderr, closed: closed.signal, untilServed, untilStarted }
}

async function nativeChannel(
  sessionId: string,
  prefix: string,
  env: Readonly<Record<string, string>> = {},
) {
  const stateDirectory = await modSocketScratch(prefix)
  const events = join(stateDirectory, "native-events.jsonl")
  const environment = await nativeEnvironment(stateDirectory, events)
  const client = new Client({ name: "test", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [nativeEntry, "--claude"],
    cwd: stateDirectory,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: stateDirectory,
      XDG_RUNTIME_DIR: stateDirectory,
      ...environment.env,
      ENVOY_HEARTBEAT_MS: "3600000",
      CLAUDE_CODE_SESSION_ID: sessionId,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      ...env,
    },
    stderr: "pipe",
  })
  return {
    client,
    transport,
    socketPath: sessionModSocket(sessionId, { XDG_RUNTIME_DIR: stateDirectory }),
    advertised: (): readonly (readonly string[] | undefined)[] =>
      completeLines(existsSync(events) ? readFileSync(events, "utf8") : "")
        .map((line): NativeEvent => JSON.parse(line))
        .filter(({ kind }) => kind === "opened")
        .map(({ capabilities }) => capabilities),
    async stop() {
      await client.close().catch(() => undefined)
      await environment.stop()
      await rm(stateDirectory, { recursive: true, force: true })
    },
  }
}

// If this test fails because it is brittle, delete it.
test("over MCP the server offers only the Envoy tools, refuses dispatch_ask, points at the dispatch command, and advertises nothing until its mod connects", async () => {
  const ended = rowEnd.signal
  const dispatchRequests: string[] = []
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: (request) => {
      dispatchRequests.push(`${request.method} ${new URL(request.url).pathname}`)
      return Response.json({ error: "unexpected" }, { status: 500 })
    },
  })
  const channel = await nativeChannel("ses_mcp", "claude-envoy-mcp-", {
    DISPATCH_URL: dispatch.url.origin,
    DISPATCH_TOKEN: fixtureSecret("dsp"),
  })
  const { advertised, client, transport } = channel
  const { stderr, closed, untilServed, untilStarted } = observeServer(client, transport)

  try {
    await connectedBeforeTheDeadline(client, transport, stderr)
    await untilStarted()

    const { tools } = await toolList(client)
    expect(tools.map(({ name }) => name)).toEqual(envoyToolSpecs.map(({ name }) => name))
    expect(advertised()).toEqual([])

    const mod = await startFakeMod(channel.socketPath, {
      sessionId: "ses_mcp",
      signal: AbortSignal.any([ended, closed]),
    })
    try {
      await untilServed(
        "the session to advertise its delivery modes",
        () => advertised().length > 0,
      )
      expect(advertised()).toEqual([["aside", "btw", "steer"]])
    } finally {
      await mod.stop()
    }
    expect(client.getInstructions()).toContain("`dispatch`")

    await expect(
      toolAnswer(client, "the server's answer to dispatch_ask", {
        name: "dispatch_ask",
        arguments: { issue: "DSP-3", question: "Ship?" },
      }),
    ).rejects.toThrow("Unsupported Envoy tool: dispatch_ask")
    const sessionOwn = [
      "GET /api/v2/agents/ses_mcp/unsubscribe-requests",
      "PATCH /api/v2/agents/ses_mcp",
    ]
    expect(dispatchRequests.filter((request) => !sessionOwn.includes(request))).toEqual([])
  } finally {
    await channel.stop()
    dispatch.stop(true)
  }
})

test("the session advertises its delivery modes for a mod that polls and never says hello", async () => {
  const ended = rowEnd.signal
  const channel = await nativeChannel("ses_quiet", "claude-envoy-quiet-")
  const { advertised, client, socketPath, transport } = channel
  const { stderr, closed, untilServed, untilStarted } = observeServer(client, transport)

  try {
    await connectedBeforeTheDeadline(client, transport, stderr)
    await untilStarted()
    expect(advertised()).toEqual([])

    await untilServed("the server to bind its mod socket", () =>
      stat(socketPath).then(
        () => true,
        () => false,
      ),
    )
    const mod = await startFakeMod(socketPath, {
      sessionId: "ses_quiet",
      hello: false,
      signal: AbortSignal.any([ended, closed]),
    })
    try {
      await untilServed(
        "the session to advertise its delivery modes",
        () => advertised().length > 0,
      )
      expect(advertised()).toEqual([["aside", "btw", "steer"]])
    } finally {
      await mod.stop()
    }
  } finally {
    await channel.stop()
  }
})

test("the Envoy tools answer while the session waits for its broker token", async () => {
  let trades = 0
  const broker = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      await request.text()
      trades += 1
      return new Response("the broker is away", { status: 503 })
    },
  })
  const stateDirectory = await modSocketScratch("claude-envoy-broker-wait-")
  const tokenFile = join(stateDirectory, "projected-token")
  await writeFile(tokenFile, `${fixtureSecret("proj")}\n`)
  const client = new Client({ name: "test", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [entry],
    cwd: stateDirectory,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: stateDirectory,
      ENVOY_NATIVE_NATS_URL: "nats://127.0.0.1:1",
      ENVOY_URL: "http://127.0.0.1:1",
      CLAUDE_CODE_SESSION_ID: "ses_broker_wait",
      CLAUDE_PLUGIN_DATA: stateDirectory,
      XDG_RUNTIME_DIR: stateDirectory,
      NATS_AUTH: "broker",
      AGENT_SECRETS_URL: broker.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  const { stderr, closed, untilServed, untilStarted } = observeServer(client, transport)
  const ended = rowEnd.signal
  try {
    await connectedBeforeTheDeadline(client, transport, stderr)
    const mod = await startFakeMod(
      sessionModSocket("ses_broker_wait", { XDG_RUNTIME_DIR: stateDirectory }),
      { sessionId: "ses_broker_wait", signal: AbortSignal.any([ended, closed]) },
    )
    try {
      await untilStarted()
      await untilServed("the session to ask for its token", () => trades > 0)
      const answer = await toolAnswer(client, "the server's answer to envoy_whoami", {
        name: "envoy_whoami",
        arguments: {},
      })
      expect(JSON.stringify(answer)).toContain("ses_broker_wait")
    } finally {
      await mod.stop()
    }
  } finally {
    await client.close().catch(() => undefined)
    broker.stop(true)
    await rm(stateDirectory, { recursive: true, force: true })
  }
})
