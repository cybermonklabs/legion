import type { Actor } from "../../../api/types";
import { isDaemon } from "../../dashboard/useWaitingItems";
import { partyOfAddress } from "../../refs/party-mention";
import { THREADS_WORDS } from "../page-words";
import type { ThreadRecord } from "./thread-records";

export interface RowNames {
  readonly author: (actor: Actor) => string;
  readonly project: string;
}

export interface RowText {
  readonly kind: string;
  readonly agent: string | undefined;
  readonly people: readonly string[];
  readonly activity: string;
}

export function nameOf(actor: Actor, names: RowNames): string {
  return isDaemon(actor, names.project)
    ? `${THREADS_WORDS.daemon} · ${names.project}`
    : names.author(actor);
}

function targetName(target: string, record: ThreadRecord, names: RowNames): string {
  const party = partyOfAddress(target);
  if (party?.kind === "role") return party.role;
  const session = party?.kind === "agent-session" ? party.session : target;
  const author = record.writes.find(
    (write) => write.author.kind === "session" && write.author.id === session
  )?.author;
  return nameOf(author ?? { id: session, kind: "session" }, names);
}

export function threadRow(record: ThreadRecord, names: RowNames): RowText {
  const words = THREADS_WORDS.kinds;
  const agent =
    record.kind === "message" && record.root.target !== null
      ? targetName(record.root.target, record, names)
      : undefined;
  const kind =
    record.kind === "ask"
      ? words.ask
      : record.kind === "comment"
        ? record.onText
          ? words.text
          : words.comment
        : agent === undefined
          ? words.message
          : `${words.message_to} ${agent}`;
  const people: string[] = [];
  for (const write of record.writes) {
    const name = nameOf(write.author, names);
    if (!people.includes(name)) people.push(name);
  }
  return { activity: record.lastActivity, agent, kind, people };
}
