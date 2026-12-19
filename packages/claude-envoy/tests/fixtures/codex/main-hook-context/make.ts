/**
 * Makes this directory's fixture with the Codex plugin of the checkout at the first argument, run
 * once: that plugin's `putInbox` puts an agent's Envoy card and then a person's Dispatch message
 * into a session's inbox, and its `takeInbox` takes both into one hook context, as its
 * `PostToolUse` hook calls it (`hooks/codex-tool-hook.ts`). Every module it runs is loaded from
 * that checkout by its absolute path, which only the command line names; none is this checkout's.
 *
 *     bun tests/fixtures/codex/main-hook-context/make.ts /path/to/checkout
 *
 * It writes `taken/`, the files `takeInbox` left there, and `context.txt`, that plugin's
 * `inboxContext` of what it took, which its hook prints and Codex records in the rollout as the
 * context's developer item.
 */
import { cpSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"

/** An inbox line as that plugin's server builds it from an Envoy frame. */
interface Item {
  readonly content: string
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly take?: { readonly sessionId: string; readonly messageId: string }
}

const checkout = process.argv[2]
if (checkout === undefined) throw new Error("usage: make.ts <checkout of the plugin to run>")
const inbox: {
  codexInboxDirectory(stateDirectory: string, sessionId: string): string
  putInbox(directory: string, item: Item): Promise<string>
  takeInbox(
    directory: string,
    taker: "hook",
    maxContextBytes: number,
  ): Promise<readonly { readonly item: Item }[]>
  inboxContext(items: readonly Item[]): string
  HOOK_CONTEXT_MAX_BYTES: number
} = await import(join(checkout, "packages", "claude-envoy", "src", "codex", "codex-inbox.ts"))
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
  await inbox.putInbox(directory, card)
  await inbox.putInbox(directory, person)
  const taken = await inbox.takeInbox(directory, "hook", inbox.HOOK_CONTEXT_MAX_BYTES)
  if (taken.length !== 2) throw new Error(`the hook took ${taken.length} lines, not both`)
  const here = import.meta.dir
  rmSync(join(here, "taken"), { force: true, recursive: true })
  cpSync(join(directory, "taken"), join(here, "taken"), { recursive: true })
  writeFileSync(join(here, "context.txt"), inbox.inboxContext(taken.map(({ item }) => item)))
} finally {
  rmSync(pluginData, { force: true, recursive: true })
}
