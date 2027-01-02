import { dirname } from "node:path"
import { projectRecords } from "@legion/envoy-client/host/records"
import { until } from "@legion/test-fixtures/wait"
import type { ClaudeHostRecords } from "../src/claude-host-records"
import { claudeMailHarness } from "../src/claude-mail-harness"
import {
  type ChannelSession,
  type ChannelSessionOptions,
  startChannelSession,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { noMod, sessionOptions } from "./channel-session-harness"
import { StandInEnvoy } from "./stand-in-envoy"

const open = new Set<ChannelSession>()

export async function endSessions(): Promise<void> {
  await Promise.all(Array.from(open, (session) => session.shutdown()))
  open.clear()
}

export async function mailOn(
  sessionId: string,
  transcriptPath: string,
  records: ClaudeHostRecords,
  notifier: ChannelSessionOptions["notifier"],
) {
  const envoy = new StandInEnvoy()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(sessionId, "/tmp"), dirname(transcriptPath), {
      native: envoy.options(claudeMailHarness(noMod())),
      notifier,
      hostRecords: {
        file: () => transcriptPath,
        async open({ binding }) {
          const saved = await records.read(binding)
          const view = saved.kind === "absent" ? projectRecords(binding, []) : saved
          return view.kind === "found"
            ? { kind: "found", value: { records, view: view.value } }
            : view
        },
      },
    }),
  )
  open.add(session)
  await until("the path to Envoy to open", () => envoy.libraries.length > 0)
  let given = 0
  return {
    session,
    give: (raw: string) => envoy.library.give(`m-${++given}`, raw),
  }
}
