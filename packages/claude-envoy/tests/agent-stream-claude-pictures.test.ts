import { expect, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { appendFile, mkdir, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamImage,
  PICTURE_SHOWN_MAX_BYTES,
  readAgentStreamImagePiece,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import {
  historyRequest,
  type Running,
  replayRequest,
  running,
  SESSION,
  watchRequest,
} from "./agent-stream-harness"

const temp = temporaryDirectories("claude-pictures-")

const AT = Date.parse("2026-12-31T09:15:00.000Z")
const SCREEN = "QUJD".repeat(160_000)
const ICON = "iVBORw0KGgo="
const PERSON = { kind: "human" } as const
const AGENT = "a4c2f0e7d9b1836e5"

type Row = Record<string, unknown>

function picture(data: string): ModContentBlock {
  return { source: { data, media_type: "image/png", type: "base64" }, type: "image" }
}

function line(uuid: string, parentUuid: string | null, ms: number, row: Row): string {
  return `${JSON.stringify({
    isSidechain: false,
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(AT + ms).toISOString(),
    uuid,
    ...row,
  })}\n`
}

function contextLine(uuid: string, parentUuid: string | null, ms: number): string {
  return line(uuid, parentUuid, ms, {
    attachment: { type: "date" },
    rendered: [{ content: `The date context of ${uuid}.` }],
    renderedRole: "system",
    type: "attachment",
  })
}

function promptLine(uuid: string, parentUuid: string | null, ms: number, content: unknown) {
  return line(uuid, parentUuid, ms, {
    message: { content, role: "user" },
    origin: PERSON,
    promptSource: "typed",
    type: "user",
  })
}

const PROMPT: readonly ModContentBlock[] = [{ text: "Look at this", type: "text" }, picture(SCREEN)]
const CALL = { id: "toolu_read", input: { file_path: "shot.png" }, name: "Read", type: "tool_use" }
const RESULT: readonly ModContentBlock[] = [
  { content: [picture(ICON)], tool_use_id: CALL.id, type: "tool_result" },
]

function callLine(uuid: string, parentUuid: string, ms: number, row: Row = {}): string {
  return line(uuid, parentUuid, ms, {
    message: { content: [CALL], id: `msg_${uuid}`, model: "claude-sonnet-5", role: "assistant" },
    type: "assistant",
    ...row,
  })
}

function resultLine(uuid: string, parentUuid: string, ms: number, row: Row = {}): string {
  return line(uuid, parentUuid, ms, {
    message: { content: RESULT, role: "user" },
    sourceToolAssistantUUID: parentUuid,
    toolUseResult: { file: { base64: ICON, originalSize: 8, type: "image/png" }, type: "image" },
    type: "user",
    ...row,
  })
}

function pictureLines(parent: string | null, ms: number): string {
  return (
    promptLine("picture", parent, ms, PROMPT) +
    callLine("read-call", "picture", ms + 1) +
    resultLine("read-result", "read-call", ms + 2)
  )
}

async function transcriptFile(text: string): Promise<{ configDir: string; path: string }> {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  await mkdir(project, { recursive: true })
  const path = join(project, `${SESSION}.jsonl`)
  await writeFile(path, text)
  return { configDir, path }
}

function start(configDir: string): Running {
  return running(undefined, SESSION, {
    now: () => AT + 60_000,
    transcript: { configDir, sessionId: SESSION },
  })
}

function stop(live: Running): void {
  live.runner.stop()
  live.mod.close()
}

let replies = 0

function nextReply(): string {
  replies += 1
  return `_INBOX.${replies}`
}

async function answerOf(live: Running, before: string, reply = nextReply()) {
  await live.control(SESSION, historyRequest(before), reply)
  return await until(`the answer on ${reply}`, () => live.answered(reply))
}

async function replayOf(live: Running) {
  const reply = nextReply()
  await live.control(SESSION, replayRequest, reply)
  return await until(`the replay on ${reply}`, () => live.answered(reply))
}

async function bytesOf(live: Running, image: AgentStreamImage | undefined): Promise<string> {
  let next: string | undefined = image?.cursor
  let data = ""
  while (next !== undefined) {
    const piece = readAgentStreamImagePiece(await answerOf(live, next), SESSION)
    if (piece === undefined) throw new Error("Expected a piece of the picture")
    data += piece.image.data
    next = piece.image.next
  }
  return data
}

function messageImages(frames: readonly AgentStreamFrame[], id: string) {
  const frame = frames.findLast((each) => each.kind === "message" && each.message.id === id)
  return frame?.kind === "message" ? frame.message.images : undefined
}

function resultImages(frames: readonly AgentStreamFrame[], toolCallId = CALL.id) {
  const frame = frames.findLast(
    (each) => each.kind === "tool-result" && each.result.toolCallId === toolCallId,
  )
  return frame?.kind === "tool-result" ? frame.result.images : undefined
}

const listed = (bytes: number) => [{ bytes, cursor: expect.any(String), mimeType: "image/png" }]
const SCREEN_LISTED = listed(480_000)
const ICON_LISTED = listed(8)

async function expectPictures(live: Running, frames: readonly AgentStreamFrame[]) {
  expect(messageImages(frames, "u:picture")).toEqual(SCREEN_LISTED)
  expect(resultImages(frames)).toEqual(ICON_LISTED)
  expect(await bytesOf(live, messageImages(frames, "u:picture")?.[0])).toBe(SCREEN)
  expect(await bytesOf(live, resultImages(frames)?.[0])).toBe(ICON)
}

function promptEvent(uuid: string, content: readonly ModContentBlock[], ms: number): ModEvent {
  return {
    at: AT + ms,
    door: "prompt",
    kind: "append",
    message: { content, role: "user", type: "user" },
    origin: PERSON,
    uuid,
  }
}

const liveEvents: readonly ModEvent[] = [
  promptEvent("picture", PROMPT, 10),
  {
    at: AT + 11,
    done: true,
    index: 0,
    kind: "step",
    model: "claude-sonnet-5",
    parts: [{ args: JSON.stringify(CALL.input), id: CALL.id, name: CALL.name, type: "tool-call" }],
    turnId: "turn-1",
  },
  {
    at: AT + 12,
    door: "tool-result",
    kind: "append",
    message: { content: RESULT, role: "user", type: "user" },
    origin: { kind: "tool", tool: "Read" },
    uuid: "read-result",
  },
]

async function watchedFirstRow(live: Running, path: string): Promise<void> {
  await live.control(SESSION, watchRequest)
  await replayOf(live)
  await appendFile(path, contextLine("ready", null, 0))
  await until("the first row", () =>
    live
      .frames(SESSION)
      .some((frame) => frame.kind === "message" && frame.message.id === "e:ready"),
  )
}

test("a picture in a person's prompt and in a tool result goes out as its type, size and cursor, live, after a reload and after a restart", async () => {
  const { configDir, path } = await transcriptFile("")
  const live = start(configDir)
  try {
    await watchedFirstRow(live, path)
    live.mod.push(...liveEvents)
    await appendFile(path, pictureLines("ready", 10))
    await until("the live result", () =>
      live.frames(SESSION).some((frame) => frame.kind === "tool-result"),
    )
    await expectPictures(live, live.frames(SESSION))
    await expectPictures(live, (await replayOf(live)).frames)
  } finally {
    stop(live)
  }

  const restarted = start(configDir)
  try {
    await restarted.control(SESSION, watchRequest)
    await expectPictures(restarted, (await replayOf(restarted)).frames)
  } finally {
    stop(restarted)
  }
})

function changed(cursor: string, from: RegExp, to: (found: string) => string): string {
  const next = cursor.replace(from, to)
  if (next === cursor) throw new Error(`Expected ${from} in the cursor ${cursor}`)
  return next
}

const otherCharacter = (found: string): string => (found === "A" ? "B" : "A")

function bytesReadFrom(path: string): {
  readonly count: () => number
  readonly restore: () => void
} {
  let read = 0
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const file = await realOpen(...args)
    if (args[0] !== path) return file
    const readBytes = file.read.bind(file) as (
      ...input: unknown[]
    ) => Promise<{ bytesRead: number }>
    file.read = (async (...input: unknown[]) => {
      const done = await readBytes(...input)
      read += done.bytesRead
      return done
    }) as typeof file.read
    return file
  })
  return { count: () => read, restore: () => opens.mockRestore() }
}

