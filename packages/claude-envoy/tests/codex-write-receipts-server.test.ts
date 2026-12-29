import { expect, test } from "bun:test"
import { appendFile, chmod, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexSessionRecordFile, writeCodexSessionRecord } from "../src/codex/codex-session-record"
import { waitFor } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { CODEX_QUEUED, ROW_TIMEOUT_MS, startReopenServer } from "./reopen-server"
import { rowReleases } from "./row-release"

const SESSION = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a7d"
const WRITTEN_POST = "88888888-8888-4888-8888-888888888888"
const UNWRITTEN_POST = "99999999-9999-4999-8999-999999999999"
const WRITTEN_BODY = "Look at the failing check."
const UNWRITTEN_BODY = "And at the one before it."
const ROLLOUT = "rollout.jsonl"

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

function userRow(id: string, text: string): string {
  const time = Date.now().toString(16).padStart(12, "0")
  const clientId = `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
  return `${JSON.stringify({
    timestamp: new Date().toISOString(),
    type: "event_msg",
    payload: {
      type: "item_completed",
      item: { type: "UserMessage", id, client_id: clientId, content: [{ type: "text", text }] },
    },
  })}\n`
}

function turnEndedRow(turn: string): string {
  return `${JSON.stringify({
    timestamp: new Date().toISOString(),
    type: "event_msg",
    payload: { type: "task_complete", turn_id: turn },
  })}\n`
}

test(
  "the Codex host asks a direct post's take for a write receipt and sends it once the rollout holds the post's row, and none for the post the rollout never holds",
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
    const rollout = join(run.stateDirectory, ROLLOUT)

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
        const text = await queued()
        return text.includes(WRITTEN_BODY) && text.includes(UNWRITTEN_BODY)
      },
      "both direct posts queued for Codex",
      run.state,
    )
    expect(dispatch.accepts).toEqual(
      posts.map(({ postId }) => ({
        post: postId,
        body: expect.objectContaining({ write_receipt: "required" }),
      })),
    )

    // The turn's end stands before the written post's row in the rollout, which the follower
    // reads in order: the receipt below proves a whole retry pass ran while no row was held.
    await appendFile(rollout, userRow("typed-row", "words typed at the terminal"))
    await appendFile(rollout, turnEndedRow("turn-1"))
    await appendFile(rollout, userRow("post-row", WRITTEN_BODY))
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
