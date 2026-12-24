import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamSubagent,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import {
  codexSessionRecordFile,
  readCodexSessionRecord,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import { watchRequest } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"
import { codexSession, ROW_TIMEOUT_MS, startReopenServer } from "./reopen-server"
import { rowReleases } from "./row-release"

const releases = rowReleases()

const SESSION = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5c"
const FRAMES = agentStreamFramesSubject(SESSION)

const V2_SESSION = readFileSync(
  join(import.meta.dir, "fixtures", "codex", "rollout-0.171.0-v2.jsonl"),
  "utf8",
)
  .trimEnd()
  .split("\n")
const RECORDED_THREAD = "01a28bb0-bd94-7041-b301-c072ae853d31"
const CHILD = "01a28bb0-c55a-7052-ba14-ee169ee51f1f"

function spawnedAt(at: number): string {
  const time = new Date(at).toISOString()
  return `${[0, 1, 11, 12]
    .map((index) => {
      const line = JSON.parse(V2_SESSION[index]?.replaceAll(RECORDED_THREAD, SESSION) ?? "{}")
      const payload = { ...line.payload }
      if ("started_at_ms" in payload) payload.started_at_ms = at
      if ("completed_at_ms" in payload) payload.completed_at_ms = at
      if (line.type === "session_meta") payload.timestamp = time
      return JSON.stringify({ ...line, payload, timestamp: time })
    })
    .join("\n")}\n`
}

function lastSubagents(
  published: readonly { readonly subject: string; readonly payload: string }[],
): readonly AgentStreamSubagent[] | undefined {
  for (const frame of published.toReversed()) {
    if (frame.subject !== FRAMES) continue
    const parsed = JSON.parse(frame.payload)
    if (parsed.kind === "subagents") return parsed.subagents
  }
  return undefined
}

test(
  "a Codex server's live view runs a subagent its session's codex process started before the server did",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
      prepare: async (stateDirectory) => {
        await codexSession(SESSION)(stateDirectory)
        const rollout = join(stateDirectory, "rollout.jsonl")
        await writeFile(rollout, spawnedAt(Date.now()))
        const file = codexSessionRecordFile(stateDirectory, process.pid)
        const record = await readCodexSessionRecord(file)
        if (record === undefined) throw new Error("the session record was not written")
        await writeCodexSessionRecord(file, { ...record, transcript_path: rollout })
      },
      releases,
    })
    const { broker } = run
    const control = agentStreamControlSubject(SESSION)
    await waitFor(
      async () => broker.subscribed.includes(control),
      "the live view's control subject",
      run.state,
    )
    broker.deliver(control, JSON.stringify(watchRequest))
    let subagents: readonly AgentStreamSubagent[] | undefined
    await waitFor(
      async () => {
        subagents = lastSubagents(broker.published)
        return subagents !== undefined && subagents.length > 0
      },
      "the subagents frame",
      run.state,
    )
    expect(subagents?.map(({ id, state }) => ({ id, state }))).toEqual([
      { id: CHILD, state: "pending" },
    ])
  },
  ROW_TIMEOUT_MS,
)
