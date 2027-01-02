import { afterAll, beforeAll, describe, expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { AGENT_STREAM_PROTOCOL, agentStreamControlSubject } from "@legion/contracts"
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "@legion/envoy-client/test/nats-server"
import { connect } from "@nats-io/transport-node"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const serverDirectory = useNatsServerDirectory()
const SESSION = "0c3b6f6e-0000-4000-8000-0000000000ab"

const { LEGION_E2E } = process.env

describe.skipIf(LEGION_E2E !== "1")("a session with ENVOY_INBOUND=off", () => {
  const nats = natsServer(serverDirectory)

  beforeAll(() => nats.start(natsHookDeadline(NATS_START_HOOK_MS)), 510_000)
  afterAll(() => nats.stop(natsHookDeadline(NATS_STOP_HOOK_MS)), 310_000)

  test("answers the live view over NATS and registers nothing", async () => {
    const home = await mkdtemp(join(tmpdir(), "inbound-off-view-"))
    const calls: string[] = []
    const listener = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: (request) => {
        calls.push(`${request.method} ${new URL(request.url).pathname}`)
        return Response.json({ error: "no call belongs here" }, { status: 500 })
      },
    })
    const viewer = await connect({ servers: [nats.url], reconnect: false })
    const server = Bun.spawn([process.execPath, channelEntry], {
      cwd: home,
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        HOME: home,
        XDG_RUNTIME_DIR: home,
        CLAUDE_CONFIG_DIR: home,
        CLAUDE_CODE_SESSION_ID: SESSION,
        CLAUDE_PLUGIN_DATA: home,
        ENVOY_URL: listener.url.origin,
        ENVOY_NATS_URL: nats.url,
        ENVOY_INBOUND: "off",
      },
      stdin: "pipe",
      stdout: "ignore",
      stderr: "inherit",
    })
    try {
      const ask = JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "replay" })
      const deadline = Date.now() + 30_000
      let answer: unknown
      while (answer === undefined) {
        answer = await viewer
          .request(agentStreamControlSubject(SESSION), ask, { timeout: 2_000 })
          .then((message) => message.json())
          .catch(async (error: unknown) => {
            if (Date.now() > deadline) throw error
            await Bun.sleep(100)
            return undefined
          })
      }
      expect(answer).toMatchObject({ v: AGENT_STREAM_PROTOCOL })
      await server.stdin.end()
      expect(await server.exited).toBe(0)
      expect(calls).toEqual([])
    } finally {
      server.kill("SIGKILL")
      await viewer.close()
      listener.stop(true)
      await rm(home, { recursive: true, force: true })
    }
  }, 60_000)
})
