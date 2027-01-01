import { expect, spyOn, test } from "bun:test"
import { readFileSync } from "node:fs"
import { appendFile, mkdir, open, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImage,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  PICTURE_SHOWN_MAX_BYTES,
  readAgentStreamImagePiece,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followCodexChild } from "../src/codex/codex-child-rollouts"
import { followRollout } from "../src/codex/codex-history"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { historyRequest, replayRequest, settle, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

const SESSION = "codex-pictures"
const AT = Date.parse("2026-12-31T09:15:00.000Z")
const SCREEN = "QUJD".repeat(160_000)
const ICON = "iVBORw0KGgo="
const OVER = "QUJD".repeat(1_250_001)
const CALL = "call_view_image"
const FIXTURES = join(import.meta.dir, "fixtures", "codex")
const NESTED = "work-0.174.0-nested"
const CHILD = "01a2c361-77c1-7000-8000-000000000008"

const directories = temporaryDirectories("codex-pictures-")

function line(ms: number, type: string, payload: object): string {
  return `${JSON.stringify({ payload, timestamp: new Date(AT + ms).toISOString(), type })}\n`
}

const dataUrl = (data: string): string => `data:image/png;base64,${data}`

const sentParts = (sent: readonly Sent[], type: string) =>
  sent.map(({ data, mimeType = "image/png" }) => ({
    image_url: `data:${mimeType};base64,${data}`,
    type,
  }))

const TURN = line(0, "turn_context", {
  cwd: "/work/proj",
  model: "standin-model",
  turn_id: "turn-1",
})

function promptLines(id: string, ms: number, words: string, sent: readonly Sent[]): string {
  return (
    line(ms, "response_item", {
      content: [{ text: words, type: "input_text" }, ...sentParts(sent, "input_image")],
      id: `${id}-input`,
      internal_chat_message_metadata_passthrough: {
        content_item_kinds: ["user.text", "user.image"],
      },
      role: "user",
      type: "message",
    }) +
    line(ms + 1, "event_msg", {
      item: {
        content: [{ text: words, text_elements: [], type: "text" }, ...sentParts(sent, "image")],
        id,
        type: "UserMessage",
      },
      turn_id: "turn-1",
      type: "item_completed",
    })
  )
}

function callLine(callId: string, ms: number, name = "view_image"): string {
  return line(ms, "response_item", {
    arguments: JSON.stringify({ path: "shot.png" }),
    call_id: callId,
    id: `fc_${callId}`,
    name,
    type: "function_call",
  })
}

function outputLine(callId: string, ms: number, data: string, words?: string): string {
  return line(ms, "response_item", {
    call_id: callId,
    id: `fco_${callId}`,
    output: [
      ...(words === undefined ? [] : [{ text: words, type: "input_text" }]),
      { image_url: dataUrl(data), type: "input_image" },
    ],
    type: "function_call_output",
  })
}

function reply(index: number, words = `Reply ${index}.`): string {
  return line(1_000 + index, "response_item", {
    content: [{ text: words, type: "output_text" }],
    id: `reply-${index}`,
    role: "assistant",
    type: "message",
  })
}

function pictureLines(ms: number): string {
  return (
    promptLines("picture", ms, "Look at this", [{ data: SCREEN }]) +
    callLine(CALL, ms + 2) +
    outputLine(CALL, ms + 3, ICON)
  )
}

type RowFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>

function messageImages(frames: readonly AgentStreamFrame[], id: string) {
  const frame = frames.findLast((each) => each.kind === "message" && each.message.id === id)
  return frame?.kind === "message" ? frame.message.images : undefined
}

function resultOf(frames: readonly AgentStreamFrame[], toolCallId = CALL) {
  const frame = frames.findLast(
    (each): each is Extract<RowFrame, { kind: "tool-result" }> =>
      each.kind === "tool-result" && each.result.toolCallId === toolCallId,
  )
  return frame?.result
}

const listed = (bytes: number) => [{ bytes, cursor: expect.any(String), mimeType: "image/png" }]

let replies = 0

function viewer(path: string, options: { codexHome?: string } = {}) {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => void warnings.push(text)
  const stream = startCodexAgentStream({
    connection: nats,
    followChild: (id, childOptions) => followCodexChild(id, { ...childOptions, pollMs: 20 }),
    now: () => AT + 60_000,
    sessionId: SESSION,
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    warn,
  })
  let follower: TranscriptFollower | undefined
  const frames = (): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(SESSION))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  const send = (body: object): string => {
    replies += 1
    const reply = `_INBOX.${replies}`
    nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(body), reply)
    return reply
  }
  const ask = async <T>(body: object): Promise<T> => {
    const reply = send(body)
    return JSON.parse(await until(`the answer on ${reply}`, () => nats.repliesOn(reply)[0]))
  }
  return {
    frames,
    warnings,
    ask,
    async start(): Promise<void> {
      nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(watchRequest))
      await until("a viewer watches", () => frames().some((frame) => frame.kind === "settings"))
      follower = followRollout({
        inboxDirectory: join(path, "..", "inbox"),
        path,
        pollMs: 20,
        stream,
        warn,
        ...options,
      })
      await follower.read()
    },
    async read(): Promise<void> {
      await follower?.read()
    },
    replay: () => ask<AgentStreamReplay>(replayRequest),
    page: (before: string) => ask<AgentStreamHistoryPage>(historyRequest(before)),
    async bytesOf(image: AgentStreamImage | undefined): Promise<string> {
      let next: string | undefined = image?.cursor
      let data = ""
      while (next !== undefined) {
        const piece = readAgentStreamImagePiece(
          await ask<AgentStreamHistoryPage>(historyRequest(next)),
          SESSION,
        )
        if (piece === undefined) throw new Error("Expected a piece of the picture")
        data += piece.image.data
        next = piece.image.next
      }
      return data
    },
    async silent(before: readonly string[], answered: string): Promise<string[][]> {
      const asked = before.map((cursor) => send(historyRequest(cursor)))
      await ask(historyRequest(answered))
      await settle()
      return asked.map((reply) => nats.repliesOn(reply))
    },
    async stop(): Promise<void> {
      follower?.stop()
      stream.stop()
      await nats.close()
    },
  }
}

