import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import type { ChannelHold, ChannelNotificationOutcome } from "../src/envoy-channel-server"
import type { InboxTakenReport } from "../src/inbox-taken-report"
import {
  createInboxNotifier,
  InboxGiveUpError,
  type InboxHeldLines,
  type InboxHold,
  type InboxReceiptsHost,
  InboxUnrecordedSendError,
} from "../src/legion-inbox"

// Each inbox's unix socket stands in for the bridge's, which Go binds
// (packages/daemon/internal/claudebridge/inbox.go) and so holds to the 107 bytes a socket path holds
// on Linux (`socketPathRefusal`). The maker names a directory <prefix>-XXXXXX.
const prefix = "inbox-receipts"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("legion-inbox-receipts.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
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
  readonly id: string
  readonly uuid?: string
  readonly kind?: string
  readonly content?: string
  readonly message?: string
  readonly take_receipts?: boolean
  readonly of?: string
  readonly count?: number
  readonly reads?: readonly string[]
  readonly handoff_record?: boolean
}

/** A stand-in for the bridge's inbox (`claudebridge/inbox.go`): it records each line, keeps each
 *  receipts connection in `receipts`, and answers each delivery line with `answer`, or, where that
 *  gives nothing, when the test calls `answerLater`. */
async function bridge(answer: (line: Line) => object | undefined) {
  const path = join(scratch(), "inbox.sock")
  const lines: Line[] = []
  const receipts: Socket[] = []
  const carriers = new Map<string, Socket>()
  const server = createServer((socket) => {
    sockets.add(socket)
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as Line
        buffered = buffered.slice(end + 1)
        lines.push(line)
        if (line.kind === "receipts") receipts.push(socket)
        if (line.kind !== undefined) continue
        carriers.set(line.id, socket)
        const response = answer(line)
        if (response !== undefined) send(socket, response)
      }
    })
  })
  servers.push(server)
  server.listen(path)
  await once(server, "listening")
  const lifetime = new AbortController()
  lifetimes.push(lifetime)
  return {
    path,
    lines,
    receipts,
    signal: lifetime.signal,
    deliveries: (id: string) => lines.filter((line) => line.kind === undefined && line.id === id),
    acks: () => lines.filter((line) => line.kind === "ack"),
    answerLater: (id: string, response: object) => {
      const socket = carriers.get(id)
      if (socket === undefined) throw new Error(`no line of ${id} reached the bridge`)
      send(socket, { id, ...response })
    },
  }
}

function send(socket: Socket, line: object): void {
  socket.write(`${JSON.stringify(line)}\n`)
}

function held(outcome: ChannelNotificationOutcome): ChannelHold {
  if (typeof outcome !== "object" || outcome.outcome !== "held") {
    throw new Error(`the inbox answered ${JSON.stringify(outcome)}, not a hold`)
  }
  return outcome
}

/** A receipts host that records each list of holds the notifier saves, with the held lines saved
 *  beside it, each hold whose take it is asked to save, each row a take names beside its line's
 *  own, each hold no frame holds that it reports settled or refused, each hold a
 *  `transcript_unread` line names, with the take report the line carries, each hold a `taken`
 *  line names, with its report, and each hold whose handoff it is asked to record. `saveTake`,
 *  `save`, `unread`, `taken` and `handedOver` answer when a take, a list of holds, a
 *  `transcript_unread` line's reply, a taken receipt and a handoff record are saved; `savedHeld`
 *  is the held lines the saved turn state gives. */
function recordingHost(
  saved: readonly InboxHold[] = [],
  {
    saveTake = async () => undefined,
    save = async () => undefined,
    unread = async () => undefined,
    taken = async () => undefined,
    handedOver = async () => undefined,
    savedHeld,
  }: {
    readonly saveTake?: (hold: InboxHold) => Promise<void>
    readonly save?: () => Promise<void>
    readonly unread?: (hold: InboxHold) => Promise<void>
    readonly taken?: (hold: InboxHold) => Promise<void>
    readonly handedOver?: InboxReceiptsHost["handedOver"]
    readonly savedHeld?: InboxHeldLines
  } = {},
) {
  const saves: (readonly InboxHold[])[] = []
  const heldSaves: (InboxHeldLines | undefined)[] = []
  const takes: InboxHold[] = []
  const rows: [InboxHold, string][] = []
  const settles: InboxHold[] = []
  const refusals: [InboxHold, string, boolean][] = []
  const unreads: [InboxHold, string, InboxTakenReport | undefined][] = []
  const takens: [InboxHold, InboxTakenReport][] = []
  const handoffs: InboxHold[] = []
  const host: InboxReceiptsHost = {
    saved,
    savedHeld,
    save: (holds, held) => {
      saves.push(holds)
      heldSaves.push(held)
      return save()
    },
    saveTake: (hold) => {
      takes.push(hold)
      return saveTake(hold)
    },
    saveRow: async (hold, row) => {
      rows.push([hold, row])
    },
    settled: async (hold) => {
      settles.push(hold)
    },
    refused: async (hold, reason, withdrawn) => {
      refusals.push([hold, reason, withdrawn])
    },
    unread: (hold, reason, report) => {
      unreads.push([hold, reason, report])
      return unread(hold)
    },
    taken: (hold, report) => {
      takens.push([hold, report])
      return taken(hold)
    },
    handedOver: (hold) => {
      handoffs.push(hold)
      return handedOver(hold)
    },
  }
  return { host, saves, heldSaves, takes, rows, settles, refusals, unreads, takens, handoffs }
}

const SEND = { messageId: "33333333-3333-4333-8333-333333333333", attempt: 1 }

