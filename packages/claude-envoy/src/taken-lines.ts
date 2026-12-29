import {
  comparableLines,
  DELIVERY_DUPLICATE_WINDOW_MS,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { RecordView } from "@legion/envoy-client/host/records"

/** An input that nothing ties to a message. */
export interface UnnamedLine {
  readonly at?: number | undefined
  readonly text: string
  /** The line holds only the beginning of what was sent. */
  readonly isCut?: boolean
}

/** What the conversation can say of the messages that an earlier release marked as taken. */
export interface TakenLines {
  /** The messages whose own line it holds. */
  readonly named: ReadonlySet<string>
  readonly unnamed: readonly UnnamedLine[]
  /** The times of the inputs that cannot be read. One without a time has no end. */
  readonly unread: readonly number[]
}

/** The mark of a message that no line names. Its own line can be one of those written until `until`. */
export interface OpenTake {
  readonly takenAt: number
  readonly until: number
}

const LINE_BEFORE_MARK_MAX_MS = 5 * 60_000

/** The words of a text as each host stores them, without pictures and the space around its lines. */
export function spokenWords(text: string): string {
  return comparableLines(text)
    .filter((line) => line !== PICTURE_PLACEHOLDER)
    .join("\n")
}

/** The open mark that this copy asks about. Another attempt asks for 72 hours. */
export function openTake(
  { attempts }: RecordView,
  { person }: HandledIdentity,
  now: number,
): OpenTake | undefined {
  if (person === undefined) return undefined
  for (const { payload } of attempts.values()) {
    const { acceptedAt, identity, takenAt } = payload
    if (takenAt === undefined || identity.person?.id !== person.id) continue
    const isSameAttempt = identity.person.attempt === person.attempt
    if (isSameAttempt || now - takenAt < DELIVERY_DUPLICATE_WINDOW_MS)
      return { takenAt, until: acceptedAt }
  }
  return undefined
}

function holds({ text, isCut }: UnnamedLine, words: string): boolean {
  const held = spokenWords(text)
  const sought = spokenWords(words)
  return held.includes(sought) || (isCut === true && sought.startsWith(held))
}

/**
 * Whether the conversation can hold the marked message. A line holds the words of the copy, or the
 * corrected ones that Dispatch gave for them.
 */
export async function mayHoldTaken(
  { unnamed, unread }: TakenLines,
  { takenAt, until }: OpenTake,
  words: string,
  presentWords: () => Promise<string | undefined>,
): Promise<boolean> {
  const from = takenAt - LINE_BEFORE_MARK_MAX_MS
  if (unread.some((at) => at === Infinity || (at >= from && at <= until))) return true
  const near = unnamed.filter(({ at = takenAt }) => at >= from && at <= until)
  if (near.length === 0) return false
  if (near.some((line) => holds(line, words))) return true
  const present = await presentWords()
  return present === undefined || near.some((line) => holds(line, present))
}
