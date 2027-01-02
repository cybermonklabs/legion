import { expect, test } from "bun:test"
import { mkdir, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { decideDelivery } from "@legion/envoy-client/host/identity"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { unreadRowPrompt } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { personIdentity, takeOverClaudeRecords } from "../src/claude-record-takeover"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import { storedRow } from "./claude-stored-rows"

const temp = temporaryDirectories("claude-review-identity-")

test.each(["prompt", "held"] as const)(
  "a numbered Claude %s gives its take only to that attempt in both unknown modes",
  async (kind) => {
    const root = temp()
    const stateDirectory = join(root, "state")
    const sessionId = "0c3b6f6e-0000-4000-8000-000000000001"
    const messageId = "019c0000-0000-7000-8000-000000000001"
    const binding = { sessionId, journalId: sessionId }
    const transcriptPath = join(root, `${sessionId}.jsonl`)
    const now = Date.now()
    const at = now - 73 * 3_600_000
    const prompt = unreadRowPrompt([
      { kind: "person", messageId, attempt: 2, text: "Ship the release." },
    ])
    await writeFile(
      transcriptPath,
      `${JSON.stringify(
        storedRow("2.1.358", kind, {
          sessionId,
          uuid: "numbered-prompt",
          text: kind === "prompt" ? prompt : `The claude-envoy plugin sent a message:\n${prompt}`,
          at,
        }),
      )}\n`,
    )
    await mkdir(join(stateDirectory, "turns"), { recursive: true })
    await writeFile(
      userTurnStateFile(stateDirectory, sessionId),
      JSON.stringify({
        handled: [1, 2, 3].map((attempt) => `${messageId}#${attempt}`),
        commands: [],
        rows: [],
      }),
    )
    await recordTakenMessage(stateDirectory, { sessionId, messageId })
    const mark = join(takenMessagesDirectory(stateDirectory, sessionId), takenMarkerName(messageId))
    await utimes(mark, new Date(at), new Date(at))
    const records = createClaudeHostRecords({ binding, configDir: root, transcriptPath })
    const opened = await takeOverClaudeRecords({
      binding,
      records,
      stateDirectory,
      now: () => now,
    })
    if (opened.kind !== "found") throw new Error(JSON.stringify(opened))
    for (const mode of ["aside", "steer"] as const) {
      const decisions = [1, 2, 3].map(
        (attempt) =>
          decideDelivery(
            opened.value,
            personIdentity(binding, messageId, attempt, mode),
            undefined,
            now,
          ).kind,
      )
      expect(decisions).toEqual(["unseen", "handled", "unseen"])
    }
  },
)
