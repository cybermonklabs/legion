import type { EventOf, RunEvent } from "../events";
import type { Statement } from "../judging";
import { expectedOf } from "../messages";
import { canSee } from "../service";
import type { Message } from "../stores";
import type { Due, Report } from "./dues";
import type { Facts } from "./facts";
import type { Item, Known } from "./known";
import type { LiveFault } from "./known-live";
import { MOST_OPEN } from "./known-mail";
import { LONGER } from "./lanes";
import type { MakeRules } from "./rules";

const REST_MS = 5_000;

type GiveEvent = EventOf<"give">;

function nameOf(facts: Facts, key: string): string {
  return facts.messages.get(key)?.name ?? key;
}

function whyOwed(
  facts: Facts,
  { mail }: Known,
  { key, seq, what, by, isAmongBad }: Item
): Statement {
  if (what.kind === "gap") return "gap";
  if (mail.rests.has(key)) return "put off";
  if (by === "live") return "live";
  if (isAmongBad) return "as it is";
  if (facts.firstGiven.some((one) => one.key === key)) return "once";
  if (facts.hidden.has(key)) return "rights";
  return seq <= mail.numberEver ? "given" : "order";
}

function nextGive(facts: Facts): Due | undefined {
  const { known } = facts;
  if (known === undefined || known.connection === undefined || known.closing) return undefined;
  const { queue, open, rests } = known.mail;
  const [first] = queue;
  if (first === undefined || open.size >= MOST_OPEN) return undefined;
  const rest = rests.get(first.key);
  return {
    statement: whyOwed(facts, known, first),
    key: `${first.key} ${rest?.count ?? 0}`,
    after: rest === undefined ? 0 : rest.at + REST_MS * LONGER,
    text: `${nameOf(facts, first.key)} has its turn and does not reach the host`,
  };
}

function wrongForm(
  message: Message,
  { item }: GiveEvent["give"],
  hasHad: (key: string, seq: number) => boolean
): string | undefined {
  const expected = expectedOf(message.kind);
  const { name, kind } = message;
  switch (expected.gets) {
    case "nothing":
      return undefined;
    case "message": {
      if (item.kind !== "message") return `${name} reaches the host as ${item.kind}`;
      const word = kind === "too_large" ? "too_large" : "message";
      if (item.mail.kind !== word) return `${name} is ${word} and comes as ${item.mail.kind}`;
      if (item.envelope.event_id !== name) return `${name} has the text of another message`;
      return hasHad(message.messageId, Number(item.mail.seq))
        ? undefined
        : `${name} has the number of another copy`;
    }
    case "newer": {
      if (item.kind !== "unreadable" || item.reason.kind !== "newer_format") {
        return `${name} has a newer format and comes as another thing`;
      }
      const { format } = item.reason;
      if (format === expected.format) return undefined;
      return `${name} has the format ${expected.format}, and the host hears ${format}`;
    }
    case "unreadable":
      if (item.kind === "unreadable" && item.reason.kind === "unreadable") return undefined;
      return `${name} cannot be read and comes as another thing`;
  }
}

function textOfFaults(faults: readonly LiveFault[]): string {
  return faults.join(", ");
}

