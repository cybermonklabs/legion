import type { SessionMailGap, SessionPlace } from "@legion/contracts/envoy-native";
import type { Call } from "../events";
import type { Statement } from "../judging";
import { expectedOf, HOST_REFUSED } from "../messages";
import { canSee } from "../service";
import { type Copy, placeAt, type Stores } from "../stores";
import type { Due } from "./dues";
import type { Facts } from "./facts";
import { isSigningIn, type Known } from "./known";
import { placeOwed } from "./known-mail";
import { newLane } from "./lanes";
import type { MakeRules } from "./rules";

type ReceiptCall = Extract<Call, { readonly verb: "receipt" }>;
type RefuseCall = Extract<Call, { readonly verb: "refuse" }>;

function mayConfirm(known: Known | undefined): known is Known {
  return known?.connection !== undefined && known.mail.hasPage && !known.hasEnded;
}

function statementFor(known: Known, at: number, own: Statement): Statement {
  return at !== 0 && at < known.connectedAt ? "first page" : own;
}

function owedPlace({ known }: Facts): Due | undefined {
  if (!mayConfirm(known)) return undefined;
  const { mail, lanes } = known;
  const place = placeOwed(known);
  if (place === undefined || place.seq <= (mail.answered?.seq ?? -1)) return undefined;
  return {
    statement: "place",
    key: `${mail.mailbox} ${place.seq}`,
    after: place.seq <= mail.sentHighest ? mail.repairMost : 0,
    lane: lanes.receipt,
    text: `no receipt names the place ${place.seq}`,
  };
}

function owedHandled({ known, messages }: Facts): Due | undefined {
  if (!mayConfirm(known)) return undefined;
  const { newest } = known.mail;
  if (newest === undefined || newest.isConfirmed) return undefined;
  return {
    statement: statementFor(known, newest.at, "handled"),
    key: newest.key,
    lane: known.lanes.receipt,
    text: `no receipt says that ${messages.get(newest.key)?.name} is handled`,
  };
}

function owedGap({ known }: Facts): Due | undefined {
  if (!mayConfirm(known)) return undefined;
  const [first] = known.mail.gapsOwed;
  if (first === undefined) return undefined;
  const [key, { at }] = first;
  const statement = statementFor(known, at, "gap");
  return { statement, key, lane: known.lanes.receipt, text: "no receipt names a saved gap" };
}

function owedRefusal({ known, messages }: Facts): Due | undefined {
  if (!mayConfirm(known)) return undefined;
  const { mail, refusals } = known;
  for (const [key, { at, mailbox, mayBeOver }] of mail.refusalsOwed) {
    if (mayBeOver) continue;
    if (mailbox !== mail.mailbox && !mail.rows.some((row) => row.key === key)) continue;
    return {
      statement: statementFor(known, at, "refusal"),
      key,
      lane: refusals.get(key) ?? newLane(),
      text: `${messages.get(key)?.name} is not refused`,
    };
  }
  return undefined;
}

function isUnderSavedGap({ truth }: Facts, copy: Copy, mailbox: string): boolean {
  return [...truth.host.gapsSaved].some((key) => {
    const [, , of, last] = key.split(" ");
    return of === mailbox && last !== "none" && Number(last) >= copy.seq;
  });
}

function isNoted({ records, mailboxes }: Stores, { seq }: Copy): boolean {
  return [...records.noted].some((name) => {
    const [of, last, as] = name.split(" ");
    if (of !== mailboxes.id) return false;
    return as === "ended" ? Number(last) >= seq : Number(last) === seq;
  });
}

function passedBy(
  facts: Facts,
  { request, context }: ReceiptCall,
  seq: number
): string | undefined {
  const { truth, known } = facts;
  const { service, host, now } = truth;
  const { mailboxes, records } = service.stores;
  const { keptForMs } = service.rules;
  for (const { seq: number, mailbox, give } of known?.mail.open.values() ?? []) {
    if (mailbox === request.mailbox_id && number !== undefined && number <= seq) {
      if (give.item.kind !== "gap")
        return `${facts.messages.get(give.key)?.name}, which the host has`;
    }
  }
  for (const copy of mailboxes.copies) {
    if (copy.seq <= records.place.seq || copy.seq > seq) continue;
    const { message, storedAt } = copy;
    if (isUnderSavedGap(facts, copy, mailboxes.id) || isNoted(service.stores, copy)) continue;
    if (message === undefined) return `the entry ${copy.seq} of fan-out`;
    const { messageId, project, name } = message;
    const isEnded = keptForMs !== undefined && now() - storedAt >= keptForMs;
    const isUnreadable = service.hindrances.unreadable.has(messageId);
    if (isEnded || isUnreadable) return `${name}, whose loss no page has told`;
    if (!canSee(service, context, project)) continue;
    if (host.done.get(messageId) === "handled" || facts.refusedInRun.has(messageId)) continue;
    if (records.refused.has(messageId)) continue;
    return `${name}, which has no word yet`;
  }
  return undefined;
}

