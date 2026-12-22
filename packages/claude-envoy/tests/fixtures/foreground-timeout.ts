import { tmuxPaneInput } from "../../src/session-title"

const ending = process.argv[2]
// The lookup's one bound, which its two ps calls share. Six seconds, so the leader rows' 3 s ids
// answer still leaves the leader ps about 3 s on a loaded runner, where Bun's spawn and read
// overhead alone has reached 700 ms. The abort rows' 20 s is far past the stand-in ps's 10 s
// descendant, so only the abort ends their call in time.
const boundMs = ending === "abort" ? 20_000 : 6_000
// The leader rows' first ps answers after 3 s: a bound per ps would end their lookup that much
// past the shared one.
const idsAnswerMs = 3_000
const order: string[] = []
let reason = ""
let ready = 0
const report = (): void => {
  process.stdout.write(JSON.stringify({ order, reason, ready }))
}
let armed = false

const input = tmuxPaneInput(
  { TMUX: "/unused,4242,0", TMUX_PANE: "%3" },
  {
    ownPane: () => true,
    foreground: {
      platform: "darwin",
      // The lookup asks for its parent just before it takes its deadline, so the timeout rows'
      // two timers are armed from the same start: one a millisecond short of the shared bound,
      // and one a millisecond short of the bound per ps the leader rows would reach.
      parentPid: () => {
        if (!armed && ending === "timeout") {
          armed = true
          setTimeout(() => order.push(`${boundMs - 1} ms`), boundMs - 1)
          setTimeout(
            () => {
              order.push(`${idsAnswerMs + boundMs - 1} ms`)
              report()
            },
            idsAnswerMs + boundMs - 1,
          )
        }
        return 900
      },
      timeoutMs: boundMs,
    },
    // The row's time left, from its argument, so the stand-in tmux's answer waits on no fixed second.
    tmuxTimeoutMs: Number(process.argv[3]),
  },
)
if (input === undefined) throw new Error("expected a pane input")
const abort = new AbortController()
void input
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
  .then((answer) => {
    reason = answer
    order.push("answer")
  })
if (process.argv[2] === "abort") {
  const reader = Bun.stdin.stream().getReader()
  await reader.read()
  await reader.cancel()
  order.push("abort")
  setTimeout(() => {
    order.push("1 s after the abort")
    report()
  }, 1_000)
  abort.abort()
}
