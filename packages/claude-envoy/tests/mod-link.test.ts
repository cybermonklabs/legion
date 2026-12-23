import { afterEach, expect, jest, test } from "bun:test"
import { readFileSync } from "node:fs"
import { chmod, mkdir, rename, rm, stat } from "node:fs/promises"
import { request as httpRequest } from "node:http"
import { createServer, type Server, type Socket } from "node:net"
import { basename, dirname, join } from "node:path"
import { type DeliveryReplyArgs, renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { realTimeDeadline } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled, timeLeft } from "@legion/test-fixtures/wait"
import {
  MOD_HEALTH_MARKER,
  MOD_INBOX_HEADER,
  MOD_INBOX_VARIABLE,
  MOD_INSTANCE_HEADER,
  MOD_POLL_HOLD_MS,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_STATUS_TAKEN,
  type ModConfigRow,
  type ModEvent,
  type ModRequest,
  type ModResult,
  modSocketPath,
} from "../hooks/mod-protocol"
import {
  MOD_POLL_HOLD_VARIABLE,
  type ModLink,
  ModRequestNotSentError,
  recordState,
  startModLink,
  writeClass,
} from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"

const scratch: string[] = []
const links: ModLink[] = []
afterEach(async () => {
  // A row that holds Bun's fake clock and is ended by the command's guard never reaches its own
  // `finally`, so the real clock comes back here too, before its link closes.
  jest.useRealTimers()
  for (const link of links.splice(0)) await link.close()
  for (const dir of scratch.splice(0)) await rm(dir, { recursive: true, force: true })
})

/** A scratch directory to put sockets in, made where a mod socket under it stays inside its bound
 *  (`modSocketScratch`). */
async function directory(): Promise<string> {
  const dir = await modSocketScratch("mod-")
  scratch.push(dir)
  return dir
}

/** A link on `sessionId`, closed after the test; `warn` takes what it says about a second mod. */
async function start(
  dir: string,
  sessionId: string,
  warn?: (text: string) => void,
): Promise<ModLink> {
  const link = await startModLink({
    sessionId,
    env: { XDG_RUNTIME_DIR: dir },
    ...(warn === undefined ? {} : { warn }),
  })
  links.push(link)
  return link
}

interface Answer {
  readonly status: number
  readonly body: unknown
}

/** One request over the socket, as the mod's `$.http.fetch({ socketPath })` makes it: a fresh
 *  connection each time, as the host's own client does while another request is in flight.
 *  `instance` is the mod instance it is sent as; a call that names none claims nothing. `inbox` is
 *  the Legion bridge inbox the mod's Claude Code names, sent where given. */
function call(
  socketPath: string,
  method: string,
  path: string,
  body?: unknown,
  instance?: string,
  inbox?: string,
): Promise<Answer> {
  const { promise, resolve, reject } = Promise.withResolvers<Answer>()
  const text = body === undefined ? undefined : JSON.stringify(body)
  const sent = httpRequest(
    {
      socketPath,
      path,
      method,
      headers: {
        host: "claude-envoy",
        ...(text === undefined ? {} : { "content-type": "application/json" }),
        ...(instance === undefined ? {} : { [MOD_INSTANCE_HEADER]: instance }),
        ...(inbox === undefined ? {} : { [MOD_INBOX_HEADER]: inbox }),
      },
    },
    (response) => {
      let answer = ""
      response.setEncoding("utf8")
      response.on("data", (chunk: string) => {
        answer += chunk
      })
      response.on("end", () => {
        try {
          resolve({ status: response.statusCode ?? 0, body: JSON.parse(answer) })
        } catch {
          resolve({ status: response.statusCode ?? 0, body: answer })
        }
      })
    },
  )
  sent.on("error", reject)
  sent.end(text)
  return promise
}

function polled(answer: Answer): readonly ModRequest[] {
  const { body } = answer
  if (typeof body !== "object" || body === null || !("requests" in body)) return []
  const { requests } = body
  return Array.isArray(requests) ? (requests as ModRequest[]) : []
}

async function readEvents(link: ModLink, count: number): Promise<ModEvent[]> {
  const read: ModEvent[] = []
  while (read.length < count) {
    const next = await link.events.next()
    if (next.done === true) break
    read.push(next.value)
  }
  return read
}

/** Wait until the link counts as connected, which `connected()` reports: while it holds a poll,
 *  and for `MOD_POLL_HOLD_MS * 2` after the last poll or events post it heard (`heard`; a results
 *  post does not count). On a link no mod has posted to yet, that is the moment the first poll
 *  arrives; on one a mod polled or posted events to just before, it is at once, and says nothing
 *  of a poll sent since. */
async function untilPolled(link: ModLink): Promise<void> {
  while (!link.connected()) await Bun.sleep(5)
}

/** A socket file with nothing behind it, as a server killed before it could unlink one leaves: a
 *  listener is bound elsewhere and its socket renamed onto `path`, so the close that follows
 *  unlinks the name it was given and leaves this one standing. */
async function staleSocket(path: string): Promise<void> {
  const server: Server = createServer()
  const bound = `${path}.bound`
  const listening = Promise.withResolvers<void>()
  server.listen(bound, () => listening.resolve())
  await listening.promise
  await rename(bound, path)
  const closed = Promise.withResolvers<void>()
  server.close(() => closed.resolve())
  await closed.promise
}

/** A process that holds `path` and answers whatever connects with `head`, then with `filler` one
 *  byte every 200 ms, never ending the answer. `trickled` counts the filler bytes it has sent. */
async function tricklingHolder(
  path: string,
  head: string,
  filler: string,
): Promise<{ readonly trickled: () => number; readonly close: () => Promise<void> }> {
  let trickled = 0
  const sockets = new Set<Socket>()
  const server: Server = createServer((socket) => {
    sockets.add(socket)
    socket.on("error", () => undefined)
    socket.write(head)
    const timer = setInterval(() => {
      if (socket.destroyed) return
      socket.write(filler)
      trickled += 1
    }, 200)
    socket.on("close", () => clearInterval(timer))
  })
  const listening = Promise.withResolvers<void>()
  server.listen(path, () => listening.resolve())
  await listening.promise
  return {
    trickled: () => trickled,
    close: async () => {
      for (const socket of sockets) socket.destroy()
      const closed = Promise.withResolvers<void>()
      server.close(() => closed.resolve())
      await closed.promise
    },
  }
}

