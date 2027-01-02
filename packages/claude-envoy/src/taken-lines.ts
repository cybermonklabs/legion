import {
  comparableLines,
  DELIVERY_DUPLICATE_WINDOW_MS,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import { type HandledIdentity, REPEAT_LINES } from "@legion/envoy-client/host/identity"
import type { RecordView } from "@legion/envoy-client/host/records"

export interface UnnamedLine {
  readonly at?: number | undefined
  readonly text: string
  readonly isCut?: boolean
}

export interface TakenLines {
  readonly named: ReadonlySet<string>
  readonly namedAttempts?: ReadonlyMap<string, ReadonlySet<number>>
  readonly unnamed: readonly UnnamedLine[]
  readonly unread: readonly number[]
}

export interface OpenTake {
  readonly takenAt: number
  readonly until: number
}

const LINE_BEFORE_MARK_MAX_MS = 5 * 60_000

export function spokenWords(text: string): string {
  return comparableLines(text)
    .filter((line) => line !== PICTURE_PLACEHOLDER && !REPEAT_LINES.includes(line))
    .join("\n")
}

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
  const isWhole = sought === "" || `\n${held}\n`.includes(`\n${sought}\n`)
  return isWhole || (isCut === true && sought.startsWith(held))
}

export function mayHoldTaken(
  { unnamed, unread }: TakenLines,
  { takenAt, until }: OpenTake,
  words: string,
): boolean {
  const from = takenAt - LINE_BEFORE_MARK_MAX_MS
  if (unread.some((at) => at === Infinity || (at >= from && at <= until))) return true
  return unnamed.some(
    (line) => (line.at ?? takenAt) >= from && (line.at ?? takenAt) <= until && holds(line, words),
  )
}
