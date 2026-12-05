// The Codex CLI's `PostToolUse` hook for the Envoy plugin: `codex/hooks/hooks.json`
// runs `dist/codex-tool-hook.js` after every tool call of a Codex session.
//
// It takes the messages waiting in the session's inbox (`../src/codex/codex-inbox`), oldest first
// and as many as fit under Codex's cap on a hook's text (`HOOK_CONTEXT_MAX_BYTES`), and hands them
// to Codex as the hook's `additionalContext`, which reaches the model in its very next request,
// inside the running turn (measured on Codex CLI 0.154.0). A message that does not fit, and every
// one behind it, waits for `codex queue` at the turn's end. A person's message takes the same
// durable native-host admission claim as UserPromptSubmit before any context is returned.
// With nothing waiting it prints nothing. Errors warn and return no context, without failing
// the tool call; a missing native row remains recoverable from its Dispatch reservation.

import { z } from "zod"
import { claimAdmission, hookHost } from "../src/codex/codex-admission"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  takeInbox,
} from "../src/codex/codex-inbox"

async function postToolUse(text: string): Promise<void> {
  const input = z
    .object({
      session_id: z.string().min(1),
      transcript_path: z.string().nullish(),
    })
    .parse(JSON.parse(text))
  const sessionId = input.session_id
  const pluginData = process.env["PLUGIN_DATA"] || process.env["CLAUDE_PLUGIN_DATA"]
  if (!pluginData) return
  // Only what fits under Codex's cap on a hook's text; a longer message waits for `codex queue`.
  const taken = await takeInbox(
    codexInboxDirectory(pluginData, sessionId),
    "hook",
    HOOK_CONTEXT_MAX_BYTES,
    (item) => {
      if (item.dispatchMessageId === undefined) return "take"
      try {
        if (input.transcript_path == null) throw new Error("the native transcript is missing")
        return claimAdmission(
          {
            stateDirectory: pluginData,
            sessionId,
            transcriptPath: input.transcript_path,
          },
          item.dispatchMessageId,
          hookHost(),
        )
          ? "take"
          : "skip"
      } catch (error) {
        process.stderr.write(`envoy: codex-tool-hook: admission undecided: ${String(error)}\n`)
        return "retry"
      }
    },
  )
  if (taken.length === 0) return
  process.stdout.write(
    JSON.stringify({
      hookSpecificOutput: {
        additionalContext: inboxContext(taken.map(({ item }) => item)),
        hookEventName: "PostToolUse",
      },
    }),
  )
}

try {
  await postToolUse(await Bun.stdin.text())
} catch (error) {
  process.stderr.write(
    `envoy: codex-tool-hook: ${error instanceof Error ? error.message : String(error)}\n`,
  )
}
process.exit(0)