/** What the library says of the mail that is done: its place, the newest handled copy, gaps and refusals. */
export const receiptRules: MakeRules = (facts, report, dues) => {
  let hasTold = false;
  let hasPage = false;
  const mayTell = new Set<string>();
  let lastHandled: string | undefined;
  for (const owed of [owedPlace, owedHandled, owedGap, owedRefusal]) dues.watch(() => owed(facts));
  dues.watch(() => {
    const { known } = facts;
    if (known === undefined || lastHandled === undefined || hasTold) return undefined;
    return {
      statement: "handled",
      key: lastHandled,
      text: "the host does not hear what is handled",
    };
  });

  const checkPlace = (call: ReceiptCall, place: SessionPlace): void => {
    const { stores } = facts.truth.service;
    if (call.request.mailbox_id !== stores.mailboxes.id) return;
    const seq = Number(place.seq);
    const passed = passedBy(facts, call, seq);
    if (passed !== undefined) report("place", "must not", `the place ${seq} passes ${passed}`);
    if (seq <= stores.records.place.seq || seq > stores.mailboxes.last) return;
    const own = placeAt(stores, seq);
    if (own.logId === place.log_id && own.logSeq === Number(place.log_seq)) return;
    report(
      "place",
      "must not",
      `the place ${seq} has the log number ${place.log_seq} and not ${own.logSeq}`
    );
  };

  const checkReceipt = (known: Known, { request }: ReceiptCall): void => {
    const { mail } = known;
    const { handled, gaps, places } = request;
    const to = Number([...places.values()][0]?.seq ?? 0n);
    for (const [key, { seq, mailbox, mayBeOver }] of mail.refusalsOwed) {
      if (mayBeOver || mailbox !== request.mailbox_id || seq > to) continue;
      const { name } = facts.messages.get(key) ?? {};
      report("place", "must not", `the place ${to} passes ${name}, whose refusal has no answer`);
    }
    for (const gap of gaps) {
      const saved = [...mail.gapsSaved.values()].some((one) => isSameGap(one, gap));
      if (!saved) report("gap", "must not", "a receipt names a gap that the host has not saved");
    }
    if (handled === null) return;
    const { host } = facts.truth;
    const message = facts.messages.get(handled.message_id);
    const name = message?.name ?? "nothing that was stored";
    if (host.done.get(handled.message_id) !== "handled") {
      report("handled", "must not", `a receipt says that ${name} is handled`);
      return;
    }
    const isIts = message?.logId === handled.log_id && message.logSeq === Number(handled.log_seq);
    if (!isIts) report("handled", "must not", `${name} stands under the number of another message`);
    if (mail.newest !== undefined && mail.newest.key !== handled.message_id) {
      const newest = facts.messages.get(mail.newest.key)?.name;
      report("handled", "has to", `a receipt names ${name}, and ${newest} is the newest`);
    }
  };

  const checkRefusal = (known: Known, { request }: RefuseCall): void => {
    const { mail } = known;
    const key = facts.keyAt(request.mailbox_id, Number(request.seq));
    const message = facts.messages.get(key ?? "");
    if (key === undefined || message === undefined) {
      report("refusal", "must not", `a refusal names ${request.seq}, and no copy stands there`);
      return;
    }
    const { host } = facts.truth;
    const expected = expectedOf(message.kind);
    const word = mail.words.get(key);
    if (mail.refused.has(key)) {
      report("refusal", "must not", `${message.name} is refused again after its answer`);
      return;
    }
    if (expected.gets === "message") {
      if (word === "never" && isSame(request.reason, HOST_REFUSED)) return;
      report("refusal", "must not", `${message.name} is refused without a word of the host`);
      return;
    }
    if (!isSame(request.reason, expected.reason)) {
      report("refusal", "must not", `${message.name} is refused with another reason than its own`);
    }
    if (expected.gets !== "nothing" && !host.wordsSaved.has(key)) {
      report(
        "refusal",
        "must not",
        `${message.name} is refused before the host has saved the word`
      );
    }
  };

  return (event) => {
    const { known } = facts;
    if (event.kind === "start") {
      hasTold = false;
      hasPage = false;
      mayTell.clear();
      lastHandled = undefined;
    }
    if (known === undefined) return;
    if (event.kind === "serve" && event.call.verb === "receipt") {
      for (const place of event.call.request.places.values()) checkPlace(event.call, place);
    }
    if (event.kind === "give") {
      const message = facts.messages.get(event.give.key);
      if (message !== undefined && expectedOf(message.kind).gets === "nothing") {
        report("refusal", "must not", `the host hears of ${message.name}`);
      }
    }
    if (event.kind === "tell" && event.told.kind === "last-handled") {
      const { messageId } = event.told;
      if (hasTold) report("handled", "must not", "the host hears twice what is handled");
      else if (!mayTell.has(messageId))
        report("handled", "must not", "another message is told as handled");
      hasTold = true;
    }
    if (event.kind === "answer" && event.answered?.verb === "mail" && !hasPage) {
      const { answer } = event.answered;
      if ("result" in answer) {
        const id = answer.result.host_handled?.message_id;
        if (id !== undefined) mayTell.add(id);
        hasPage = known.lanes.mail.open?.id === event.call.id && !isSigningIn(known);
        if (hasPage) lastHandled = id;
      }
    }
    if (event.kind !== "call") return;
    const { call } = event;
    if (call.verb !== "receipt" && call.verb !== "refuse") return;
    if (!known.mail.hasPageOnConnection) {
      report(
        "first page",
        "must not",
        `a ${call.verb} goes before the first page of its connection`
      );
    }
    if (call.verb === "receipt") checkReceipt(known, call);
    else checkRefusal(known, call);
  };
};

function isSame(a: object, b: object): boolean {
  return Bun.deepEquals(a, b);
}

function isSameGap(one: SessionMailGap, other: SessionMailGap): boolean {
  const nameOf = ({ kind, session, mailbox_id, last_lost, since }: SessionMailGap) =>
    [kind, session, mailbox_id, last_lost, since].join(" ");
  return nameOf(one) === nameOf(other);
}