async function rolloutFile(text: string): Promise<string> {
  const directory = directories()
  await mkdir(join(directory, "inbox"))
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, text)
  return path
}

type ReadBytes = (image: AgentStreamImage | undefined) => Promise<string>

async function expectPictures(bytesOf: ReadBytes, frames: readonly AgentStreamFrame[]) {
  expect(messageImages(frames, "picture")).toEqual(listed(480_000))
  expect(resultOf(frames)?.images).toEqual(listed(8))
  expect(await bytesOf(messageImages(frames, "picture")?.[0])).toBe(SCREEN)
  expect(await bytesOf(resultOf(frames)?.images?.[0])).toBe(ICON)
}

test("a picture in a person's prompt and in a tool result goes out as its type, size and cursor, live, after a reload and after a restart", async () => {
  const path = await rolloutFile(TURN)
  const live = viewer(path)
  try {
    await live.start()
    await appendFile(path, pictureLines(10))
    await live.read()
    await until("the live result", () => resultOf(live.frames()) !== undefined)
    await expectPictures(live.bytesOf, live.frames())
    const message = live
      .frames()
      .findLast((frame) => frame.kind === "message" && frame.message.id === "picture")
    expect(message?.kind === "message" && message.message.parts).toEqual([
      { text: "Look at this", type: "text" },
      { text: "[image]", type: "text" },
    ])
    await expectPictures(live.bytesOf, (await live.replay()).frames)
    expect(live.warnings).toEqual([])
  } finally {
    await live.stop()
  }

  const restarted = viewer(path)
  try {
    await restarted.start()
    await expectPictures(restarted.bytesOf, (await restarted.replay()).frames)
  } finally {
    await restarted.stop()
  }
})

function changed(cursor: string, from: RegExp, to: (found: string) => string): string {
  const next = cursor.replace(from, to)
  if (next === cursor) throw new Error(`Expected ${from} in the cursor ${cursor}`)
  return next
}

const otherCharacter = (found: string): string => (found === "A" ? "B" : "A")

async function bytesRead(run: () => Promise<void>): Promise<number> {
  const probe = await open(import.meta.path, "r")
  const handles = Object.getPrototypeOf(probe) as { read: (...input: unknown[]) => unknown }
  await probe.close()
  const realRead = handles.read
  let read = 0
  const reads = spyOn(handles, "read").mockImplementation(async function (
    this: unknown,
    ...input: unknown[]
  ) {
    const done = (await realRead.apply(this, input)) as { bytesRead: number }
    read += done.bytesRead
    return done
  })
  try {
    await run()
  } finally {
    reads.mockRestore()
  }
  return read
}

