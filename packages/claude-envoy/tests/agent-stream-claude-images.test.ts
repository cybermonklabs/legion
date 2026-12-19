/**
 * The images a Claude Code session's rows hold, in a prompt and in a tool result, and those of a
 * subagent's own rows: each goes out as its type, its size and a cursor, which the session's
 * records answer with its bytes, read from the row that holds it, the transcript's or the
 * subagent's file's, one piece at a time. Driven through the stream's runner over constructed
 * sessions.
 */
import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamReplay,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  BACKGROUND_AGENT,
  BACKGROUND_CALL,
  backgroundChildRow,
  chainRow,
  jsonl,
  replayNaming,
  toolResults,
} from "./agent-stream-claude-records-harness"
import { historyRequest, running, SESSION, watchRequest } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

const temp = temporaryDirectories("claude-images-")

const image = (data: string) => ({
  source: { data, media_type: "image/png", type: "base64" },
  type: "image",
})

test("an image of a prompt and of a tool result goes out as its type, size and a cursor of its bytes", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  // Two pieces' worth of base64, and a small one.
  const big = "QUJD".repeat(160_000)
  const small = "iVBORw0KGgo="
  const rows = [
    chainRow("picture", null, 0, {
      message: { content: [{ text: "look at this", type: "text" }, image(big)], role: "user" },
      type: "user",
    }),
    chainRow("read-call", "picture", 10, {
      message: {
        content: [
          { id: "toolu_png", input: { file_path: "/work/a.png" }, name: "Read", type: "tool_use" },
        ],
        id: "msg_read",
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    }),
    chainRow("read-result", "read-call", 20, {
      message: {
        content: [{ content: [image(small)], tool_use_id: "toolu_png", type: "tool_result" }],
        role: "user",
      },
      type: "user",
    }),
  ]
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), jsonl(rows))
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  const piece = async (cursor: string, reply: string): Promise<AgentStreamImagePiece> => {
    await live.control(SESSION, historyRequest(cursor), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the piece on ${reply}`)
    return live.answered(reply) as unknown as AgentStreamImagePiece
  }
  try {
    await live.control(SESSION, watchRequest)
    let replay: AgentStreamReplay | undefined
    let attempt = 0
    await waitFor(async () => {
      const reply = `_INBOX.replay-${attempt++}`
      await live.control(SESSION, { type: "replay", v: AGENT_STREAM_PROTOCOL }, reply)
      await waitFor(async () => live.answered(reply) !== undefined, "a replay")
      replay = live.answered(reply) as AgentStreamReplay
      return replay.frames.some((frame) => frame.kind === "tool-result")
    }, "the restored picture and result")
    const prompt = replay?.frames.find(
      (frame) => frame.kind === "message" && frame.message.id === "u:picture",
    )
    if (prompt?.kind !== "message") throw new Error("Expected the prompt's frame")
    expect(prompt.message.parts).toEqual([
      { text: "look at this", type: "text" },
      { text: "[image]", type: "text" },
    ])
    expect(prompt.message.images).toEqual([
      { bytes: (big.length * 3) / 4, cursor: expect.any(String), mimeType: "image/png" },
    ])
    const result = toolResults(replay?.frames ?? []).get("toolu_png")
    expect(result?.images).toEqual([
      { bytes: 8, cursor: expect.any(String), mimeType: "image/png" },
    ])

    const first = await piece(prompt.message.images?.[0]?.cursor ?? "", "_INBOX.piece-1")
    const { image: firstImage, ...firstPage } = first
    expect(firstPage).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      v: AGENT_STREAM_PROTOCOL,
    })
    expect(typeof firstImage.next).toBe("string")
    const second = await piece(firstImage.next ?? "", "_INBOX.piece-2")
    expect(second.image.next).toBeUndefined()
    expect(firstImage.data + second.image.data).toBe(big)
    expect(new TextEncoder().encode(JSON.stringify(first)).length).toBeLessThanOrEqual(512 * 1024)
    const resultPiece = await piece(result?.images?.[0]?.cursor ?? "", "_INBOX.piece-3")
    expect(resultPiece.image).toEqual({ data: small })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A subagent's page lists the images of its own rows as the session's rows list theirs, each by
// the subagent's file and its row, so its bytes are read from that row of that file.
test("an image of a subagent's own prompt and tool result goes out on its page as its type, size and a cursor of its bytes", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const big = "QUJD".repeat(160_000)
  const small = "iVBORw0KGgo="
  await mkdir(join(project, SESSION, "subagents"), { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    jsonl([
      chainRow("call", null, 0, {
        message: {
          content: [
            {
              id: BACKGROUND_CALL,
              input: {
                description: "Look at the screenshot",
                prompt: "look",
                run_in_background: true,
              },
              name: "Agent",
              type: "tool_use",
            },
          ],
          id: "msg_call",
          model: "claude-haiku-4-5",
          role: "assistant",
        },
        type: "assistant",
      }),
      chainRow("launched", "call", 10, {
        message: {
          content: [{ content: "launched", tool_use_id: BACKGROUND_CALL, type: "tool_result" }],
          role: "user",
        },
        toolUseResult: { agentId: BACKGROUND_AGENT, isAsync: true, status: "async_launched" },
        type: "user",
      }),
    ]),
  )
  await writeFile(
    join(project, SESSION, "subagents", `agent-${BACKGROUND_AGENT}.jsonl`),
    jsonl([
      backgroundChildRow(20, "child-picture", {
        message: { content: [{ text: "look at this", type: "text" }, image(big)], role: "user" },
        type: "user",
      }),
      backgroundChildRow(30, "child-read-call", {
        message: {
          content: [
            {
              id: "toolu_child_png",
              input: { file_path: "/work/b.png" },
              name: "Read",
              type: "tool_use",
            },
          ],
          id: "msg_child_read",
          model: "claude-haiku-4-5",
          role: "assistant",
        },
        type: "assistant",
      }),
      backgroundChildRow(40, "child-read-result", {
        message: {
          content: [
            { content: [image(small)], tool_use_id: "toolu_child_png", type: "tool_result" },
          ],
          role: "user",
        },
        type: "user",
      }),
    ]),
  )
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  let replies = 0
  const answer = async <T>(cursor: string | undefined): Promise<T> => {
    const reply = `_INBOX.child-${replies++}`
    await live.control(SESSION, historyRequest(cursor ?? ""), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the answer on ${reply}`)
    return live.answered(reply) as unknown as T
  }
  try {
    await live.control(SESSION, watchRequest)
    let cursor: string | undefined
    await waitFor(async () => {
      const { frames } = await replayNaming(live, `_INBOX.replay-${replies++}`, SESSION)
      const listed = frames.flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []))
      cursor = listed.find(
        ({ id, toolCount }) => id === BACKGROUND_AGENT && toolCount === 1,
      )?.transcript
      return cursor !== undefined
    }, "the subagent's rows")
    const page = await answer<AgentStreamHistoryPage>(cursor)
    const prompt = page.frames.find(
      (frame) => frame.kind === "message" && frame.message.role === "user",
    )
    if (prompt?.kind !== "message") throw new Error("Expected the subagent's prompt")
    expect(prompt.message.images).toEqual([
      { bytes: (big.length * 3) / 4, cursor: expect.any(String), mimeType: "image/png" },
    ])
    const result = toolResults(page.frames).get("toolu_child_png")
    expect(result?.images).toEqual([
      { bytes: 8, cursor: expect.any(String), mimeType: "image/png" },
    ])

    const first = await answer<AgentStreamImagePiece>(prompt.message.images?.[0]?.cursor)
    const second = await answer<AgentStreamImagePiece>(first.image.next)
    expect(first.image.data + second.image.data).toBe(big)
    const resultPiece = await answer<AgentStreamImagePiece>(result?.images?.[0]?.cursor)
    expect(resultPiece.image).toEqual({ data: small })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})
