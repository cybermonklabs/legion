import { join } from "node:path"
import { addToCodexQueue, type CodexRelayBinding } from "../src/codex/codex-cli"
import { codexPhaseNewsDirectory } from "../src/legion/codex-phase-news"
import { writeAtomicStateFile } from "../src/session-state"

export async function queueOlderDelivery({
  remote,
  home,
  threadId,
  text,
  deliveryKey,
  prepared,
}: {
  readonly remote: string
  readonly home: string
  readonly threadId: string
  readonly text: string
  readonly deliveryKey: string
  readonly prepared?: CodexRelayBinding | undefined
}): Promise<void> {
  const clientId = Bun.randomUUIDv7()
  await writeAtomicStateFile(
    join(codexPhaseNewsDirectory(home, threadId), `${clientId}.json`),
    JSON.stringify({ threadId, deliveryKey, prepared }),
  )
  await addToCodexQueue({ remote, threadId, text, clientId })
}
