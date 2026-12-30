import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import type { MailStatus } from "../client";
import type { MailSaid } from "../data";
import type { Call, EventOf } from "../events";
import { SESSION } from "../messages";
import type { Due } from "./dues";
import type { Facts } from "./facts";
import { isSigningIn, isWaiting, type Known } from "./known";
import { goesOn, leastOf, type Trouble } from "./lanes";
import type { MakeRules } from "./rules";

const PERIOD_MS = 90_000;
const SILENT_MS = 120_000;
const LATE_MS = 9_000;

type Beat = Extract<Call, { readonly verb: "heartbeat" }>;

function nextBeat({ known }: Facts): Due | undefined {
  if (known === undefined || known.connection === undefined || known.closing) return undefined;
  const { lanes, hasBeat, lastBeatAt } = known;
  const { heartbeat: lane } = lanes;
  const base = { statement: "heartbeat", key: `${lastBeatAt} ${known.connection}` } as const;
  if (!hasBeat) return { ...base, lane, text: "no heartbeat goes on a new connection" };
  const isAgain = lane.open !== undefined || lane.step > 0 || lane.namedMost > lastBeatAt;
  if (isAgain && !lane.awaitsBeat)
    return { ...base, lane, text: "the heartbeat does not go again" };
  return { ...base, after: lastBeatAt + PERIOD_MS, text: "no heartbeat goes in its period" };
}

interface Times {
  readonly confirmed: number | undefined;
  readonly nothingMissingEither: readonly (number | undefined)[];
}

const NO_TIMES: Times = { confirmed: undefined, nothingMissingEither: [undefined] };

function timesAfter(
  { list, mail }: Known,
  heard: Extract<HeartbeatMail, { readonly state: "known" }>,
  sentAt: number,
  before: Times
): Times {
  const isOwn = heard.log_id === list.at?.logId && heard.list_seq === list.at.listSeq;
  if (!isOwn || !heard.list_read || heard.gaps || list.owedSave !== undefined) return before;
  const newest = Number(heard.newest.get(SESSION) ?? 0n);
  const isMissing = newest > (mail.number ?? 0) || mail.isReset;
  if (isMissing) return { ...before, confirmed: sentAt };
  const others = mail.queue.length > 0 ? before.nothingMissingEither : [];
  return { confirmed: sentAt, nothingMissingEither: [sentAt, ...others] };
}

/** The pauses between the tries of one kind of call, and the heartbeat in its period. */
export const pauseRules: MakeRules = (facts, report, dues) => {
  let times = NO_TIMES;
  dues.watch(() => nextBeat(facts));
  dues.watch(() => {
    const { known } = facts;
    const status = known === undefined || known.closing ? undefined : facts.truth.status();
    if (status === undefined) return undefined;
    const isRight =
      status.listConfirmedAt === times.confirmed &&
      times.nothingMissingEither.includes(status.nothingMissingAt);
    const text = `the host hears ${status.listConfirmedAt} and ${status.nothingMissingAt} for the times of the list and of the mail`;
    return isRight ? undefined : { statement: "heartbeat", key: "times", text };
  });

  const checkBeat = (known: Known, { request }: Beat): void => {
    if ("end" in request) return;
    const { mail, lanes, lastBeatAt, hasBeat } = known;
    const { heartbeat: lane } = lanes;
    const now = facts.now();
    const named = Number(request.mail?.at_host?.get(SESSION) ?? 0n);
    const had = mail.rows.filter(({ key }) => mail.open.has(key) || mail.words.has(key));
    if (named > Math.max(mail.highestGiven, ...had.map(({ seq }) => seq))) {
      report(
        "heartbeat",
        "must not",
        `the heartbeat names ${named}, and the host got ${mail.highestGiven}`
      );
    } else if (named < mail.highestGiven) {
      report(
        "heartbeat",
        "has to",
        `the heartbeat names ${named}, and the host got ${mail.highestGiven}`
      );
    }
    if (!hasBeat || now >= lastBeatAt + PERIOD_MS) return;
    if (lane.step > 0 || lane.open !== undefined || lane.namedMost > lastBeatAt) return;
    const statement = lane.secondUntil > lastBeatAt ? "first answer" : "heartbeat";
    report(statement, "must not", `a heartbeat goes ${now - lastBeatAt} ms after the one before`);
  };

  const checkPause = (known: Known, call: Call): void => {
    if ("end" in call.request) return;
    const lane = facts.laneOf(known, call);
    const now = facts.now();
    const isOneAtATime = call.verb === "list" || call.verb === "mail" || call.verb === "receipt";
    if (lane.open !== undefined) {
      const text = `a ${call.verb} goes ${now - lane.open.at} ms after one that has no answer yet`;
      report(isOneAtATime ? "one at a time" : "waits", "must not", text);
      return;
    }
    const least = call.verb === "heartbeat" && lane.awaitsBeat ? 0 : leastOf(lane);
    if (now >= least) return;
    report("waits", "must not", `a ${call.verb} goes ${least - now} ms before its wait is over`);
  };

  return (event) => {
    const { known } = facts;
    if (event.kind === "start") times = NO_TIMES;
    if (known === undefined) return;
    if (event.kind === "call") {
      const { call } = event;
      const isBeatHeld = facts.now() < known.lanes.heartbeat.namedMost;
      if (call.verb === "mail" && !known.hasBeat && !isBeatHeld) {
        report("heartbeat", "has to", "a read goes before the heartbeat of its connection");
      }
      checkPause(known, call);
      if (call.verb === "heartbeat") checkBeat(known, call);
    }
    if (event.kind !== "answer" || event.answered?.verb !== "heartbeat") return;
    const { call, answered } = event;
    if (known.heard.has(call.id) || !("result" in answered.answer)) return;
    const { mail } = answered.answer.result;
    const isLate = known.lanes.heartbeat.open?.id !== call.id;
    if (mail?.state === "known" && !isLate) times = timesAfter(known, mail, call.at, times);
  };
};

