import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import type { TopicChange } from "../client";
import type { Call, EventOf, RunEvent } from "../events";
import type { Truth } from "../judging";
import { type Expected, expectedOf } from "../messages";
import type { Message } from "../stores";
import { takeAnswer } from "./answers";
import { type Known, newKnown, newWish, type SentWith } from "./known";
import { hearLog } from "./known-list";
import { faultsOfLive, hearLive, type LiveFault, numberOf } from "./known-live";
import { dropWhatWaits, mailLosesConnection, putOff, refuseWhatIsDue } from "./known-mail";
import { connectionStands, type Lane, newLane, tick } from "./lanes";

export interface FirstGiven {
  readonly key: string;
  readonly mailbox: string;
  readonly seq: number;
}

export type AnswerEvent = EventOf<"answer">;

/** Keeps what one program can know, and beside it what has been true over all programs of the run. */
export class Facts {
  readonly truth: Truth;
  readonly messages = new Map<string, Message>();
  /** In the order in which the host saw each copy for the first time. */
  readonly firstGiven: FirstGiven[] = [];
  /** Copies that a page passed without giving them: hidden, refused, gone or unreadable at that time. */
  readonly passed = new Set<string>();
  readonly hidden = new Set<string>();
  /** What only a second answer to a request has brought. */
  readonly broughtTwice = new Set<string>();
  readonly refusedInRun = new Set<string>();
  known: Known | undefined;
  programs = 0;
  /** Counts the events, since two of them can come in one moment. */
  turn = 0;

  readonly #keys = new Map<string, string>();
  readonly #numbers = new Set<string>();

  constructor(truth: Truth) {
    this.truth = truth;
  }

  now(): number {
    return this.truth.now();
  }

  laneOf(known: Known, call: Call): Lane {
    if (call.verb !== "refuse") return known.lanes[call.verb];
    const key = this.keyAt(call.request.mailbox_id, Number(call.request.seq)) ?? String(call.id);
    const lane = known.refusals.get(key) ?? newLane();
    known.refusals.set(key, lane);
    return lane;
  }

  /** The message that stands or stood under a number of a mailbox. */
  keyAt(mailbox: string, seq: number): string | undefined {
    return this.#keys.get(`${mailbox} ${seq}`);
  }

  /** Whether a message has had this number in any mailbox of the run. */
  hasHad(key: string, seq: number): boolean {
    return this.#numbers.has(`${key} ${seq}`);
  }

  gets = (copy: SessionMailCopy): Expected["gets"] => {
    const message = this.messages.get(copy.message_id);
    return message === undefined ? "message" : expectedOf(message.kind).gets;
  };

  tick(): void {
    if (this.known === undefined) return;
    const { lanes, refusals, connection } = this.known;
    const isCut = connection === undefined;
    for (const lane of [...Object.values(lanes), ...refusals.values()])
      tick(lane, this.now(), isCut);
  }

  take(event: RunEvent): void {
    this.turn += 1;
    const now = this.now();
    if (event.kind === "stored") {
      const { message, copy } = event;
      this.messages.set(message.messageId, message);
      const { id } = this.truth.service.stores.mailboxes;
      if (copy === undefined) return;
      this.#keys.set(`${id} ${copy.seq}`, message.messageId);
      this.#numbers.add(`${message.messageId} ${copy.seq}`);
      return;
    }
    if (event.kind === "start") {
      this.programs += 1;
      this.known = newKnown(event.start, now);
      return;
    }
    if (event.kind === "gone") this.known = undefined;
    if (this.known === undefined) return;
    this.#takeAs(this.known, event, now);
    refuseWhatIsDue(this.known, now);
  }