test("a line is marked take_receipts only where the receipts variable names this inbox", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  for (const advertised of [inbox.path, undefined, "/tmp/legion-claude-0/inbox.sock", ""]) {
    const notifier = createInboxNotifier(inbox.path, inbox.path, advertised, inbox)
    expect(await notifier.notification({ content: "agent", eventId: "evt-agent" })).toBe("taken")
  }
  expect(inbox.deliveries("evt-agent").map((line) => line.take_receipts)).toEqual([
    true,
    undefined,
    undefined,
    undefined,
  ])
})

test("without the receipts variable an undecided answer is still a refusal and no receipts connection opens", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: false, code: "undecided", error: "undecided" }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, undefined, inbox)
  await expect(notifier.notification({ content: "agent", eventId: "evt-agent" })).rejects.toThrow(
    "the Legion inbox refused delivery evt-agent",
  )
  expect(notifier.receipts).toBeUndefined()
  expect(inbox.receipts).toEqual([])
})

for (const code of ["undecided", "take_unrecorded", "frame_unrecorded"] as const) {
  test(`a ${code} answer holds the delivery with no refusal, opens a receipts connection, and a repeated settled line takes it once while another delivery is answered`, async () => {
    const inbox = await bridge(({ id }) =>
      id === "evt-later" ? undefined : { id, ok: false, code, error: "held" },
    )
    const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
    const hold = held(await notifier.notification({ content: "agent", eventId: "evt-agent" }))
    expect(hold.code).toBe(code)
    let takes = 0
    void hold.decided.then(() => {
      takes += 1
    })
    await until("the receipts connection", () => inbox.receipts[0])
    expect(inbox.lines.find((line) => line.kind === "receipts")).toEqual({
      kind: "receipts",
      id: expect.any(String),
      reads: ["transcript_unread", "taken", "rehand", "handoff"],
    })
    // The bridge answers in input order on a connection; this stand-in answers at once, so the
    // held frame's own resubmission is answered before the later line is written.
    if (code === "frame_unrecorded") {
      await until("the frame's resubmission", () => inbox.deliveries("evt-agent").length === 2)
    }
    const later = notifier.notification({ content: "later", eventId: "evt-later" })
    await until("the later line waiting for its answer", () => inbox.deliveries("evt-later")[0])
    const uuid = inbox.deliveries("evt-agent")[0]?.uuid
    const receipts = inbox.receipts[0]
    if (uuid === undefined || receipts === undefined) throw new Error("no receipts connection")
    send(receipts, { kind: "settled", id: "evt-agent", uuid })
    send(receipts, { kind: "settled", id: "evt-agent", uuid })
    expect(await settled("the settled delivery", hold.decided)).toBe("taken")
    await until("both acknowledgements", () => inbox.acks().length === 2)
    inbox.answerLater("evt-later", { ok: true })
    expect(await settled("the later delivery's own answer", later)).toBe("taken")
    expect(takes).toBe(1)
    expect(inbox.acks()).toEqual([
      { kind: "ack", id: "evt-agent", uuid, of: "settled" },
      { kind: "ack", id: "evt-agent", uuid, of: "settled" },
    ])
  })
}

test("three undecided answers for one delivery are no refusals, and its settled line takes each of them", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: false, code: "undecided", error: "undecided" }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const holds: ChannelHold[] = []
  for (let answer = 0; answer < 3; answer += 1) {
    holds.push(held(await notifier.notification({ content: "agent", eventId: "evt-agent" })))
  }
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  const uuid = inbox.deliveries("evt-agent")[0]?.uuid
  send(receipts, { kind: "settled", id: "evt-agent", uuid })
  expect(
    await settled("every hold's take", Promise.all(holds.map((hold) => hold.decided))),
  ).toEqual(["taken", "taken", "taken"])
})