/** Which copies reach the host, in which order, and in which form. */
export const mailRules: MakeRules = (facts, report, dues) => {
  const lives = new Map<string, { readonly at: number; readonly faults: readonly LiveFault[] }>();
  dues.watch(() => nextGive(facts));

  const checkSource = (known: Known, { give }: GiveEvent): void => {
    const { mail } = known;
    const { key, item } = give;
    const now = facts.now();
    const rest = mail.rests.get(key);
    if (rest !== undefined && now < rest.at + REST_MS) {
      report(
        "put off",
        "must not",
        `${nameOf(facts, key)} comes again ${now - rest.at} ms after its "not now"`
      );
      return;
    }
    const queued = mail.queue.find((one) => one.key === key);
    const brought = queued ?? mail.optional.get(key);
    const resting = mail.queue.find(
      (one) => one.key !== key && one.seq < (brought?.seq ?? 0) && mail.rests.has(one.key)
    );
    if (resting !== undefined && queued !== undefined) {
      const text = `${nameOf(facts, key)} starts before ${nameOf(facts, resting.key)}, which is put off`;
      report("put off", "must not", text);
      return;
    }
    if (brought !== undefined) return;
    const live = lives.get(key);
    if (live?.at === now) {
      if (live.faults.every((fault) => fault === "before")) return;
      report(
        "live",
        "must not",
        `${nameOf(facts, key)} goes on live in spite of: ${textOfFaults(live.faults)}`
      );
      return;
    }
    if (facts.broughtTwice.has(key)) {
      report("first answer", "must not", `${nameOf(facts, key)} comes from a second answer`);
    } else if (rest !== undefined) {
      report(
        "put off",
        "must not",
        `${nameOf(facts, key)} comes from memory after its reading is over`
      );
    } else if (item.kind !== "gap") {
      report("rights", "must not", `${nameOf(facts, key)} comes from a page that counts no more`);
    }
  };

  const checkOrder = (known: Known, key: string, seq: number): void => {
    const { mailbox } = known.mail;
    if (facts.passed.has(key) || facts.firstGiven.some((one) => one.key === key)) return;
    const later = facts.firstGiven.find((one) => one.mailbox === mailbox && one.seq > seq);
    if (later === undefined) return;
    report("order", "must not", `${nameOf(facts, key)} comes after ${nameOf(facts, later.key)}`);
  };

  const checkGive = (known: Known, event: GiveEvent): void => {
    const { give } = event;
    const { mail, rights } = known;
    const { key, item } = give;
    if (mail.open.has(key)) {
      report("once", "must not", `${nameOf(facts, key)} is given while the host has it`);
      return;
    }
    checkSource(known, event);
    if (item.kind === "gap") return;
    const word = mail.words.get(key);
    if ((word !== undefined && word !== "not-now") || mail.refused.has(key)) {
      report("once", "must not", `${nameOf(facts, key)} is given again after its end`);
      return;
    }
    const message = facts.messages.get(key);
    if (message === undefined || message.kind === "other_mailbox") {
      report("as it is", "must not", "the host gets what is not in its mailbox");
      return;
    }
    if (!canSee(facts.truth.service, rights.context, message.project)) {
      report("rights", "must not", `${message.name} is of a project outside the present rights`);
    }
    const wrong = wrongForm(message, give, (id, seq) => facts.hasHad(id, seq));
    if (wrong !== undefined) report("as it is", "must not", wrong);
    const queued = mail.queue.find((one) => one.key === key) ?? mail.optional.get(key);
    const number = item.kind === "message" ? Number(item.mail.seq) : queued?.seq;
    if (number !== undefined) checkOrder(known, key, number);
  };

  let place = 0;
  let passedByOthers = 0;
  let isOwn = false;
  const watchPlace = (event: RunEvent): void => {
    const { seq } = facts.truth.service.stores.records.place;
    if (seq > place && !isOwn && place > 0) passedByOthers = seq;
    place = seq;
    isOwn = event.kind === "serve" && event.call.verb === "receipt";
  };

  return (event) => {
    watchPlace(event);
    if (event.kind === "live" && event.read !== undefined && event.read.copy.kind !== "gap") {
      const { message_id } = event.read.copy;
      lives.set(message_id, { at: facts.now(), faults: facts.liveFaults(event) });
    }
    if (event.kind === "give" && facts.known !== undefined) checkGive(facts.known, event);
    if (event.kind === "finish") checkEnd(facts, report, passedByOthers);
  };
};

function checkEnd(facts: Facts, report: Report, passedByOthers: number): void {
  const { known, truth } = facts;
  if (known === undefined || known.connection === undefined || known.closing) return;
  const { host, service } = truth;
  const { mailboxes } = service.stores;
  const { keptForMs } = service.rules;
  const last = Math.max(
    ...[...known.mail.gapsSaved.values()].map((gap) => Number(gap.last_lost ?? 0n))
  );
  for (const { seq, message, storedAt } of mailboxes.copies) {
    if (message === undefined) continue;
    const { messageId, project, name } = message;
    const isKept = keptForMs === undefined || facts.now() - storedAt < keptForMs;
    const isSeen = isKept && canSee(service, known.rights.context, project);
    const isRefused =
      facts.refusedInRun.has(messageId) || service.stores.records.refused.has(messageId);
    const isEnded = host.done.has(messageId) || host.wordsSaved.has(messageId) || isRefused;
    if (
      !isSeen ||
      isEnded ||
      seq <= Math.max(last, passedByOthers) ||
      service.hindrances.unreadable.has(messageId)
    )
      continue;
    report("given", "must not", `${name} ends without a word of the host`);
  }
}
