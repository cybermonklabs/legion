import { LONGEST_TIMER_MS, settled, timeLeft } from "@legion/test-fixtures/wait"
import type { Client } from "@modelcontextprotocol/sdk/client/index.js"
import type { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"

/** How far past the row's deadline a request's own timeout lands (`pastTheDeadline`). */
const PAST_THE_DEADLINE_MS = 1_000

/**
 * The timeout to give a request that a shared wait (`until`'s probe, or `settled`) waits on (an
 * MCP request's `timeout`, or the `AbortSignal.timeout` of a shared Codex tool call): a second
 * past the row's deadline, so the wait gives up first and names its fact. A request whose
 * timeout is the deadline itself (`timeLeft()`) races it, and when the SDK's timer wins the row
 * fails naming only "MCP error -32001: Request timed out". The SDK's own default, 60 s, would end
 * a request that a loaded host still answers inside the row's deadline. It is capped as
 * `timeLeft()` is, at the longest delay a timer takes, so that it can be handed to a timer.
 */
export function pastTheDeadline(): number {
  return Math.min(LONGEST_TIMER_MS, timeLeft() + PAST_THE_DEADLINE_MS)
}

/**
 * Connects `client` to the channel server `transport` starts: the wait for its answer to
 * `initialize` ends at the row's deadline (`settled`), naming it, with the request's own timeout
 * just past that deadline (`pastTheDeadline`) in place of the MCP SDK's 60 s, and fails by name,
 * with what the server wrote to stderr, when the server never answers.
 */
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

/**
 * The answer to the tool call `params`, waited on through `settled` until the row's deadline, with
 * the request's own timeout a second past it (`pastTheDeadline`), so the wait names `what` first.
 */
export function toolAnswer(
  client: Client,
  what: string,
  params: Parameters<Client["callTool"]>[0],
) {
  return settled(what, client.callTool(params, undefined, { timeout: pastTheDeadline() }))
}

/** The server's tool list, waited on as `toolAnswer` waits on a tool call's answer. */
export function toolList(client: Client) {
  return settled(
    "the server's tool list",
    client.listTools(undefined, { timeout: pastTheDeadline() }),
  )
}
