import { beforeEach, expect, setDefaultTimeout, test } from "bun:test"
import { appendFileSync, chmodSync, existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { agentStreamControlSubject, legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { admissionHookCommand, nativeMessageRows } from "../src/codex/codex-admission"
import { dispatchMessageId } from "../src/codex/codex-message-id"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { processStarted } from "../src/session-identity"
import { waitFor } from "./channel-session-harness"
import { codexHomes, codexHostExecutable, startCodexServer } from "./codex-server-process"
import { FakeNatsServer } from "./fake-nats-server"

// Each row's waits end by the file's guard (`useRowGuard`), naming what they waited for.
setDefaultTimeout(HANG_GUARD_MS)
beforeEach(() => useRowGuard(HANG_GUARD_MS))
const scratch = temporaryDirectories("codex-server-ingress")
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const SESSION = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"

async function serveCodex(transcriptExists: boolean, accept: () => Response) {
  const root = scratch()
  const subject = legacyAgentSubject(SESSION)
  const broker = new FakeNatsServer()
  const requests: string[] = []
  const listener = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: keyedLayer(
      async (request: Request) => {
        const url = new URL(request.url)
        if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
          return Response.json({
            session_id: SESSION,
            machine_id: "test",
            dir: root,
            topics: [subject],
            delivery: consumerDelivery(SESSION),
          })
        }
        if (request.method === "GET" && url.pathname === `/v1/interests/${SESSION}`) {
          return Response.json({
            session_id: SESSION,
            machine_id: "test",
            dir: root,
            topics: [subject],
          })
        }
        if (
          ["v1", "v2"].some((version) =>
            url.pathname.startsWith(`/api/${version}/messages/${MESSAGE}/`),
          )
        ) {
          requests.push(url.pathname)
          return accept()
        }
        if (request.method === "DELETE") return new Response(null, { status: 200 })
        return new Response(`unexpected request: ${request.method} ${url.pathname}`, {
          status: 404,
        })
      },
      { judged: (response) => response.ok || response.status === 409 },
    ),
  })
  const envoy = { url: `http://127.0.0.1:${listener.port}`, natsUrls: [broker.url] }
  const homes = codexHomes(root, envoy)
  writeFileSync(
    join(homes.home, ".config", "legion", "envoy.json"),
    JSON.stringify({
      envoy,
      dispatch: { enabled: true },
    }),
  )
  const executable = join(root, "codex")
  const log = join(root, "queued")
  const transcript = join(homes.codexHome, "rollout.jsonl")
  if (transcriptExists) writeFileSync(transcript, "")
  writeFileSync(
    executable,
    `#!${process.execPath} --smol
import {appendFileSync} from "node:fs";
import {createInterface} from "node:readline";
if (process.argv[2] === "app-server") {
  for await (const line of createInterface({input:process.stdin})) {
    const request=JSON.parse(line);
    if (request.id === undefined) continue;
    const result=request.method === "hooks/list" ? {data:[{hooks:[{
      key:"fixture",currentHash:"fixture",eventName:"userPromptSubmit",handlerType:"command",
      command:${JSON.stringify(admissionHookCommand(root))},async:false,enabled:true,trustStatus:"trusted"
    }]}]} : {};
    console.log(JSON.stringify({id:request.id,result}));
  }
} else appendFileSync(${JSON.stringify(log)}, process.argv.slice(2).join("\\0")+"\\0");
`,
  )
  chmodSync(executable, 0o755)
  const server = startCodexServer(
    {
      HOME: homes.home,
      PLUGIN_DATA: homes.pluginData,
      TMPDIR: process.env["TMPDIR"] ?? root,
      DISPATCH_URL: `http://127.0.0.1:${listener.port}`,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      ENVOY_HEARTBEAT_MS: "200",
    },
    root,
    codexHostExecutable(join(root, "native-host")),
  )
  const stop = async () => {
    await server.stop()
    listener.stop(true)
    await broker.stop()
  }
  try {
    await writeCodexSessionRecord(codexSessionRecordFile(homes.pluginData, server.process.pid), {
      codex_executable: executable,
      codex_home: homes.codexHome,
      codex_started: processStarted(server.process.pid) ?? null,
      cwd: homes.cwd,
      session_id: SESSION,
      source: "startup",
      transcript_path: transcript,
    })
    await waitFor(
      async () => broker.subscribed.includes(deliverSubject(SESSION)),
      "the Codex server's consumer subscription",
      server.stderr,
    )
  } catch (error) {
    await stop()
    throw error
  }
  const send = (reply: string) =>
    broker.deliverRelay(SESSION, {
      subject,
      seq: 1,
      reply,
      payload: JSON.stringify({
        event_id: "evt-send",
        source: "dispatch",
        source_event_id: "src-send",
        topic: subject,
        dedupe_key: `agent.${SESSION}.${MESSAGE}:steer`,
        issued_at: Date.now(),
        payload_summary: "stored Send",
        trace_id: "trace-send",
        payload: JSON.stringify({
          event: {
            actor: { id: "alice", kind: "user" },
            issue_key: null,
            type: "message.created",
            payload: {
              author: { id: "alice", kind: "user" },
              body: "stored Send",
              created_at: new Date().toISOString(),
              deliveries: [],
              id: MESSAGE,
              in_reply_to: null,
              issue_key: null,
              target: `session:${SESSION}`,
            },
          },
          delivery: { attempt: 1, mode: "steer" },
        }),
      }),
    })
  const queued = () =>
    existsSync(log)
      ? readFileSync(log, "utf8")
          .split("\0")
          .filter((arg) => arg.startsWith("--message="))
          .map((arg) => arg.slice("--message=".length))
      : []
  return { broker, requests, server, transcript, send, queued, stop }
}

