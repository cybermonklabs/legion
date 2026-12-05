// This hook must remain synchronous: Codex 0.154.0 runs it before recording or sampling a prompt.
import { z } from "zod"
import { claimAdmission, hookHost, observeAdmissionHook } from "../src/codex/codex-admission"
import { DISPATCH_MARKER, dispatchMessageId } from "../src/codex/codex-message-id"

const stdin = await Bun.stdin.text()
// Decided before parsing: an error may block only a prompt that can bear a Send's marker. Every
// other prompt, including one of a fork or ephemeral session with no transcript, continues.
let marked = stdin.includes(DISPATCH_MARKER)
try {
  const input = z
    .object({
      prompt: z.string(),
      session_id: z.string().min(1),
      transcript_path: z.string().nullish(),
      cwd: z.string(),
    })
    .parse(JSON.parse(stdin))
  const messageId = dispatchMessageId(input.prompt)
  marked = messageId !== undefined
  if (input.transcript_path == null) {
    if (marked) throw new Error("a marked Send needs the native transcript to check its row")
    process.exit(0)
  }
  const stateDirectory = process.env["PLUGIN_DATA"] ?? process.env["CLAUDE_PLUGIN_DATA"]
  const pluginRoot = process.env["PLUGIN_ROOT"] ?? process.env["CLAUDE_PLUGIN_ROOT"]
  if (!stateDirectory || !pluginRoot) {
    throw new Error("native admission needs the plugin's state and install directories")
  }
  const options = {
    stateDirectory,
    sessionId: input.session_id,
    transcriptPath: input.transcript_path,
  }
  const host = hookHost()
  // A record of native execution, not a declaration: the server queues nothing without it.
  observeAdmissionHook(options, host, input.cwd, pluginRoot)
  if (messageId !== undefined && !claimAdmission(options, messageId, host)) {
    process.stdout.write(JSON.stringify({ continue: false, suppressOutput: true }))
  }
} catch (error) {
  process.stderr.write(`envoy: Codex admission unavailable: ${String(error)}\n`)
  // An error is not proof that the Send is new. Codex treats nonzero hook errors as nonblocking,
  // so explicitly stop the marked prompt and return valid control output with exit status zero.
  if (marked) process.stdout.write(JSON.stringify({ continue: false, suppressOutput: true }))
}
process.exit(0)
