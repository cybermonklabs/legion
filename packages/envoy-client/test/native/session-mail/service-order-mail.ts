import { SESSION } from "./bench";
import { RETAIN_MS } from "./recovery-view";
import type { Moment, StoredList } from "./types";

export type Place = { readonly log_id: string; readonly log_seq: bigint };

/** @internal What fan-out had read before a step, and whether it is held back since. */
export interface Reader {
  readonly read: Place;
  readonly row?: StoredList;
  readonly held: boolean;
}

/** @internal The messages that a session has to get: each has a copy, or a gap that was told since covers the time it was stored,
 * or an answer said since that no list is there, and the whole list that follows brings the gap.
 * One that fan-out can't tell from what it has read is not among them: it stands at or below fan-out's place, the log lost it
 * under its own identity, the log changed its identity twice, or the session's list had ended by age. */
export class OwedMail {
  readonly #owed = new Map<string, { at: number; isPassed: boolean }>();

  stored({ log }: Moment, { read, row }: Reader, now: number): void {
    const last = log.entries.at(-1);
    if (last?.kind !== "message" || row === undefined || row.ended) return;
    if (read.log_id === log.id && read.log_seq < last.message.log_seq)
      this.#owed.set(last.message.id, { at: now, isPassed: false });
  }

  /** @internal Takes out what has its copy or its gap, and what nobody can owe any more. */
  settle({ log, records, mailboxes }: Moment, reader: Reader, known: Moment, now: number): void {
    const { read, row, held } = reader;
    const copied = new Set(
      (mailboxes.entries.get(SESSION) ?? []).flatMap((entry) =>
        entry.type === "copy" ? [entry.message.id] : []
      )
    );
    const before = new Set(known.records.sessions.get(SESSION)?.gaps);
    const told = (records.sessions.get(SESSION)?.gaps ?? []).filter(
      (gap) => ![...before].some((old) => Bun.deepEquals(old, gap))
    );
    const isSame = read.log_id === log.id;
    const isReadable = isSame || log.recovery?.before === read.log_id;
    const isListed = row !== undefined && now - row.writtenAt < RETAIN_MS;
    for (const [id, mail] of this.#owed) {
      const entry = log.entries.find((one) => one.kind === "message" && one.message.id === id);
      const seq = entry?.kind === "message" ? entry.message.log_seq : undefined;
      const isOver =
        copied.has(id) ||
        told.some((gap) => gap.open_start === true || gap.since <= mail.at) ||
        (!mail.isPassed &&
          (!isReadable || !isListed || (isSame && (seq === undefined || seq <= read.log_seq))));
      if (isOver) this.#owed.delete(id);
      else if (!held) mail.isPassed = true;
    }
  }

  absent(): void {
    this.#owed.clear();
  }

  /** @internal A message that fan-out has passed, and no copy and no gap says so. */
  get lost(): string | undefined {
    return [...this.#owed].find(([, { isPassed }]) => isPassed)?.[0];
  }
}
