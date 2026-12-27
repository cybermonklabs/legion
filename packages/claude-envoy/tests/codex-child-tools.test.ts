import { afterEach, expect, test } from "bun:test"
import { readdir } from "node:fs/promises"
import { join, resolve } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { codexInboxDirectory, putInbox } from "../src/codex/codex-inbox"
import { codexServersDirectory, currentOwner } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import {
  codexSessionRecordFile,
  markSessionEnded,
  markSharedCodexThreadEnded,
  sharedCodexRecordFile,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import { FakeNatsServer } from "./fake-nats-server"
import { runStops, type Stop } from "./cleanup-sequence"
import { connectedBeforeTheDeadline, toolAnswer } from "./mcp-connect"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channel = resolve(import.meta.dir, "../bin/envoy-channel.ts")
const rootId = "root-thread"
const childId = "child-thread"
const otherId = "other-root"
const listenerToken = fixtureSecret("listener")
const sessionEntry = {
  dir: "/work",
  host: "host-a",
  machine_id: "listener-a",
  port: 0,
  self_subscribed: true,
  session_id: "peer-thread",
  state: "unresponsive",
  title: "Peer",
  topics: [],
}
type Meta = Record<string, unknown>
const rootMeta = { threadId: rootId, sessionId: rootId }
const childMeta = { threadId: childId, sessionId: rootId }
const sendArgs = { session_id: "peer-thread", message: "hello" }
const stop: Stop[] = []
afterEach(() => runStops(stop))
const scratch = temporaryDirectories("ce")

async function setup(shared = false) {
  const directory = scratch()
  const state = join(directory, "state")
  const hub = new FakeNatsServer({ host: loopbackHost() })
  const requests: { method: string; url: string; authorization: string | null; body: unknown }[] = []
  const listener = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const url = new URL(request.url)
      const body =
        request.method === "POST" ? ((await request.json()) as Record<string, unknown>) : null
      requests.push({
        method: request.method,
        url: url.pathname + url.search,
        authorization: request.headers.get("authorization"),
        body,
      })
      if (request.headers.get("authorization") !== `Bearer ${listenerToken}`) {
        return Response.json({ error: "listener credential required" }, { status: 401 })
      }
      if (url.pathname === "/v1/interests/subscribe" && typeof body?.["session_id"] === "string") {
        return Response.json({
          ...sessionEntry,
          ...body,
          delivery: consumerDelivery(body["session_id"]),
        })
      }
      if (url.pathname === "/v1/sessions" && request.method === "GET") {
        return Response.json([sessionEntry, { ...sessionEntry, session_id: "other-peer", host: "host-b" , machine_id: "listener-b" }])
      }
      if (url.pathname === "/v1/messages/send") {
        return Response.json({
          event_id: "fixture-send",
          source: "agent",
          source_event_id: "fixture-send",
          source_session: body?.["source_session"],
          topic: "notifications.agent.peer-thread",
          dedupe_key: "fixture-send",
          issued_at: 1,
          payload_summary: "hello",
          trace_id: "fixture-trace",
          recipient: "peer-thread",
        })
      }
      return Response.json({ error: "unexpected request" }, { status: 404 })
    },
  })
  stop.push(() => hub.stop(), () => { listener.stop(true) })
  const connect = async () => {
    const args = [channel, "--host", "codex"]
    const transport = new StdioClientTransport({
      command: shared ? "sh" : process.execPath,
      args: shared
        ? ["-c", 'exec 3<&0; "$@" <&3 & wait', "app-server", process.execPath, ...args]
        : args,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: directory,
        TMPDIR: directory,
        PLUGIN_DATA: state,
        ENVOY_TOKEN: listenerToken,
        ENVOY_URL: listener.url.origin,
        ENVOY_NATS_URL: hub.url,
        ...NO_TRANSPILER_CACHE,
      },
      cwd: directory,
      stderr: "pipe",
    })
    const client = new Client({ name: "codex-child-tools-test", version: "0.0.1" })
    let stderr = ""
    transport.stderr?.on("data", (chunk: Buffer) => { stderr += chunk.toString() })
    stop.push(() => client.close())
    await connectedBeforeTheDeadline(client, transport, () => stderr)
    const pid = shared ? transport.pid : process.pid
    if (pid === null) throw new Error("the stand-in Codex process did not start")
    const call = async (name: string, meta: Meta | undefined, args: Record<string, unknown> = {}) => {
      const response = await toolAnswer(client, name, {
        name,
        arguments: args,
        ...(meta === undefined ? {} : { _meta: meta }),
      }).catch((error: unknown) => ({ isError: true, content: [{ text: String(error) }] }))
      const content = response.content as { text: string }[]
      return { isError: response.isError === true, text: content[0]?.text ?? "" }
    }
    return { call, pid }
  }
  const owner = await connect()
  const started = processStarted(owner.pid)
  if (started === undefined) throw new Error("the stand-in Codex process start could not be read")
  await until("the first Envoy server owns this process's slot", async () =>
    (await currentOwner(codexServersDirectory(state, owner.pid))) !== undefined,
  )
  const generation = "fixture-generation"
  const record = async (id = rootId, { pid = owner.pid, start = started } = {}) => {
    const file = shared ? sharedCodexRecordFile(state, pid, id) : codexSessionRecordFile(state, pid)
    await writeCodexSessionRecord(file, {
      session_id: id,
      cwd: directory,
      codex_home: directory,
      codex_executable: null,
      codex_started: start,
      source: "startup",
      transcript_path: null,
      ...(shared ? { generation } : {}),
    })
  }
  const end = () => shared
    ? markSharedCodexThreadEnded(sharedCodexRecordFile(state, owner.pid, rootId), generation)
    : markSessionEnded(state, owner.pid, rootId)
  const ready = async () => {
    await record()
    await until("the root has subscribed and its Envoy tools answer", async () =>
      hub.subscribed.includes(deliverSubject(rootId)) && !(await owner.call("envoy_whoami", rootMeta)).isError,
    )
  }
  const inbox = codexInboxDirectory(state, rootId)
  const inboxItem = "fixture-waiting.json"
  const stageInbox = () => putInbox(inbox, { content: "root inbox item" }, inboxItem)
  const effects = async () => ({
    requests: requests.slice(),
    subjects: [...hub.subscribed],
    waiting: await readdir(join(inbox, "waiting")).catch(() => []),
  })
  return { call: owner.call, connect, effects, end, pid: owner.pid, ready, record, requests, stageInbox }
}

