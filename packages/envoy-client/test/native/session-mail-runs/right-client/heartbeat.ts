import {
  decodeHeartbeatAnswer,
  encodeHeartbeatRequest,
  type HeartbeatAnswer,
  type HeartbeatMail,
} from "@legion/contracts/envoy-native";
import {
  hasCome,
  isTaken,
  nameWait,
  noTrouble,
  nowOf,
  refusedBy,
  requestId,
  send,
  trouble,
} from "./lanes";
import { hearLog } from "./list";
import { newMailbox } from "./mailbox";
import { newsOf, saveLater } from "./saves";
import type { Client } from "./state";
import { hearRemovals, reasonsOf, removalsSaved } from "./topics";

const EVERY_MS = 90_000;

function atHost({ mail, start, flaw }: Client) {
  const { mailboxId, highestGiven } = mail;
  if (mailboxId === undefined || highestGiven === 0) return {};
  if (flaw === "names no copy in its heartbeat") return {};
  return { mailbox_id: mailboxId, at_host: new Map([[start.session, BigInt(highestGiven)]]) };
}

/** On each new connection at once, then in its period, and sooner after a named wait or no answer. */
export function beatOn(client: Client, pump: () => void): void {
  const { lanes, closing } = client;
  const lane = lanes.heartbeat;
  if (client.connection === undefined || closing?.hasGoneOut || lane.open !== undefined) return;
  const isAgain = lane.step > 0 || lane.namedUntil > client.lastBeatAt;
  const again = Math.max(lane.pausedUntil, lane.namedUntil);
  const at = isAgain ? again : client.lastBeatAt + EVERY_MS;
  if (client.hasBeat && !hasCome(client, at)) return;
  if (!client.hasBeat && !hasCome(client, lane.namedUntil)) return;
  client.hasBeat = true;
  client.lastBeatAt = nowOf(client);
  for (const one of Object.values(lanes)) one.waitsForBeat = false;
  for (const { lane: one } of client.mail.refusals.values()) one.waitsForBeat = false;
  const id = requestId(client);
  const body = encodeHeartbeatRequest({
    request_id: id,
    presence: client.start.presence,
    mail: atHost(client),
  });
  const sentAt = nowOf(client);
  send(client, lane, body, id, { takesLate: false, pump, trouble: undefined }, (text) => {
    let answer: HeartbeatAnswer;
    try {
      answer = decodeHeartbeatAnswer(text);
    } catch {
      return false;
    }
    if ("refusal" in answer) {
      refusedBy(client, lane, answer.refusal);
      lane.waitsForBeat = false;
      return true;
    }
    isTaken(client, lane);
    const { mail, mail_fault: fault } = answer.result;
    if (fault !== undefined) {
      if (client.flaw === "drops the whole answer for a bad mail part") return false;
      trouble(client, "heartbeat");
    } else if (mail?.state === "unknown") {
      nameWait(client, lane, mail.retry_after_ms);
      trouble(client, "heartbeat");
    } else if (mail !== undefined) {
      noTrouble(client, "heartbeat");
      hearMail(client, mail, sentAt);
    }
    if (client.flaw === "stays silent since heartbeats are answered") client.troubles.clear();
    return true;
  });
}

function hearMail(
  client: Client,
  known: Extract<HeartbeatMail, { readonly state: "known" }>,
  sentAt: number
): void {
  const { mail, list, start, flaw, closing } = client;
  if (closing?.kind === "end" && flaw === "answers a late heartbeat with its whole list") {
    list.isReopened = true;
  }
  newMailbox(client, known.mailbox_id);
  const newest = Number(known.newest.get(start.session) ?? 0n);
  if (known.mailbox_id === mail.mailboxId) mail.reach = Math.max(mail.reach, newest);
  if (flaw === "reads at each heartbeat") mail.owesReadAt = nowOf(client);
  const hasGaps =
    known.gaps && sentAt >= mail.lastReceiptAt && mail.gapsOwed.size === 0 && !hasGap(client);
  if (hasGaps && flaw !== "reads only for a higher number") mail.gapsHeardAt = nowOf(client);
  hearList(client, known, sentAt);
  noteTimes(client, known, sentAt, newest);
}

function hasGap({ mail }: Client): boolean {
  return mail.gapHolds.some(({ key }) => !mail.gapsSaved.has(key));
}

function hearList(
  client: Client,
  known: Extract<HeartbeatMail, { readonly state: "known" }>,
  sentAt: number
): void {
  const { list, rights, flaw } = client;
  if (sentAt < list.lastAnswerAt || list.at === undefined) return;
  hearLog(client, known.log_id);
  if (known.replaces_wanted) list.owesStart = true;
  const isOther = known.log_id === list.at.logId && known.list_seq !== list.at.listSeq;
  const isPassive = list.context !== undefined && list.context !== rights.context;
  if (isOther && !isPassive && !list.isCallOpen && list.recovery === undefined)
    list.isWanted = true;
  if (flaw === "reads no list of another program") list.isWanted = false;
  const { list_seq: above } = known;
  if (isOther && above !== null && flaw === "sends its whole list over another program's") {
    list.above = { logId: known.log_id, listSeq: above };
  }
  const named = new Map(
    [...reasonsOf(known.taken_off)].filter(([topic]) => !list.adding.has(topic))
  );
  for (const topic of list.adding) if (list.removals.has(topic)) named.set(topic, "");
  const heard = hearRemovals(client, named, list.at, sentAt);
  if (heard.takenOff.length === 0) return;
  const news = newsOf(heard);
  saveLater(client, {
    news,
    isHolding: false,
    whenSaved: () => {
      removalsSaved(client, news.takenOff);
      const gone = new Set(news.takenOff.map(({ topic }) => topic));
      list.topics = list.topics?.filter((topic) => !gone.has(topic));
    },
  });
  const gone = new Set(news.takenOff.map(({ topic }) => topic));
  list.topics = list.topics?.filter((topic) => !gone.has(topic));
}

function noteTimes(
  client: Client,
  known: Extract<HeartbeatMail, { readonly state: "known" }>,
  sentAt: number,
  newest: number
): void {
  const { list, mail } = client;
  const isOwn = known.log_id === list.at?.logId && known.list_seq === list.at.listSeq;
  if (!isOwn || !known.list_read || known.gaps) return;
  if (list.saves.some(({ news }) => news.list !== undefined || news.takenOff.length > 0)) return;
  client.confirmedAt = sentAt;
  const isMissing = newest > (mail.number ?? 0) || mail.queue.length > 0 || mail.isReset;
  if (!isMissing) client.nothingMissingAt = sentAt;
}