/** The message a request rejects with, read as the request is made: a rejection nothing is
 *  listening for yet fails the test run on its own. */
function rejection(answered: Promise<unknown>): Promise<string> {
  return answered.then(
    (value) => `resolved with ${JSON.stringify(value)}`,
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
}

/** What a promise came to: the value it resolved with, or the error it rejected with, as thrown. */
type Outcome<T> = { readonly value: T } | { readonly error: unknown }

/** The outcome of `pending`, read as it is made, as {@link rejection} reads a request's: a
 *  rejection nothing is listening for yet fails the test run on its own, so a row that fails, or
 *  closes its link, before it reads `pending` leaves none behind. */
function outcome<T>(pending: Promise<T>): Promise<Outcome<T>> {
  return pending.then(
    (value) => ({ value }),
    (error: unknown) => ({ error }),
  )
}

/** The value `result` holds, or the error it holds, thrown again as it was. */
function unwrap<T>(result: Outcome<T>): T {
  if ("error" in result) throw result.error
  return result.value
}

/**
 * Resolves as `pending` does, or fails once the row's deadline has passed in real time, naming
 * `what` and whether `link` counts as connected. It is the wait of a row that holds Bun's fake
 * clock, under which the shared wait refuses to start and no timer of the row's runs: the deadline
 * is the one the row-deadline preload armed in real time (`realTimeDeadline`), so a wait that never
 * ends fails by name before Bun's guard ends the row.
 */
async function beforeTheRowsDeadline<T>(
  what: string,
  link: ModLink,
  pending: Promise<T>,
): Promise<T> {
  const deadline = realTimeDeadline(what)
  const came = await Promise.race([
    pending.then((value) => ({ value })),
    deadline.reached.then(() => undefined),
  ])
  if (came !== undefined) return came.value
  throw new Error(
    `${what} had not happened by the row's deadline, ${deadline.source}, with the fake clock held; the link's connected() is ${link.connected()}`,
  )
}

/**
 * Runs `body` with the mod's first poll of a fresh `link` held on Bun's fake clock, and answers
 * what `body` answered. `body` is handed that poll's outcome, read the moment the poll is sent. The
 * poll is real HTTP over the link's socket; the hold the link arms for it is a timer of the fake
 * clock, which only the row moves. A row that reads the poll once real timers are back has `body`
 * hand it back inside an object, `{ poll: sent }`: this ends with `return await body(poll)`, and
 * an async function awaits a promise it returns bare, so a body that returned the held poll
 * itself would wait on it while the fake clock stands still.
 *
 * The fake clock starts at the real time read just before it, so the link takes its fresh
 * `lastPollAt` of 0 as long past and reports the poll's arrival (`onConnected`), which this
 * listens for from before the poll is sent. The wait for the arrival ends at the row's deadline
 * (`beforeTheRowsDeadline`). A poll that comes back, or fails, before the link reports it fails the
 * wait at once, with what it came back with or with its own error. Real timers come back however
 * this ends. The link has no way to take a listener off, so the one this adds stops acting once
 * this returns.
 */
async function onHeldPoll<T>(
  link: ModLink,
  body: (poll: Promise<Outcome<Answer>>) => T | Promise<T>,
): Promise<T> {
  const heard = Promise.withResolvers<void>()
  let listening = true
  link.onConnected(() => {
    if (listening) heard.resolve()
  })
  const epoch = Date.now()
  jest.useFakeTimers({ now: epoch })
  try {
    const poll = outcome(call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
    const early = await beforeTheRowsDeadline(
      "the link to hear the mod's first poll",
      link,
      Promise.race([heard.promise.then(() => undefined), poll]),
    )
    if (early !== undefined)
      throw new Error(
        `the mod's first poll came back before the link reported it: ${JSON.stringify(unwrap(early))}`,
      )
    return await body(poll)
  } finally {
    listening = false
    jest.useRealTimers()
  }
}

test("binds the path the mod computes, answers the liveness marker, and keeps the socket private", async () => {
  const dir = await directory()
  const link = await start(dir, "s1")
  expect(link.socketPath.startsWith(join(dir, "claude-envoy/"))).toBe(true)
  expect(modSocketPath("s1", { XDG_RUNTIME_DIR: dir })).toBe(link.socketPath)
  expect(await call(link.socketPath, "GET", MOD_ROUTE_HEALTH)).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
  expect((await stat(link.socketPath)).mode & 0o777).toBe(0o600)
  // The socket is only as private as the directory it sits in: another user who can write that
  // directory binds the path first and reads the conversation (INFRA-1026 review).
  expect((await stat(dirname(link.socketPath))).mode & 0o777).toBe(0o700)
})

// A Legion pane under tmux names `<state_dir>/claude/<claim token>` as its CLAUDE_CONFIG_DIR, and
// gets no run directory under a pane user: once its state directory and claim token together pass
// 54 bytes, the socket path under it passes the bound, and the link must still bind where the mod
// will look.
test("a configuration directory too deep for its socket links under the home's .claude, says where, and carries the mod's rows", async () => {
  const home = await modSocketScratch("home-", "HOME")
  scratch.push(home)
  const env = { CLAUDE_CONFIG_DIR: join(home, "c".repeat(100)), HOME: home }
  const warned: string[] = []
  const link = await startModLink({ sessionId: "deep", env, warn: (text) => warned.push(text) })
  links.push(link)
  expect(dirname(link.socketPath)).toBe(join(home, ".claude", "claude-envoy"))
  expect(modSocketPath("deep", env)).toBe(link.socketPath)
  const passedOver = join(env.CLAUDE_CONFIG_DIR, "claude-envoy", basename(link.socketPath))
  expect(warned).toHaveLength(1)
  expect(warned[0]).toContain(link.socketPath)
  expect(warned[0]).toContain(`${passedOver} (${Buffer.byteLength(passedOver)} bytes)`)
  const row: ModEvent = {
    kind: "append",
    uuid: "row-deep",
    door: "prompt",
    origin: { kind: "plugin", name: "claude-envoy", asUser: true },
    message: { type: "user", role: "user", content: [{ type: "text", text: "a person's Send" }] },
  }
  expect(await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: [row] })).toEqual({
    status: 200,
    body: { ok: true },
  })
  expect(await readEvents(link, 1)).toEqual([row])
})

