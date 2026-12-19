// The live view of a whole Codex plugin server, started with `--host codex` as Codex starts it,
// beneath this test's process, which stands in for the `codex` process the session record names
// (`./reopen-server`). The rollout's records written before that process started are an earlier
// process's, whose work ended with it; a record written since, even before this server started,
// is the running process's.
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

/** A Codex thread id, in the shape Codex gives one. */
const SESSION = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5c"
const FRAMES = agentStreamFramesSubject(SESSION)

/** The recorded Codex 0.171.0 session whose `spawn_agent` starts one subagent with multi-agent V2
 *  (`CHILD`), and the thread it records it under. */
const V2_SESSION = readFileSync(
  join(import.meta.dir, "fixtures", "codex", "rollout-0.171.0-v2.jsonl"),
  "utf8",
)
  .trimEnd()
  .split("\n")
const RECORDED_THREAD = "01a28bb0-bd94-7041-b301-c072ae853d31"
const CHILD = "01a28bb0-c55a-7052-ba14-ee169ee51f1f"

/** The recorded session's start, its turn's start, its `spawn_agent` call and the activity that
 *  started `CHILD`, as `SESSION`'s rollout, each written at `at`. */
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

/** The subagents the newest `subagents` frame the server published lists. */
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
        // This test's process, the session's `codex`, started before this line was written, and
        // the server starts after it.
        await writeFile(rollout, spawnedAt(Date.now()))
        const file = codexSessionRecordFile(stateDirectory, process.pid)
        const record = await readCodexSessionRecord(file)
        if (record === undefined) throw new Error("the session record was not written")
        await writeCodexSessionRecord(file, { ...record, transcript_path: rollout })
      },
    })
    const { broker } = run
    try {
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
    } finally {
      await run.stop()
    }
  },
  ROW_TIMEOUT_MS,
)
