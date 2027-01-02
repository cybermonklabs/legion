import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { startNative, tool } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { SESSION } from "./stopped-session"

isolatePaneEnvironment()

test("the inbox lists a sender that is a publisher's name, or none, by the message's source", async () => {
  const run = await startNative()
  const sent = [
    { source: "agent", source_session: "slack" },
    { source_session: " GitHub" },
    { source: "slack", source_session: "dispatch" },
    { source: "agent", source_session: "legion-daemon:infra" },
    { source: "" },
    { source: "agent", sender: { session_id: "github" } },
    { source: "agent", sender: { session_id: "legion-daemon:INFRA", title: "Coordinator" } },
  ]
  const topic = legacyAgentSubject(SESSION)
  for (const [index, sender] of sent.entries()) {
    const id = `evt-${index}`
    const envelope = { event_id: id, topic, payload_summary: "hello", ...sender }
    expect(await run.envoy.library.give(id, JSON.stringify(envelope))).toBe("handled")
  }

  const inbox = (await tool(run, "envoy_inbox", {})) as readonly { readonly from: string }[]
  expect(inbox.map(({ from }) => from)).toEqual([
    "legion-daemon:INFRA (Coordinator)",
    "agent",
    "agent",
    "legion-daemon:infra",
    "slack",
    "agent",
    "agent",
  ])
})
