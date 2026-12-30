import { queryTmux } from "../../src/session-title"

// The SIGTERM row's child, started with the stand-in tmux first on its PATH. It reports the order
// of what it saw on its one event loop, which fires the earlier deadline first however loaded the
// machine: a timer a millisecond short of the call's one-second bound, armed before the call, the
// call's answer, and a timer at twice the bound, armed once the call has armed its own. queryTmux
// spawns the stand-in and arms its bound before it first awaits, so a slow spawn moves the bound
// and the later timer alike. A bound that grew past 2 s leaves the answer out.
const which = Bun.which("tmux")
const order: string[] = []
setTimeout(() => order.push("999 ms"), 999)
const answering = queryTmux("/nonexistent/tmux.sock", "%0", "x")
setTimeout(() => {
  order.push("2000 ms")
  process.stdout.write(JSON.stringify({ which, order }))
}, 2_000)
order.push(`answer ${String(await answering)}`)
