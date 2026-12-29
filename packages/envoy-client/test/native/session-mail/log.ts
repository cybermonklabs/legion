import type { Message, ServiceState } from "./types";

/** @internal Takes the log to its next number, or to `through`. */
export function growLog({ log }: ServiceState, at: number, through = log.last + 1n): bigint {
  log.last = through;
  log.lastAt = at;
  return through;
}

/** @internal Fan-out reads the log from its place to the end: a list goes into the session's row, and a message is copied by the
 * list that stands there. Nothing else writes its store. A log that was set back under its own identity is read again only above
 * the place, so fan-out goes on by a list that the log has lost until a later one comes. In a log of a new identity it takes each
 * session's list wherever it stands, and copies only what came after the restore. */
export function readLog(
  { log, fanout, settings }: ServiceState,
  onMessage: (session: string, message: Message) => void
): void {
  if (settings.isFanoutHeld) return;
  const isNew = fanout.place.log_id !== log.id;
  const from = isNew ? (log.recovery?.through ?? 0n) : fanout.place.log_seq;
  for (const read of log.entries) {
    if (read.kind === "message") {
      if (read.message.log_seq > from) onMessage(read.session, read.message);
    } else if (isNew || read.entry.log_seq > from)
      fanout.rows.set(read.session, structuredClone(read.entry));
  }
  for (const [session, { write_id, log_seq, writtenAt }] of log.lists) {
    const row = fanout.rows.get(session);
    if (row?.write_id === write_id && row.log_seq === log_seq) row.writtenAt = writtenAt;
  }
  if (isNew || log.last > from) fanout.place = { log_id: log.id, log_seq: log.last };
}
