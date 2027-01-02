import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { place } from "@legion/envoy-client/host/placed"
import type { PersonEnd } from "@legion/envoy-client/host/session-mail-host"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { type ClaudeRecordRuntime, createClaudeRecordRuntime } from "../src/claude-record-delivery"
import type { UserTurnRouter } from "../src/user-turn-router"

export async function openRuntime(
  sessionId: string,
  configDir: string,
): Promise<ClaudeRecordRuntime> {
  const binding = { sessionId, journalId: sessionId }
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "", { flag: "a" })
  const runtime = createClaudeRecordRuntime({
    binding,
    records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
  })
  await runtime.append([
    runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  return runtime
}

export function carry(router: UserTurnRouter, sessionId: string, raw: string) {
  const subject = legacyAgentSubject(sessionId)
  const rendered = renderInbound(raw, sessionId, subject)
  const { delivery } = rendered
  if (delivery === undefined) throw new Error("this is no message of a person")
  const identity = frameIdentity(sessionId, rendered, "mail:1")
  const message = { delivery, identity, lines: [], rendered, startsTurn: true, subject }
  return place<PersonEnd>(
    (work) => router.carryOut(message, async () => undefined, work),
    async () => "seen",
  )
}
