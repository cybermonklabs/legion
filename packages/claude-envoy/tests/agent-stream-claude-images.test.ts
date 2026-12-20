/**
 * The images a Claude Code session's rows hold, in a prompt and in a tool result, and those of a
 * subagent's own rows: each goes out as its type, its size and a cursor, which the session's
 * records answer with its bytes, read from the row that holds it, the transcript's or the
 * subagent's file's, one piece at a time. Driven through the stream's runner over constructed
 * sessions.
 */
import { expect, spyOn, test } from "bun:test"
import { mkdir, open, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamReplay,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import * as fileLines from "../src/file-lines"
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

/** A subagent's prompt picture: two pieces' worth of base64. */
const CHILD_PROMPT_PICTURE = "QUJD".repeat(160_000)

/** The rows of the subagent's file: its prompt, which holds `CHILD_PROMPT_PICTURE`, and a `Read`
 *  call and its result, which holds `small`. */
function childRows(small: string): Record<string, unknown>[] {
  return [
    backgroundChildRow(20, "child-picture", {
      message: {
        content: [{ text: "look at this", type: "text" }, image(CHILD_PROMPT_PICTURE)],
        role: "user",
      },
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
        content: [{ content: [image(small)], tool_use_id: "toolu_child_png", type: "tool_result" }],
        role: "user",
      },
      type: "user",
    }),
  ]
}

/**
 * A watched session whose background `Agent` call started a subagent whose file holds `rows`,
 * `toolCount` calls of its own among them: that file, the cursor of the subagent's rows, its
 * page, and `answer`, which asks a history request and waits for its answer.
 */