test("a picture of an earlier page answers from its own row of the record, and a changed cursor gets no answer", async () => {
  let text = ""
  let parent: string | null = null
  for (const index of [0, 1, 2, 3]) {
    text += promptLine(`long-${index}`, parent, index, "words ".repeat(200_000))
    parent = `long-${index}`
  }
  text += pictureLines(parent, 10)
  parent = "read-result"
  for (let index = 0; index < AGENT_STREAM_LIMITS.historyMessages; index += 1) {
    text += contextLine(`later-${index}`, parent, 100 + index)
    parent = `later-${index}`
  }
  const { configDir, path } = await transcriptFile(text)
  const before = start(configDir)
  let foreign: string | undefined
  try {
    await before.control(SESSION, watchRequest)
    const earlier = (await replayOf(before)).earlier
    if (typeof earlier !== "string") throw new Error("Expected an earlier page")
    foreign = messageImages((await answerOf(before, earlier)).frames, "u:picture")?.[0]?.cursor
  } finally {
    stop(before)
  }

  const live = start(configDir)
  try {
    await live.control(SESSION, watchRequest)
    const tail = await replayOf(live)
    expect(messageImages(tail.frames, "u:picture")).toBeUndefined()
    if (typeof tail.earlier !== "string") throw new Error("Expected an earlier page")
    const page = (await answerOf(live, tail.earlier)).frames
    const cursor = messageImages(page, "u:picture")?.[0]?.cursor ?? ""

    const reads = bytesReadFrom(path)
    try {
      await expectPictures(live, page)
    } finally {
      reads.restore()
    }
    const pictureRow = Buffer.byteLength(promptLine("picture", "long-3", 10, PROMPT))
    const iconRow = Buffer.byteLength(resultLine("read-result", "read-call", 12))
    expect((await stat(path)).size).toBeGreaterThan(4 * pictureRow)
    expect(reads.count()).toBeLessThan(2 * pictureRow + iconRow + 64 * 1024)

    const refused = [
      changed(cursor, /,1,/u, () => ",0,"),
      changed(cursor, /(?<=\[")[A-Za-z0-9_-]/u, otherCharacter),
      changed(cursor, /^~0:\["[^"]+"/u, () => `~0:["${path}"`),
      changed(cursor, /^~0:/u, () => "~4:"),
      foreign ?? "",
    ]
    const asked = refused.map((before) => {
      const reply = nextReply()
      void live.control(SESSION, historyRequest(before), reply)
      return reply
    })
    expect(await bytesOf(live, { bytes: 480_000, cursor, mimeType: "image/png" })).toBe(SCREEN)
    expect(asked.map((reply) => live.answered(reply))).toEqual(asked.map(() => undefined))
  } finally {
    stop(live)
  }
})

const OVER = "QUJD".repeat(1_250_001)

test("a picture over the shown size goes out as its type and size", async () => {
  expect(3_750_003).toBeGreaterThan(PICTURE_SHOWN_MAX_BYTES)
  const { configDir } = await transcriptFile(
    promptLine("over", null, 10, [{ text: "Too big", type: "text" }, picture(OVER)]),
  )
  const live = start(configDir)
  try {
    await live.control(SESSION, watchRequest)
    expect(messageImages((await replayOf(live)).frames, "u:over")).toEqual(listed(3_750_003))
  } finally {
    stop(live)
  }
})

const NEAR = "QUJD".repeat(1_100_000)

function posted(text: string, bytes: number): ModContentBlock[] {
  return [
    { text, type: "text" },
    { source: { bytes, media_type: "image/png", type: "base64" }, type: "image" },
  ]
}

test("a picture that the mod posted without its bytes goes out as its type and size, and its bytes come from the same picture in the record", async () => {
  const { configDir, path } = await transcriptFile("")
  const over = [{ text: "Too big", type: "text" }, picture(OVER)]
  const near = [{ text: "Nearly too big", type: "text" }, picture(NEAR)]
  const other = [{ text: "Another", type: "text" }, picture(SCREEN)]
  const live = start(configDir)
  try {
    await watchedFirstRow(live, path)
    live.mod.push(
      promptEvent("over", posted("Too big", 3_750_003), 10),
      promptEvent("near", posted("Nearly too big", 3_300_000), 20),
      promptEvent("other", posted("Another", 3_300_000), 30),
    )
    await appendFile(
      path,
      promptLine("over", "ready", 10, over) +
        promptLine("near", "over", 20, near) +
        promptLine("other", "near", 30, other),
    )
    await until("the live rows", () =>
      live
        .frames(SESSION)
        .some((frame) => frame.kind === "message" && frame.message.id === "u:other"),
    )

    expect(messageImages(live.frames(SESSION), "u:over")).toEqual(listed(3_750_003))
    expect(messageImages(live.frames(SESSION), "u:near")).toEqual(listed(3_300_000))
    expect(messageImages(live.frames(SESSION), "u:other")).toEqual(listed(3_300_000))
    const mismatched = nextReply()
    await live.control(
      SESSION,
      historyRequest(messageImages(live.frames(SESSION), "u:other")?.[0]?.cursor ?? ""),
      mismatched,
    )
    expect(await bytesOf(live, messageImages(live.frames(SESSION), "u:near")?.[0])).toBe(NEAR)
    expect(live.answered(mismatched)).toBeUndefined()
  } finally {
    stop(live)
  }
})

const ENVOY_CARD =
  "The claude-envoy plugin sent a message:\nenvoy:\n  from: Alice\n  message: Look at the screen."

test.each(["a prompt", "a tool result"])(
  "a picture that the record of %s keeps only as a file gets no answer, and never the bytes of the picture beside it",
  async (row) => {
    const { configDir, path } = await transcriptFile("")
    const size = {
      source: { bytes: 3_300_000, media_type: "image/png", type: "base64" },
      type: "image",
    }
    const file = { source: { file_id: "file_1", type: "file" }, type: "image" }
    const live = start(configDir)
    const shown = () =>
      row === "a prompt"
        ? messageImages(live.frames(SESSION), "u:two")
        : resultImages(live.frames(SESSION))
    try {
      await watchedFirstRow(live, path)
      if (row === "a prompt") {
        live.mod.push(promptEvent("two", [size, size], 10))
        await appendFile(path, promptLine("two", "ready", 10, [file, picture(NEAR)]))
      } else {
        const result = (content: readonly unknown[]) => [
          { content, tool_use_id: CALL.id, type: "tool_result" },
        ]
        const [prompt, step, ended] = liveEvents
        if (prompt === undefined || step === undefined || ended?.kind !== "append") {
          throw new Error("the live events changed")
        }
        live.mod.push(prompt, step, {
          ...ended,
          message: { ...ended.message, content: result([size, size]) },
        })
        await appendFile(
          path,
          promptLine("picture", "ready", 10, PROMPT) +
            callLine("read-call", "picture", 11) +
            resultLine("read-result", "read-call", 12, {
              message: { content: result([file, picture(NEAR)]), role: "user" },
            }),
        )
      }
      const [missing, beside] = await until("the two pictures", () => {
        const images = shown()
        return images?.length === 2 ? images : undefined
      })
      const reply = nextReply()
      await live.control(SESSION, historyRequest(missing?.cursor ?? ""), reply)
      expect(await bytesOf(live, beside)).toBe(NEAR)
      expect(live.answered(reply)).toBeUndefined()
    } finally {
      stop(live)
    }
  },
)

test("a picture in an Envoy card's prompt shows with the card, live and from the record", async () => {
  const { configDir, path } = await transcriptFile("")
  const content = [{ text: ENVOY_CARD, type: "text" }, picture(ICON)]
  const origin = { kind: "plugin", name: "claude-envoy" }
  const live = start(configDir)
  try {
    await watchedFirstRow(live, path)
    live.mod.push({
      at: AT + 10,
      door: "prompt",
      kind: "append",
      message: { content, role: "user", type: "user" },
      origin,
      uuid: "card",
    })
    await appendFile(
      path,
      line("card", "ready", 10, { message: { content, role: "user" }, origin, type: "user" }),
    )
    const card = await until("the card's row", () =>
      live
        .frames(SESSION)
        .find((frame) => frame.kind === "message" && frame.message.id === "e:card"),
    )
    expect(messageImages([card], "e:card")).toEqual(ICON_LISTED)
    expect(await bytesOf(live, messageImages([card], "e:card")?.[0])).toBe(ICON)
    expect(
      card.kind === "message" &&
        card.message.parts.map((part) => part.type === "text" && part.text),
    ).toEqual(["Envoy message from Alice:", "Look at the screen.", "[image]"])
  } finally {
    stop(live)
  }
})

async function subagentRecord(): Promise<string> {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  await mkdir(join(project, SESSION, "subagents"), { recursive: true })
  const agentCall = {
    id: "toolu_agent",
    input: { description: "Look", prompt: "look", run_in_background: true },
    name: "Agent",
    type: "tool_use",
  }
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    promptLine("go", null, 0, "go") +
      line("agent-call", "go", 1, {
        message: {
          content: [agentCall],
          id: "msg_agent",
          model: "claude-sonnet-5",
          role: "assistant",
        },
        type: "assistant",
      }) +
      line("launched", "agent-call", 2, {
        message: {
          content: [{ content: "launched", tool_use_id: agentCall.id, type: "tool_result" }],
          role: "user",
        },
        toolUseResult: { agentId: AGENT, isAsync: true, status: "async_launched" },
        type: "user",
      }),
  )
  const child = { agentId: AGENT, isSidechain: true }
  await writeFile(
    join(project, SESSION, "subagents", `agent-${AGENT}.jsonl`),
    line("child-picture", null, 10, {
      ...child,
      message: { content: PROMPT, role: "user" },
      type: "user",
    }) +
      callLine("child-call", "child-picture", 11, child) +
      resultLine("child-result", "child-call", 12, child),
  )
  return configDir
}

test("a picture in a subagent's rows shows on its page, and a changed cursor of that page gets no answer", async () => {
  const live = start(await subagentRecord())
  try {
    await live.control(SESSION, watchRequest)
    const transcript = await until("the subagent's cursor", () => {
      const rows = live.frames(SESSION).findLast((frame) => frame.kind === "subagents")
      return rows?.kind === "subagents" ? rows.subagents[0]?.transcriptCursor : undefined
    })
    const page = (await answerOf(live, transcript)).frames
    expect(messageImages(page, "e:child-picture")).toEqual(SCREEN_LISTED)
    expect(resultImages(page)).toEqual(ICON_LISTED)
    const cursor = messageImages(page, "e:child-picture")?.[0]?.cursor ?? ""
    expect(cursor.startsWith(`${transcript}.~`)).toBe(true)
    expect(await bytesOf(live, messageImages(page, "e:child-picture")?.[0])).toBe(SCREEN)
    expect(await bytesOf(live, resultImages(page)?.[0])).toBe(ICON)

    const refused = [
      changed(cursor, /,1,/u, () => ",0,"),
      changed(cursor, /(?<=^child\.)[A-Za-z0-9_-]/u, otherCharacter),
      cursor.slice(transcript.length + 1),
    ]
    const asked = refused.map((before) => {
      const reply = nextReply()
      void live.control(SESSION, historyRequest(before), reply)
      return reply
    })
    expect(await bytesOf(live, { bytes: 480_000, cursor, mimeType: "image/png" })).toBe(SCREEN)
    expect(asked.map((reply) => live.answered(reply))).toEqual(asked.map(() => undefined))
  } finally {
    stop(live)
  }
})