test("a frame_unrecorded frame is resubmitted byte for byte on each new receipts connection until it is settled, and no other hold is", async () => {
  const inbox = await bridge(({ id }) => ({
    id,
    ok: false,
    code: id === "evt-undecided" ? "undecided" : "frame_unrecorded",
    error: "held",
  }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const frame = held(await notifier.notification({ content: "exact\nwords", eventId: "evt-agent" }))
  held(await notifier.notification({ content: "other", eventId: "evt-undecided" }))
  await until("the resubmission on the first receipts connection", () =>
    inbox.deliveries("evt-agent").length === 2 ? inbox.receipts[0] : undefined,
  )
  inbox.receipts[0]?.destroy()
  await until("the resubmission on the reconnected receipts connection", () =>
    inbox.deliveries("evt-agent").length === 3 ? inbox.receipts[1] : undefined,
  )
  const [original, ...resubmitted] = inbox.deliveries("evt-agent")
  if (original === undefined) throw new Error("the frame reached no bridge")
  expect(resubmitted).toEqual([original, original])
  expect(inbox.deliveries("evt-undecided")).toHaveLength(1)
  const { uuid } = original
  if (uuid === undefined) throw new Error("the frame carries no uuid")
  inbox.receipts[1]?.write(`${JSON.stringify({ kind: "settled", id: "evt-agent", uuid })}\n`)
  expect(await settled("the settled frame", frame.decided)).toBe("taken")
})

test("a refused line counts once per refusal number, a held frame stays held below the third, and the third gives up even after a reconnect", async () => {
  const inbox = await bridge(({ id }) => ({
    id,
    ok: false,
    code: "frame_unrecorded",
    error: "held",
  }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const hold = held(await notifier.notification({ content: "agent", eventId: "evt-agent" }))
  let ended: unknown
  void hold.decided.then(
    (taken) => {
      ended = taken
    },
    (error: unknown) => {
      ended = error
    },
  )
  const first = await until("the receipts connection", () => inbox.receipts[0])
  const uuid = inbox.deliveries("evt-agent")[0]?.uuid
  for (const count of [1, 1, 2, 2]) {
    send(first, { kind: "refused", id: "evt-agent", uuid, count, error: "prompt_check" })
  }
  await until("four acknowledgements", () => inbox.acks().length === 4)
  expect(ended).toBeUndefined()
  first.destroy()
  const second = await until("the reconnected receipts connection", () => inbox.receipts[1])
  send(second, { kind: "refused", id: "evt-agent", uuid, count: 2, error: "prompt_check" })
  send(second, { kind: "refused", id: "evt-agent", uuid, count: 3, error: "prompt_check" })
  await expect(hold.decided).rejects.toBeInstanceOf(InboxGiveUpError)
  await until("six acknowledgements", () => inbox.acks().length === 6)
  expect(inbox.acks().map(({ of, count }) => [of, count])).toEqual([
    ["refused", 1],
    ["refused", 1],
    ["refused", 2],
    ["refused", 2],
    ["refused", 2],
    ["refused", 3],
  ])
})

test("a refused line below the third rejects an undecided hold as an inbox refusal, since the bridge waits for the delivery again", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: false, code: "undecided", error: "undecided" }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const hold = held(await notifier.notification({ content: "agent", eventId: "evt-agent" }))
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  const uuid = inbox.deliveries("evt-agent")[0]?.uuid
  send(receipts, { kind: "refused", id: "evt-agent", uuid, count: 1, error: "prompt_check" })
  const refusal = await hold.decided.then(
    () => undefined,
    (error: unknown) => error,
  )
  expect(refusal).toBeInstanceOf(Error)
  expect(refusal).not.toBeInstanceOf(InboxGiveUpError)
})

test("a refused line the bridge sends again after a lost acknowledgement refuses nothing a second time, and the next refusal number does", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: false, code: "undecided", error: "undecided" }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const first = held(await notifier.notification({ content: "agent", eventId: "evt-agent" }))
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  const uuid = inbox.deliveries("evt-agent")[0]?.uuid
  send(receipts, { kind: "refused", id: "evt-agent", uuid, count: 1, error: "prompt_check" })
  await expect(first.decided).rejects.toThrow("the Legion inbox refused delivery evt-agent")
  // The relay's redelivery of the frame is answered undecided again.
  const again = held(await notifier.notification({ content: "agent", eventId: "evt-agent" }))
  let ended: unknown
  void again.decided.then(
    (taken) => {
      ended = taken
    },
    (error: unknown) => {
      ended = error
    },
  )
  const open = await until("the reopened receipts connection", () => inbox.receipts[1])
  send(open, { kind: "refused", id: "evt-agent", uuid, count: 1, error: "prompt_check" })
  await until("the replay's acknowledgement", () => inbox.acks().length === 2)
  expect(ended).toBeUndefined()
  send(open, { kind: "refused", id: "evt-agent", uuid, count: 2, error: "prompt_check" })
  await expect(again.decided).rejects.toThrow("the Legion inbox refused delivery evt-agent")
})

test("a person's Send answered frame_unrecorded is refused, never held", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: false, code: "frame_unrecorded", error: "x" }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  await expect(
    notifier.notification({
      content: "the person's words",
      eventId: "evt-send",
      messageId: SEND.messageId,
      nativeAttempt: SEND,
    }),
  ).rejects.toThrow("the Legion inbox refused delivery evt-send")
  // A marked line keeps a receipts connection open only until its answer: a refusal holds
  // nothing, so none stays open.
  await until("every receipts connection closed", () =>
    inbox.receipts.every((socket) => socket.destroyed),
  )
})

test("a marked person's Send answered frame_unrecorded rejects as an unrecorded Send, and the same answer to an unmarked line, or a refusal with no code, rejects as any refusal", async () => {
  const inbox = await bridge(({ id }) =>
    id === "evt-uncoded"
      ? { id, ok: false, error: "Claude Code did not take this delivery" }
      : { id, ok: false, code: "frame_unrecorded", error: "the bridge could not record it" },
  )
  const refusal = (receipts: string | undefined, eventId: string): Promise<unknown> =>
    createInboxNotifier(inbox.path, inbox.path, receipts, inbox)
      .notification({
        content: "the person's words",
        eventId,
        messageId: SEND.messageId,
        nativeAttempt: SEND,
      })
      .then(
        (outcome) => {
          throw new Error(`the inbox answered ${JSON.stringify(outcome)}, not a refusal`)
        },
        (error: unknown) => error,
      )
  const unrecorded = await refusal(inbox.path, "evt-marked")
  expect(unrecorded).toBeInstanceOf(InboxUnrecordedSendError)
  expect(String(unrecorded)).toContain("the bridge could not record it")
  for (const [receipts, eventId] of [
    [undefined, "evt-unmarked"],
    [inbox.path, "evt-uncoded"],
  ] as const) {
    const other = await refusal(receipts, eventId)
    expect(other).toBeInstanceOf(Error)
    expect(other).not.toBeInstanceOf(InboxUnrecordedSendError)
  }
  await until("every receipts connection closed", () =>
    inbox.receipts.every((socket) => socket.destroyed),
  )
})

test("a restarted plugin reopens the receipts connection for the holds its turn state saved, acknowledges their lines, reports the settled one alone, and closes it once none is left", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const { host, saves, settles } = recordingHost([
    ["evt-saved", "uuid-saved"],
    ["evt-refused", "uuid-refused"],
  ])
  notifier.receipts?.bind(host)
  const receipts = await until("the reopened receipts connection", () => inbox.receipts[0])
  send(receipts, { kind: "refused", id: "evt-refused", uuid: "uuid-refused", count: 1 })
  send(receipts, { kind: "settled", id: "evt-saved", uuid: "uuid-saved" })
  await until("the acknowledgements", () => inbox.acks().length === 2)
  await until("the closed receipts connection", () => receipts.closed || receipts.destroyed)
  expect(saves.at(-1)).toEqual([])
  expect(settles).toEqual([["evt-saved", "uuid-saved"]])
})