test("a configuration directory whose socket fits keeps it there, and says nothing", async () => {
  const config = await directory()
  const env = { CLAUDE_CONFIG_DIR: config, HOME: "/home/kim" }
  const warned: string[] = []
  const link = await startModLink({ sessionId: "fits", env, warn: (text) => warned.push(text) })
  links.push(link)
  expect(dirname(link.socketPath)).toBe(join(config, "claude-envoy"))
  expect(modSocketPath("fits", env)).toBe(link.socketPath)
  expect(warned).toEqual([])
})

test("refuses a socket directory another user could use, rather than binding in it", async () => {
  const dir = await directory()
  const path = sessionModSocket("open", { XDG_RUNTIME_DIR: dir })
  await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  await chmod(dirname(path), 0o755)
  await expect(startModLink({ sessionId: "open", env: { XDG_RUNTIME_DIR: dir } })).rejects.toThrow(
    `${dirname(path)} is mode 755`,
  )
  expect(await stat(path).catch(() => undefined)).toBeUndefined()
})

test("takes over a socket a dead server left behind", async () => {
  const dir = await directory()
  const path = sessionModSocket("s2", { XDG_RUNTIME_DIR: dir })
  await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  await staleSocket(path)
  expect((await stat(path)).isSocket()).toBe(true)
  const link = await start(dir, "s2")
  expect(link.socketPath).toBe(path)
  expect(await call(path, "GET", MOD_ROUTE_HEALTH)).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
})

// A process that holds the socket's path and answers the probe a byte at a time resets an idle
// timeout with every byte, so the link takes the path only because the whole probe has a limit.
// It runs on the real clock: the defect is bytes spaced out in real time, which a probe held on
// Bun's fake clock would never see time pass between. The probe gives up after a second; five
// leave room for a loaded host and stay far inside the half minute the mod spends looking for the
// socket.
const TRICKLED_PROBE_BOUND_MS = 5_000
for (const [answer, head, filler] of [
  ["its status line and headers a byte at a time", "HTTP/1.1 200 OK\r\nx-pad: ", "a"],
  [
    "its body a byte at a time, never ending it",
    "HTTP/1.1 200 OK\r\ncontent-type: application/json\r\n\r\n",
    " ",
  ],
] as const) {
  test(`takes over a socket whose holder answers the probe with ${answer}, within ${TRICKLED_PROBE_BOUND_MS} ms`, async () => {
    const dir = await directory()
    const path = sessionModSocket("trickled", { XDG_RUNTIME_DIR: dir })
    await mkdir(dirname(path), { recursive: true, mode: 0o700 })
    const holder = await tricklingHolder(path, head, filler)
    try {
      const started = performance.now()
      const link = unwrap(
        await settled(
          "the link to take the path from a holder that trickles its answer",
          outcome(start(dir, "trickled")),
        ),
      )
      expect(performance.now() - started).toBeLessThan(TRICKLED_PROBE_BOUND_MS)
      expect(holder.trickled()).toBeGreaterThan(1)
      expect(link.socketPath).toBe(path)
      expect(await call(path, "GET", MOD_ROUTE_HEALTH)).toEqual({
        status: 200,
        body: { link: MOD_HEALTH_MARKER },
      })
    } finally {
      await holder.close()
    }
  })
}

test("refuses a socket a live link already answers, and leaves that link serving", async () => {
  const dir = await directory()
  const first = await start(dir, "s3")
  await expect(startModLink({ sessionId: "s3", env: { XDG_RUNTIME_DIR: dir } })).rejects.toThrow(
    `another claude-envoy server already serves this session at ${first.socketPath}`,
  )
  expect(await call(first.socketPath, "GET", MOD_ROUTE_HEALTH)).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
})

test("a request is handed to the next poll and resolves with the value the mod answers", async () => {
  const dir = await directory()
  const link = await start(dir, "s4")
  const answered = link.request("session.model", undefined)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests).toHaveLength(1)
  const [request] = requests
  expect(request?.call).toBe("session.model")
  expect(request?.args).toBeUndefined()
  const result: ModResult = { id: request?.id ?? "", ok: true, value: "claude-opus-5" }
  expect(await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, { results: [result] })).toEqual({
    status: 200,
    body: { ok: true },
  })
  expect(await answered).toBe("claude-opus-5")
})

test("a request the mod could not make rejects with the mod's own words", async () => {
  const dir = await directory()
  const link = await start(dir, "s5")
  const answered = rejection(link.request("command.run", { command: "nope" }))
  const [request] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(request?.args).toEqual({ command: "nope" })
  const result: ModResult = { id: request?.id ?? "", ok: false, error: "unknown command nope" }
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, { results: [result] })
  expect(await answered).toBe("the mod could not command.run: unknown command nope")
})

/** The error a message the mod answered with a failure rejects with, as the server's caller reads
 *  it: its message and the write class it carries. */
async function failedWith(
  link: ModLink,
  result: Record<string, unknown>,
): Promise<{ readonly message: string; readonly wrote: unknown }> {
  const answered = outcome(
    link.request("session.message", {
      content: [{ type: "text", text: "a card" }],
      message: { kind: "card", text: "a card" },
      eventId: "evt-failure",
    }),
  )
  const [request] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: request?.id ?? "", ok: false, ...result }],
  })
  const answer = await answered
  if (!("error" in answer) || !(answer.error instanceof Error)) {
    throw new Error(`the request did not reject with an error: ${JSON.stringify(answer)}`)
  }
  const { error } = answer
  return { message: error.message, wrote: "wrote" in error ? error.wrote : undefined }
}

