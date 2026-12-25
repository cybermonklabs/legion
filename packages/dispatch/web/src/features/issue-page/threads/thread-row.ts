import type { Actor } from "../../../api/types";
import { isDaemon } from "../../dashboard/useWaitingItems";
import { THREADS_WORDS } from "../page-words";
import type { ThreadRecord } from "./thread-records";

export interface RowNames {
  readonly author: (actor: Actor) => string;
  readonly project: string;
}

export interface RowText {
  readonly kind: string;
  readonly people: readonly string[];
  readonly activity: string;
}

export function nameOf(actor: Actor, names: RowNames): string {
  return isDaemon(actor, names.project)
    ? `${THREADS_WORDS.daemon} · ${names.project}`
    : names.author(actor);
}

export function threadRow(record: ThreadRecord, names: RowNames): RowText {
  const words = THREADS_WORDS.kinds;
  const kind = record.kind === "ask" ? words.ask : record.onText ? words.text : words.comment;
  const people: string[] = [];
  for (const write of record.writes) {
    const name = nameOf(write.author, names);
    if (!people.includes(name)) people.push(name);
  }
  return { activity: record.lastActivity, kind, people };
}
