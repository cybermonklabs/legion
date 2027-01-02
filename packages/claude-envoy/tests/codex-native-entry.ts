import { appendFileSync } from "node:fs"
import { messageFor } from "@legion/envoy-client/errors"
import type { NativeBuild } from "@legion/envoy-client/host/native-build"
import type {
  HostWord,
  SessionMailOpening,
  TokenPathRequest,
  TopicChange,
} from "@legion/envoy-client/host/session-transport"
import type { NatsToken } from "@legion/envoy-client/nats-credential"
import { pathToken } from "@legion/envoy-client/test/path-token"
import type { GivenItem } from "@legion/envoy-client/test/stand-in-library"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { runCodexEnvoyServer, runCodexEnvoyStandby } from "../src/codex/codex-server"
import { runEnvoyChannelServer } from "../src/envoy-channel-server"
import { exitProcess } from "../src/process-exit"
import { StandInLibrary } from "./stand-in-library"
import { askAllTheTime, WatchedService } from "./watched-service"

const STEP_MS = 20

type MailNotice = Parameters<SessionMailOpening["host"]["tellSession"]>[0]

export interface NativeSettings {
  readonly path: "native" | "legacy"
  readonly events?: string
  readonly calls?: string
}

export interface NativeEvent {
  readonly kind: "opened" | "closed"
  readonly pid: number
  readonly process: string
  readonly session: string
  readonly capabilities?: readonly string[]
  readonly dir?: string
  readonly plugin?: string
  readonly title?: string
}

export interface LibrarySeen {
  readonly session: string
  readonly capabilities: readonly string[]
  readonly startChanges: readonly TopicChange[]
  readonly changes: readonly TopicChange[]
  readonly wanted: readonly { readonly role: string; readonly previous: string | undefined }[]
  readonly taken: readonly string[]
  readonly released: readonly string[]
  readonly isClosed: boolean
  readonly hasEnded: boolean
}

export interface NativeSeen {
  readonly requests: readonly { readonly session: string; readonly request: TokenPathRequest }[]
  readonly libraries: readonly LibrarySeen[]
  readonly holder: string | undefined
  readonly roleMailWaiting: number
  readonly roleCalls: readonly string[]
  readonly answersToThird: readonly string[]
  readonly isClaimWatched: boolean
}

const settings: NativeSettings = JSON.parse(process.env["LEGION_TEST_CODEX_NATIVE"] ?? "")
const clock = new Timeline(Date.now(), 12)
const service = new WatchedService(clock)
const requests: NativeSeen["requests"][number][] = []
const libraries: StandInLibrary[] = []
const tokens = new Map<string, NatsToken>()
let { path } = settings
let trades = 0
let lists = 0n
let answersToThird: readonly string[] = []
let released = Promise.withResolvers<void>()
released.resolve()

function libraryOf(session: string): StandInLibrary {
  const library = libraries.findLast(({ options }) => options.session === session)
  if (library === undefined) throw new Error(`no library was opened for ${session}`)
  return library
}

function endOf(signal: AbortSignal | undefined): Promise<void> {
  const ended = Promise.withResolvers<void>()
  if (signal?.aborted === true) ended.resolve()
  signal?.addEventListener("abort", () => ended.resolve(), { once: true })
  return ended.promise
}

