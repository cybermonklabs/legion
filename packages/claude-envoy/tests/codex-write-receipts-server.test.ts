import { expect, test } from "bun:test"
import { appendFile, chmod, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { CODEX_QUEUED, ROW_TIMEOUT_MS, startReopenServer } from "./reopen-server"
import { rowReleases } from "./row-release"

const SESSION = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a6c"
const MESSAGE = "66666666-6666-4666-8666-666666666666"
const BODY = "Look at the failing check."
const ROLLOUT = "rollout.jsonl"

const releases = rowReleases()

function standInDispatch() {
  const accepts: unknown[] = []
  const receipts: { readonly path: string; readonly body: unknown }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(
      async (request: Request) => {
        const path = new URL(request.url).pathname
        if (request.method === "PUT" && path === `/api/v2/messages/${MESSAGE}/deliveries/1/state`) {
          receipts.push({ path, body: await request.json() })
          return Response.json({
            message_id: MESSAGE,
            attempt: 1,
            body: BODY,
            delivery: "steer",
            write_receipt: "written",
          })
        }
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        if (
          request.method === "POST" &&
          path === `/api/v1/messages/${MESSAGE}/deliveries/1/accept`
        ) {
          accepts.push(body)
          return Response.json({
            message_id: MESSAGE,
            attempt: 1,
            body: BODY,
            delivery: "steer",
            ...(body["write_receipt"] === "required" ? { write_receipt: "pending" } : {}),
          })
        }
        return Response.json({ code: "NOT_FOUND", error: `no ${path} here` }, { status: 404 })
      },
      { judged: (response) => response.ok },
    ),
  })
  releases.push(async () => {
    server.stop(true)
  })
  return { accepts, receipts, url: server.url.origin }
}

async function codexWithRollout(stateDirectory: string): Promise<void> {
  const started = processStarted(process.pid)
  if (started === undefined) throw new Error("this process's start cannot be read")
  const codex = join(stateDirectory, "codex")
  await writeFile(
    codex,
    `#!/bin/sh\nfor arg in "$@"; do printf '%s\\n' "$arg"; done >> '${join(stateDirectory, CODEX_QUEUED)}'\n`,
  )
  await chmod(codex, 0o755)
  await writeFile(join(stateDirectory, ROLLOUT), "")
  await writeCodexSessionRecord(codexSessionRecordFile(stateDirectory, process.pid), {
    codex_executable: codex,
    codex_home: join(stateDirectory, "codex-home"),
    codex_started: started,
    cwd: stateDirectory,
    session_id: SESSION,
    source: "startup",
    transcript_path: join(stateDirectory, ROLLOUT),
  })
}

function clientIdNow(): string {
  const time = Date.now().toString(16).padStart(12, "0")
  return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
}

test(
  "the Codex host asks a Send's accept for a write receipt and sends it once the rollout holds the Send's row",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const dispatch = standInDispatch()
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({
        PLUGIN_DATA: stateDirectory,
        DISPATCH_URL: dispatch.url,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
      }),
      prepare: codexWithRollout,
      releases,
    })
    const queued = (): Promise<string> =>
      readFile(join(run.stateDirectory, CODEX_QUEUED), "utf8").catch(() => "")

    run.broker.deliverRelay(SESSION, {
      subject: legacyAgentSubject(SESSION),
      seq: 1,
      payload: personSendFrame({
        session: SESSION,
        eventId: "evt-send",
        messageId: MESSAGE,
        body: BODY,
      }),
      reply: "_INBOX.send",
    })
    await waitFor(
      async () => (await queued()).includes(BODY),
      "the Send queued for Codex",
      run.state,
    )
    expect(dispatch.accepts).toEqual([expect.objectContaining({ write_receipt: "required" })])
    expect(dispatch.receipts).toEqual([])

    await appendFile(
      join(run.stateDirectory, ROLLOUT),
      `${JSON.stringify({
        timestamp: new Date().toISOString(),
        type: "event_msg",
        payload: {
          type: "item_completed",
          item: {
            type: "UserMessage",
            id: "send-row",
            client_id: clientIdNow(),
            content: [{ type: "text", text: BODY }],
          },
        },
      })}\n`,
    )
    await waitFor(async () => dispatch.receipts.length === 1, "the Send's write receipt", run.state)
    expect(dispatch.receipts).toEqual([
      {
        path: `/api/v2/messages/${MESSAGE}/deliveries/1/state`,
        body: { state: "written", actor: { id: SESSION, kind: "session" } },
      },
    ])
  },
  ROW_TIMEOUT_MS,
)