// The server reads what a failure of the mod's wrote off the class the mod names. A mod built
// before the class names none, and a plugin updated in place can pair one with this server, so a
// failure with no class reads as one that may have written.
test("a failure the mod answered keeps the write class it names, and one that names none may have written", async () => {
  const dir = await directory()
  const link = await start(dir, "s-failure-class")
  expect(await failedWith(link, { error: "the session is gone", wrote: "nothing" })).toEqual({
    message: "the mod could not session.message: the session is gone",
    wrote: "nothing",
  })
  expect(await failedWith(link, { error: "the submit threw" })).toEqual({
    message: "the mod could not session.message: the submit threw",
    wrote: "maybe",
  })
})

// The same for the answers that carry a field of their own: a refusal with no class may have
// written, and a write with no record field is one whose record may not have saved.
test("an answer an older mod gives reads maybe for a refusal with no class and unsaved for a write with no record", () => {
  expect(writeClass({ as: "prompt", deny: "the session dropped it" })).toBe("maybe")
  expect(writeClass({ as: "prompt", deny: "the session dropped it", wrote: "nothing" })).toBe(
    "nothing",
  )
  expect(writeClass({ kind: "refused", reason: "the composer changed" })).toBe("maybe")
  expect(writeClass({ deny: "Claude Code is not idle at its composer" })).toBe("maybe")
  expect(recordState({ as: "prompt" })).toBe("unsaved")
  expect(recordState({ as: "row", uuid: "row-1", record: "saved" })).toBe("saved")
})

// The mod has nowhere of its own to say why it wrote nothing for a message, so its failure
// carries its store's refusal of the read, and the server says it on stderr.
test("a failure that carries the store's refusal of a read is said on stderr with the store's words", async () => {
  const dir = await directory()
  const warned: string[] = []
  const link = await start(dir, "s-store-refusal", (text) => warned.push(text))
  const cause = "EIO: the plugin's store could not be read"
  expect(
    await failedWith(link, {
      error: `the store refused to read the record, so the message was not written: ${cause}`,
      wrote: "maybe",
      storeRefusal: cause,
    }),
  ).toMatchObject({ wrote: "maybe" })
  expect(warned).toEqual([expect.stringContaining(cause)])
})

test("a request still unanswered when the link closes rejects", async () => {
  const dir = await directory()
  const link = await start(dir, "s6")
  const answered = rejection(link.request("config.list", undefined))
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests).toHaveLength(1)
  await link.close()
  expect(await answered).toBe("the mod link closed before the mod answered")
})

// The hold is a timer of the running server: a poll with nothing to do comes back on its own once
// MOD_POLL_HOLD_MS is up, and a request or a probe that comes while the poll is held does not wait
// for it. These rows hold the mod's first poll on Bun's fake clock (`onHeldPoll`), so the clock the
// hold runs on moves only as a row moves it, and each row reads what the real poll over the real
// socket comes back with.
test("a poll with nothing to do answers an empty list once the hold is up, rather than hanging", async () => {
  const dir = await directory()
  const link = await start(dir, "s7")
  await onHeldPoll(link, async (poll) => {
    // To MOD_POLL_HOLD_MS exactly, and no further: the fake clock stands there until the answer
    // comes, so a hold any longer never answers, and the wait for the answer names it.
    jest.advanceTimersByTime(MOD_POLL_HOLD_MS)
    const answer = unwrap(await beforeTheRowsDeadline("the held poll's answer", link, poll))
    expect(answer).toEqual({ status: 200, body: { requests: [] } })
  })
})

// The real-binary rows name a short hold (`MOD_POLL_HOLD_VARIABLE`): Claude Code run headless
// waits for the mod's poll in flight before a queued turn and before it exits.
test("a link whose environment names a shorter hold answers an empty poll once that hold is up", async () => {
  const dir = await directory()
  const link = await startModLink({
    sessionId: "s7",
    env: { XDG_RUNTIME_DIR: dir, [MOD_POLL_HOLD_VARIABLE]: "250" },
  })
  links.push(link)
  await onHeldPoll(link, async (poll) => {
    // To the named hold exactly: the fake clock never reaches the default's 5 s, so a link that
    // held the poll that long never answers, and the wait for the answer names it.
    jest.advanceTimersByTime(250)
    const answer = unwrap(await beforeTheRowsDeadline("the held poll's answer", link, poll))
    expect(answer).toEqual({ status: 200, body: { requests: [] } })
  })
})

// The window in which the mod counts as connected stays two of the default hold's length, 10 s
// after its last poll, whatever hold the variable names, so the delivery modes read off
// `connected()` are the same with a short hold.
test("a link whose environment names a shorter hold still counts the mod as connected for 10 s after its last poll", async () => {
  const dir = await directory()
  const link = await startModLink({
    sessionId: "s7",
    env: { XDG_RUNTIME_DIR: dir, [MOD_POLL_HOLD_VARIABLE]: "250" },
  })
  links.push(link)
  const window = MOD_POLL_HOLD_MS * 2
  await onHeldPoll(link, async (poll) => {
    jest.advanceTimersByTime(250)
    unwrap(await beforeTheRowsDeadline("the held poll's answer", link, poll))
    // The poll came at the fake clock's start and is answered: only its time keeps the link live.
    jest.advanceTimersByTime(window - 100 - 250)
    expect(link.connected(), `${window - 100} ms after the mod's last poll`).toBe(true)
    jest.advanceTimersByTime(200)
    expect(link.connected(), `${window + 100} ms after the mod's last poll`).toBe(false)
  })
})

test("a request made while a poll is held is answered at once, not after the hold", async () => {
  const dir = await directory()
  const link = await start(dir, "s8")
  const { poll } = await onHeldPoll(link, (sent) => {
    // A millisecond short of the hold the poll is still held, so the request below is what it
    // comes back with: a hold that ran out sooner answers it with nothing first. The request is
    // made once real timers are back, so its own timeout runs on the real clock.
    jest.advanceTimersByTime(MOD_POLL_HOLD_MS - 1)
    return { poll: sent }
  })
  const answered = outcome(link.request("command.list", undefined))
  const requests = polled(unwrap(await settled("the held poll's answer", poll)))
  expect(requests).toHaveLength(1)
  const [request] = requests
  expect(request?.call).toBe("command.list")
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: request?.id ?? "", ok: true, value: [] }],
  })
  expect(unwrap(await settled("command.list's answer", answered))).toEqual([])
})