function troublesOf(known: Known, beat: Trouble | undefined, host: Iterable<number>) {
  const { lanes, refusals } = known;
  const sure = [lanes.mail.trouble, lanes.receipt.trouble, beat];
  const others = [lanes.heartbeat.trouble, ...[...refusals.values()].map(({ trouble }) => trouble)];
  (isSigningIn(known) ? sure : others).push(lanes.list.trouble);
  sure.push(...[...host].map((at) => ({ least: at, most: at })));
  const isThere = (one: Trouble | undefined): one is Trouble => one !== undefined;
  const surely = sure.filter(isThere);
  return {
    least: Math.min(...[...surely, ...others.filter(isThere)].map(({ least }) => least)),
    most: Math.min(...surely.map(({ most }) => most)),
  };
}

function wrongStatus(status: MailStatus, says: MailSaid, now: number): string[] {
  const openFor = status.oldestOpenSince === undefined ? 0 : now - status.oldestOpenSince;
  const said: MailSaid = {
    number: status.number,
    answered: status.answered,
    handled_above: status.handledAbove,
    open_for: openFor / 1_000,
    came_live: status.cameLive,
    came_by_page: status.cameByPage,
    dropped_live: status.droppedLive,
    reads: status.reads,
  };
  const lines = (one: MailSaid) =>
    Object.entries(one).map(([name, value]) => `${name} ${sorted(value)}`);
  const right = new Set(lines(says));
  return lines(said).filter((line) => !right.has(line));
}

function sorted(value: number | Readonly<Record<string, number>>): string {
  if (typeof value === "number") return value.toFixed(3);
  const names = Object.keys(value).filter((name) => value[name] !== 0);
  return names
    .sort()
    .map((name) => `${name}: ${value[name]}`)
    .join(", ");
}

