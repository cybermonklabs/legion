import type { SessionRefuseReason } from "@legion/contracts/envoy-native";
import type { HostWord, SessionItem } from "../client";
import { drawn, hasCome, noTrouble, nowOf, trouble } from "./lanes";
import { newLane } from "./new-client";
import { readCopy } from "./reading";
import type { Client, OpenItem, Queued } from "./state";

export const MOST_OPEN = 16;
const NOT_NOW_MS = 5_000;

function reasonOf(client: Client, { item }: Queued): SessionRefuseReason {
  if (item.kind === "gap") return { kind: "unreadable" };
  return readCopy(client, item).reason ?? { kind: "host_refused" };
}

function refuse(
  client: Client,
  { key, seq }: Pick<Queued, "key"> & { readonly seq: number | undefined },
  reason: SessionRefuseReason
): void {
  const lane = newLane("refuse");
  client.mail.refusals.set(key, { messageId: key, seq, reason, lane });
}

function itemOf(client: Client, { item }: Queued): SessionItem | undefined {
  return item.kind === "gap" ? item : readCopy(client, item).item;
}

/** Hands on what waits, in its order, while the host has fewer than 16 and nothing before it is put off. */
export function giveOn(client: Client, pump: () => void): void {
  const { mail } = client;
  while (mail.queue.length > 0) {
    if (client.closing !== undefined && client.flaw !== "starts the next copy") return;
    if (mail.open.size >= (client.flaw === "gives one copy at a time" ? 1 : MOST_OPEN)) return;
    const [first] = mail.queue;
    if (first === undefined) return;
    if (mail.open.has(first.key) || mail.handled.has(first.key) || mail.refused.has(first.key)) {
      mail.queue.shift();
      continue;
    }
    if (!hasCome(client, mail.rest.get(first.key) ?? 0)) return;
    mail.queue.shift();
    give(client, first, pump);
  }
}

export function give(client: Client, queued: Queued, pump: () => void): void {
  const { mail, outside } = client;
  const { key } = queued;
  const item = itemOf(client, queued);
  if (item === undefined) {
    refuse(client, queued, reasonOf(client, queued));
    return;
  }
  if (client.flaw === "refuses before the save" && item.kind === "unreadable") {
    refuse(client, queued, reasonOf(client, queued));
  }
  if (client.flaw === "confirms on delivery" && item.kind === "gap") saveGap(client, queued);
  const { connection } = client;
  const { mailboxId } = mail;
  const at = nowOf(client);
  const open: OpenItem = { queued, item, at, connection: connection ?? 0, mailboxId };
  mail.open.set(key, open);
  if (item.kind !== "gap") mail.highestGiven = Math.max(mail.highestGiven, queued.seq);
  if (item.kind !== "gap" && !mail.notNows.has(key)) {
    if (queued.from === "live") mail.cameLive += 1;
    else mail.cameByPage += 1;
  }
  let isHeard = false;
  const hear = (word: HostWord): void => {
    if (isHeard || client.isGone) return;
    isHeard = true;
    mail.open.delete(key);
    take(client, open, word);
    pump();
  };
  const notNows = mail.notNows.get(key) ?? 0;
  if (!outside.give({ item, notNows, answer: hear })) hear("not-now");
}

function saveGap({ mail }: Client, { key, item }: Queued): void {
  if (item.kind !== "gap") return;
  mail.gapsSaved.add(key);
  mail.gapsOwed.set(key, item.gap);
}

function numberNow({ mail }: Client, { queued, mailboxId }: OpenItem): number | undefined {
  const row = mail.rows.find(({ messageId }) => messageId === queued.key);
  return row?.seq ?? (mailboxId === mail.mailboxId ? queued.seq : undefined);
}

function take(client: Client, open: OpenItem, word: HostWord): void {
  const { mail } = client;
  const { queued, item } = open;
  const { key } = queued;
  if (word === "not-now" || (word === "never" && item.kind !== "message")) {
    putOff(client, open);
    return;
  }
  noTrouble(client, `host ${key}`);
  if (item.kind === "gap") {
    saveGap(client, queued);
    return;
  }
  const { item: copy } = queued;
  if (item.kind === "unreadable" || word === "never") {
    if (!mail.refusals.has(key)) {
      refuse(client, { key, seq: numberNow(client, open) }, reasonOf(client, queued));
    }
    if (client.flaw !== "names the copy that it refused") return;
  } else {
    mail.handled.add(key);
  }
  if (copy.kind === "gap") return;
  const row = {
    seq: queued.seq,
    logId: copy.log_id,
    logSeq: Number(copy.log_seq),
    messageId: key,
  };
  if (isNewer(client, row)) mail.newest = { ...row, isConfirmed: false };
}

function isNewer({ mail, list }: Client, row: { logId: string; logSeq: number }): boolean {
  const { newest } = mail;
  if (newest === undefined) return true;
  if (newest.logId === row.logId) return row.logSeq > newest.logSeq;
  return row.logId === (list.heardLog ?? list.at?.logId);
}

function putOff(client: Client, open: OpenItem): void {
  const { mail } = client;
  const { queued, connection } = open;
  const { key } = queued;
  trouble(client, `host ${key}`);
  mail.notNows.set(key, (mail.notNows.get(key) ?? 0) + 1);
  const rest = nowOf(client) + drawn(client, NOT_NOW_MS);
  mail.rest.set(key, client.flaw === "never gives it again" ? Number.POSITIVE_INFINITY : rest);
  const isPresent = connection === client.connection && !mail.isReset;
  if (isPresent || client.flaw === "gives it again from memory on a new connection") {
    mail.queue = [...mail.queue, queued].sort((a, b) => a.seq - b.seq);
    return;
  }
  if (client.connection === undefined) return;
  if (!mail.hasPage && client.lanes.mail.open === undefined) return;
  if (client.flaw !== "forgets the number of a copy that a reset dropped") {
    mail.reach = Math.max(mail.reach, numberNow(client, open) ?? 0);
  }
  resetReading(client, rest);
}

/** The numbers of what is dropped stay known, so that the next read asks for them. */
export function keepReach({ mail, flaw }: Client): void {
  if (flaw === "forgets the number of a copy that a reset dropped") return;
  const dropped = mail.queue.filter(({ item }) => item.kind !== "gap").map(({ seq }) => seq);
  mail.reach = Math.max(mail.reach, mail.number ?? 0, ...dropped);
}

/** What waits is dropped, and the next read begins at the place of the service. */
export function resetReading(client: Client, readNotBefore: number): void {
  const { mail } = client;
  keepReach(client);
  if (client.flaw !== "asks from its old number after not now") mail.number = undefined;
  mail.reading += 1;
  mail.queue = [];
  mail.more = false;
  mail.isReset = true;
  mail.readNotBefore = readNotBefore;
}