test("the liveness probe is answered while a poll is held", async () => {
  const dir = await directory()
  const link = await start(dir, "s9")
  const { poll } = await onHeldPoll(link, (sent) => ({ poll: sent }))
  // The probe is answered while the poll is held, and leaves it held: the request after the probe
  // is what that same poll comes back with.
  const probe = outcome(call(link.socketPath, "GET", MOD_ROUTE_HEALTH))
  expect(unwrap(await settled("the liveness probe's answer", probe))).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
  expect(link.connected()).toBe(true)
  const answered = outcome(link.request("session.model", undefined))
  const requests = polled(unwrap(await settled("the held poll's answer", poll)))
  expect(requests.map((request) => request.call)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(unwrap(await settled("session.model's answer", answered))).toBe("claude-opus-5")
})

test("events reach the owner in the order the mod posted them", async () => {
  const dir = await directory()
  const link = await start(dir, "s10")
  const first: ModEvent[] = [
    { kind: "hello", sessionId: "s10", claudeVersion: "2.1.310", interactive: true },
    { kind: "turn-start", turnId: "t1" },
  ]
  const second: ModEvent[] = [
    {
      kind: "step",
      turnId: "t1",
      index: 0,
      model: "claude-opus-5",
      parts: [{ type: "text", text: "hi" }],
      done: false,
    },
    { kind: "turn-complete", turnId: "t1", stopReason: "answer" },
  ]
  expect(await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: first })).toEqual({
    status: 200,
    body: { ok: true },
  })
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: second })
  expect(await readEvents(link, 4)).toEqual([...first, ...second])
})

// An event too long for one of Claude Code's posts crosses in pieces, one post each, in order. A
// piece that follows none the link holds belongs to an event that lost an earlier piece to a
// failed post, so nothing of that event can be read.
test("an event posted in pieces reaches the owner whole at its last piece, and a piece that follows none is dropped and said", async () => {
  const dir = await directory()
  const warned: string[] = []
  const link = await start(dir, "s-pieces", (text) => warned.push(text))
  const long: ModEvent = { kind: "turn-start", turnId: "a turn whose event crosses in pieces" }
  const text = JSON.stringify(long)
  const after: ModEvent = { kind: "turn-start", turnId: "after" }
  const posts = [
    { events: [], piece: { index: 0, last: false, text: text.slice(0, 9) } },
    { events: [], piece: { index: 1, last: false, text: text.slice(9, 20) } },
    { events: [], piece: { index: 2, last: true, text: text.slice(20) } },
    { events: [], piece: { index: 1, last: true, text: text.slice(9) } },
    { events: [after] },
  ]
  for (const body of posts) {
    expect(await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, body)).toEqual({
      status: 200,
      body: { ok: true },
    })
  }
  // A link that joins no pieces hands over `after` alone, so the read is bounded.
  const read = await Promise.race([readEvents(link, 2), Bun.sleep(5_000).then(() => "one event")])
  expect(read).toEqual([long, after])
  expect(warned).toEqual([expect.stringContaining("piece 1 of an event")])
})

// The mod keeps every post within Claude Code's limit, so a post of the mod's fails for another
// cause, such as a socket a plugin restart closed: the line says the posts failed, with Claude
// Code's error, and names the limit only where the longest of them was over it.
test("a report of the mod's failed posts is said with Claude Code's error, naming the limit only where a post was over it", async () => {
  const dir = await directory()
  const warned: string[] = []
  const link = await start(dir, "s-failed-posts", (text) => warned.push(text))
  const closed = "claude-envoy: $.http.fetch: the socket closed"
  const over = "claude-envoy: $.http.fetch: a request body of 5000 characters is over the limit"
  for (const refused of [
    { posts: 1, carried: 2, chars: 900, limit: 4_000, error: closed },
    { posts: 3, carried: 7, chars: 5_000, limit: 4_000, error: over },
  ]) {
    expect(await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: [], refused })).toEqual({
      status: 200,
      body: { ok: true },
    })
  }
  expect(warned).toEqual([
    `a post of 900 characters from this session's mod failed, so the 2 events or answers it carried are lost: ${closed}`,
    `3 posts from this session's mod failed, the longest of 5000 characters, over Claude Code's limit of 4000, so the 7 events or answers they carried are lost: ${over}`,
  ])
})

test("the owner reads the session id the mod reports and is told when a clear moves it", async () => {
  const dir = await directory()
  const link = await start(dir, "s11")
  const moves: string[] = []
  link.onSessionId((sessionId) => moves.push(sessionId))
  expect(link.sessionId()).toBeUndefined()
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, {
    events: [{ kind: "hello", sessionId: "s11", claudeVersion: "2.1.310", interactive: false }],
  })
  expect(link.sessionId()).toBe("s11")
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, {
    events: [{ kind: "session-id", sessionId: "after-clear" }],
  })
  expect(link.sessionId()).toBe("after-clear")
  expect(moves).toEqual(["s11", "after-clear"])
})

test("a link nothing has polled is not connected, and a closed one serves nothing at all", async () => {
  const dir = await directory()
  const link = await start(dir, "s12")
  expect(link.connected()).toBe(false)
  await link.close()
  expect(link.connected()).toBe(false)
  expect(await stat(link.socketPath).catch(() => undefined)).toBeUndefined()
  expect(await rejection(link.request("session.model", undefined))).toBe("the mod link is closed")
  // A second close is the shutdown path's: `stop()` and the `finally` both call it.
  await link.close()
})