/** What the host hears of mail that stands still, of changes without an answer, and of a malformed call. */
export const standstillRules: MakeRules = (facts, report, dues) => {
  const host = new Map<string, number>();
  const told = new Set<string>();
  const unfit = new Set<string>();
  let beat: Trouble | undefined;
  let isTold = false;
  const troubles = () =>
    facts.known === undefined
      ? { least: Number.POSITIVE_INFINITY, most: Number.POSITIVE_INFINITY }
      : troublesOf(facts.known, beat, host.values());
  const waiting = () => (facts.known?.list.wishes ?? []).filter(isWaiting);

  dues.watch(() => {
    const { most } = troubles();
    if (isTold || most === Number.POSITIVE_INFINITY || facts.known?.closing) return undefined;
    const text = "the host does not hear that its mail stands still";
    return { statement: "standstill", key: "silent", after: most + SILENT_MS + LATE_MS, text };
  });
  dues.watch(() => {
    const { least } = troubles();
    const isOver = isTold && least === Number.POSITIVE_INFINITY && !facts.known?.closing;
    if (!isOver || facts.known?.connection === undefined) return undefined;
    return {
      statement: "standstill",
      key: "over",
      text: "the host does not hear that its mail moves",
    };
  });
  dues.watch(() => {
    const first = waiting().find(({ change }) => !told.has(change.id));
    if (first === undefined || facts.known?.closing) return undefined;
    const { id, topic } = first.change;
    const text = `the host does not hear that ${topic} has no answer`;
    return { statement: "standstill", key: id, after: first.at + SILENT_MS + LATE_MS, text };
  });
  dues.watch(() => {
    const lanes = Object.entries(facts.known?.lanes ?? {});
    const verb = lanes.find(([name, lane]) => lane.isMalformed && !unfit.has(name))?.[0];
    if (verb === undefined) return undefined;
    const text = `the host does not hear that ${verb} is malformed`;
    return { statement: "standstill", key: verb, text };
  });

  const hearTold = ({ told: word }: EventOf<"tell">): void => {
    const now = facts.now();
    switch (word.kind) {
      case "mail-silent": {
        const { least, most } = troubles();
        const text = "the host hears that its mail stands still";
        if (isTold) report("standstill", "must not", `${text}, a second time`);
        else if (now < least + SILENT_MS) report("standstill", "must not", `${text}, too early`);
        else if (word.since < least || word.since > most) {
          report("standstill", "has to", `${text}, with another beginning`);
        }
        isTold = true;
        return;
      }
      case "mail-answers":
        if (!isTold)
          report("standstill", "must not", "the host hears that mail moves which stood never");
        isTold = false;
        return;
      case "changes-silent": {
        const silent = waiting().filter(({ change }) => word.topics.includes(change.topic));
        const isEarly = !silent.some(({ at }) => now >= at + SILENT_MS);
        const isAgain = silent.length > 0 && silent.every(({ change }) => told.has(change.id));
        if (isEarly || isAgain) {
          report("standstill", "must not", `the host hears of ${word.topics}, too early or again`);
        }
        for (const { change, at } of silent) if (now >= at + SILENT_MS) told.add(change.id);
        return;
      }
      case "call-unfit":
        if (unfit.has(word.call)) {
          report("standstill", "must not", `the host hears twice that ${word.call} is malformed`);
        }
        unfit.add(word.call);
        return;
      default:
        return;
    }
  };

  return (event) => {
    const { known } = facts;
    if (event.kind === "start") {
      for (const one of [host, told, unfit]) one.clear();
      beat = undefined;
      isTold = false;
    }
    if (known === undefined) return;
    switch (event.kind) {
      case "word": {
        const { give, word } = event;
        const isOver = word === "handled" || (word === "never" && give.item.kind === "message");
        if (isOver) host.delete(give.key);
        else if (!host.has(give.key)) host.set(give.key, facts.now());
        return;
      }
      case "answer": {
        const { call, answered } = event;
        if (known.heard.has(call.id) || answered === undefined || "end" in call.request) return;
        if ("result" in answered.answer) unfit.delete(call.verb);
        if (answered.verb !== "heartbeat" || !("result" in answered.answer)) return;
        const { mail, mail_fault } = answered.answer.result;
        const isLate = known.lanes.heartbeat.open?.id !== call.id;
        if (mail?.state === "known")
          beat = isLate && beat ? goesOn(undefined, beat.least) : undefined;
        else if (mail !== undefined || mail_fault !== undefined)
          beat = goesOn(beat, call.at, isLate ? undefined : facts.now());
        return;
      }
      case "tell":
        hearTold(event);
        return;
      case "said": {
        const status = facts.truth.status();
        if (status === undefined) return;
        for (const line of wrongStatus(status, event.says, facts.now())) {
          report("standstill", "has to", `the host asks and hears ${line}`);
        }
        return;
      }
      default:
        return;
    }
  };
};
