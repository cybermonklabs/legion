import { expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { collected } from "./collected"
import { FakeNatsServer } from "./fake-nats-server"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

test("a hangup from the Claude process group deregisters the session before the server exits", async () => {
  const broker = new FakeNatsServer()
  const calls: string[] = []
  const registered = Promise.withResolvers<void>()
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const read = await readStandinBody(request)
      if (read.refusal !== undefined) return read.refusal
      const url = new URL(request.url)
      calls.push(`${request.method} ${url.pathname}`)
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const body = read.body as { session_id: string; topics: string[] }
        registered.resolve()
        return Response.json({
          session_id: body.session_id,
          machine_id: "test",
          dir: "/tmp",
          topics: body.topics,
          delivery: consumerDelivery(body.session_id),
        })
      }
      if (request.method === "DELETE") return new Response(null, { status: 200 })
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  const stateDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-lifecycle-"))
  const server = Bun.spawn([process.execPath, entry], {
    cwd: stateDirectory,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: stateDirectory,
      ENVOY_NATS_URL: broker.url,
      ENVOY_URL: listener.url.origin,
      CLAUDE_CODE_SESSION_ID: "ses_hangup",
      CLAUDE_PLUGIN_DATA: stateDirectory,
      ...NO_TRANSPILER_CACHE,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  })
  const stderr = collected(server.stderr)
  const state = () => `the listener was asked [${calls.join(", ")}]; stderr: ${stderr.text()}`

  try {
    await settledInRealTime(
      "the channel server's registration",
      Promise.race([
        registered.promise,
        server.exited.then(async (code) => {
          throw new Error(
            `the channel server exited ${code} before it registered: ${await stderr.ended}`,
          )
        }),
      ]),
      state,
    )
    server.kill("SIGHUP")
    const exitCode = await settledInRealTime(
      "the channel server's exit on SIGHUP",
      server.exited,
      state,
    )

    expect(exitCode).toBe(0)
    expect(calls).toContain("DELETE /v1/sessions/ses_hangup")
  } finally {
    server.kill("SIGKILL")
    listener.stop(true)
    await broker.stop()
    await rm(stateDirectory, { recursive: true, force: true })
  }
})
