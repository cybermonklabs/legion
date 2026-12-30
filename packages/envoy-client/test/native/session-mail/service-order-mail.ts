import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import {
  beginsBy,
  gapsIn,
  listAt,
  listsIn,
  RETAIN_MS,
  type Reader,
  renewedAt,
} from "./service-order-reader";
import type { Message, Moment } from "./types";

interface Owed {
  readonly at: number;
  readonly log_id: string;
  isPassed: boolean;
}

function messageIn({ log }: Moment, id: string): Message | undefined {
  for (const entry of log.entries)
    if (entry.kind === "message" && entry.message.id === id) return entry.message;
  return undefined;
}

/** @internal Whether fan-out, which reads the log in its order, comes to this message with a list that was renewed in the 72 hours
 * before it. */
function isWanted(moment: Moment, reader: Reader, log_seq: bigint, at: number): boolean {
  const list = listAt(moment, reader, log_seq);
  return list !== undefined && !list.ended && at - renewedAt(list, moment, reader) < RETAIN_MS;
}

export class OwedMail {
  readonly #owed = new Map<string, Owed>();
  readonly #writes = new Set<string>();
  readonly #listsBefore = new Map<string, ReadonlySet<string>>();
  readonly #first = new Map<string, string>();

  stored(moment: Moment, reader: Reader, at: number): void {
    const { log } = moment;
    const last = log.entries.at(-1);
    if (last?.kind !== "message") return;
    const { id, log_seq } = last.message;
    this.#listsBefore.set(id, new Set(this.#writes));
    const isRead = reader.read.log_id === log.id && log_seq <= reader.read.log_seq;
    if (!isRead && isWanted(moment, reader, log_seq, at))
      this.#owed.set(id, { at, log_id: log.id, isPassed: false });
  }

  /** @internal Takes out what has its copy or its gap, and what fan-out can't know of: the log lost it unread, or fan-out's own store
   * came back with a place behind it or without its list. */
  settle(
    moment: Moment,
    reader: Reader,
    isHeld: boolean,
    told: readonly SessionMailPageGap[],
    now: number
  ): void {
    const { read } = reader;
    const gaps = gapsIn(moment);
    const copied = new Set(
      (moment.mailboxes.entries.get(SESSION) ?? []).flatMap((entry) =>
        entry.type === "copy" ? [entry.message.id] : []
      )
    );
    const canCome = (id: string, { at, log_id }: Owed) => {
      const message = messageIn(moment, id);
      return (
        message !== undefined &&
        (message.log_seq > read.log_seq || ![moment.log.id, log_id].includes(read.log_id)) &&
        isWanted(moment, reader, message.log_seq, at)
      );
    };
    for (const [id, mail] of this.#owed) {
      if (
        copied.has(id) ||
        now - mail.at >= RETAIN_MS ||
        told.some((gap) => gap.open_start === true || beginsBy(gap, mail.at, gaps)) ||
        (!mail.isPassed && !canCome(id, mail))
      )
        this.#owed.delete(id);
      else if (!isHeld) mail.isPassed = true;
    }
  }

  /** @internal The first new copy that was made by a list which is younger than its message, or that names another list than the one
   * by which fan-out came to the message. */
  copiedLate(moment: Moment, copiedTo: bigint, reader: Reader): string | undefined {
    const saved = moment.records.lists.get(SESSION);
    for (const entry of [...listsIn(moment), ...(saved === undefined ? [] : [saved])]) {
      if (this.#first.has(entry.write_id)) continue;
      const first =
        entry.list.list_seq === entry.log_seq
          ? entry.write_id
          : (this.#first.get(entry.write_before ?? "") ?? entry.write_id);
      this.#first.set(entry.write_id, first);
      this.#writes.add(first);
    }
    for (const entry of moment.mailboxes.entries.get(SESSION) ?? []) {
      if (entry.type !== "copy" || entry.seq <= copiedTo) continue;
      const before = this.#listsBefore.get(entry.message.id);
      const by = listAt(moment, reader, entry.log_seq);
      const first = by === undefined ? undefined : this.#first.get(by.write_id);
      if (before !== undefined && (first === undefined || !before.has(first)))
        return `message ${entry.log_seq} was copied by later first writing ${by?.write_id}`;
      if (before !== undefined && by?.list.list_seq !== entry.copy.list_seq)
        return `message ${entry.log_seq} was copied by list ${entry.copy.list_seq}, but fan-out came to it by ${by?.list.list_seq}`;
    }
  }

  absent(): void {
    this.#owed.clear();
  }

  get isOpen(): boolean {
    return this.#owed.size > 0;
  }

  /** @internal A message that fan-out has passed, and no copy and no gap says so. */
  get lost(): string | undefined {
    return [...this.#owed].find(([, { isPassed }]) => isPassed)?.[0];
  }
}