test("a body that is not JSON is refused, and a route the mod does not speak is not found", async () => {
  const dir = await directory()
  const link = await start(dir, "s13")
  const broken = await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, "{ not json")
  expect(broken.status).toBe(400)
  const empty = await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, { nothing: true })
  expect(empty.status).toBe(400)
  expect((await call(link.socketPath, "GET", "/elsewhere")).status).toBe(404)
  expect((await call(link.socketPath, "POST", "/elsewhere", {})).status).toBe(404)
})

// Two Claude Code processes can boot on one session id - `claude -c`, and `claude --resume <id>`
// in a second terminal - and one server serving both would put two conversations in one live
// view and hand a person's Send to whichever mod polled first (INFRA-1026 review).
test("one link serves one mod: a second instance is refused and said so, and the first goes on", async () => {
  const dir = await directory()
  const refusals: string[] = []
  const link = await start(dir, "s14", (text) => refusals.push(text))
  const hello = await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    { events: [{ kind: "hello", sessionId: "s14", claudeVersion: "2.1.310", interactive: true }] },
    "mod-one",
  )
  expect(hello.status).toBe(200)

  const second = await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    {
      events: [
        { kind: "hello", sessionId: "s14-older", claudeVersion: "2.1.310", interactive: true },
      ],
    },
    "mod-two",
  )
  expect(second.status).toBe(MOD_STATUS_TAKEN)
  const refusedPoll = await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}, "mod-two")
  expect(refusedPoll.status).toBe(MOD_STATUS_TAKEN)
  expect(link.sessionId()).toBe("s14")
  expect(refusals.join("\n")).toContain("mod-two")

  const answered = link.request("session.model", undefined)
  const [request] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}, "mod-one"))
  await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_RESULTS,
    { results: [{ id: request?.id ?? "", ok: true, value: "claude-opus-5" }] },
    "mod-one",
  )
  expect(await answered).toBe("claude-opus-5")
})

/** A link on `sessionId` whose environment names the Legion bridge inbox `inbox`, or none. */
async function startUnder(
  dir: string,
  sessionId: string,
  inbox: string | undefined,
  warn?: (text: string) => void,
): Promise<ModLink> {
  const link = await startModLink({
    sessionId,
    env: { XDG_RUNTIME_DIR: dir, ...(inbox === undefined ? {} : { [MOD_INBOX_VARIABLE]: inbox }) },
    ...(warn === undefined ? {} : { warn }),
  })
  links.push(link)
  return link
}

function hello(sessionId: string): { readonly events: readonly ModEvent[] } {
  return { events: [{ kind: "hello", sessionId, claudeVersion: "2.1.311", interactive: false }] }
}

// Each run of the Legion bridge makes an inbox of its own and names it in Claude Code's
// environment, which this server inherits. A bridge killed alone leaves its Claude Code ending for
// a few seconds while the next run's Claude Code starts on the same session id, and the ending
// one's mod can reach the new server's socket before the new mod does.
test("under the Legion bridge, a mod naming another run's inbox is refused even when it posts first, and this run's mod holds the link", async () => {
  const dir = await directory()
  const refusals: string[] = []
  const ours = "/run/legion-claude-2222222222/inbox.sock"
  const ended = "/run/legion-claude-1111111111/inbox.sock"
  const link = await startUnder(dir, "s16", ours, (text) => refusals.push(text))

  const older = await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    hello("s16-ending"),
    "mod-ending",
    ended,
  )
  expect(older.status).toBe(MOD_STATUS_TAKEN)
  const mine = await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, hello("s16"), "mod-ours", ours)
  expect(mine.status).toBe(200)
  expect(link.sessionId()).toBe("s16")
  expect(refusals.join("\n")).toContain("mod-ending")
  const olderPoll = await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}, "mod-ending", ended)
  expect(olderPoll.status).toBe(MOD_STATUS_TAKEN)

  const answered = link.request("session.model", undefined)
  const [request] = polled(
    await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}, "mod-ours", ours),
  )
  await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_RESULTS,
    { results: [{ id: request?.id ?? "", ok: true, value: "claude-opus-5" }] },
    "mod-ours",
    ours,
  )
  expect(await answered).toBe("claude-opus-5")
})

// A mod of a release before the inbox header names none, and a server outside the bridge has no
// inbox to compare with: there the inbox tells nothing, and the first mod to post holds the link.
test("where the mod or the server names no inbox, the first mod to post holds the link", async () => {
  const dir = await directory()
  const ours = "/run/legion-claude-3333333333/inbox.sock"
  const bridged = await startUnder(dir, "s17", ours)
  const unnamed = await call(bridged.socketPath, "POST", MOD_ROUTE_EVENTS, hello("s17"), "mod-old")
  expect(unnamed.status).toBe(200)
  const named = await call(
    bridged.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    hello("s17-second"),
    "mod-new",
    ours,
  )
  expect(named.status).toBe(MOD_STATUS_TAKEN)
  expect(bridged.sessionId()).toBe("s17")

  const plain = await startUnder(dir, "s18", undefined)
  const first = await call(
    plain.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    hello("s18"),
    "mod-first",
    "/run/legion-claude-4444444444/inbox.sock",
  )
  expect(first.status).toBe(200)
  const second = await call(
    plain.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    hello("s18-second"),
    "mod-second",
    "/run/legion-claude-5555555555/inbox.sock",
  )
  expect(second.status).toBe(MOD_STATUS_TAKEN)
  expect(plain.sessionId()).toBe("s18")
})

// A request waits in the queue while no mod polls, which is exactly where one that timed out was
// left: a mod that connected later ran it, so an old `session.message` the listener had already
// sent again reached the agent twice (INFRA-1026 review).
test("a request that timed out is not handed to a mod that polls afterwards", async () => {
  const dir = await directory()
  const link = await start(dir, "s15")
  const gone = link.request(
    "session.message",
    {
      content: [{ type: "text", text: "a message from Dispatch" }],
      message: { kind: "card", text: "a message from Dispatch" },
    },
    { timeoutMs: 20 },
  )
  await expect(gone).rejects.toBeInstanceOf(ModRequestNotSentError)

  const answered = link.request("session.model", undefined)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map(({ call: name }) => name)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answered).toBe("claude-opus-5")
})