async function childPictures(rows: Record<string, unknown>[], toolCount = 1) {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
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
  const file = join(project, SESSION, "subagents", `agent-${BACKGROUND_AGENT}.jsonl`)
  await writeFile(file, jsonl(rows))
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  let replies = 0
  const answer = async <T>(cursor: string | undefined): Promise<T> => {
    const reply = `_INBOX.child-${replies++}`
    await live.control(SESSION, historyRequest(cursor ?? ""), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the answer on ${reply}`)
    return live.answered(reply) as unknown as T
  }
  await live.control(SESSION, watchRequest)
  let cursor: string | undefined
  await waitFor(async () => {
    const { frames } = await replayNaming(live, `_INBOX.replay-${replies++}`, SESSION)
    const listed = frames.flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []))
    cursor = listed.find(
      (child) => child.id === BACKGROUND_AGENT && child.toolCount === toolCount,
    )?.transcript
    return cursor !== undefined
  }, "the subagent's rows")
  const page = await answer<AgentStreamHistoryPage>(cursor)
  return { answer, cursor, file, live, page }
}

// A subagent's page lists the images of its own rows as the session's rows list theirs, each by
// the subagent's file and its row, so its bytes are read from that row of that file.
test("an image of a subagent's own prompt and tool result goes out on its page as its type, size and a cursor of its bytes", async () => {
  const small = "iVBORw0KGgo="
  const { answer, live, page } = await childPictures(childRows(small))
  try {
    const prompt = page.frames.find(
      (frame) => frame.kind === "message" && frame.message.role === "user",
    )
    if (prompt?.kind !== "message") throw new Error("Expected the subagent's prompt")
    expect(prompt.message.images).toEqual([
      {
        bytes: (CHILD_PROMPT_PICTURE.length * 3) / 4,
        cursor: expect.any(String),
        mimeType: "image/png",
      },
    ])
    const result = toolResults(page.frames).get("toolu_child_png")
    expect(result?.images).toEqual([
      { bytes: 8, cursor: expect.any(String), mimeType: "image/png" },
    ])

    const first = await answer<AgentStreamImagePiece>(prompt.message.images?.[0]?.cursor)
    const second = await answer<AgentStreamImagePiece>(first.image.next)
    expect(first.image.data + second.image.data).toBe(CHILD_PROMPT_PICTURE)
    const resultPiece = await answer<AgentStreamImagePiece>(result?.images?.[0]?.cursor)
    expect(resultPiece.image).toEqual({ data: small })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A subagent's picture is read again from its row only while the subagent's file still holds the
// bytes its page read there: a row written over since, in the same bytes' room, answers nothing.
test("a subagent's picture whose row was written over since its page read it answers nothing", async () => {
  const { answer, cursor, file, live, page } = await childPictures(childRows("iVBORw0KGgo="))
  try {
    const picture = toolResults(page.frames).get("toolu_child_png")?.images?.[0]
    expect(picture).toMatchObject({ bytes: 8 })
    await writeFile(file, jsonl(childRows("AAAAAAAAAAA=")))
    await live.control(SESSION, historyRequest(picture?.cursor ?? ""), "_INBOX.written-over")
    // The picture's read takes one line of the file, and the page asked after it the whole file.
    await answer<AgentStreamHistoryPage>(cursor)
    expect(live.answered("_INBOX.written-over")).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** The picture of the `index`th `Read` call of `manyPictureRows`. */
const pictureOf = (index: number): string => Buffer.from(`picture ${index}`).toString("base64")

/** A subagent's `count` `Read` calls, each answered with a picture of its own (`pictureOf`) and
 *  `text`, where given. The default has more pictures than the session keeps the place of. */
function manyPictureRows(count = 600, text?: string): Record<string, unknown>[] {
  return Array.from({ length: count }, (_, index) => [
    backgroundChildRow(20 + 2 * index, `child-read-call-${index}`, {
      message: {
        content: [
          {
            id: `toolu_png_${index}`,
            input: { file_path: `/work/${index}.png` },
            name: "Read",
            type: "tool_use",
          },
        ],
        id: `msg_png_${index}`,
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    }),
    backgroundChildRow(21 + 2 * index, `child-read-result-${index}`, {
      message: {
        content: [
          {
            content: [
              ...(text === undefined ? [] : [{ text, type: "text" }]),
              image(pictureOf(index)),
            ],
            tool_use_id: `toolu_png_${index}`,
            type: "tool_result",
          },
        ],
        role: "user",
      },
      type: "user",
    }),
  ]).flat()
}

// A subagent's page keeps the place of the pictures of the rows it returns alone, and a picture
// whose place is no longer kept is found again in the subagent's file, so reading the subagent's
// newer pages, which hold more pictures than the session keeps the place of, loses no picture of
// an earlier one.
test("a picture on the first page of a subagent with 600 picture rows loads, also once every newer page is read again", async () => {
  const { answer, cursor, live, page: newest } = await childPictures(manyPictureRows(), 600)
  let replies = 0
  const loaded = async (picture: string | undefined) => {
    const reply = `_INBOX.first-picture-${replies++}`
    await live.control(SESSION, historyRequest(picture ?? ""), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the picture on ${reply}`)
    return (live.answered(reply) as AgentStreamImagePiece).image
  }
  try {
    const newer: (string | undefined)[] = [cursor]
    let page = newest
    while (page.earlier !== undefined) {
      newer.push(page.earlier)
      page = await answer<AgentStreamHistoryPage>(page.earlier)
    }
    const first = toolResults(page.frames).get("toolu_png_0")?.images?.[0]?.cursor
    expect(await loaded(first)).toEqual({ data: pictureOf(0) })
    for (const later of newer.slice(0, -1)) await answer<AgentStreamHistoryPage>(later)
    expect(await loaded(first)).toEqual({ data: pictureOf(0) })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A page hashes the line of each picture it returns, to keep its place, and no other picture row
// of the subagent's file: the newest 200 messages of 600 calls and their results hold 100 of them.
test("the newest page of a subagent with 600 picture rows keeps the place of its own pictures alone", async () => {
  const { answer, cursor, live } = await childPictures(manyPictureRows(), 600)
  const hashed = spyOn(fileLines, "lineDigest")
  try {
    const page = await answer<AgentStreamHistoryPage>(cursor)
    const pictures = [...toolResults(page.frames).values()].filter(
      (result) => result.images !== undefined,
    )
    expect(pictures.length).toBe(100)
    expect(hashed).toHaveBeenCalledTimes(100)
  } finally {
    hashed.mockRestore()
    live.runner.stop()
    live.mod.close()
  }
})

test("a byte-limited subagent page hashes only the picture lines of the rows it returns", async () => {
  const { answer, cursor, live } = await childPictures(manyPictureRows(70, "x".repeat(8_000)), 70)
  const hashed = spyOn(fileLines, "lineDigest")
  try {
    const page = await answer<AgentStreamHistoryPage>(cursor)
    const pictures = [...toolResults(page.frames).values()].filter(
      (result) => result.images !== undefined,
    )
    expect(pictures.length).toBeGreaterThan(0)
    expect(pictures.length).toBeLessThan(70)
    expect(page.frames.length).toBeLessThan(140)
    expect(hashed).toHaveBeenCalledTimes(pictures.length)
  } finally {
    hashed.mockRestore()
    live.runner.stop()
    live.mod.close()
  }
})

// A session's picture is read again from its row only while the transcript still holds the bytes
// the records read there: a row written over since, in the same bytes' room, answers nothing.
test("a session's picture whose row was written over since the records read it answers nothing", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const transcript = join(project, `${SESSION}.jsonl`)
  const rows = (first: string) => [
    chainRow("first-picture", null, 0, {
      message: { content: [{ text: "look at this", type: "text" }, image(first)], role: "user" },
      type: "user",
    }),
    chainRow("second-picture", "first-picture", 10, {
      message: {
        content: [{ text: "and this", type: "text" }, image("iVBORw0KGgo=")],
        role: "user",
      },
      type: "user",
    }),
  ]
  await mkdir(project, { recursive: true })
  await writeFile(transcript, jsonl(rows("iVBORw0KGgo=")))
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  try {
    await live.control(SESSION, watchRequest)
    const cursors = new Map<string, string | undefined>()
    let attempt = 0
    await waitFor(async () => {
      const { frames } = await replayNaming(live, `_INBOX.replay-${attempt++}`, SESSION)
      for (const frame of frames) {
        if (frame.kind === "message")
          cursors.set(frame.message.id, frame.message.images?.[0]?.cursor)
      }
      return (
        cursors.get("u:first-picture") !== undefined &&
        cursors.get("u:second-picture") !== undefined
      )
    }, "the two pictures")
    const changed = new TextEncoder().encode(`${JSON.stringify(rows("AAAAAAAAAAA=")[0])}\n`)
    const file = await open(transcript, "r+")
    try {
      await file.write(changed, 0, changed.length, 0)
    } finally {
      await file.close()
    }
    await live.control(SESSION, historyRequest(cursors.get("u:first-picture") ?? ""), "_INBOX.over")
    const intact = "_INBOX.intact"
    await live.control(SESSION, historyRequest(cursors.get("u:second-picture") ?? ""), intact)
    await waitFor(async () => live.answered(intact) !== undefined, "the intact picture")
    expect((live.answered(intact) as AgentStreamImagePiece).image).toEqual({ data: "iVBORw0KGgo=" })
    expect(live.answered("_INBOX.over")).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a picture locator with a wrong prefix, an extra part or an index claudeImages never writes answers nothing", async () => {
  const configDir = temp()
  const transcript = join(configDir, `${SESSION}.jsonl`)
  const row = chainRow("picture", null, 0, {
    message: { content: [image("iVBORw0KGgo=")], role: "user" },
    type: "user",
  })
  const body = new TextEncoder().encode(JSON.stringify(row))
  await writeFile(transcript, body)
  const records = new ClaudeSessionRecords({
    configDir,
    framesSubject: () => "frames",
    publisher: {
      adapterPage: (sessionID, messages) => ({
        page: { frames: [], kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
        start: messages.length,
      }),
      mintCursor: () => undefined,
      redrawCall: () => {},
      redrawResult: () => {},
      setPlan: () => {},
      setSubagents: () => [],
    },
    sessionId: SESSION,
    warn: () => {},
  })
  try {
    records.transcript(transcript)
    records.row(row, { body, start: 0 })
    expect(await records.imageData("picture::0")).toBe("iVBORw0KGgo=")
    for (const locator of [
      `x:${BACKGROUND_AGENT}:picture::0`,
      "picture::0:extra",
      "picture::",
      "picture::-0",
      "picture::0e0",
      "s::picture::0",
    ]) {
      expect(await records.imageData(locator)).toBeUndefined()
    }
  } finally {
    records.stop()
  }
})
