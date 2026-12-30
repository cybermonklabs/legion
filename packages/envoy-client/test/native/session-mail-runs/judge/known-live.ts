import {
  NATS_SEQUENCE_HEADER,
  SESSION_LIVE_HEADERS,
  type SessionLiveCopy,
} from "@legion/contracts/envoy-native";
import type { EventOf } from "../events";
import type { Gets, Known } from "./known";
import { addRow, hearMailbox, isStarted, MOST_OPEN } from "./known-mail";

export type LiveFault =
  | "connection"
  | "owner"
  | "headers"
  | "mailbox"
  | "page"
  | "waiting"
  | "row"
  | "list"
  | "before"
  | "closing";

/** Each condition of a live copy that does not hold. With none, it goes on at once. */
export function faultsOfLive(
  { mail, list, connection, closing }: Known,
  live: SessionLiveCopy | undefined,
  isOwn: boolean,
  from: number
): LiveFault[] {
  const faults: LiveFault[] = [];
  if (from !== connection) faults.push("connection");
  if (!isOwn) faults.push("owner");
  const copy = live?.copy;
  if (live === undefined || copy === undefined || copy.kind === "gap")
    return [...faults, "headers"];
  const { before, list_seq: listSeq } = copy;
  const hasNoKind = copy.kind === "unreadable" && copy.word === undefined;
  if (before === undefined || listSeq === undefined || hasNoKind) faults.push("headers");
  if (live.mailbox_id !== mail.mailbox) faults.push("mailbox");
  if (!mail.hasPage || mail.isReset) faults.push("page");
  if (mail.queue.length > 0 || mail.more || mail.isCut) faults.push("waiting");
  if (mail.open.size >= MOST_OPEN) faults.push("row");
  const { threshold } = list;
  if (threshold?.logId !== copy.log_id || (listSeq ?? 0n) < threshold.seq) faults.push("list");
  if (before === undefined || Number(before) !== mail.number) faults.push("before");
  if (closing !== undefined) faults.push("closing");
  return faults;
}

export function hearLive(
  known: Known,
  live: SessionLiveCopy | undefined,
  faults: readonly LiveFault[],
  number: number | undefined,
  gets: Gets
): void {
  const { mail } = known;
  if (faults.includes("owner") || number === undefined) return;
  if (live !== undefined && live.mailbox_id !== mail.mailbox) {
    if (faults.includes("connection")) return;
    const isFirst = mail.mailbox === undefined;
    hearMailbox(known, live.mailbox_id);
    mail.reachMost = Math.max(mail.reachMost, number);
    if (!isFirst) return;
  }
  mail.reachMost = Math.max(mail.reachMost, number);
  if (faults.includes("connection")) return;
  mail.reach = Math.max(mail.reach, number);
  if (faults.length > 0 || live === undefined || live.copy.kind === "gap") return;
  const { copy } = live;
  mail.number = number;
  mail.numberMost = Math.max(mail.numberMost, number);
  const key = copy.message_id;
  addRow(mail, copy);
  if (isStarted(mail, key)) return;
  const isForHost = gets(copy) !== "nothing";
  mail.queue.push({ key, seq: number, what: copy, by: "live", isAmongBad: false, isForHost });
}

/** The number of a live copy, also where another header of it is bad. */
export function numberOf({ copy, read }: EventOf<"live">): number | undefined {
  if (read !== undefined) return Number(read.copy.seq);
  const header = (name: string) => copy.headers.find(([other]) => other === name)?.[1];
  const seq = Number(header(NATS_SEQUENCE_HEADER));
  const hasNames = header(SESSION_LIVE_HEADERS.mailbox_id) !== undefined;
  return hasNames && Number.isSafeInteger(seq) ? seq : undefined;
}
