import { expect, test } from "bun:test"
import { appendFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { startFakeMod } from "./fake-mod"
import { sessionModSocket } from "./mod-socket-scratch"
import { prepareTranscript, ROW_TIMEOUT_MS, startReopenServer } from "./reopen-server"
import { rowReleases } from "./row-release"

const SESSION = "ses_receipts"
const MESSAGE = "55555555-5555-4555-8555-555555555555"
const BODY = "Look at the failing check."

const releases = rowReleases()

function standInDispatch() {
  const accepts: unknown[] = []
  const receipts: { readonly path: string; readonly body: unknown }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(
      async (request: Request) => {
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        const path = new URL(request.url).pathname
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

test(
  "the Claude Code channel server asks a Send's accept for a write receipt and sends it once the transcript holds the Send's row",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const dispatch = standInDispatch()
    const run = await startReopenServer({
      sessionId: SESSION,
      env: (stateDirectory) => ({
        CLAUDE_CODE_SESSION_ID: SESSION,
        CLAUDE_PLUGIN_DATA: stateDirectory,
        DISPATCH_URL: dispatch.url,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
      }),
      releases,
    })
    const transcript = await prepareTranscript(run.stateDirectory, SESSION)
    const mod = await startFakeMod(
      sessionModSocket(SESSION, { XDG_RUNTIME_DIR: run.stateDirectory }),
      {
        sessionId: SESSION,
        exited: run.server.exited,
        wrote: run.stderr,
        answers: { "session.message": () => ({ as: "row", uuid: "row-send" }) },
      },
    )
    releases.push(mod.stop)
    await waitFor(
      async () => {
        const modes = run.advertised.at(-1)
        return Array.isArray(modes) && modes.includes("steer")
      },
      "the session to advertise its delivery modes once its mod connects",
      run.state,
    )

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
      async () => mod.madeOf("session.message").some((args) => args.message.text.includes(BODY)),
      "the Send to reach Claude Code",
      run.state,
    )
    expect(dispatch.accepts).toEqual([expect.objectContaining({ write_receipt: "required" })])
    await mod.send({ kind: "turn-complete", turnId: "turn-1", stopReason: "answer" })
    expect(dispatch.receipts).toEqual([])

    await appendFile(
      transcript,
      `${JSON.stringify({ type: "user", sessionId: SESSION, uuid: "row-send", parentUuid: null })}\n`,
    )
    await mod.send({ kind: "turn-complete", turnId: "turn-2", stopReason: "answer" })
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
