import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { startChannelSession } from "../src/envoy-channel-server"
import { createInboxNotifier } from "../src/legion-inbox"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { SessionIdentity } from "../src/session-identity"
import {
  deliveryRaw,
  directSubject,
  FakeNats,
  noInterest,
  recordingClient,
  sessionOptions,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()
const prefix = "receipt-channel"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("receipt channel inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "i")),
  ),
})
const servers: Server[] = []
const sockets = new Set<Socket>()
const lifetimes: AbortController[] = []
afterEach(() => {
  for (const lifetime of lifetimes.splice(0)) lifetime.abort()
  for (const socket of sockets) socket.destroy()
  sockets.clear()
  for (const server of servers.splice(0)) server.close()
})

interface Line {
  id: string
  uuid: string
  kind?: string
  content?: string
  count?: number
}
/** A channel session whose bridge holds `evt-42`'s line for `code` and takes every other line,
 *  but a failure notice's line where `notice` names a code to hold it for too. */
async function rig(
  code: "undecided" | "take_unrecorded" | "frame_unrecorded",
  notice?: "undecided",
) {
  const directory = scratch()
  const path = join(directory, "i")
  const lines: Line[] = []
  const receipts: Socket[] = []
  const answer = (line: Line): object => {
    if (line.id === "evt-42") return { ok: false, code }
    if (notice !== undefined && line.content?.includes("message not shown")) {
      return { ok: false, code: notice }
    }
    return { ok: true }
  }
  const server = createServer((socket) => {
    sockets.add(socket)
    socket.setEncoding("utf8")
    let buffer = ""
    socket.on("data", (chunk: string) => {
      buffer += chunk
      for (let end = buffer.indexOf("\n"); end >= 0; end = buffer.indexOf("\n")) {
        const line = JSON.parse(buffer.slice(0, end)) as Line
        buffer = buffer.slice(end + 1)
        lines.push(line)
        if (line.kind === "receipts") receipts.push(socket)
        else if (line.kind === undefined)
          socket.write(`${JSON.stringify({ id: line.id, ...answer(line) })}\n`)
      }
    })
  })
  servers.push(server)
  server.listen(path)
  await once(server, "listening")
  const lifetime = new AbortController()
  lifetimes.push(lifetime)
  const notifier = createInboxNotifier(path, path, path, { signal: lifetime.signal })
  const nats = new FakeNats()
  const client = recordingClient([], {
    subscribe: async () => ({
      ...noInterest(),
      delivery: consumerDelivery("ses_claude", { streamID: "stream-1" }),
    }),
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", directory), directory, {
      connection: nats,
      notifier,
      client,
    }),
  )
  return {
    nats,
    lines,
    receipts,
    session,
    directory,
    /** Writes the bridge's `kind` line of the line of `id` on the newest receipts connection. */
    receipt: async (kind: "settled" | "refused", count?: number, id = "evt-42") => {
      const socket = await until("the receipts connection", () => receipts.at(-1))
      const uuid = lines.find((line) => line.id === id)?.uuid
      socket.write(
        `${JSON.stringify({ kind, id, uuid, ...(count === undefined ? {} : { count, error: "prompt_check" }) })}\n`,
      )
    },
  }
}

