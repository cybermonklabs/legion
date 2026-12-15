import { tmuxPaneInput } from "../../src/session-title"

const input = tmuxPaneInput(
  { TMUX: "/unused,4242,0", TMUX_PANE: "%3" },
  {
    ownPane: () => true,
    // Three seconds, so the leader rows' 2.25 s ids answer still leaves the leader ps about 750 ms
    // on a loaded runner, where the default second left it about 250 ms less Bun's overhead. The
    // abort rows take 20 s, far past their upper bound, so only the abort ends the call in time.
    foreground: {
      platform: "darwin",
      parentPid: () => 900,
      timeoutMs: process.argv[2] === "abort" ? 20_000 : 3_000,
    },
  },
)
if (input === undefined) throw new Error("expected a pane input")
const abort = new AbortController()
let ready = 0
const started = Date.now()
const result = input
  .key(
    "Escape",
    {
      ready: async () => {
        ready += 1
        return true
      },
      current: () => true,
      beforeWrite: () => undefined,
    },
    abort.signal,
  )
  .then(
    () => "unexpected key",
    (error: unknown) => String(error),
  )
if (process.argv[2] === "abort") {
  const reader = Bun.stdin.stream().getReader()
  await reader.read()
  await reader.cancel()
  abort.abort()
}
const reason = await result
process.stdout.write(JSON.stringify({ reason, ready, elapsed: Date.now() - started }))
