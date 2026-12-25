import { z } from "zod"
import { admitPrompt, hookHost } from "../src/codex/codex-admission"
import { DISPATCH_MARKER, dispatchMessageId } from "../src/codex/codex-message-id"

const stdin = await Bun.stdin.text()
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
  if (!admitPrompt(options, hookHost(), input.cwd, pluginRoot, messageId)) {
    process.stdout.write(JSON.stringify({ continue: false, suppressOutput: true }))
  }
} catch (error) {
  process.stderr.write(`envoy: Codex admission unavailable: ${String(error)}\n`)
  if (marked) process.stdout.write(JSON.stringify({ continue: false, suppressOutput: true }))
}
process.exit(0)