for (const code of ["undecided", "take_unrecorded", "frame_unrecorded"] as const) {
  test(`relay ${code} stays owned without nak or a delivered record, lets the next frame proceed, then records one take at settled`, async () => {
    const r = await rig(code)
    try {
      r.nats.emitRelay("ses_claude", {
        subject: directSubject,
        seq: 1,
        raw: deliveryRaw,
        reply: "_INBOX.held",
      })
      await until("the held frame reaching the inbox", () =>
        r.lines.some((line) => line.kind === "receipts"),
      )
      const later = JSON.parse(deliveryRaw) as Record<string, unknown>
      later["event_id"] = "evt-later"
      later["dedupe_key"] = "delivery-later"
      r.nats.emitRelay("ses_claude", {
        subject: directSubject,
        seq: 2,
        raw: JSON.stringify(later),
        reply: "_INBOX.later",
      })
      await until("the later frame finishing", () =>
        r.nats.repliesOn("_INBOX.later").includes("done"),
      )
      expect(r.nats.repliesOn("_INBOX.held")).toEqual(["received"])
      expect(r.session.delivery.inbox().map((entry) => entry.event_id)).toEqual(["evt-later"])
      expect(
        (await readReplayState(replayStateFile(r.directory, "ses_claude"))).ledger.some(
          (entry) => entry.event_id === "evt-42",
        ),
      ).toBe(false)
      await r.receipt("settled")
      await until("the held frame finishing", () =>
        r.nats.repliesOn("_INBOX.held").includes("done"),
      )
      expect(r.nats.repliesOn("_INBOX.held")).toEqual(["received", "done"])
      expect(
        r.session.delivery.inbox().filter((entry) => entry.event_id === "evt-42"),
      ).toHaveLength(1)
    } finally {
      await r.session.shutdown()
    }
  })
}

test("relay third refused receipt gives up with today's failure notice once without a fourth delivery", async () => {
  const r = await rig("frame_unrecorded")
  try {
    r.nats.emitRelay("ses_claude", {
      subject: directSubject,
      seq: 1,
      raw: deliveryRaw,
      reply: "_INBOX.held",
    })
    await r.receipt("refused", 1)
    await r.receipt("refused", 1)
    await r.receipt("refused", 2)
    await until(
      "three refusal acknowledgements",
      () => r.lines.filter((line) => line.kind === "ack").length === 3,
    )
    expect(r.nats.repliesOn("_INBOX.held")).toEqual(["received"])
    await r.receipt("refused", 3)
    await until("the give-up notice settling the frame", () =>
      r.nats.repliesOn("_INBOX.held").includes("done"),
    )
    const notices = r.lines.filter((line) => line.content?.includes("message not shown"))
    expect(notices).toHaveLength(1)
    expect(notices[0]?.content).toContain("evt-42")
    expect(r.nats.repliesOn("_INBOX.held")).toEqual(["received", "done"])
    expect(r.session.delivery.inbox()).toEqual([])
  } finally {
    await r.session.shutdown()
  }
})

// A notice names no message, so the bridge can hold its line as it holds a frame's, and refuse it
// later. The give-up notice is shown, and the frame it names reported, only once the bridge takes
// that line; a refused one leaves the frame reported to nobody, so it goes back to the stream,
// unrecorded.
for (const [receipt, answer] of [
  ["settled", "done"],
  ["refused", "nak"],
] as const) {
  test(`relay give-up whose failure notice the bridge holds and then ${receipt === "settled" ? "takes is answered done" : "refuses goes back to the stream unrecorded"}`, async () => {
    const r = await rig("frame_unrecorded", "undecided")
    try {
      r.nats.emitRelay("ses_claude", {
        subject: directSubject,
        seq: 1,
        raw: deliveryRaw,
        reply: "_INBOX.held",
      })
      for (const count of [1, 2, 3]) await r.receipt("refused", count)
      const notice = await until("the failure notice's line", () =>
        r.lines.find(
          (line) => line.kind === undefined && line.content?.includes("message not shown"),
        ),
      )
      // The frame's hold ended at its third refusal, which closed the receipts connection; the
      // notice's hold opens the next one.
      await until("the notice's receipts connection", () => r.receipts.length === 2)
      await r.receipt(receipt, receipt === "refused" ? 1 : undefined, notice.id)
      expect(await settled("the given-up frame's answer", r.nats.settled("_INBOX.held"))).toBe(
        answer,
      )
      if (receipt === "refused") {
        expect(
          (await readReplayState(replayStateFile(r.directory, "ses_claude"))).ledger.some(
            (entry) => entry.event_id === "evt-42",
          ),
        ).toBe(false)
      }
    } finally {
      await r.session.shutdown()
    }
  })
}
