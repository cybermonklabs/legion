// One channel server's phase hook endpoint (`../src/legion-phase-hook`) in a process of its own,
// for a test that kills the process and starts another over the same files. Each stdin line is a
// hook call `{ seq, input }`, answered on stdout as `{ seq, answer }`, or the channel server's hand
// of an inbox line to the bridge `{ seq, handOver: { uuid, text } }`; each effect the endpoint has
// on the daemon, the listener, the bridge's inbox or the claim is a stdout line `{ effect, at, ... }`.
//
// The environment names the session's files and what the daemon says: `PHASE_CONFIG_DIR` (where
// the stall record lives), `PHASE_STATE_DIR` (the session's Dispatch state directory),
// `PHASE_ROLE` (`implementer`, `architect`, or `none` for no claim) and `PHASE_OWES` (`work` or
// `nothing`); the `LEGION_STALL_*` limits are the endpoint's own.
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { createPhaseHookEndpoint, paneReminderLog, phaseStallFile } from "../src/legion-phase-hook"

const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const WORK = "the implementing phase of LEGION-208"

const say = (line: object): void => {
  process.stdout.write(`${JSON.stringify(line)}\n`)
}
const effect = (name: string, detail: object = {}): void =>
  say({ effect: name, at: Date.now(), ...detail })

const env = process.env
const claimFor = (role: ClaimCapability["role"]): ClaimCapability => ({
  sessionID: SESSION,
  tree: "LEGION-208",
  issue: "LEGION-208",
  role,
  secret: "U2VjcmV0",
  claimToken: `legion-legion-legion-208-${role}`,
  generation: 1,
})
const claim =
  env["PHASE_ROLE"] === "none"
    ? undefined
    : claimFor(env["PHASE_ROLE"] === "architect" ? "architect" : "implementer")

const booted = Promise.resolve()
const endpoint = createPhaseHookEndpoint({
  stateFile: phaseStallFile(env["PHASE_CONFIG_DIR"] ?? "", SESSION),
  claim: () => claim,
  booted,
  firstTurnStarted: () => effect("firstTurnStarted"),
  sessionStateDirectory: () => env["PHASE_STATE_DIR"] ?? "",
  readOwed: async (input) => {
    effect("owed", { input })
    return env["PHASE_OWES"] === "work" ? { owes: true, work: WORK } : { owes: false, work: "" }
  },
  reportActivity: async (input) => effect("activity", { input }),
  inbox: async (text) => effect("inbox", { text }),
  publish: async (input) => {
    effect("publish", { input })
    return {}
  },
  env: { ...env, LEGION_PROJECT: "legion" },
  log: paneReminderLog(() => undefined),
})
// After the endpoint's own boot step, which arms a claimed worker's resume reminder.
void booted.then(() => effect("booted", { claimed: claim?.role ?? null }))

let buffered = ""
process.stdin.setEncoding("utf8")
process.stdin.on("data", (chunk: string) => {
  buffered += chunk
  for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
    const { seq, input, handOver } = JSON.parse(buffered.slice(0, end)) as {
      seq: number
      input?: unknown
      handOver?: { uuid: string; text: string }
    }
    buffered = buffered.slice(end + 1)
    // The phase hook receives no hand-over at this code: nothing ties a submitted prompt to the
    // inbox line that carried it, so the hand-over is answered and records nothing.
    if (handOver !== undefined) say({ seq, answer: {} })
    else void endpoint.handle(input).then((answer) => say({ seq, answer }))
  }
})
process.stdin.on("end", () => {
  endpoint.stop()
  process.exit(0)
})
say({ ready: true })