test("a Codex fallback card is unmarked and never becomes a Send's native receipt", async () => {
  const rig = await serveCodex(true, () =>
    Response.json(
      {
        code: "ACCEPT_STALE",
        error: "the attempt is not the latest",
      },
      { status: 409 },
    ),
  )
  try {
    rig.send("_INBOX.card")
    await waitFor(
      async () =>
        rig.broker.published.some(
          (frame) => frame.subject === "_INBOX.card" && frame.payload === "done",
        ),
      "the fallback card's consumer ACK",
      rig.server.stderr,
    )
    expect(rig.requests).toEqual([`/api/v1/messages/${MESSAGE}/deliveries/1/accept`])
    expect(rig.queued()).toHaveLength(1)
    const prompt = rig.queued()[0] ?? ""
    expect(prompt).toContain("stored Send")
    expect(dispatchMessageId(prompt)).toBeUndefined()
    appendFileSync(
      rig.transcript,
      `${JSON.stringify({
        type: "response_item",
        payload: {
          type: "message",
          role: "user",
          id: "card-row",
          content: [{ type: "input_text", text: prompt }],
          internal_chat_message_metadata_passthrough: { content_item_kinds: ["user.text"] },
        },
      })}\n`,
    )
    expect(nativeMessageRows(rig.transcript).has(MESSAGE)).toBe(false)
  } finally {
    await rig.stop()
  }
})

test("unreadable Codex transcript readiness defers a frame without accepting or delivering a card", async () => {
  const rig = await serveCodex(false, () =>
    Response.json({
      message_id: MESSAGE,
      body: "stored Send",
      delivery: "steer",
      write_receipt: "pending",
    }),
  )
  try {
    rig.send("_INBOX.unreadable")
    await waitFor(
      async () =>
        rig.broker.published.some(
          (frame) => frame.subject === "_INBOX.unreadable" && frame.payload === "nak",
        ),
      "the unreadable transcript's consumer NAK",
      rig.server.stderr,
    )
    expect(rig.requests).toEqual([])
    expect(rig.queued()).toEqual([])
    expect(
      rig.broker.published.some(
        (frame) => frame.subject === "_INBOX.unreadable" && frame.payload === "done",
      ),
    ).toBe(false)
    // Once the follower catches up, redelivery must still be able to accept and hand off the Send.
    rig.broker.deliver(agentStreamControlSubject(SESSION), JSON.stringify({ type: "watch" }))
    writeFileSync(
      rig.transcript,
      `${JSON.stringify({
        type: "turn_context",
        payload: { model: "transcript-now-readable" },
      })}\n`,
    )
    await waitFor(
      async () =>
        rig.broker.published.some((frame) => frame.payload.includes("transcript-now-readable")),
      "the recovered transcript follower",
      rig.server.stderr,
    )
    rig.send("_INBOX.readable")
    await waitFor(
      async () =>
        rig.broker.published.some(
          (frame) => frame.subject === "_INBOX.readable" && frame.payload === "done",
        ),
      "the redelivered Send's consumer ACK",
      rig.server.stderr,
    )
    expect(rig.requests).toEqual([`/api/v1/messages/${MESSAGE}/deliveries/1/accept`])
    expect(rig.queued()).toEqual([`[[dispatch-message:${MESSAGE}]]\nstored Send`])
  } finally {
    await rig.stop()
  }
})
