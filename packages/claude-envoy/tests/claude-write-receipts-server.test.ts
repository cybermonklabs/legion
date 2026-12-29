import { expect, test } from "bun:test"
import { appendFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { waitFor } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { startFakeMod } from "./fake-mod"
import { sessionModSocket } from "./mod-socket-scratch"
import { prepareTranscript, ROW_TIMEOUT_MS, startReopenServer } from "./reopen-server"
import { rowReleases } from "./row-release"

const SESSION = "ses_post_receipts"
const WRITTEN_POST = "77777777-7777-4777-8777-777777777777"
const UNWRITTEN_POST = "66666666-6666-4666-8666-666666666666"
const WRITTEN_BODY = "Look at the failing check."
const UNWRITTEN_BODY = "And at the one before it."
const WRITTEN_ROW = "row-written"
const UNWRITTEN_ROW = "row-unwritten"

const releases = rowReleases()

function stateRoute(post: string): string {
  return `/api/v2/comments/${post}/deliveries/1/state`
}

function standInDispatch() {
  const accepts: { readonly post: string; readonly body: unknown }[] = []
  const receipts: { readonly path: string; readonly body: unknown }[] = []
  const posts: Readonly<Record<string, string>> = {
    [stateRoute(WRITTEN_POST)]: WRITTEN_POST,
    [stateRoute(UNWRITTEN_POST)]: UNWRITTEN_POST,
  }
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(
      async (request: Request) => {
        const path = new URL(request.url).pathname
        const post = Object.hasOwn(posts, path) ? posts[path] : undefined
        if (request.method === "PUT" && post !== undefined) {
          const body = (await request.json()) as Record<string, unknown>
          const taken = {
            comment_id: post,
            attempt: 1,
            body: post === WRITTEN_POST ? WRITTEN_BODY : UNWRITTEN_BODY,
            delivery: "steer",
          }
          if (body["state"] === "written") {
            receipts.push({ path, body })
            return Response.json({ ...taken, write_receipt: "written" })
          }
          accepts.push({ post, body })
          return Response.json({
            ...taken,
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

function transcriptRow(uuid: string, parentUuid: string | null): string {
  return `${JSON.stringify({ type: "user", sessionId: SESSION, uuid, parentUuid })}\n`
}

test(
  "the Claude Code channel server asks a direct post's take for a write receipt and sends it once the transcript holds the post's row, and none for the post the transcript never holds",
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
        answers: {
          "session.message": (args) => ({
            as: "row",
            uuid: args.message.text.includes(WRITTEN_BODY) ? WRITTEN_ROW : UNWRITTEN_ROW,
          }),
        },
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

    const posts = [
      { postId: UNWRITTEN_POST, body: UNWRITTEN_BODY, eventId: "evt-unwritten" },
      { postId: WRITTEN_POST, body: WRITTEN_BODY, eventId: "evt-written" },
    ]
    for (const [index, post] of posts.entries()) {
      run.broker.deliverRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq: index + 1,
        payload: personPostFrame({ session: SESSION, ...post }),
        reply: `_INBOX.${post.eventId}`,
      })
    }
    await waitFor(
      async () => {
        const sent = mod.madeOf("session.message").map((args) => args.message.text)
        return posts.every(({ body }) => sent.some((text) => text.includes(body)))
      },
      "both direct posts to reach Claude Code",
      run.state,
    )
    expect(dispatch.accepts).toEqual(
      posts.map(({ postId }) => ({
        post: postId,
        body: expect.objectContaining({ write_receipt: "required" }),
      })),
    )

    // The turn ends with neither row in the transcript, which the receipt below proves the
    // server read: the post whose row never lands is never reported written.
    await appendFile(transcript, transcriptRow("other-row", null))
    await mod.send({ kind: "turn-complete", turnId: "turn-1", stopReason: "answer" })
    await appendFile(transcript, transcriptRow(WRITTEN_ROW, "other-row"))
    await mod.send({ kind: "turn-complete", turnId: "turn-2", stopReason: "answer" })
    await waitFor(
      async () => dispatch.receipts.length === 1,
      "the written direct post's write receipt",
      run.state,
    )
    expect(dispatch.receipts).toEqual([
      {
        path: stateRoute(WRITTEN_POST),
        body: { state: "written", actor: { id: SESSION, kind: "session" } },
      },
    ])
  },
  ROW_TIMEOUT_MS,
)