  #takeAs(known: Known, event: RunEvent, now: number): void {
    const { mail, list } = known;
    switch (event.kind) {
      case "up": {
        mailLosesConnection(known);
        known.connection = event.connection;
        known.connectedAt = now;
        known.hasBeat = false;
        list.tries.clear();
        const lanes = [...Object.values(known.lanes), ...known.refusals.values()];
        for (const lane of lanes) connectionStands(lane);
        return;
      }
      case "down":
        if (known.connection !== event.connection) return;
        mailLosesConnection(known);
        known.connection = undefined;
        return;
      case "rights":
        mailLosesConnection(known);
        known.connection = undefined;
        if (event.rights.context !== known.rights.context) {
          list.owesRights = true;
          list.threshold = undefined;
        }
        known.rights = event.rights;
        return;
      case "stop":
      case "end":
        known.closing = { kind: event.kind, at: now, bound: event.bound ?? now };
        dropWhatWaits(known, now);
        return;
      case "changes":
        list.wishes.push(...event.changes.map((change) => newWish(change, this.turn, now)));
        return;
      case "topics":
        if (event.topics !== "not-known") {
          const known = new Set(list.wishes.map(({ change }) => change.id));
          const added = event.topics.filter(({ id }) => !known.has(id));
          list.wishes.push(...added.map((change) => newWish(change, this.turn, now)));
        }
        if (list.recovery?.topics === undefined && list.recovery !== undefined) {
          const { recovery } = list;
          if (event.topics !== "not-known") {
            recovery.topics = event.topics
              .filter(({ kind }) => kind === "follow")
              .map(({ topic }) => topic);
          } else recovery.isGone = true;
        }
        return;
      case "save": {
        const isNew = ({ id }: TopicChange) => !list.wishes.some(({ change }) => change.id === id);
        const own = (event.save.news.changes ?? []).filter(isNew);
        list.wishes.unshift(...own.map((change) => newWish(change, this.turn, now)));
        return;
      }
      case "live": {
        const faults = this.liveFaults(event);
        hearLive(known, event.read, faults, numberOf(event), this.gets);
        const copy = event.read?.copy;
        if (faults.includes("connection") || faults.includes("owner")) return;
        if (copy !== undefined && copy.kind !== "gap") hearLog(known, copy.log_id);
        return;
      }
      case "call":
        this.#takeCall(known, event.call);
        return;
      case "answer":
        takeAnswer(this, known, event, now);
        return;
      case "give": {
        const { give } = event;
        const queued = mail.queue.find(({ key }) => key === give.key);
        const seq = queued?.seq ?? mail.optional.get(give.key)?.seq;
        mail.queue = mail.queue.filter(({ key }) => key !== give.key);
        mail.open.set(give.key, { give, seq, mailbox: mail.mailbox });
        if (give.item.kind === "gap") return;
        const number = give.item.kind === "message" ? Number(give.item.mail.seq) : seq;
        mail.highestGiven = Math.max(mail.highestGiven, number ?? 0);
        const isKnown = this.firstGiven.some(({ key }) => key === give.key);
        if (!isKnown && number !== undefined && mail.mailbox !== undefined) {
          this.firstGiven.push({ key: give.key, mailbox: mail.mailbox, seq: number });
        }
        return;
      }
      case "word":
        this.#takeWord(known, event, now);
        return;
      case "saved":
        if (event.isSaved) this.#takeSaved(known, event);
        return;
      default:
        return;
    }
  }

  liveFaults(event: EventOf<"live">): LiveFault[] {
    const { known } = this;
    if (known === undefined) return ["connection"];
    return faultsOfLive(known, event.read, event.isOwn, event.copy.connection);
  }

  #takeCall(known: Known, call: Call): void {
    const { mail, list } = known;
    const isEnd = "end" in call.request;
    if (!isEnd) this.laneOf(known, call).open = call;
    const sent: SentWith = {
      reading: mail.reading,
      number: call.verb === "mail" ? numberIn(call.request.after) : undefined,
      receiptAt: mail.lastReceiptAt,
      turn: this.turn,
    };
    known.sent.set(call.id, sent);
    if (call.verb === "mail") mail.hasLatePage = false;
    if (call.verb === "list") list.tries.set(call.id, sent);
    if (call.verb === "receipt") {
      const place = [...call.request.places.values()][0];
      mail.sentHighest = Math.max(mail.sentHighest, Number(place?.seq ?? 0n));
    }
    if (isEnd) {
      known.hasEnded = true;
      return;
    }
    if (call.verb !== "heartbeat") return;
    known.hasBeat = true;
    known.lastBeatAt = this.now();
    for (const one of [...Object.values(known.lanes), ...known.refusals.values()]) {
      one.awaitsBeat = false;
    }
  }

  #takeWord(known: Known, { give, word }: EventOf<"word">, now: number): void {
    const { mail, list } = known;
    const { key, item } = give;
    const open = mail.open.get(key);
    if (word === "not-now" || (word === "never" && item.kind !== "message")) {
      putOff(known, key, give.connection, now);
      return;
    }
    mail.open.delete(key);
    mail.words.set(key, item.kind === "unreadable" ? "never" : word);
    if (item.kind === "gap") {
      mail.gapsSaved.set(key, item.gap);
      mail.gapsOwed.set(key, { gap: item.gap, at: now });
      return;
    }
    if (item.kind !== "message" || word === "never") {
      const row = mail.rows.find((one) => one.key === key);
      const seq = row?.seq ?? open?.seq ?? 0;
      const mailbox = row === undefined ? open?.mailbox : mail.mailbox;
      mail.refusalsOwed.set(key, { seq, mailbox: mailbox ?? "", at: now, mayBeOver: false });
      return;
    }
    const { mail: copy } = item;
    const newest = {
      key,
      at: now,
      isConfirmed: false,
      seq: Number(copy.seq),
      logId: copy.log_id,
      logSeq: Number(copy.log_seq),
    };
    const before = mail.newest;
    const isNewer =
      before === undefined ||
      (before.logId === newest.logId
        ? newest.logSeq > before.logSeq
        : newest.logId === (list.heardLog ?? list.at?.logId));
    if (isNewer) mail.newest = newest;
  }

  #takeSaved(known: Known, { save }: EventOf<"saved">): void {
    const { list } = known;
    const { news } = save;
    const { recovery } = list;
    if (news.followsGone && recovery !== undefined) {
      recovery.topics = [];
      list.topics = [];
    }
    if (news.list !== undefined) {
      list.topics = news.list.topics;
      if (list.owedSave !== undefined && news.list.at.listSeq === list.owedSave.at.listSeq) {
        list.owedSave = undefined;
      }
    }
    list.wishes = this.truth.host.changes.map((change) => {
      const wish = list.wishes.find((one) => one.change.id === change.id);
      return { ...(wish ?? newWish(change, this.turn, this.now())), change };
    });
  }
}

function numberIn(after: ReadonlyMap<string, bigint>): number | undefined {
  const [own] = after.values();
  return own === undefined ? undefined : Number(own);
}
