import { rm, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { pathGrant } from "@legion/envoy-client/test/native-modules"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { MOD_POLL_HOLD_VARIABLE, startModLink } from "../src/mod-link"
import { startFakeMod } from "./fake-mod"
import { FakeNatsServer } from "./fake-nats-server"
import { connectedBeforeTheDeadline } from "./mcp-connect"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const SESSION = "ses_paths"
const NATIVE_MODULES = join(import.meta.dir, "native-modules-preload.ts")
const LOADED = /^native module (\S+)$/gm

export interface PathsServer {
  readonly asked: readonly (string | null)[]
  readonly relay: FakeNatsServer
  readonly native: FakeNatsServer
  readonly modules: () => readonly string[]
  readonly told: () => readonly string[]
  readonly stderr: () => string
  readonly untilServed: (what: string, probe: () => boolean | Promise<boolean>) => Promise<void>
  readonly untilOnRelay: () => Promise<void>
}

export async function withPathsServer(
  server: {
    readonly entry: string
    readonly answer: object
    readonly hasNativeServer?: boolean
    readonly isLinkedLate?: boolean
    readonly through?: (path: "relay" | "native", url: string) => Promise<string>
  },
  run: (paths: PathsServer) => Promise<void>,
): Promise<void> {
  const asked: (string | null)[] = []
  const tokens = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const paths = new URLSearchParams(await request.text()).get("envoy_paths")
      asked.push(paths)
      const answer = paths === null ? {} : server.answer
      return Response.json(pathGrant(fixtureSecret("channel"), answer))
    },
  })
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      if (request.method === "DELETE") return new Response(null, { status: 200 })
      if (new URL(request.url).pathname !== "/v1/interests/subscribe") {
        return Response.json({ error: "not found" }, { status: 404 })
      }
      const read = await readStandinBody(request)
      if (read.refusal !== undefined) return read.refusal
      const { session_id, topics } = read.body as { session_id: string; topics: string[] }
      const delivery = consumerDelivery(session_id)
      return Response.json({ session_id, machine_id: "test", dir: "/tmp", topics, delivery })
    },
  })
  const relay = new FakeNatsServer({ nonce: "fake-nonce" })
  const native = new FakeNatsServer({ nonce: "fake-nonce" })
  const directory = await modSocketScratch("claude-envoy-paths-")
  const relayUrl = (await server.through?.("relay", relay.url)) ?? relay.url
  const nativeUrl = (await server.through?.("native", native.url)) ?? native.url
  const tokenFile = join(directory, "projected-token")
  await writeFile(tokenFile, `${fixtureSecret("proj")}\n`)
  const client = new Client({ name: "test", version: "0" })
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: ["--preload", NATIVE_MODULES, server.entry],
    cwd: directory,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: directory,
      ENVOY_NATS_URL: relayUrl,
      ...(server.hasNativeServer === true ? { ENVOY_NATIVE_NATS_URL: nativeUrl } : {}),
      ...(server.isLinkedLate === true ? { [MOD_POLL_HOLD_VARIABLE]: "250" } : {}),
      ENVOY_URL: listener.url.origin,
      CLAUDE_CODE_SESSION_ID: SESSION,
      CLAUDE_PLUGIN_DATA: directory,
      XDG_RUNTIME_DIR: directory,
      NATS_AUTH: "broker",
      AGENT_SECRETS_URL: tokens.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  const ended = new AbortController()
  client.onclose = () => ended.abort(new Error("the channel server's MCP transport closed"))
  const untilServed: PathsServer["untilServed"] = async (what, probe) => {
    try {
      await until(what, () => {
        ended.signal.throwIfAborted()
        return probe()
      })
    } catch (error) {
      throw new Error(`${String(error)}; its stderr: ${stderr}`, { cause: error })
    }
  }
  try {
    const earlier =
      server.isLinkedLate === true
        ? await startModLink({ sessionId: SESSION, env: { XDG_RUNTIME_DIR: directory } })
        : undefined
    try {
      await connectedBeforeTheDeadline(client, transport, () => stderr)
      if (earlier !== undefined)
        await untilServed(
          "the token's answer before the link",
          () => asked.length > 0 && stderr.includes("no link to this session's"),
        )
    } finally {
      await earlier?.close()
    }
    const socket = sessionModSocket(SESSION, { XDG_RUNTIME_DIR: directory })
    await untilServed("the server to bind its mod socket", () =>
      stat(socket).then(
        () => true,
        () => false,
      ),
    )
    const mod = await startFakeMod(socket, { sessionId: SESSION, signal: ended.signal })
    try {
      await run({
        asked,
        relay,
        native,
        modules: () => [...stderr.matchAll(LOADED)].map(([, module = ""]) => module),
        told: () => mod.madeOf("session.message").map(({ message }) => message.text),
        stderr: () => stderr,
        untilServed,
        untilOnRelay: () =>
          untilServed("the session's relay to open", () =>
            relay.subscribed.includes(deliverSubject(SESSION)),
          ),
      })
    } finally {
      await mod.stop()
    }
  } finally {
    await client.close().catch(() => undefined)
    listener.stop(true)
    tokens.stop(true)
    await Promise.all([relay.stop(), native.stop()])
    await rm(directory, { recursive: true, force: true })
  }
}
