import { existsSync, readFileSync, realpathSync } from "node:fs"
import { dirname, isAbsolute, join, relative, sep } from "node:path"
import type { TranscriptSources } from "@legion/contracts"
import type { ChannelConnection } from "../src/channel-topics"
import { type CodexDeliveries, NO_DELIVERIES } from "../src/codex/codex-inbox"

const BASELINE_ROOT = "CODEX_KIND_BASELINE_ROOT"

type CodexKindsEvent = object

interface CodexKindsStream {
  event(event: CodexKindsEvent): void
  stop(): void
}

interface CodexKindsStreamOptions {
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly now: () => number
  readonly transcriptSources: () => TranscriptSources
}

type StartStream = (options: CodexKindsStreamOptions) => CodexKindsStream

type Reader = (deliveries: CodexDeliveries) => (raw: string) => readonly CodexKindsEvent[]

interface CodexKindsProducer {
  readonly root: string
  readonly reader: "transcriptReader" | "transcriptEvents"
  readonly modules: readonly string[] | null
}

interface CodexKindsHost {
  readonly startCodexAgentStream: StartStream
  readonly transcriptReader: Reader
  readonly producer: CodexKindsProducer
}

async function thisCheckout(): Promise<CodexKindsHost> {
  const stream = await import("../src/codex/codex-agent-stream")
  const transcript = await import("../src/codex/codex-transcript")
  return {
    startCodexAgentStream: stream.startCodexAgentStream,
    transcriptReader: transcript.transcriptReader,
    producer: {
      root: realpathSync(join(import.meta.dir, "..", "..", "..")),
      reader: "transcriptReader",
      modules: null,
    },
  }
}

function exported(loaded: unknown, name: string): ((...args: never[]) => unknown) | undefined {
  const value =
    typeof loaded === "object" && loaded !== null
      ? (loaded as Record<string, unknown>)[name]
      : undefined
  return typeof value === "function" ? (value as (...args: never[]) => unknown) : undefined
}

function checkoutModules(checkout: string, entries: readonly string[]): string[] {
  const transpiler = new Bun.Transpiler({ loader: "ts" })
  const reached = new Set<string>()
  const queue = entries.map((entry) => realpathSync(entry))
  for (let file = queue.shift(); file !== undefined; file = queue.shift()) {
    if (reached.has(file)) continue
    reached.add(file)
    if (file.includes(`${sep}node_modules${sep}`) || !/\.(ts|tsx|js|mjs)$/.test(file)) continue
    for (const { path } of transpiler.scanImports(readFileSync(file, "utf8"))) {
      if (path.startsWith("node:") || path === "bun" || path.startsWith("bun:")) continue
      let resolved: string
      try {
        resolved = realpathSync(Bun.resolveSync(path, dirname(file)))
      } catch {
        continue
      }
      queue.push(resolved)
    }
  }
  const outside = [...reached].filter((file) => !file.startsWith(`${checkout}${sep}`))
  if (outside.length > 0)
    throw new Error(
      `${BASELINE_ROOT}: the host of ${checkout} would load ${outside.join(", ")}, outside that checkout`,
    )
  return [...reached].map((file) => relative(checkout, file))
}

function place(file: string): string {
  const parts = file.split(sep)
  return parts.slice(0, parts[0] === "node_modules" ? 3 : 2).join("/")
}

function readerOf(
  checkout: string,
  loaded: unknown,
  file: string,
): readonly [CodexKindsProducer["reader"], Reader] {
  const reader = exported(loaded, "transcriptReader")
  if (reader !== undefined) return ["transcriptReader", reader as Reader]
  const events = exported(loaded, "transcriptEvents")
  if (events === undefined)
    throw new Error(`${file} exports neither transcriptReader nor transcriptEvents`)
  const read = events as (raw: string) => readonly CodexKindsEvent[]
  return [
    "transcriptEvents",
    (deliveries) => {
      if (deliveries !== NO_DELIVERIES)
        process.stderr.write(
          `codex-conversation-kinds: ${checkout}'s reader reads each line alone (transcriptEvents), so the inbox records handed to this read reach none of its host\n`,
        )
      return read
    },
  ]
}

async function checkoutAt(root: string): Promise<CodexKindsHost> {
  if (process.env["UPDATE_CODEX_FRAMES"] === "1")
    throw new Error(
      `${BASELINE_ROOT} runs another checkout's host, whose frames UPDATE_CODEX_FRAMES=1 would write over this checkout's fixture: set one of them`,
    )
  if (!isAbsolute(root))
    throw new Error(
      `${BASELINE_ROOT} is ${JSON.stringify(root)}, not the absolute path of a checkout`,
    )
  const codex = join(root, "packages", "claude-envoy", "src", "codex")
  const streamFile = join(codex, "codex-agent-stream.ts")
  const readerFile = join(codex, "codex-transcript.ts")
  for (const file of [streamFile, readerFile])
    if (!existsSync(file))
      throw new Error(`${BASELINE_ROOT} is ${root}, which holds no ${relative(root, file)}`)
  const checkout = realpathSync(root)
  const modules = checkoutModules(checkout, [streamFile, readerFile])
  const start = exported(await import(streamFile), "startCodexAgentStream")
  if (start === undefined) throw new Error(`${streamFile} exports no startCodexAgentStream`)
  const [readerName, reader] = readerOf(checkout, await import(readerFile), readerFile)
  const places = new Map<string, number>()
  for (const file of modules) places.set(place(file), (places.get(place(file)) ?? 0) + 1)
  const listed = [...places]
    .toSorted(([left], [right]) => left.localeCompare(right))
    .map(([name, count]) => `  ${name}: ${count}\n`)
  process.stderr.write(
    `codex-conversation-kinds: the Codex host under test is ${checkout}'s, its reader ${readerName}, ${modules.length} modules, all loaded from under it:\n${listed.join("")}`,
  )
  return {
    startCodexAgentStream: start as StartStream,
    transcriptReader: reader,
    producer: { root: checkout, reader: readerName, modules },
  }
}

const root = process.env[BASELINE_ROOT]
const host = root === undefined ? await thisCheckout() : await checkoutAt(root)

export const startCodexAgentStream = host.startCodexAgentStream
export const transcriptReader = host.transcriptReader
export const producer = host.producer