test("a refused line of a hold no frame holds reports a Stop's withdrawal only where the line says so", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const { host, refusals } = recordingHost([
    ["evt-withdrawn", "uuid-withdrawn"],
    ["evt-refused", "uuid-refused"],
  ])
  notifier.receipts?.bind(host)
  const receipts = await until("the reopened receipts connection", () => inbox.receipts[0])
  send(receipts, {
    kind: "refused",
    id: "evt-withdrawn",
    uuid: "uuid-withdrawn",
    count: 1,
    error: "withdrawn by a stop of turn turn-1",
    withdrawn: true,
  })
  send(receipts, {
    kind: "refused",
    id: "evt-refused",
    uuid: "uuid-refused",
    count: 1,
    error: "Claude Code refused this delivery before it checked its prompt",
  })
  await until("the acknowledgements", () => inbox.acks().length === 2)
  expect(refusals).toEqual([
    [["evt-withdrawn", "uuid-withdrawn"], "withdrawn by a stop of turn turn-1", true],
    [
      ["evt-refused", "uuid-refused"],
      "Claude Code refused this delivery before it checked its prompt",
      false,
    ],
  ])
})

test("a settled line is acknowledged only once the host has saved its take, and one whose save fails comes again on a reopened connection", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const saving: PromiseWithResolvers<void>[] = []
  const { host, takes, settles } = recordingHost([["evt-saved", "uuid-saved"]], {
    saveTake: () => {
      const save = Promise.withResolvers<void>()
      saving.push(save)
      return save.promise
    },
  })
  notifier.receipts?.bind(host)
  const first = await until("the reopened receipts connection", () => inbox.receipts[0])
  send(first, { kind: "settled", id: "evt-saved", uuid: "uuid-saved" })
  await until("the take's first save", () => saving.length === 1)
  saving[0]?.reject(new Error("the disk is full"))
  const second = await until("the receipts connection opened again", () => inbox.receipts[1])
  expect(inbox.acks()).toEqual([])
  send(second, { kind: "settled", id: "evt-saved", uuid: "uuid-saved" })
  await until("the take's second save", () => saving.length === 2)
  expect(inbox.acks()).toEqual([])
  expect(settles).toEqual([])
  saving[1]?.resolve()
  await until("the acknowledgement", () => inbox.acks().length === 1)
  expect(takes).toEqual([
    ["evt-saved", "uuid-saved"],
    ["evt-saved", "uuid-saved"],
  ])
  expect(settles).toEqual([["evt-saved", "uuid-saved"]])
})

// A save that keeps failing leaves its line unacknowledged on each connection, and the receipts
// connection reopens after a wait that doubles from 250 ms with each failure in a row, up to
// 30 s. One line is logged as the failing starts and one as the ack after a save ends it.
test("a save that keeps failing reopens the receipts connection after waits that grow to 30 s, logs the failing once and its end once, and the line is acknowledged once the save succeeds", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  const waits: number[] = []
  const reopens: (() => void)[] = []
  const logs: string[] = []
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, {
    signal: inbox.signal,
    log: (text) => logs.push(text),
    reopenAfter: (reopen, ms) => {
      waits.push(ms)
      reopens.push(reopen)
      return () => undefined
    },
  })
  let failing = true
  const { host, settles } = recordingHost([["evt-saved", "uuid-saved"]], {
    saveTake: async () => {
      if (failing) throw new Error("the disk is full")
    },
  })
  notifier.receipts?.bind(host)
  for (let attempt = 0; attempt < 9; attempt += 1) {
    const socket = await until(`receipts connection ${attempt + 1}`, () => inbox.receipts[attempt])
    send(socket, { kind: "settled", id: "evt-saved", uuid: "uuid-saved" })
    await until(`reopening ${attempt + 1}`, () => waits.length === attempt + 1)
    reopens[attempt]?.()
  }
  expect(waits).toEqual([500, 1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000, 30_000])
  expect(inbox.acks()).toEqual([])
  expect(logs).toHaveLength(1)
  expect(logs[0]).toContain("the disk is full")
  failing = false
  const last = await until("receipts connection 10", () => inbox.receipts[9])
  send(last, { kind: "settled", id: "evt-saved", uuid: "uuid-saved" })
  await until("the acknowledgement", () => inbox.acks().length === 1)
  expect(settles).toEqual([["evt-saved", "uuid-saved"]])
  expect(logs).toHaveLength(2)
  expect(logs[1]).toContain("after 9 failed attempts")
})

test("a frame's settled or refused line is acknowledged only once the hold's end is saved", async () => {
  const inbox = await bridge(({ id }) =>
    id === "evt-taken" || id === "evt-refused"
      ? { id, ok: false, code: "undecided", error: "undecided" }
      : undefined,
  )
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const ending = Promise.withResolvers<void>()
  let gated = false
  const { host } = recordingHost([], { save: () => (gated ? ending.promise : Promise.resolve()) })
  notifier.receipts?.bind(host)
  const taken = held(await notifier.notification({ content: "a", eventId: "evt-taken" }))
  const refused = held(await notifier.notification({ content: "b", eventId: "evt-refused" }))
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  const uuidOf = (id: string) => inbox.deliveries(id)[0]?.uuid
  gated = true
  send(receipts, { kind: "settled", id: "evt-taken", uuid: uuidOf("evt-taken") })
  send(receipts, {
    kind: "refused",
    id: "evt-refused",
    uuid: uuidOf("evt-refused"),
    count: 1,
    error: "Claude Code did not take this delivery",
  })
  await settled("the take", taken.decided)
  await expect(refused.decided).rejects.toThrow("Claude Code did not take this delivery")
  // A line of no hold changes nothing and is acknowledged at once, after any ack written before
  // it on this connection.
  send(receipts, { kind: "settled", id: "evt-unknown", uuid: "uuid-unknown" })
  await until("the ack of the line of no hold", () => inbox.acks().length > 0)
  expect(inbox.acks().map(({ id }) => id)).toEqual(["evt-unknown"])
  ending.resolve()
  await until("the acknowledgements", () => inbox.acks().length === 3)
})

