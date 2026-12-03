import { afterEach, expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { createServer, type Server, type Socket } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { type AgentStreamFrame, agentStreamFramesSubject } from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { createClaudeAgentStream } from "../src/agent-stream-claude"
import { createInboxNotifier } from "../src/legion-inbox"

const scratch: string[] = []
const servers: Server[] = []
const sockets = new Set<Socket>()
afterEach(async () => {
  for (const socket of sockets) socket.destroy()
  sockets.clear()
  for (const server of servers.splice(0)) server.close()
  for (const dir of scratch.splice(0)) await rm(dir, { recursive: true, force: true })
})

interface InboxDelivery {
  readonly id: string
  readonly content: string
  readonly blocks?: readonly ModContentBlock[]
}

/** A stand-in for the bridge's inbox (`claudebridge/inbox.go`): it records each line and answers
 * it with `answer`. */
async function inbox(answer: (delivery: InboxDelivery) => object): Promise<{
  readonly socketPath: string
  readonly lines: InboxDelivery[]
}> {
  const dir = await mkdtemp(join(tmpdir(), "legion-inbox-"))
  scratch.push(dir)
  const socketPath = join(dir, "inbox.sock")
  const lines: InboxDelivery[] = []
  const server = createServer((socket: Socket) => {
    sockets.add(socket)
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const delivery = JSON.parse(buffered.slice(0, end)) as InboxDelivery
        buffered = buffered.slice(end + 1)
        lines.push(delivery)
        socket.write(`${JSON.stringify(answer(delivery))}\n`)
      }
    })
  })
  servers.push(server)
  await new Promise<void>((listening) => server.listen(socketPath, listening))
  return { socketPath, lines }
}

function notification(content: string, eventID?: string) {
  return { content, ...(eventID === undefined ? {} : { eventId: eventID }) }
}

test("writes each delivery as one line keyed by its event id and resolves on the bridge's ok", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(socketPath)
  await notifier.notification(notification("envoy:\n  id: evt-1", "evt-1"))
  await notifier.notification(notification("envoy:\n  id: evt-2", "evt-2"))
  expect(lines).toEqual([
    { id: "evt-1", content: "envoy:\n  id: evt-1" },
    { id: "evt-2", content: "envoy:\n  id: evt-2" },
  ])
})

test("an ordinary native picture delivery keeps the existing inbox wire fields and text", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const blocks = [
    { type: "text", text: "Look at this" },
    { type: "image", source: { type: "base64", media_type: "image/png", data: "iVBORw0KGgo=" } },
  ]
  const notifier = createInboxNotifier(socketPath)
  await notifier.notification({ eventId: "picture", content: "Look at this ![image](ref)", blocks })
  expect(lines).toEqual([{ id: "picture", content: "Look at this ![image](ref)", blocks }])
})

test("a pane hides both echoes of a written attachment, but shows user text quoting the old marker", async () => {
  const session = "0c3b6f6e-0000-4000-8000-000000000001"
  const subject = agentStreamFramesSubject(session)
  const published: AgentStreamFrame[] = []
  const now = () => 1_000
  const publisher = new AgentStreamPublisher({
    now,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
  })
  publisher.noteViewer()
  const promptRow = (uuid: string, content: readonly ModContentBlock[]): ModEvent => ({
    kind: "append",
    door: "prompt",
    origin: { kind: "unclassified" },
    uuid,
    message: { content, role: "user", type: "user" },
  })
  const { socketPath, lines } = await inbox((line) => {
    // The mod can report the native prompt before the bridge answers the socket write.
    stream.record(subject, promptRow("pane-prompt", line.blocks ?? []))
    return { id: line.id, ok: true }
  })
  const notifier = createInboxNotifier(socketPath)
  const stream = createClaudeAgentStream({
    isPane: true,
    isAttachmentEcho: notifier.isAttachmentEcho,
    now,
    publisher,
  })
  const card = "The card: look at dispatch://agent/session/artifact/shot@v1"
  const file = "Private attached text"
  const blocks = [
    { type: "text", text: card },
    { type: "text", text: file },
    { type: "image", source: { type: "base64", media_type: "image/png", data: "iVBORw0KGgo=" } },
  ]
  await notifier.notification({ attachmentCard: true, eventId: "private", content: card, blocks })
  expect(lines).toHaveLength(1)
  const line = lines[0]
  if (line === undefined) throw new Error("no attachment delivery written")
  const marker = line.blocks?.[0]?.["text"]
  if (typeof marker !== "string") throw new Error("the attachment carried no correlation marker")
  expect(line).toEqual({
    id: "private",
    content: `${marker}\n${card}\n${file}`,
    blocks: [{ type: "text", text: marker }, ...blocks],
  })
  expect(published).toEqual([])
  expect(publisher.replay(session).frames).toEqual([])

  const queued = (uuid: string, text: string): ModEvent => ({
    kind: "append",
    door: "delivery",
    origin: { kind: "composer" },
    uuid,
    message: {
      content: [
        {
          type: "text",
          text: [
            "<system-reminder>",
            "The user sent a new message while you were working:",
            text,
            "",
            "This is how Claude Code surfaces messages the user sends mid-turn.",
            "</system-reminder>",
          ].join("\n"),
        },
      ],
      name: "queued_command",
      role: "user",
      type: "attachment",
    },
  })
  // Claude can also record the queued composer row, after the socket write has resolved.
  stream.record(subject, queued("pane-queued", line.content))
  // A bridge without native block support can echo the same text in one block.
  stream.record(subject, promptRow("legacy-pane-prompt", [{ type: "text", text: line.content }]))
  expect(published).toEqual([])
  expect(publisher.replay(session).frames).toEqual([])

  const oldMarker = "[claude-envoy: Dispatch attachment card]"
  const prompt = `${oldMarker}\nWhat did this marker mean?`
  const followUp = `${oldMarker}\nWhere did it appear?`
  // The prefix and a syntactically valid UUID still aren't proof this inbox wrote a row.
  const unmatched = "[claude-envoy attachment:00000000-0000-4000-8000-000000000000]\nNot a card"
  stream.record(subject, promptRow("ordinary-prompt", [{ type: "text", text: prompt }]))
  stream.record(subject, queued("ordinary-queued", followUp))
  stream.record(subject, queued("unmatched-token", unmatched))
  const visible = [prompt, followUp, unmatched].map((text) => ({ type: "text" as const, text }))
  for (const frames of [published, publisher.replay(session).frames]) {
    expect(
      frames.flatMap((frame) => (frame.kind === "message" ? frame.message.parts : [])),
    ).toEqual(visible)
  }
})

test("a delivery without an event id still gets an id of its own", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  await createInboxNotifier(socketPath).notification(notification("plain"))
  expect(lines).toHaveLength(1)
  expect(lines[0]?.id).not.toBe("")
})

test("rejects a delivery the bridge refuses, naming its error", async () => {
  const { socketPath } = await inbox(({ id }) => ({ id, error: "the bridge is stopping" }))
  await expect(
    createInboxNotifier(socketPath).notification(notification("x", "evt-3")),
  ).rejects.toThrow("the Legion inbox refused delivery evt-3: the bridge is stopping")
})

test("rejects when no bridge listens at the socket", async () => {
  const dir = await mkdtemp(join(tmpdir(), "legion-inbox-"))
  scratch.push(dir)
  await expect(
    createInboxNotifier(join(dir, "absent.sock")).notification(notification("x", "evt-4")),
  ).rejects.toThrow("the Legion inbox")
})
