/**
 * The Codex host that `codex-conversation-kinds.test.ts` holds to its expected rows: the reader of
 * a session's rollout and the live view's stream, which together make every frame the test reads.
 *
 * By default they are this checkout's (`src/codex/codex-transcript.ts` and
 * `src/codex/codex-agent-stream.ts`). With `CODEX_KIND_BASELINE_ROOT` set to the absolute path of
 * another checkout of this repository, such as the merge base of a change, they are that
 * checkout's, and the same run holds that checkout's host to this checkout's rollout, inbox and
 * expected rows, each case passing or failing on its own:
 *
 *     CODEX_KIND_BASELINE_ROOT=/path/to/checkout bun test --timeout=150000 \
 *       --preload @legion/test-fixtures/row-deadline tests/codex-conversation-kinds.test.ts
 *
 * Both modules are imported from that checkout by their absolute paths, so every import of theirs
 * loads from it as it does there: its contracts, its shared publisher
 * (`@legion/pi-shared/agent-stream`), its control subscription and its other modules. Before the
 * import, every module the two reach is resolved, and one that would load from outside the
 * checkout is refused; stderr then names the checkout, its reader and the packages the modules
 * load from. This checkout's reader and stream are then never loaded, no module is mocked and no
 * resolver is hooked, so no other test file sees the choice. What the test builds its input and
 * its expected rows from stays this checkout's: the rollout fixture, the inbox it writes
 * (`putInbox`, `takeInbox`, `recordQueued`) and reads back (`inboxDeliveries`), `fitArgument`,
 * `spilledEnding`, `renderInbound`, `FakeNats`, and the constants and subjects of its
 * `@legion/contracts`.
 *
 * A checkout whose reader takes no inbox reads each line alone (`transcriptEvents`), as its server
 * read the rollout. Such a server told its stream of each message it delivered as it handed the
 * message over (`delivered` for one the hook took, `expect` before `codex queue`), and this test
 * runs no server, so the inbox's records reach none of that host: each read that is handed them
 * says so on stderr, in the log of the case or hook that reads.
 *
 * `UPDATE_CODEX_FRAMES=1` beside `CODEX_KIND_BASELINE_ROOT` is refused, since it would write that
 * checkout's frames over this checkout's fixture.
 *
 * `producer` names the host under test, for the evidence `CODEX_KIND_FRAME_EVIDENCE` writes of
 * what it published: its checkout, its reader and, for a chosen checkout, the modules it loads.
 */
import { existsSync, readFileSync, realpathSync } from "node:fs"
import { dirname, isAbsolute, join, relative, sep } from "node:path"
import type { ChannelConnection } from "../src/channel-topics"
import { type CodexDeliveries, NO_DELIVERIES } from "../src/codex/codex-inbox"

const BASELINE_ROOT = "CODEX_KIND_BASELINE_ROOT"

/** What the host's reader reads a line into: only the stream of the same checkout reads it, and
 *  the test hands each one on untouched. */
type CodexKindsEvent = object

/** The live view's stream, as the test drives it: a checkout from before subagents were followed
 *  takes no subagent's events. */
interface CodexKindsStream {
  event(event: CodexKindsEvent): void
  childEvent?(thread: string, path: string, event: CodexKindsEvent): void
  stop(): void
}

interface CodexKindsStreamOptions {
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly now: () => number
}

type StartStream = (options: CodexKindsStreamOptions) => CodexKindsStream

/** A reader of one session's rollout, handed what that session's inbox kept. */
type Reader = (deliveries: CodexDeliveries) => (raw: string) => readonly CodexKindsEvent[]

/** Which checkout's host this is. */
interface CodexKindsProducer {
  /** The real path of the checkout whose reader and stream these are. */
  readonly root: string
  /** The reader's export: `transcriptEvents` for a reader that takes no inbox. */
  readonly reader: "transcriptReader" | "transcriptEvents"
  /** Each module the host loads, from the checkout's root, where `CODEX_KIND_BASELINE_ROOT` chose
   *  the checkout; null for this checkout's own host, whose imports are not walked. */
  readonly modules: readonly string[] | null
}

interface CodexKindsHost {
  readonly startCodexAgentStream: StartStream
  readonly transcriptReader: Reader
  readonly producer: CodexKindsProducer
}

/** This checkout's host. Imported only here, and only when no other checkout is chosen: a static
 *  import would load this checkout's reader and stream beside the chosen checkout's. */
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

/** The function `loaded` exports as `name`, or undefined where it exports none. */
function exported(loaded: unknown, name: string): ((...args: never[]) => unknown) | undefined {
  const value =
    typeof loaded === "object" && loaded !== null
      ? (loaded as Record<string, unknown>)[name]
      : undefined
  return typeof value === "function" ? (value as (...args: never[]) => unknown) : undefined
}

/**
 * The file of each module that `entries` reach through their imports, named from `checkout`, found
 * as `reachedModules` (`./hook-wait-sites`) finds a hook's: each import as Bun resolves it from its
 * importing file, type-only ones dropped, and no package under `node_modules` read into. A module
 * that resolves outside `checkout` is refused: the host would not then be that checkout's alone.
 */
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

/** The package, or the directory, that the module `file` of a checkout is in. */
function place(file: string): string {
  const parts = file.split(sep)
  return parts.slice(0, parts[0] === "node_modules" ? 3 : 2).join("/")
}

/** The checkout's reader: its own where it takes the session's inbox (`transcriptReader`), else
 *  each line read alone (`transcriptEvents`), as that checkout's server read its rollout. */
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

/** The host of the checkout at `root`, every module of it loaded from that checkout. */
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

/** Starts the live view's stream of the host under test. */
export const startCodexAgentStream = host.startCodexAgentStream
/** A reader of a session's rollout by the host under test, handed what the session's inbox kept. */
export const transcriptReader = host.transcriptReader
/** Which checkout's host is under test, and how it reads a rollout. */
export const producer = host.producer