test("a picture of an earlier page answers from its own line of the rollout, and a changed cursor gets no answer", async () => {
  const long = Array.from({ length: 4 }, (_, index) => reply(index, "words ".repeat(200_000)))
  const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
    reply(10 + index),
  )
  const path = await rolloutFile([TURN, ...long, pictureLines(100), ...later].join(""))
  const before = viewer(path)
  let foreign: string | undefined
  try {
    await before.start()
    const earlier = (await before.replay()).earlier
    if (typeof earlier !== "string") throw new Error("Expected an earlier page")
    foreign = messageImages((await before.page(earlier)).frames, "picture")?.[0]?.cursor
  } finally {
    await before.stop()
  }

  const live = viewer(path)
  try {
    await live.start()
    const tail = await live.replay()
    expect(messageImages(tail.frames, "picture")).toBeUndefined()
    if (typeof tail.earlier !== "string") throw new Error("Expected an earlier page")
    const page = (await live.page(tail.earlier)).frames
    const cursor = messageImages(page, "picture")?.[0]?.cursor ?? ""

    const read = await bytesRead(() => expectPictures(live.bytesOf, page))
    const pictureLine = Buffer.byteLength(
      promptLines("picture", 100, "Look at this", [{ data: SCREEN }]),
    )
    expect((await stat(path)).size).toBeGreaterThan(4 * pictureLine)
    expect(read).toBeGreaterThan(SCREEN.length)
    expect(read).toBeLessThan(2 * pictureLine + 64 * 1024)

    const refused = [
      changed(cursor, /,1,/u, () => ",0,"),
      changed(cursor, /(?<=\[")[A-Za-z0-9_-]/u, otherCharacter),
      changed(cursor, /^~0:\["[^"]+"/u, () => `~0:["${path}"`),
      changed(cursor, /^~0:/u, () => "~4:"),
      foreign ?? "",
    ]
    expect(await live.silent(refused, cursor)).toEqual(refused.map(() => []))
    expect(live.warnings).toEqual([])
  } finally {
    await live.stop()
  }
})

test("a picture over the shown size goes out as its type and size", async () => {
  expect(3_750_003).toBeGreaterThan(PICTURE_SHOWN_MAX_BYTES)
  const path = await rolloutFile(TURN + callLine(CALL, 10) + outputLine(CALL, 11, OVER, "Too big"))
  const live = viewer(path)
  try {
    await live.start()
    expect(resultOf((await live.replay()).frames)?.images).toEqual(listed(3_750_003))
  } finally {
    await live.stop()
  }
})

const failedLine = (ms: number): string =>
  line(ms, "event_msg", {
    item: {
      id: CALL,
      server: "browser",
      status: "failed",
      tool: "screenshot",
      type: "McpToolCall",
    },
    turn_id: "turn-1",
    type: "item_completed",
  })

test("a tool result that fails after it was drawn keeps its picture, and its bytes come from the rollout", async () => {
  const failed = failedLine(20)
  const path = await rolloutFile(
    TURN +
      callLine(CALL, 10, "screenshot") +
      outputLine(CALL, 11, SCREEN, "The page did not load."),
  )
  const live = viewer(path)
  try {
    await live.start()
    expect(resultOf(live.frames())?.images).toEqual(listed(480_000))
    await appendFile(path, failed)
    await live.read()
    await until("the failed result", () => resultOf(live.frames())?.isError === true)
    const result = resultOf(live.frames())
    expect(result?.images).toEqual(listed(480_000))
    expect(await live.bytesOf(result?.images?.[0])).toBe(SCREEN)
    expect(resultOf((await live.replay()).frames)?.images).toEqual(listed(480_000))
  } finally {
    await live.stop()
  }
})

test("the live view keeps no picture bytes: a recent row's pictures come from its rollout line", async () => {
  const path = await rolloutFile(TURN + pictureLines(10))
  const live = viewer(path)
  try {
    await live.start()
    const frames = (await live.replay()).frames
    const read = await bytesRead(() => expectPictures(live.bytesOf, frames))
    expect(read).toBeGreaterThan(SCREEN.length + ICON.length)
  } finally {
    await live.stop()
  }
})

interface Sent {
  readonly data: string
  readonly mimeType?: string
}

interface Form {
  readonly sent: readonly Sent[]
  readonly shown: readonly Buffer[]
  readonly omitted: number
}

const picture = (seed: number): Buffer =>
  Buffer.from(Array.from({ length: 68 }, (_, index) => (seed * 31 + index) % 256))
const CANONICAL = picture(1).toString("base64")
const MALFORMED = "not base64!"
const many = Array.from({ length: AGENT_STREAM_LIMITS.images + 1 }, (_, index) => picture(index))

const FORMS: Readonly<Record<string, Form>> = {
  "canonical base64": { omitted: 0, sent: [{ data: CANONICAL }], shown: [picture(1)] },
  "base64 wrapped with line breaks": {
    omitted: 0,
    sent: [{ data: CANONICAL.replace(/.{16}/gu, "$&\n") }],
    shown: [picture(1)],
  },
  "base64 without padding": {
    omitted: 0,
    sent: [{ data: CANONICAL.replace(/=+$/u, "") }],
    shown: [picture(1)],
  },
  "malformed data": { omitted: 1, sent: [{ data: MALFORMED }], shown: [] },
  "empty data": { omitted: 0, sent: [{ data: "" }], shown: [] },
  "a type that is too long": {
    omitted: 1,
    sent: [
      { data: CANONICAL, mimeType: `image/${"x".repeat(AGENT_STREAM_LIMITS.imageTypeChars)}` },
    ],
    shown: [],
  },
  "two pictures of which one is malformed": {
    omitted: 1,
    sent: [{ data: CANONICAL }, { data: MALFORMED }],
    shown: [picture(1)],
  },
  "more pictures than a row lists": {
    omitted: 1,
    sent: many.map((bytes) => ({ data: bytes.toString("base64") })),
    shown: many.slice(0, AGENT_STREAM_LIMITS.images),
  },
  "two pictures of the same byte count": {
    omitted: 0,
    sent: [{ data: CANONICAL }, { data: picture(2).toString("base64") }],
    shown: [picture(1), picture(2)],
  },
}

function sentLine(ms: number, sent: readonly Sent[]): string {
  return line(ms, "response_item", {
    call_id: CALL,
    id: `fco_${CALL}`,
    output: [{ text: "Shots.", type: "input_text" }, ...sentParts(sent, "input_image")],
    type: "function_call_output",
  })
}

async function expectForm(
  state: string,
  bytesOf: ReadBytes,
  frames: readonly AgentStreamFrame[],
  form: Form,
): Promise<void> {
  const result = resultOf(frames)
  expect(result, state).toBeDefined()
  const images = result?.images ?? []
  expect(
    { bytes: images.map(({ bytes }) => bytes), omitted: result?.imagesOmitted ?? 0 },
    state,
  ).toEqual({ bytes: form.shown.map(({ length }) => length), omitted: form.omitted })
  const read: string[] = []
  for (const image of images) read.push(Buffer.from(await bytesOf(image), "base64").toString("hex"))
  expect(read, state).toEqual(form.shown.map((bytes) => bytes.toString("hex")))
}

async function earlierResult(
  view: ReturnType<typeof viewer>,
): Promise<readonly AgentStreamFrame[]> {
  let answer: AgentStreamReplay | AgentStreamHistoryPage = await view.replay()
  while (resultOf(answer.frames) === undefined && typeof answer.earlier === "string") {
    answer = await view.page(answer.earlier)
  }
  return answer.frames
}

test.each(Object.entries(FORMS))(
  "a Codex tool result with %s lists the same pictures live, in a replay, after a late failure, after it left the ring and after a restart, and each link gives its own bytes",
  async (_label, form) => {
    const path = await rolloutFile(
      TURN + callLine(CALL, 10, "screenshot") + sentLine(11, form.sent),
    )
    const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
      reply(index),
    )
    const live = viewer(path)
    try {
      await live.start()
      await until("the live result", () => resultOf(live.frames()) !== undefined)
      await expectForm("live", live.bytesOf, live.frames(), form)
      await expectForm("replay", live.bytesOf, (await live.replay()).frames, form)
      await appendFile(path, failedLine(20))
      await live.read()
      await until("the failed result", () => resultOf(live.frames())?.isError === true)
      await expectForm("late failure", live.bytesOf, live.frames(), form)
      await expectForm("late failure replay", live.bytesOf, (await live.replay()).frames, form)
      await appendFile(path, later.join(""))
      await live.read()
      await until("the result leaves the ring", async () => !resultOf((await live.replay()).frames))
      await expectForm("left the ring", live.bytesOf, await earlierResult(live), form)
      expect(live.warnings).toEqual([])
    } finally {
      await live.stop()
    }
    const restarted = viewer(path)
    try {
      await restarted.start()
      await expectForm("restart", restarted.bytesOf, await earlierResult(restarted), form)
    } finally {
      await restarted.stop()
    }
  },
)

interface HeapSnapshot {
  readonly snapshot: {
    readonly meta: {
      readonly node_fields: readonly string[]
      readonly node_types: readonly [readonly string[], ...unknown[]]
      readonly edge_fields: readonly string[]
    }
  }
  readonly nodes: readonly number[]
  readonly edges: readonly number[]
  readonly strings: readonly string[]
}

const HEAP_MARK = Buffer.from("a picture in the heap")

function picturesAlive(): string[] {
  Bun.gc(true)
  const heap = JSON.parse(Bun.generateHeapSnapshot("v8")) as HeapSnapshot
  const { edge_fields: edgeFields, node_fields: fields, node_types: types } = heap.snapshot.meta
  const field = (at: number, name: string) => heap.nodes[at + fields.indexOf(name)] ?? 0
  const labelOf = (at: number) =>
    `${types[0][field(at, "type")]}:${heap.strings[field(at, "name")]?.slice(0, 24)}`
  const mark = HEAP_MARK.toString("base64")
  const alive = new Map<number, string[]>()
  for (let at = 0; at < heap.nodes.length; at += fields.length) {
    const big = field(at, "self_size") > 64 * 1024
    if (big && heap.strings[field(at, "name")]?.includes(mark)) alive.set(at, [])
  }
  let edge = 0
  for (let at = 0; at < heap.nodes.length; at += fields.length) {
    for (let index = 0; index < field(at, "edge_count"); index += 1) {
      alive.get(heap.edges[edge + edgeFields.indexOf("to_node")] ?? -1)?.push(labelOf(at))
      edge += edgeFields.length
    }
  }
  return [...alive].map(([at, holders]) => `${labelOf(at)} held by ${holders.join(", ")}`)
}

const large = (seed: number, bytes: number): string => {
  const picture = Buffer.alloc(bytes, seed)
  HEAP_MARK.copy(picture)
  return picture.toString("base64")
}

const wrapped = (data: string): string =>
  Array.from({ length: Math.ceil(data.length / 76) }, (_, index) =>
    data.slice(index * 76, (index + 1) * 76),
  ).join("\n")

interface LargeForm {
  readonly sent: () => readonly Sent[]
  readonly shown: readonly number[]
  readonly omitted: number
}

const MEGABYTE = 1_000_000

const LARGE_FORMS: Readonly<Record<string, LargeForm>> = {
  "a readable picture": {
    omitted: 0,
    sent: () => [{ data: large(1, MEGABYTE) }],
    shown: [MEGABYTE],
  },
  "a picture wrapped with line breaks": {
    omitted: 0,
    sent: () => [{ data: wrapped(large(2, MEGABYTE)) }],
    shown: [MEGABYTE],
  },
  "malformed data": { omitted: 1, sent: () => [{ data: `${large(3, MEGABYTE)}!` }], shown: [] },
  "a type that is too long": {
    omitted: 1,
    sent: () => [
      {
        data: large(4, MEGABYTE),
        mimeType: `image/${"x".repeat(AGENT_STREAM_LIMITS.imageTypeChars)}`,
      },
    ],
    shown: [],
  },
  "17 pictures": {
    omitted: 1,
    sent: () =>
      Array.from({ length: AGENT_STREAM_LIMITS.images + 1 }, (_, index) => ({
        data: large(10 + index, 60_001),
      })),
    shown: Array.from({ length: AGENT_STREAM_LIMITS.images }, () => 60_001),
  },
}

type Listing = { readonly images?: readonly AgentStreamImage[]; readonly imagesOmitted?: number }

const listing = (found: Listing | undefined) => ({
  bytes: found?.images?.map(({ bytes }) => bytes) ?? [],
  omitted: found?.imagesOmitted ?? 0,
})

test.each(Object.entries(LARGE_FORMS))(
  "a prompt and a tool result with %s of about 1 MB list it as before, and no string of it is alive after the draw or after the rows left the ring",
  async (_label, form) => {
    const path = await rolloutFile(
      TURN +
        promptLines("large", 10, "Look at this", form.sent()) +
        callLine(CALL, 12, "screenshot") +
        sentLine(13, form.sent()),
    )
    const live = viewer(path)
    try {
      await live.start()
      const { frames } = await live.replay()
      const prompt = frames.findLast(
        (each) => each.kind === "message" && each.message.id === "large",
      )
      const expected = { bytes: [...form.shown], omitted: form.omitted }
      expect(listing(prompt?.kind === "message" ? prompt.message : undefined)).toEqual(expected)
      expect(listing(resultOf(frames))).toEqual(expected)
      expect(picturesAlive()).toEqual([])
      await appendFile(
        path,
        Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
          reply(index),
        ).join(""),
      )
      await live.read()
      await until("the rows leave the ring", async () => !resultOf((await live.replay()).frames))
      expect(picturesAlive()).toEqual([])
      expect(live.warnings).toEqual([])
    } finally {
      await live.stop()
    }
  },
)

test("a tool result that waits behind a note about an attachment keeps no string of its picture, and shows when the turn ends", async () => {
  const words = [
    "Look at this",
    "Codex could not read the local image at `/home/ada/shot.png`: No such file or directory (os error 2)",
  ]
  const note = line(10, "response_item", {
    content: words.map((text) => ({ text, type: "input_text" })),
    id: "noted-input",
    internal_chat_message_metadata_passthrough: {
      content_item_kinds: words.map(() => "user.text"),
    },
    role: "user",
    type: "message",
  })
  const result = sentLine(13, [{ data: large(5, MEGABYTE) }, { data: wrapped(large(6, MEGABYTE)) }])
  const path = await rolloutFile(TURN + note + callLine(CALL, 12, "screenshot") + result)
  const live = viewer(path)
  try {
    await live.start()
    await live.read()
    expect(resultOf((await live.replay()).frames)).toBeUndefined()
    expect(picturesAlive()).toEqual([])
    await appendFile(path, line(20, "event_msg", { turn_id: "turn-1", type: "task_complete" }))
    await live.read()
    await until("the result shows", async () => resultOf((await live.replay()).frames))
    expect(listing(resultOf((await live.replay()).frames))).toEqual({
      bytes: [MEGABYTE, MEGABYTE],
      omitted: 0,
    })
    expect(live.warnings).toEqual([])
  } finally {
    await live.stop()
  }
})

function fixture(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

test("a picture in a subagent's rows shows on its page, and a changed cursor of that page gets no answer", async () => {
  const directory = directories()
  const codexHome = join(directory, "home")
  const day = join(codexHome, "sessions", "2026", "12", "29")
  await mkdir(day, { recursive: true })
  await mkdir(join(directory, "inbox"))
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, `${fixture(`${NESTED}.jsonl`).join("\n")}\n`)
  const child = fixture(`${NESTED}/${CHILD}.jsonl`)
  const ended = child.findLastIndex((each) => each.includes('"task_complete"'))
  const shot = [callLine("call_child_view", 20), outputLine("call_child_view", 21, SCREEN)]
    .join("")
    .trimEnd()
    .split("\n")
  await writeFile(
    join(day, `rollout-2026-12-29T19-57-54-${CHILD}.jsonl`),
    `${[...child.slice(0, ended), ...shot, ...child.slice(ended)].join("\n")}\n`,
  )
  const live = viewer(path, { codexHome })
  try {
    await live.start()
    const cursor = await until("the subagent's cursor", () => {
      const frame = live.frames().findLast((each) => each.kind === "subagents")
      return frame?.kind === "subagents"
        ? frame.subagents.find((subagent) => subagent.id === CHILD)?.transcriptCursor
        : undefined
    })
    const pages: AgentStreamFrame[] = []
    for (let before: string | null | undefined = cursor; typeof before === "string"; ) {
      const page = await live.page(before)
      pages.push(...page.frames)
      before = page.earlier
    }
    const images = resultOf(pages, "call_child_view")?.images
    expect(images).toEqual(listed(480_000))
    const picture = images?.[0]?.cursor ?? ""
    expect(picture.startsWith("child.")).toBe(true)
    expect(await live.bytesOf(images?.[0])).toBe(SCREEN)
    const refused = [
      changed(picture, /,1,/u, () => ",0,"),
      changed(picture, /(?<=\[")[A-Za-z0-9_-]/u, otherCharacter),
    ]
    expect(await live.silent(refused, picture)).toEqual(refused.map(() => []))
    expect(live.warnings).toEqual([])
  } finally {
    await live.stop()
  }
})