const calls = {
  async look(): Promise<NativeSeen> {
    await clock.runUntil(clock.now() + STEP_MS)
    return {
      requests,
      libraries: libraries.map((library) => ({
        session: library.options.session,
        capabilities: library.options.presence().capabilities,
        startChanges: library.options.start.changes,
        changes: library.changes,
        wanted: library.wanted,
        taken: library.taken,
        released: library.released,
        isClosed: library.isClosed,
        hasEnded: library.hasEnded,
      })),
      holder: service.holder,
      roleMailWaiting: service.waiting(),
      roleCalls: service.asked.map(({ text }) => text),
      answersToThird,
      isClaimWatched: service.claimed !== undefined,
    }
  },
  give: (session: string, id: string, raw: string, item?: GivenItem): Promise<HostWord> =>
    libraryOf(session).give(id, raw, item),
  wholeList: async (session: string) => await libraryOf(session).options.host.wholeList(),
  async tell(session: string, notice: MailNotice): Promise<void> {
    libraryOf(session).options.host.tellSession(notice)
  },
  async saveList(session: string, before: readonly string[] = []): Promise<void> {
    const library = libraryOf(session)
    const asked = [...library.options.start.changes, ...library.changes]
    const topics = new Set(before)
    for (const { kind, topic } of asked) {
      if (kind === "follow") topics.add(topic)
      else topics.delete(topic)
    }
    lists += 1n
    await library.save({
      answered: asked.map(({ id }) => id),
      list: {
        topics: [...topics],
        leavesOut: [],
        at: { logId: "log-a", listSeq: lists, write: `write-${lists}` },
      },
    })
  },
  async ask(session: string, order: string): Promise<string> {
    const answered = Promise.withResolvers<string>()
    libraryOf(session).order(new TextEncoder().encode(order), (answer) => {
      answered.resolve(new TextDecoder().decode(answer))
      return true
    })
    return await answered.promise
  },
  async order(session: string, order: string): Promise<void> {
    libraryOf(session).order(new TextEncoder().encode(order), undefined)
  },
  frames: async (session: string): Promise<readonly string[]> => libraryOf(session).frames,
  takeOff: (session: string, topic: string): Promise<void> =>
    libraryOf(session).save({ takenOff: [{ topic, reason: "not_allowed" }] }),
  async holdClose(session: string): Promise<void> {
    libraryOf(session).closesAfter = new Promise(() => undefined)
  },
  async moveToOldPath(session: string): Promise<void> {
    path = "legacy"
    tokens.clear()
    await libraryOf(session).signIn()
  },
  async holdTokens(): Promise<void> {
    released = Promise.withResolvers<void>()
  },
  async releaseTokens(): Promise<void> {
    released.resolve()
  },
  async roleMail(name: string): Promise<void> {
    service.mail(name)
  },
  async loseReceipt(): Promise<void> {
    service.plan("receipt", { request: "lost" })
  },
  async mailAroundClaim(by: string, before: string, after: string): Promise<void> {
    service.claimed = {
      by,
      before: () => service.mail(before),
      after: () => service.mail(after),
    }
  },
  async moveRoleBeforeClaim(by: string, to: string): Promise<void> {
    service.claimed = {
      by,
      before: () => void service.give("reviewer", to),
      after: () => undefined,
    }
  },
  async thirdAsks(): Promise<void> {
    answersToThird = askAllTheTime(service)
  },
  async giveRole(session: string): Promise<string> {
    return String(service.give("reviewer", session).epoch)
  },
}

export type NativeCalls = typeof calls

export interface NativeCall {
  readonly id: number
  readonly name: keyof NativeCalls
  readonly args: readonly unknown[]
}

export interface NativeAnswer {
  readonly id: number
  readonly value?: unknown
  readonly error?: string
}

class RecordedLibrary extends StandInLibrary {
  override async close(): Promise<void> {
    note({ kind: "closed", process: this.options.process, session: this.options.session })
    await super.close()
  }
}

function note(event: Omit<NativeEvent, "pid">): void {
  if (settings.events === undefined) return
  appendFileSync(settings.events, `${JSON.stringify({ ...event, pid: process.pid })}\n`)
}

const build: NativeBuild = {
  removalRequestsAndReports: true,
  openSessionMail(opening) {
    const library = new RecordedLibrary(opening, () => undefined, { service, clock })
    libraries.push(library)
    const { session, process } = opening
    queueMicrotask(() => {
      const { capabilities, dir, plugin, title } = opening.presence()
      note({ kind: "opened", process, session, capabilities, dir, plugin, title })
    })
    return library
  },
  broker(request, session) {
    requests.push({ session, request })
    return {
      async trade(signal) {
        await Promise.race([released.promise, endOf(signal)])
        signal?.throwIfAborted()
        const held = tokens.get(session)
        if (held !== undefined) return held
        trades += 1
        const token = { ...pathToken(`token-${trades}`, path), session }
        tokens.set(session, token)
        return token
      },
      held: () => tokens.get(session),
      drop: ({ token }) => {
        if (tokens.get(session)?.token.accessToken === token.accessToken) tokens.delete(session)
      },
      admitted: () => undefined,
    }
  },
}

function take({ id, name, args }: NativeCall, answer: (said: NativeAnswer) => void): void {
  const run = calls[name] as (...given: readonly unknown[]) => Promise<unknown>
  run(...args).then(
    (value) => answer({ id, value }),
    (error: unknown) => answer({ id, error: messageFor(error) }),
  )
}

function takeCalls(): void {
  if (settings.calls === undefined) {
    const answer = (said: NativeAnswer): void => void process.send?.(said)
    process.on("message", (message) => take(message as NativeCall, answer))
    answer({ id: 0 })
    return
  }
  const socket = new WebSocket(settings.calls)
  const answer = (said: NativeAnswer): void => socket.send(JSON.stringify(said))
  socket.addEventListener("open", () => answer({ id: 0 }))
  socket.addEventListener("message", ({ data }) => take(JSON.parse(String(data)), answer))
}

const args = process.argv.slice(2)
try {
  if (args[0] === "--codex-standby") {
    await runCodexEnvoyStandby(Number(args[1]), args[2] ?? "", args[3] === "--from-hook", build)
  } else {
    takeCalls()
    await (args[0] === "--claude" ? runEnvoyChannelServer : runCodexEnvoyServer)(build)
  }
  await exitProcess(0)
} catch (error) {
  process.stderr.write(`Native test server failed: ${messageFor(error)}\n`)
  await exitProcess(1)
}