// The mod says hello once per Claude Code process, so a server started again inside that process
// hears only the poll, and a session that waited for a hello advertised nothing for up to a
// heartbeat (INFRA-1026 review).
test("the link reports the first poll of a mod that never said hello, and only the first", async () => {
  const dir = await directory()
  const link = await start(dir, "s16")
  let rises = 0
  link.onConnected(() => {
    rises += 1
  })
  expect(link.connected()).toBe(false)

  const poll = call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})
  await untilPolled(link)
  expect(rises).toBe(1)
  const answered = link.request("session.model", undefined)
  const [request] = polled(await poll)
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: request?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answered).toBe("claude-opus-5")

  const answeredAgain = link.request("session.model", undefined)
  const [again] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: again?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answeredAgain).toBe("claude-opus-5")
  expect(rises).toBe(1)
})

// The link drops what its queue holds when it closes: a mod of the next server to bind this
// socket is handed nothing of the session that went (INFRA-1026 review, round ten).
test("the queue goes with the link, so nothing of it waits for a later mod", async () => {
  const dir = await directory()
  const link = await start(dir, "s22")
  const gone = link.request("session.model", undefined).catch((error: unknown) => error)
  await link.close()
  expect(await gone).toBeInstanceOf(ModRequestNotSentError)

  const next = await start(dir, "s22")
  const answered = next.request("session.message", {
    content: [{ text: "the new session's own", type: "text" }],
    message: { kind: "card", text: "the new session's own" },
  })
  const requests = polled(await call(next.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.message"])
  await call(next.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: { as: "row", uuid: "row-1" } }],
  })
  expect(await answered).toEqual({ as: "row", uuid: "row-1" })
})

// What a card does over this link, end to end (`../src/mod-session`, `show`): the frame is
// answered on the row the mod answers with and on nothing else, so these drive the real link
// rather than a stand-in for it.

/** The card the session is shown, as the server renders one, and a second of its own. */
const CARD = "Dispatch message from alice: the migration is approved."
const SECOND_CARD = "Dispatch message from bob: the rollout is paused."
const BLOCKS = [{ text: CARD, type: "text" }]

function sessionOn(link: ModLink, showMs: number): ModSession {
  const session = modSession({ link, showMs, warn: () => undefined })
  void (async () => {
    for await (const event of link.events) session.observe(event)
  })()
  return session
}

/** What the mod answers one `session.message` with: the prompt an idle session took, which
 *  carries no row of its own (`../hooks/mod-protocol.ts`, `ModCallResults["session.message"]`). */
function wrote(request: ModRequest): ModResult {
  return { id: request.id, ok: true, value: { as: "prompt" } }
}

// Repro `R-A` (INFRA-1026 review, round eleven): a mod that is not polling - stopped,
// reconnecting after a server restart, or never started at all - answers nothing, so the card's
// frame goes unanswered and Envoy sends the card again. Nothing of the first attempt may be left
// for a later poll: the mod that polls next would be handed both it and the resend's, and the
// one message would reach the engine twice over two event ids it could not tell apart.
test("a card no mod answered is written once, by its resend, when the mod finally polls", async () => {
  const dir = await directory()
  const link = await start(dir, "s23")
  // The first card's show bound is short only so the row does not wait a live session's 30 s for
  // a frame no mod answers.
  const stopped = sessionOn(link, 300)

  await expect(
    stopped.show({ content: BLOCKS, eventId: "evt-1", text: CARD }),
  ).rejects.toBeInstanceOf(ModRequestNotSentError)

  // The resend waits for the mod's poll and its answer as long as the row has left, as a live
  // session's show waits its 30 s: on a loaded runner a 300 ms bound here ran out before the poll
  // below reached the link, or before its answer came back. Its outcome is read as it is made, so
  // a row that fails before it reads `showing` leaves no rejection behind.
  const showing = outcome(
    modSession({ link, showMs: Math.floor(timeLeft()), warn: () => undefined }).show({
      content: BLOCKS,
      eventId: "evt-1",
      text: CARD,
    }),
  )
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.message"])
  const asked = requests[0]
  if (asked === undefined) throw new Error("the resend was handed over as no request")
  // The id the mod writes once by, carried on both copies (`../hooks/mod-writer.ts`,
  // `writeOnce`).
  expect((asked.args as { eventId?: string }).eventId).toBe("evt-1")
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [wrote(asked)],
  })
  unwrap(await showing)

  const next = call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})
  const model = link.request("session.model", undefined)
  const handed = polled(await next)
  expect(handed.map((request) => request.call)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: handed[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await model).toBe("claude-opus-5")
})

// A session whose mod never connects - Claude Code before 2.1.310, or a mod that gave up its
// connect backoff - takes nothing, and every frame must come again: a card answered as delivered
// here would be a message lost, where R12 allows only a message shown twice (INFRA-1026, check
// k7's second clause).
test("no card is answered as delivered while no mod has ever connected", async () => {
  const dir = await directory()
  const link = await start(dir, "s25")
  const session = sessionOn(link, 150)

  for (const text of [CARD, SECOND_CARD, CARD]) {
    await expect(session.show({ content: BLOCKS, text })).rejects.toBeInstanceOf(
      ModRequestNotSentError,
    )
  }

  // Nor does the queue hold them: the mod that starts now is held with nothing to do, and the
  // first work it is handed is the call made after it. A queue that had kept the three would
  // answer this poll with them instead, and write cards Envoy has long since sent again.
  const poll = call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})
  await untilPolled(link)
  const model = link.request("session.model", undefined)
  const held = polled(await poll)
  expect(held.map((request) => request.call)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: held[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await model).toBe("claude-opus-5")
})

/** Accept a real rendered Send, then drive its command over the real mod socket. Only
 *  Dispatch is a stand-in: it gives the stored body and records the replies the person reads. */