const refusedTools = [
  ["envoy_send", sendArgs],
  ["envoy_publish", { topic: "notifications.test", message: "hello" }],
  ["envoy_subscribe", { topics: ["notifications.test"] }],
  ["envoy_unsubscribe", { topics: ["notifications.test"] }],
  ["envoy_list", {}],
  ["envoy_inbox", {}],
  ["envoy_role_set", { role: "reviewer" }],
  ["envoy_role_get", { role: "reviewer" }],
  ["envoy_future_tool", {}],
] as const

type Run = Awaited<ReturnType<typeof setup>>
async function refuses(run: Run, call: Run["call"], meta: Meta | undefined, verified: boolean) {
  const before = await run.effects()
  const tools = verified ? refusedTools : [...refusedTools, ["envoy_whoami", {}], ["envoy_sessions", {}]] as const
  const replies = []
  for (const [name, args] of tools) replies.push(await call(name, meta, args))
  expect(await run.effects()).toEqual(before)
  for (const answer of replies) {
    expect(answer.isError).toBe(true)
    expect(answer.text).toContain(verified ? "Codex sub-agent" : "could not verify")
    expect(answer.text).toContain("root thread")
    expect(answer.text).toContain("parent")
    expect(answer.text).not.toMatch(/\/new|retry|dispatch/i)
  }
}

