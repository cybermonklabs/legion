// The native user row ids of the lines the Legion bridge's inbox writes (`./legion-inbox`). They
// are pure functions of a message id and an attempt, kept apart from the inbox's socket so that a
// module that only reads or names such a row, as the session hook's record of user turns does
// (`./user-turn-state`), opens no socket and imports nothing that does.
import { createHash } from "node:crypto"
import type { ChannelNotification } from "./envoy-channel-server"

/** A Dispatch message UUID stays its native UUID. Other event ids get one stable UUID. A row an
 *  earlier release wrote for a person's Send, or for a card of one, carries its message's UUID
 *  alone, which names no attempt. */
export function inboxUserUUID(id: string): string {
  if (/^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(id)) {
    return id.toLowerCase()
  }
  const bytes = createHash("sha256").update(id).digest().subarray(0, 16)
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x50
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80
  const hex = bytes.toString("hex")
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

/** The most attempts of one message Dispatch stores (`message_deliveries.attempt`, a Postgres
 *  `int`), which is the most the low 31 bits of a row id hold. */
export const ATTEMPT_MAX = 0x7fff_ffff

/**
 * The native user row id of a person's Send of one Dispatch attempt, and of a card of that same
 * attempt (`ChannelNotification.nativeAttempt`), on a bridge that guards it (`InboxRows` in
 * `./legion-inbox`): its message's tag (`inboxUserUUID`) with the low 31 bits XORed with the
 * attempt, every other bit, the version and variant bits among them, as the tag has them. A row of
 * one attempt is then evidence of no other, and is never the tag itself. Every row id of one
 * message is equal outside the low 31 bits, which is how a guarded bridge finds an earlier
 * release's row or line of the message, also after a restart: a match of 91 random bits of a
 * UUIDv4 message id, so another message's row id matches by chance only. An attempt Dispatch could
 * not store is refused, never cut down to 31 bits.
 */
export function inboxAttemptUUID(
  attempt: NonNullable<ChannelNotification["nativeAttempt"]>,
): string {
  if (!Number.isInteger(attempt.attempt) || attempt.attempt < 1 || attempt.attempt > ATTEMPT_MAX) {
    throw new RangeError(
      `attempt ${attempt.attempt} of message ${attempt.messageId} is outside 1..${ATTEMPT_MAX}`,
    )
  }
  const tag = inboxUserUUID(attempt.messageId)
  const low = (Number.parseInt(tag.slice(-8), 16) ^ attempt.attempt) >>> 0
  return `${tag.slice(0, -8)}${low.toString(16).padStart(8, "0")}`
}

/** The attempt of message `messageId` whose row id is `uuid` (`inboxAttemptUUID`), read back from
 *  the low 31 bits; undefined for a row id of the message alone or of another message. */
export function attemptOfInboxRow(
  messageId: string,
  uuid: string,
): NonNullable<ChannelNotification["nativeAttempt"]> | undefined {
  const tag = inboxUserUUID(messageId)
  const attempt = (Number.parseInt(tag.slice(-8), 16) ^ Number.parseInt(uuid.slice(-8), 16)) >>> 0
  if (attempt < 1 || attempt > ATTEMPT_MAX) return undefined
  const found = { messageId, attempt }
  return inboxAttemptUUID(found) === uuid.toLowerCase() ? found : undefined
}
