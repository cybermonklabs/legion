/**
 * host-dispatch-contract: the typed contract between an Envoy plugin and
 * its Dispatch sidecar, carried over host-abi.
 *
 * Both Claude Code and Codex use this contract. The Envoy plugin (server)
 * delivers person-turn events and exposes conversation state. The Dispatch
 * plugin (client) accepts or refuses each event and exposes a live view.
 *
 * Shape decisions:
 * - `person-turn` is the only event type the Dispatch plugin handles.
 *   Other event types are refused with reason "not a person-turn".
 * - `identity` is the dedupe key (the Dispatch delivery identity, not
 *   the session identity). Missing identity is a refusal.
 * - `content` is required. A message with no content is not a person's turn.
 * - `mode` distinguishes Send from Aside. The Dispatch plugin uses it
 *   for timeout selection (acceptUserTurn reads it via rendered.delivery.mode).
 * - `conversation` scopes the turn. On Codex, one thread is one conversation.
 * - `actor` and `issueKey` are Dispatch metadata for the take.
 * - `messageId` is the NATS message ID or frame reply key.
 */

/** The event data the Envoy plugin delivers to the Dispatch subscriber. */
export interface PersonTurnEvent {
  readonly type: "person-turn"
  readonly messageId: string
  readonly identity: string
  readonly session: string
  readonly mode: "aside" | "steer"
  readonly content: unknown
  readonly conversation: string
  readonly actor?: unknown
  readonly issueKey?: string
}

/** What the Dispatch subscriber returns for each event. */
export interface PersonTurnDisposition {
  readonly id: string
  readonly accepted: boolean
  /**
   * When accepted, the processed turn detail.
   * When refused, the reason.
   */
  readonly result?: PersonTurnAccepted | PersonTurnRefused
}

export interface PersonTurnAccepted {
  readonly kind: "processed"
  readonly messageId: string
  readonly conversation: string
  readonly identity: string
  readonly at: number
}

export interface PersonTurnRefused {
  readonly kind: "refused"
  readonly messageId: string
  readonly reason: string
  readonly at: number
}

/**
 * Subscriber lifecycle phases.
 *
 * The Dispatch plugin tracks these for the live view. The Envoy gate
 * uses the host-abi server's everSubscribed set to distinguish
 * standalone (NO_SUBSCRIBER) from disconnected (SUBSCRIBER_DISCONNECTED).
 *
 * Paths:
 *   not-started → connecting → connected → disconnected (socket drop)
 *                            → failed (bind or subscribe rejected)
 *
 * On reconnect: a new MCP server process starts, calls connectSubscriber,
 * and transitions from not-started → connecting → connected.
 */
export type SubscriberPhase =
  | "not-started"
  | "connecting"
  | "connected"
  | "disconnected"
  | "failed"

/**
 * The live projection the dispatch_status tool returns.
 *
 * Fields:
 *   session       — the session ID this plugin serves
 *   conversation  — from host-abi conversation method (Envoy's ConversationWatcher state)
 *   subscriber    — the lifecycle phase of the host-abi subscriber connection
 *   lastProcessed — the last accepted person-turn (messageId, conversation, identity, at)
 *   lastRefused   — the last refused person-turn (messageId, reason, at)
 */
export interface DispatchStatusProjection {
  readonly session: string
  readonly conversation: unknown
  readonly subscriber: SubscriberPhase
  readonly lastProcessed?: PersonTurnAccepted
  readonly lastRefused?: PersonTurnRefused
}

/**
 * Host-abi method names the Dispatch plugin calls on the Envoy server.
 *
 * Both Claude Code and Codex expose these methods on their host-abi server.
 * The Dispatch plugin calls them through HostAbiClient.call(method, session).
 */
export const HOST_ABI_METHODS = {
  /** Returns the current conversation state. */
  conversation: "conversation",
  /** Returns the current turn state (running, idle, last ended). */
  turnState: "turn-state",
} as const

/**
 * Validates that an event data object is a well-formed PersonTurnEvent.
 * Returns a reason string on failure, undefined on success.
 */
export function validatePersonTurnEvent(
  data: Readonly<Record<string, unknown>>,
  session: string,
): string | undefined {
  if (data.type !== "person-turn") return "not a person-turn"
  if (data.session !== session) return "wrong session"
  if (data.identity === undefined || data.identity === "") return "missing identity"
  if (data.content === undefined) return "missing content"
  return undefined
}
