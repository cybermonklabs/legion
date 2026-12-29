import { envoyNoticeText } from "@legion/envoy-client/delivery-ledger"
import type { Unavailable } from "@legion/envoy-client/host/records"

const TOLD_AFTER_MS = 60_000

export interface RecordsOutageOptions {
  /** Shows a line that needs no record, since the records are what fails. */
  readonly show: (text: string) => void
  readonly stopping: () => boolean
  readonly now?: () => number
}

/**
 * Tells the agent that its records do not answer only while that costs it something, so an outage
 * of the session database leaves an idle agent alone.
 */
export interface RecordsOutage {
  /** Counts a message as waiting until `handled` settles. */
  waits(handled: Promise<unknown>): void
  refused(answer: Unavailable, file: string): void
  /** Needs no waiting message, since a session that opens no records registers nothing and gets none. */
  openRefused(answer: Unavailable, file: string): void
  answered(): void
}

const RESTORED = envoyNoticeText({
  notice: "Envoy inbound restored",
  detail:
    "Envoy can use this session's message records again, and each message that waited arrives now.",
})

function outageText({ reason, lost }: Unavailable, file: string): string {
  const end =
    lost === true
      ? " The record is gone while the session runs. A restart of the session makes it again from the conversation."
      : ""
  return envoyNoticeText({
    notice: "Envoy inbound unavailable",
    error: reason,
    detail: `Envoy cannot use this session's message records (${file}). Messages wait until it can, and none is lost. Everything else works.${end}`,
  })
}

export function recordsOutage({
  show,
  stopping,
  now = Date.now,
}: RecordsOutageOptions): RecordsOutage {
  const waiting = new Set<{ readonly since: number }>()
  let began: number | undefined
  let isTold = false
  const note = (answer: Unavailable, file: string, heldSince: number | undefined): void => {
    const at = now()
    began ??= at
    if (isTold || heldSince === undefined || stopping()) return
    if (at - Math.max(began, heldSince) <= TOLD_AFTER_MS) return
    isTold = true
    show(outageText(answer, file))
  }
  return {
    waits(handled) {
      const message = { since: now() }
      waiting.add(message)
      const end = (): void => {
        waiting.delete(message)
      }
      handled.then(end, end)
    },
    refused(answer, file) {
      const [oldest] = waiting
      note(answer, file, oldest?.since)
    },
    openRefused: (answer, file) => note(answer, file, Number.NEGATIVE_INFINITY),
    answered() {
      began = undefined
      if (!isTold) return
      isTold = false
      if (!stopping()) show(RESTORED)
    },
  }
}
