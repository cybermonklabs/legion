import { expect } from "bun:test"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { directSubject, FakeNats, testOnBothPaths, waitFor } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = temporaryDirectories("inbox-sender-", { root: memoryRoot() })

testOnBothPaths(
  "the inbox lists a sender that is a publisher's name, or none, by the message's source",
  async (optionsOn) => {
    const connection = new FakeNats()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity("ses_claude", "/tmp"), scratchState(), { connection }),
    )
    const sent = [
      { source: "agent", source_session: "slack" },
      { source_session: " GitHub" },
      { source: "slack", source_session: "dispatch" },
      { source: "agent", source_session: "legion-daemon:infra" },
      { source: "" },
      { source: "agent", sender: { session_id: "github" } },
      { source: "agent", sender: { session_id: "legion-daemon:INFRA", title: "Coordinator" } },
    ]
    try {
      for (const [index, sender] of sent.entries()) {
        const envelope = { event_id: `evt-${index}`, payload_summary: "hello", ...sender }
        connection.emitRelay("ses_claude", {
          subject: directSubject,
          seq: index + 1,
          raw: JSON.stringify(envelope),
          reply: `_INBOX.${index}`,
        })
      }
      await waitFor(
        async () => session.delivery.inbox().length === sent.length,
        `${sent.length} messages in the inbox`,
        () => `it holds ${session.delivery.inbox().length}`,
      )

      expect(session.delivery.inbox().map(({ from }) => from)).toEqual([
        "legion-daemon:INFRA (Coordinator)",
        "agent",
        "agent",
        "legion-daemon:infra",
        "slack",
        "agent",
        "agent",
      ])
    } finally {
      await session.shutdown()
    }
  },
)