test("the host saves each hold as it begins, and the list without it once it ends", async () => {
  const answers: Record<string, object> = {
    "evt-undecided": { ok: false, code: "undecided", error: "undecided" },
    "evt-unrecorded": { ok: false, code: "take_unrecorded", error: "unrecorded" },
  }
  const inbox = await bridge(({ id }) => {
    const answer = answers[id]
    return answer === undefined ? undefined : { id, ...answer }
  })
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const { host, saves, settles } = recordingHost()
  notifier.receipts?.bind(host)
  const undecided = held(await notifier.notification({ content: "a", eventId: "evt-undecided" }))
  const unrecorded = held(
    await notifier.notification({
      content: "the person's words",
      eventId: "evt-unrecorded",
      messageId: SEND.messageId,
      nativeAttempt: SEND,
    }),
  )
  expect(saves.at(-1)?.map(([id]) => id)).toEqual(["evt-undecided", "evt-unrecorded"])
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  const uuidOf = (id: string) => inbox.deliveries(id)[0]?.uuid
  send(receipts, { kind: "settled", id: "evt-unrecorded", uuid: uuidOf("evt-unrecorded") })
  await settled("the unrecorded Send's take", unrecorded.decided)
  expect(saves.at(-1)?.map(([id]) => id)).toEqual(["evt-undecided"])
  send(receipts, { kind: "settled", id: "evt-undecided", uuid: uuidOf("evt-undecided") })
  await settled("the undecided delivery's take", undecided.decided)
  expect(saves.at(-1)).toEqual([])
  // Each hold a frame of this process holds reports its take through that frame alone.
  expect(settles).toEqual([])
})

// The bridge sends a settled line of every take of a person's Send's line, a take it answers
// taken among them, and only that line proves the write where Claude Code reports no row of it.
test("a person's Send answered taken is watched for the bridge's settled line of its take, which the host saves and reports settled, and an agent's line answered taken is not watched", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const { host, saves, takes, settles } = recordingHost()
  notifier.receipts?.bind(host)
  expect(await notifier.notification({ content: "agent", eventId: "evt-agent" })).toBe("taken")
  expect(saves).toEqual([])
  expect(
    await notifier.notification({
      content: "the person's words",
      eventId: "evt-send",
      messageId: SEND.messageId,
      nativeAttempt: SEND,
    }),
  ).toBe("taken")
  const uuid = inbox.deliveries("evt-send")[0]?.uuid
  if (uuid === undefined) throw new Error("no line of the Send reached the bridge")
  expect(saves).toEqual([[["evt-send", uuid]]])
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  send(receipts, { kind: "settled", id: "evt-send", uuid })
  await until("the acknowledgement", () => inbox.acks().length === 1)
  expect(takes).toEqual([["evt-send", uuid]])
  expect(settles).toEqual([["evt-send", uuid]])
  expect(saves.at(-1)).toEqual([])
  await until("the closed receipts connection", () => receipts.closed || receipts.destroyed)
})

// A Send this session accepted as its user's turn is marked handoff_record, so the bridge hands it
// to Claude Code only once its handoff is recorded in Dispatch; a card, which no accept reserved,
// and an agent's message are not. The receipts connection lists handoff among what it reads.
test("a line of a Send this session accepted is marked handoff_record, and a card's line is not", async () => {
  const inbox = await bridge(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  notifier.receipts?.bind(recordingHost().host)
  await notifier.notification({
    content: "the person's words",
    eventId: "evt-send",
    messageId: SEND.messageId,
    nativeAttempt: SEND,
  })
  await notifier.notification({ content: "a card", eventId: "evt-card", messageId: SEND.messageId })
  await notifier.notification({ content: "an agent's message", eventId: "evt-agent" })
  expect(inbox.deliveries("evt-send")[0]?.handoff_record).toBe(true)
  expect(inbox.deliveries("evt-card")[0]?.handoff_record).toBeUndefined()
  expect(inbox.deliveries("evt-agent")[0]?.handoff_record).toBeUndefined()
  const opening = await until("the receipts opening line", () =>
    inbox.lines.find((line) => line.kind === "receipts"),
  )
  expect(opening.reads).toContain("handoff")
})

// The bridge's handoff line is acknowledged only once the host recorded the handoff in Dispatch.
// A host that rejects, as one whose save fails, sends no ack and reopens the receipts connection,
// where the bridge sends the line again, and that line is acknowledged once the record is taken.
test("a handoff line is acknowledged only once its handoff is recorded, and one whose record fails comes again on the reopened connection", async () => {
  const inbox = await bridge(() => undefined)
  const waits: number[] = []
  const reopens: (() => void)[] = []
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, {
    signal: inbox.signal,
    reopenAfter: (reopen, ms) => {
      waits.push(ms)
      reopens.push(reopen)
      return () => undefined
    },
  })
  const recording = Promise.withResolvers<undefined>()
  let calls = 0
  const { host, handoffs } = recordingHost([["evt-saved", "uuid-saved"]], {
    handedOver: () => {
      calls += 1
      return calls === 1
        ? Promise.reject(new Error("Dispatch is not answering"))
        : recording.promise
    },
  })
  notifier.receipts?.bind(host)
  const first = await until("the receipts connection", () => inbox.receipts[0])
  send(first, { kind: "handoff", id: "evt-send", uuid: "uuid-send" })
  await until("the failed record's reopening", () => waits.length === 1)
  expect(handoffs).toEqual([["evt-send", "uuid-send"]])
  expect(inbox.acks()).toEqual([])
  reopens[0]?.()
  const second = await until("the reopened receipts connection", () => inbox.receipts[1])
  send(second, { kind: "handoff", id: "evt-send", uuid: "uuid-send" })
  await until("the second record", () => handoffs.length === 2)
  expect(inbox.acks()).toEqual([])
  recording.resolve(undefined)
  await until("the acknowledgement", () => inbox.acks().length === 1)
  expect(inbox.acks()[0]).toMatchObject({ id: "evt-send", uuid: "uuid-send", of: "handoff" })
})