for (const route of ["per-thread standby", "shared app server"] as const) {
  test(`${route} gives a verified child only local identity and direct session lookup`, async () => {
    const shared = route === "shared app server"
    const run = await setup(shared)
    await run.ready()
    await run.stageInbox()
    const { call } = shared ? run : await run.connect()
    const before = await run.effects()
    const who = await call("envoy_whoami", childMeta)
    const sessions = await call("envoy_sessions", childMeta, { dir: "/work", title: "Peer", machine: "host-a" })
    expect(await run.effects()).toEqual({ ...before, requests: [...before.requests, {
      authorization: `Bearer ${listenerToken}`,
      body: null,
      method: "GET",
      url: "/v1/sessions?dir=%2Fwork&title=Peer&include=unresponsive",
    }] })
    expect(who.isError).toBe(false)
    expect(JSON.parse(who.text)).toMatchObject({ thread_id: childId, root_session_id: rootId, envoy_address: null })
    expect(sessions.isError).toBe(false)
    expect(JSON.parse(sessions.text)).toEqual([expect.objectContaining({ session_id: "peer-thread", state: "unresponsive" })])
    await refuses(run, call, childMeta, true)
  })

  test(`${route} retains root whoami, listing, sending, and inbox`, async () => {
    const run = await setup(route === "shared app server")
    await run.ready()
    expect(JSON.parse((await run.call("envoy_whoami", rootMeta)).text)).toMatchObject({ session_id: rootId })
    expect(JSON.parse((await run.call("envoy_whoami", { threadId: rootId })).text)).toMatchObject({ session_id: rootId })
    expect(JSON.parse((await run.call("envoy_sessions", rootMeta)).text)).toHaveLength(2)
    const sent = await run.call("envoy_send", rootMeta, sendArgs)
    expect(sent.isError).toBe(false)
    expect(run.requests.find((request) => request.url === "/v1/messages/send")?.body).toMatchObject({ source_session: rootId })
    expect(JSON.parse((await run.call("envoy_inbox", rootMeta)).text)).toEqual([])
  })
}

for (const [label, meta] of [
  ["absent metadata", undefined],
  ["malformed thread", { threadId: "../root-thread", sessionId: rootId }],
  ["malformed session on root thread", { threadId: rootId, sessionId: 42 }],
  ["wrong root session", { threadId: childId, sessionId: otherId }],
  ["a different root thread", { threadId: otherId, sessionId: otherId }],
  ["an older child with only its thread", { threadId: childId }],
  ["an inline review delegate", { threadId: "review-thread", sessionId: rootId }],
  ["a worker with only the root session ID", { sessionId: rootId }],
] as const) {
  test(`legacy owner refuses address-bound tools from ${label}`, async () => {
    const run = await setup()
    await run.ready()
    await run.stageInbox()
    await refuses(run, run.call, meta, label === "an inline review delegate")
  })
}

test("shared owner refuses a child pair whose thread is another registered root", async () => {
  const run = await setup(true)
  await run.ready()
  await run.record(otherId)
  await until("the second root's own tools work", async () =>
    !(await run.call("envoy_whoami", { threadId: otherId, sessionId: otherId })).isError,
  )
  await run.stageInbox()
  await refuses(run, run.call, { threadId: otherId, sessionId: rootId }, false)
})

for (const condition of ["a different PID", "a stale start time", "an ended legacy root", "an ended shared root"] as const) {
  test(`refuses child lookup under ${condition}`, async () => {
    const run = await setup(condition === "an ended shared root")
    if (condition === "a different PID") await run.record(rootId, { pid: run.pid + 1 })
    else if (condition === "a stale start time") await run.record(rootId, { start: "stale-start" })
    else {
      await run.ready()
      await run.end()
    }
    const before = await run.effects()
    const who = await run.call("envoy_whoami", childMeta)
    const list = await run.call("envoy_sessions", childMeta)
    const send = await run.call("envoy_send", childMeta, sendArgs)
    const after = await run.effects()
    expect(after.requests.filter(({ method }) => method !== "DELETE")).toEqual(before.requests.filter(({ method }) => method !== "DELETE"))
    expect(after.subjects).toEqual(before.subjects)
    expect(after.waiting).toEqual(before.waiting)
    for (const answer of [who, list, send]) {
      expect(answer.isError).toBe(true)
      expect(answer.text).toContain("could not verify")
    }
  })
}