async function commandRouterOn(link: ModLink, dir: string, body: string, staleConnection = false) {
  const acceptingSessionId = "ses_command"
  let liveSessionId = acceptingSessionId
  const messageId = "33333333-3333-4333-8333-333333333333"
  const topic = `notifications.agent.${acceptingSessionId}`
  const replies: { result: DeliveryReplyArgs; sessionId: string | undefined }[] = []
  const session = modSession({ link, warn: () => undefined })
  const mode = "steer"
  const router = createUserTurnRouter({
    taken: async () => undefined,
    // A connected check can precede a close. The request still uses the real closed link.
    session: staleConnection ? { ...session, connected: () => true } : session,
    sessionId: () => liveSessionId,
    state: userTurnState(join(dir, "turns.json"), { handled: [], commands: [], rows: [] }),
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({ message_id: messageId, body, delivery: mode }),
      }) as unknown as DispatchClient,
    reply: async (_delivery, result, sessionId) => {
      replies.push({ result, sessionId })
      return undefined
    },
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    warn: () => undefined,
  })
  const rendered = renderInbound(
    JSON.stringify({
      event_id: "evt-command",
      source: "dispatch",
      source_event_id: "src-command",
      topic,
      dedupe_key: `agent.${acceptingSessionId}.${messageId}:${mode}`,
      issued_at: 1_760_000_000_000,
      payload_summary: body,
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: null,
          type: "message.created",
          payload: {
            author: { id: "alice", kind: "user" },
            body,
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            id: messageId,
            in_reply_to: null,
            issue_key: null,
            target: `session:${acceptingSessionId}`,
          },
        },
        delivery: { attempt: 1, mode },
      }),
      trace_id: "trace-command",
    }),
    acceptingSessionId,
    topic,
  )
  const prepared = await router.prepare(
    rendered,
    () => undefined,
    () => undefined,
  )
  if (prepared?.acceptedKind !== "command") throw new Error("Dispatch did not accept the command")
  return {
    handoff: prepared.handoff,
    replies,
    move: () => {
      liveSessionId = "ses_after_command"
    },
  }
}

const commandReplies = JSON.parse(
  readFileSync(
    new URL("../../contracts/fixtures/command-reply-outcomes.json", import.meta.url),
    "utf8",
  ),
) as readonly {
  name: string
  line: string
  reply: string
  outcome: "ran" | "refused" | "not_sent" | "not_known"
  mod?: (
    | { ending: "mod-refusal"; error: string }
    | {
        ending: "timeout" | "close" | "closed" | "queued-timeout" | "queued-close" | "model-refusal"
      }
  ) & {
    call: ModRequest["call"]
    args: unknown
    timeoutMs: number
  }
}[]

/** The `/config` row `model` a session answers `config.list` with, trimmed from Claude Code
 *  2.1.310's (`./fixtures/claude-2.1.310-turn.json`). */
const offeredModels: ModConfigRow = {
  isLocked: false,
  key: "model",
  kind: "choice",
  label: "Model",
  options: ["sonnet", "opus", "haiku"],
  provider: { plugin: "engine", tier: "core" },
  value: "Default (recommended)",
}

for (const row of commandReplies) {
  if (row.mod === undefined) continue
  const scenario = row.mod
  test(`command reply fixture: ${row.name}`, async () => {
    jest.useFakeTimers()
    let link: ModLink | undefined
    try {
      const dir = await directory()
      link = await start(dir, "ses_command")
      await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: [] })
      const routed = await commandRouterOn(link, dir, row.line, scenario.ending === "closed")
      expect(routed.replies).toEqual([])
      if (scenario.ending === "closed") await link.close()
      await routed.handoff()
      let asked: ModRequest | undefined
      const handed = !scenario.ending.startsWith("queued-") && scenario.ending !== "closed"
      if (handed) {
        const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
        expect(requests).toHaveLength(1)
        asked = requests[0]
        expect(asked).toMatchObject({ call: scenario.call, args: scenario.args })
      }
      routed.move()
      const waited = scenario.ending !== "closed" && scenario.ending !== "queued-close"
      if (waited) {
        // Advance after the socket handed out the request, or while the request remains queued.
        jest.advanceTimersByTime(10_000)
        await turnsUntil("the command's waiting reply", () => routed.replies.length === 1)
        expect(routed.replies[0]?.result).toMatchObject({
          body: expect.stringContaining(`${row.line.split(" ")[0]} is still running`),
          followUp: false,
        })
        expect(routed.replies[0]?.result).not.toHaveProperty("command_outcome")
        expect(routed.replies[0]?.sessionId).toBeUndefined()
      }

      switch (scenario.ending) {
        case "timeout":
        case "queued-timeout":
          jest.advanceTimersByTime(scenario.timeoutMs - 10_000)
          break
        case "close":
        case "queued-close":
          await link.close()
          break
        case "mod-refusal":
        case "model-refusal":
          if (asked === undefined) throw new Error("the command was handed over as no request")
          await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
            results: [
              scenario.ending === "mod-refusal"
                ? { id: asked.id, ok: false, error: scenario.error }
                : { id: asked.id, ok: true, value: { deny: "model unavailable" } },
            ],
          })
          if (scenario.ending === "model-refusal") {
            // A pick Claude Code refused is answered with the models the session offers
            // (`pickModel`), which the router reads with one more request.
            const [listing] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
            expect(listing).toMatchObject({ call: "config.list" })
            await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
              results: [{ id: listing?.id ?? "", ok: true, value: [offeredModels] }],
            })
          }
          break
        case "closed":
          break
      }
      const count = waited ? 2 : 1
      await turnsUntil("the command's final reply", () => routed.replies.length === count)
      expect(routed.replies[count - 1]).toEqual({
        result: {
          body: row.reply,
          followUp: waited,
          ...(row.outcome === "not_known" ? {} : { command_outcome: row.outcome }),
        },
        sessionId: "ses_command",
      })
      if (scenario.ending === "timeout" && asked !== undefined) {
        // A late answer cannot turn a lost acknowledgment into a terminal report.
        await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
          results: [{ id: asked.id, ok: true, value: {} }],
        })
        await turn()
        expect(routed.replies).toHaveLength(count)
      }
    } finally {
      try {
        await link?.close()
      } finally {
        jest.useRealTimers()
      }
    }
  })
}