// Where Dispatch refused a Send's handoff record for good, its handoff line is acknowledged as
// refused, in place of the handoff ack, so the bridge retires it and Claude Code never gets it.
// Control: the plain handoff ack.
test("a handoff line whose record Dispatch refused for good is acknowledged handoff_refused, never with the handoff ack", async () => {
  const inbox = await bridge(() => undefined)
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const { host, handoffs } = recordingHost([["evt-saved", "uuid-saved"]], {
    handedOver: async () => "refused",
  })
  notifier.receipts?.bind(host)
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  send(receipts, { kind: "handoff", id: "evt-send", uuid: "uuid-send" })
  await until("the acknowledgement", () => inbox.acks().length > 0)
  expect(handoffs).toEqual([["evt-send", "uuid-send"]])
  expect(inbox.acks()).toEqual([
    { kind: "ack", id: "evt-send", uuid: "uuid-send", of: "handoff_refused" },
  ])
})

/** A notifier on `inbox` whose waits before a handoff record is asked again are listed in `waits`
 *  and tried only when the row fires `retries`, and whose reopenings of the receipts connection are
 *  listed in `reopens` and never made. */
function handoffNotifier(inbox: Awaited<ReturnType<typeof bridge>>) {
  const waits: number[] = []
  const retries: (() => void)[] = []
  const reopens: number[] = []
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, {
    signal: inbox.signal,
    reopenAfter: (_reopen, ms) => {
      reopens.push(ms)
      return () => undefined
    },
    retryHandoffAfter: (retry, ms) => {
      waits.push(ms)
      retries.push(retry)
      return () => undefined
    },
  })
  return { notifier, waits, retries, reopens }
}

// While Dispatch does not take a Send's handoff record, the host answers the bridge's handoff line
// `wait`: the line's ack stays pending and the record is asked again on the retry timer, with the
// receipts connection kept open, so another line on it keeps its ack, and the handoff ack comes on
// that same connection once the record is taken. Control: today's teardown, which ends the
// connection at a record not taken.
test("a handoff line whose record waits keeps the receipts connection open across its tries, another line on it is acknowledged, and its ack comes on that connection", async () => {
  const inbox = await bridge(() => undefined)
  const { notifier, retries, reopens } = handoffNotifier(inbox)
  const answers: ("wait" | undefined)[] = ["wait", "wait", undefined]
  const { host, handoffs } = recordingHost([["evt-saved", "uuid-saved"]], {
    handedOver: async () => answers.shift(),
  })
  notifier.receipts?.bind(host)
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  send(receipts, { kind: "handoff", id: "evt-send", uuid: "uuid-send" })
  await until(
    "the record's next try, its ack, or a reopening",
    () => retries.length > 0 || inbox.acks().length > 0 || reopens.length > 0,
  )
  expect(reopens).toEqual([])
  expect(inbox.acks()).toEqual([])
  send(receipts, { kind: "taken", id: "evt-other", uuid: "uuid-other" })
  await until("the other line's acknowledgement", () => inbox.acks().length > 0)
  expect(inbox.acks()).toEqual([{ kind: "ack", id: "evt-other", uuid: "uuid-other", of: "taken" }])
  for (const tries of [2, 3]) {
    for (const retry of retries.splice(0)) retry()
    await until("the record asked again", () => handoffs.length === tries)
  }
  await until("the handoff line's acknowledgement", () => inbox.acks().length === 2)
  expect(inbox.acks()[1]).toEqual({ kind: "ack", id: "evt-send", uuid: "uuid-send", of: "handoff" })
  expect(inbox.receipts).toHaveLength(1)
  expect(receipts.destroyed).toBe(false)
  expect(reopens).toEqual([])
})

// The tries of a handoff record that waits are 1 s apart, then twice the wait before, up to 30 s.
test("a handoff line whose record waits is asked again after 1 s, each wait doubling up to 30 s", async () => {
  const inbox = await bridge(() => undefined)
  const { notifier, waits, retries, reopens } = handoffNotifier(inbox)
  const { host, handoffs } = recordingHost([["evt-saved", "uuid-saved"]], {
    handedOver: async () => (handoffs.length <= 7 ? "wait" : undefined),
  })
  notifier.receipts?.bind(host)
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  send(receipts, { kind: "handoff", id: "evt-send", uuid: "uuid-send" })
  for (let tries = 1; tries <= 7; tries += 1) {
    await until(
      "the record's next try, its ack, or a reopening",
      () => retries.length > 0 || inbox.acks().length > 0 || reopens.length > 0,
    )
    expect(retries).toHaveLength(1)
    for (const retry of retries.splice(0)) retry()
    await until("the record asked again", () => handoffs.length === tries + 1)
  }
  await until("the handoff line's acknowledgement", () => inbox.acks().length > 0)
  expect(waits).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000])
})

