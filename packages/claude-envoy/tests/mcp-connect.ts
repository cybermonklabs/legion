import { LONGEST_TIMER_MS, settled, timeLeft } from "@legion/test-fixtures/wait"
import type { Client } from "@modelcontextprotocol/sdk/client/index.js"
import type { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { untilTheGuard } from "./row-deadline"

export async function connectedToServer(
  client: Client,
  transport: StdioClientTransport,
  stderr: () => string,
  guardMs?: number,
): Promise<void> {
  await client.connect(transport, { timeout: untilTheGuard(guardMs) }).catch((error: unknown) => {
    throw new Error(
      `the channel server did not answer initialize: ${String(error)}; its stderr: ${stderr()}`,
    )
  })
}

const PAST_THE_DEADLINE_MS = 1_000

export function pastTheDeadline(): number {
  return Math.min(LONGEST_TIMER_MS, timeLeft() + PAST_THE_DEADLINE_MS)
}

export async function connectedBeforeTheDeadline(
  client: Client,
  transport: StdioClientTransport,
  stderr: () => string,
): Promise<void> {
  await settled(
    "the channel server's answer to initialize",
    client.connect(transport, { timeout: pastTheDeadline() }),
  ).catch((error: unknown) => {
    throw new Error(
      `the channel server did not answer initialize: ${String(error)}; its stderr: ${stderr()}`,
    )
  })
}

export function toolAnswer(
  client: Client,
  what: string,
  params: Parameters<Client["callTool"]>[0],
) {
  return settled(what, client.callTool(params, undefined, { timeout: pastTheDeadline() }))
}
