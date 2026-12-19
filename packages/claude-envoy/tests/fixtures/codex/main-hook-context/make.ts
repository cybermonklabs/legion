/**
 * Makes this directory's fixture with the Codex plugin of the checkout at the first argument, run
 * once: that plugin's delivery (`createCodexDelivery`) puts an agent's Envoy card and then a
 * person's Dispatch message into the inbox of a session whose turn runs, and that plugin's
 * `PostToolUse` hook (`hooks/codex-tool-hook.ts`, a process of its own) takes both into one hook
 * context. Every module it runs is loaded from that checkout by its absolute path; none is this
 * checkout's.
 *
 *     bun tests/fixtures/codex/main-hook-context/make.ts /path/to/checkout
 *
 * It writes `taken/`, the files the hook left there, and `context.txt`, the `additionalContext`
 * the hook printed, which Codex records in the rollout as the context's developer item.
 */
import { cpSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"

/** An inbox line as that plugin's server builds it from an Envoy frame. */
interface Item {
  readonly content: string
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly take?: { readonly sessionId: string; readonly messageId: string }
}

interface Delivery {
  deliver(item: Item): Promise<void>
  turnStarted(): void
  stop(): Promise<void>
}

const checkout = process.argv[2]
if (checkout === undefined) throw new Error("usage: make.ts <checkout of the plugin to run>")
const plugin = join(checkout, "packages", "claude-envoy")
const inbox: {
  codexInboxDirectory(stateDirectory: string, sessionId: string): string
} = await import(join(plugin, "src", "codex", "codex-inbox.ts"))
const delivery: {
  createCodexDelivery(options: {
    sessionId: () => string
    inboxDirectory: (sessionId: string) => string
    queue: (item: Item) => Promise<void>
    warn: (text: string) => void
    pollMs: number
  }): Delivery
} = await import(join(plugin, "src", "codex", "codex-delivery.ts"))
const envoy: {
  renderInbound(raw: string, sessionID: string): { readonly content: string }
} = await import(join(checkout, "packages", "envoy-client", "src", "delivery.ts"))

const SESSION = "01a1d759-0000-7000-8000-0000000c0de5"
const PEER = "01a1d759-1111-7000-8000-00000000a6e7"
const MESSAGE = "01a1d759-2222-7000-8000-00000000d15c"

// An agent's `envoy_send` to the session, as Envoy delivers it.
const card: Item = {
  content: envoy.renderInbound(
    JSON.stringify({
      dedupe_key: `agent.${SESSION}.evt-agent-card`,
      event_id: "evt-agent-card",
      issued_at: 1_794_614_400_000,
      payload: "Build 41 is green; merge it when you are ready.",
      payload_summary: "Build 41 is green; merge it when you are ready.",
      sender: { session_id: PEER, title: "Reviewer" },
      source: "agent",
      source_event_id: "src-agent-card",
      source_session: PEER,
      topic: `notifications.agent.${SESSION}`,
      trace_id: "trace-agent-card",
    }),
    SESSION,
  ).content,
  eventId: "evt-agent-card",
}
// A person's Dispatch message as that plugin's router hands it on (`codex-user-turns.ts`).
const person: Item = {
  content: "Hold the merge until the release notes are in.",
  dispatchMessageId: MESSAGE,
  eventId: "evt-person-message",
  take: { messageId: MESSAGE, sessionId: SESSION },
}

const pluginData = mkdtempSync(join(tmpdir(), "main-hook-context-"))
try {
  const directory = inbox.codexInboxDirectory(pluginData, SESSION)
  const waiting = (): number => {
    try {
      return readdirSync(join(directory, "waiting")).length
    } catch {
      return 0
    }
  }
  const until = async (count: number): Promise<void> => {
    while (waiting() < count) await Bun.sleep(5)
  }
  const deliveries = delivery.createCodexDelivery({
    sessionId: () => SESSION,
    inboxDirectory: (sessionId) => inbox.codexInboxDirectory(pluginData, sessionId),
    queue: () => Promise.reject(new Error("the turn never ends here, so nothing is queued")),
    warn: (text) => process.stderr.write(`${text}\n`),
    pollMs: 20,
  })
  deliveries.turnStarted()
  const writes = [deliveries.deliver(card)]
  await until(1)
  writes.push(deliveries.deliver(person))
  await until(2)
  const hook = Bun.spawn([process.execPath, join(plugin, "hooks", "codex-tool-hook.ts")], {
    env: {
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      PATH: process.env["PATH"] ?? "",
      PLUGIN_DATA: pluginData,
    },
    stdin: new TextEncoder().encode(
      JSON.stringify({ hook_event_name: "PostToolUse", session_id: SESSION }),
    ),
    stdout: "pipe",
    stderr: "inherit",
  })
  const printed = await new Response(hook.stdout).text()
  if ((await hook.exited) !== 0) throw new Error("the hook failed")
  await Promise.all(writes)
  await deliveries.stop()
  const context: unknown = JSON.parse(printed).hookSpecificOutput?.additionalContext
  if (typeof context !== "string") throw new Error(`the hook printed no context: ${printed}`)
  const here = import.meta.dir
  rmSync(join(here, "taken"), { force: true, recursive: true })
  cpSync(join(directory, "taken"), join(here, "taken"), { recursive: true })
  writeFileSync(join(here, "context.txt"), context)
} finally {
  rmSync(pluginData, { force: true, recursive: true })
}