// A transcript_unread line that carries the bridge's report of the take hands that report to the
// host, which posts it as the attempt's taken receipt in place of the cannot-tell reply.
test("a transcript_unread line hands the host the bridge's report of the take it carries", async () => {
  const inbox = await bridge(() => undefined)
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const { host, unreads } = recordingHost([
    ["evt-taken", "uuid-taken"],
    ["evt-unread", "uuid-unread"],
  ])
  notifier.receipts?.bind(host)
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  const taken: InboxTakenReport = {
    reason: "turn_incomplete",
    tool_record: "named",
    tools: ["Bash"],
    history_lost: true,
  }
  send(receipts, {
    kind: "transcript_unread",
    id: "evt-taken",
    uuid: "uuid-taken",
    error: "no row",
    taken,
  })
  send(receipts, {
    kind: "transcript_unread",
    id: "evt-unread",
    uuid: "uuid-unread",
    error: "no row",
  })
  await until("both lines taken", () => unreads.length === 2)
  expect(unreads).toEqual([
    [["evt-taken", "uuid-taken"], "no row", taken],
    [["evt-unread", "uuid-unread"], "no row", undefined],
  ])
})

// The bridge's taken line carries its report of a take that evidence other than the Send's row
// proved after the Send's transcript_unread answer or line went out. The host posts it over the
// cannot-tell reply, so the taken line of a hold whose transcript_unread line was read before it
// goes to the host only once what that line changes is saved, as a settled line waits for it.
test("a taken line hands the host the bridge's report of the take once the transcript_unread line read before it on its hold is saved", async () => {
  const inbox = await bridge(() => undefined)
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
  const events: string[] = []
  const unreadSaved = Promise.withResolvers<void>()
  const { host, takens } = recordingHost([["evt-send", "uuid-send"]], {
    unread: async () => {
      events.push("transcript_unread")
      await unreadSaved.promise
      events.push("transcript_unread saved")
    },
    taken: async () => {
      events.push("taken")
    },
  })
  notifier.receipts?.bind(host)
  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  send(receipts, { kind: "transcript_unread", id: "evt-send", uuid: "uuid-send", error: "no row" })
  send(receipts, {
    kind: "taken",
    id: "evt-send",
    uuid: "uuid-send",
    taken: { reason: "row_unsaved" },
  })
  await until("the transcript_unread line taken", () => events.length > 0)
  unreadSaved.resolve()
  await until("both acknowledgements", () => inbox.acks().length === 2)
  expect(events).toEqual(["transcript_unread", "transcript_unread saved", "taken"])
  expect(takens).toEqual([[["evt-send", "uuid-send"], { reason: "row_unsaved" }]])
  expect(inbox.acks()).toEqual([
    { kind: "ack", id: "evt-send", uuid: "uuid-send", of: "transcript_unread" },
    { kind: "ack", id: "evt-send", uuid: "uuid-send", of: "taken" },
  ])
})

// A taken line names nothing to post where this session keeps no hold of it, as where the settled
// line of its take ended the watch, or where its report is one Dispatch would refuse, which reads
// as none: it is acknowledged, so the bridge sends it no more, and the host hears nothing of it.
for (const [what, line] of [
  ["of no hold here", { id: "evt-gone", uuid: "uuid-gone", taken: { reason: "row_unsaved" } }],
  [
    "whose report Dispatch would refuse",
    { id: "evt-send", uuid: "uuid-send", taken: { reason: "row_lost" } },
  ],
] as const) {
  test(`a taken line ${what} is acknowledged and hands the host nothing`, async () => {
    const inbox = await bridge(() => undefined)
    const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, inbox)
    const { host, takens } = recordingHost([["evt-send", "uuid-send"]])
    notifier.receipts?.bind(host)
    send(await until("the receipts connection", () => inbox.receipts[0]), {
      kind: "taken",
      ...line,
    })
    await until("the acknowledgement", () => inbox.acks().length === 1)
    expect(inbox.acks()).toEqual([{ kind: "ack", id: line.id, uuid: line.uuid, of: "taken" }])
    expect(takens).toEqual([])
  })
}

// The bridge owes a taken line until its ack and sends it again on each new receipts connection
// meanwhile, so the line is acknowledged only once the host has posted its report. A post that
// fails sends no ack and reopens the connection, where the bridge sends the line again, and that
// line is acknowledged once the host has posted it.
test("a taken line is acknowledged only once the host has taken its report, and one the host fails to take comes again on the reopened connection", async () => {
  const inbox = await bridge(() => undefined)
  const waits: number[] = []
  const reopens: (() => void)[] = []
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, {
    signal: inbox.signal,
    reopenAfter: (reopen, ms) => {
      waits.push(ms)
      reopens.push(reopen)
      return () => undefined
    },
  })
  const posting = Promise.withResolvers<void>()
  let calls = 0
  const { host, takens } = recordingHost([["evt-send", "uuid-send"]], {
    taken: () => {
      calls += 1
      return calls === 1 ? Promise.reject(new Error("Dispatch is not answering")) : posting.promise
    },
  })
  notifier.receipts?.bind(host)
  const line = {
    kind: "taken",
    id: "evt-send",
    uuid: "uuid-send",
    taken: { reason: "row_unsaved" },
  }
  send(await until("the receipts connection", () => inbox.receipts[0]), line)
  await until("the failed post's reopening", () => waits.length === 1)
  expect(inbox.acks()).toEqual([])
  reopens[0]?.()
  send(await until("the reopened receipts connection", () => inbox.receipts[1]), line)
  await until("the second post", () => takens.length === 2)
  expect(inbox.acks()).toEqual([])
  posting.resolve()
  await until("the acknowledgement", () => inbox.acks().length === 1)
  expect(inbox.acks()).toEqual([{ kind: "ack", id: "evt-send", uuid: "uuid-send", of: "taken" }])
})

// The bridge's hold of this session's lines runs from the first line it holds unanswered to the end
// of the last one, and its start goes to the turn state with the held lines. A person's Send the
// bridge answered taken is watched, and holds nothing. Once no line is held the span ends, though a
// watch remains: the gap until the next hold is held by none, and the span that ended still covers
// what it covered.
test("the bridge's hold of this session's lines runs from the first line it holds to the end of the last, is saved with them, and a watched Send is none", async () => {
  const answers: Record<string, object> = {
    "evt-undecided": { ok: false, code: "undecided", error: "undecided" },
    "evt-unrecorded": {
      ok: false,
      code: "frame_unrecorded",
      error: "the journal cannot be opened",
    },
    "evt-later": { ok: false, code: "undecided", error: "undecided" },
    "evt-send": { ok: true },
  }
  const inbox = await bridge(({ id }) => {
    const answer = answers[id]
    return answer === undefined ? undefined : { id, ...answer }
  })
  let clock = 1_000
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, {
    signal: inbox.signal,
    now: () => clock,
  })
  const { host, heldSaves } = recordingHost()
  notifier.receipts?.bind(host)
  expect(notifier.receipts?.heldThrough(1_000, 1_000)).toBe(false)

  const undecided = held(await notifier.notification({ content: "a", eventId: "evt-undecided" }))
  clock = 2_000
  const unrecorded = held(await notifier.notification({ content: "b", eventId: "evt-unrecorded" }))
  const uuidOf = (id: string) => inbox.deliveries(id)[0]?.uuid ?? ""
  expect(notifier.receipts?.heldThrough(1_000, 2_000)).toBe(true)
  expect(notifier.receipts?.heldThrough(999, 2_000)).toBe(false)
  expect(heldSaves.at(-1)).toEqual({
    since: 1_000,
    lines: [
      ["evt-undecided", uuidOf("evt-undecided")],
      ["evt-unrecorded", uuidOf("evt-unrecorded")],
    ],
  })

  clock = 2_500
  expect(
    await notifier.notification({
      content: "the person's words",
      eventId: "evt-send",
      messageId: SEND.messageId,
      nativeAttempt: SEND,
    }),
  ).toBe("taken")
  expect(notifier.receipts?.heldThrough(1_000, 2_500)).toBe(true)
  expect(heldSaves.at(-1)?.lines.map(([id]) => id)).toEqual(["evt-undecided", "evt-unrecorded"])

  const receipts = await until("the receipts connection", () => inbox.receipts[0])
  clock = 3_000
  send(receipts, { kind: "settled", id: "evt-undecided", uuid: uuidOf("evt-undecided") })
  await settled("the undecided line's take", undecided.decided)
  expect(notifier.receipts?.heldThrough(1_000, 3_000)).toBe(true)
  send(receipts, { kind: "settled", id: "evt-unrecorded", uuid: uuidOf("evt-unrecorded") })
  await settled("the unrecorded line's take", unrecorded.decided)
  clock = 4_000
  expect(notifier.receipts?.heldThrough(1_000, 3_000)).toBe(true)
  expect(notifier.receipts?.heldThrough(1_000, 4_000)).toBe(false)
  expect(heldSaves.at(-1)).toBeUndefined()

  clock = 5_000
  held(await notifier.notification({ content: "c", eventId: "evt-later" }))
  expect(notifier.receipts?.heldThrough(5_000, 5_000)).toBe(true)
  expect(notifier.receipts?.heldThrough(3_000, 5_000)).toBe(false)
  expect(notifier.receipts?.heldThrough(1_000, 3_000)).toBe(true)
})

// A restarted plugin restores its saved holds: those its record shows held keep the span's saved
// start through the restart, and a restored watch is no hold. Once the last held line ends, the
// span ends, whatever watch remains.
test("a restarted plugin keeps the span its saved record gives for the lines it restores as held, and a restored watch holds none", async () => {
  const inbox = await bridge(() => undefined)
  let clock = 9_000
  const notifier = createInboxNotifier(inbox.path, inbox.path, inbox.path, {
    signal: inbox.signal,
    now: () => clock,
  })
  const { host } = recordingHost(
    [
      ["evt-held", "uuid-held"],
      ["evt-watched", "uuid-watched"],
    ],
    { savedHeld: { since: 100, lines: [["evt-held", "uuid-held"]] } },
  )
  notifier.receipts?.bind(host)
  expect(notifier.receipts?.heldThrough(100, 9_000)).toBe(true)
  expect(notifier.receipts?.heldThrough(99, 9_000)).toBe(false)
  const receipts = await until("the reopened receipts connection", () => inbox.receipts[0])
  clock = 9_500
  send(receipts, { kind: "settled", id: "evt-held", uuid: "uuid-held" })
  await until("the acknowledgement", () => inbox.acks().length === 1)
  clock = 10_000
  expect(notifier.receipts?.heldThrough(100, 9_500)).toBe(true)
  expect(notifier.receipts?.heldThrough(100, 10_000)).toBe(false)

  const watched = await bridge(() => undefined)
  const restarted = createInboxNotifier(watched.path, watched.path, watched.path, {
    signal: watched.signal,
    now: () => 9_000,
  })
  restarted.receipts?.bind(recordingHost([["evt-watched", "uuid-watched"]]).host)
  expect(restarted.receipts?.heldThrough(0, 9_000)).toBe(false)
})
