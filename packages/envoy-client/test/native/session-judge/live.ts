import type { HeartbeatMail, SessionLiveCopy } from "@legion/contracts/envoy-native";
import { type Facts, readingOf, waitUntil } from "./facts";
import { SESSION } from "./context";
import { knownDone, movesTo } from "./mailbox";
import type { Seen } from "./judge";
import { hears, type Moment } from "./removals";
import { needsStart } from "./restoration";

export function heartbeatFacts(
  before: Facts,
  mail: HeartbeatMail | undefined,
  sent: Moment
): Facts {
  const facts = { ...before, bad: new Set<string>() };
  if (mail?.state !== "known") return facts;
  const listed = sent.answers === facts.listAnswers ? heardOfList(facts, mail, sent) : facts;
  if (listed.left.has(mail.mailbox_id)) return { ...listed, doubtedAt: listed.newest };
  const next = movesTo(listed, mail.mailbox_id);
  const heard = mail.newest.get(SESSION) ?? 0n;
  return {
    ...next,
    causes: next.causes + 1,
    highestHeard: heard > next.highestHeard ? heard : next.highestHeard,
  };
}

/** @internal Only a heartbeat that went out after the latest list answer says anything of the list. */
function heardOfList(
  facts: Facts,
  { log_id, list_seq, replaces_wanted, taken_off }: Extract<HeartbeatMail, { state: "known" }>,
  sent: Moment
): Facts {
  const next = namesLog(facts, log_id);
  return {
    ...next,
    startNeededAfter:
      replaces_wanted && !needsStart(next) ? facts.newest : next.startNeededAfter,
    removals: hears(facts.removals, {
      takenOff: taken_off,
      at: { log_id, list_seq },
      sent,
      open: facts.trying,
    }),
  };
}

/** @internal Another log than that of the list begins a sign-in without a base, and an answer to a call from before settles
 * nothing any more. While such a sign-in, a lost list or a question to the host is open, the name begins nothing new. */
function namesLog(facts: Facts, log: string): Facts {
  if (facts.question === "open" || facts.isRecovering) return facts;
  if (!facts.holdsList || facts.logHeard === log) return { ...facts, logHeard: log };
  return {
    ...facts,
    logHeard: log,
    holdsList: false,
    startNeededAfter: facts.newest,
    listResetThrough: facts.newest,
    trying: new Set(),
  };
}

export function liveHeard(facts: Facts, store: string, seq: bigint, id: string | undefined): Facts {
  if (facts.left.has(store)) return { ...facts, doubtedAt: facts.newest };
  const next = movesTo(facts, store);
  return {
    ...next,
    causes: next.causes + 1,
    completed: id === undefined ? next.completed : knownDone(next, id, store, seq),
    highestHeard: next === facts && seq > next.highestHeard ? seq : next.highestHeard,
    highestById:
      id === undefined ||
      (next.highestById.get(id)?.store === store && (next.highestById.get(id)?.seq ?? 0n) >= seq)
        ? next.highestById
        : new Map(next.highestById).set(id, { store, seq }),
    heard:
      id === undefined
        ? next.heard
        : new Map(next.heard).set(id, {
            store,
            seq,
            link: next.link,
            rights: next.rights,
            call: undefined,
            behind: [],
          }),
  };
}

export function liveFacts(
  facts: Facts,
  live: SessionLiveCopy,
  own: boolean,
  { host, now }: Seen,
  hostCalls: number,
  isFirstOfStore: boolean
): Facts {
  if (!own || facts.left.has(live.mailbox_id)) return facts;
  const current = movesTo(facts, live.mailbox_id);
  if (current !== facts) return current;
  const { copy } = live;
  const isOtherLog =
    !isFirstOfStore &&
    "log_id" in copy &&
    current.firstList?.rights === current.rights &&
    copy.log_id !== current.firstList.list.log_id;
  const observed = {
    ...(isOtherLog ? namesLog(current, copy.log_id) : current),
    highestHeard:
      (isFirstOfStore && current.left.size > 0) || copy.seq <= current.highestHeard
        ? current.highestHeard
        : copy.seq,
  };
  const reading = readingOf(current);
  const first = current.firstList?.list;
  const waiting = [...current.putOff].some(([id]) => {
    const heard = current.heard.get(id);
    return (
      heard === undefined ||
      (heard.store === live.mailbox_id &&
        heard.link === current.link &&
        heard.rights === current.rights)
    );
  });
  const pageWait = current.waits.get("page");
  if (
    reading === undefined ||
    first === undefined ||
    !("log_id" in copy) ||
    copy.list_seq === undefined ||
    copy.log_id !== first.log_id ||
    copy.list_seq < first.list_seq ||
    copy.before !== reading.seq ||
    host.open.length >= hostCalls ||
    waiting ||
    current.page?.page.more ||
    (pageWait !== undefined && waitUntil(pageWait) > now)
  )
    return observed;
  if (copy.kind === "unreadable" && copy.word === undefined) return observed;
  return {
    ...observed,
    liveThrough: { seq: copy.seq, log_id: copy.log_id, log_seq: copy.log_seq },
    reached: copy.seq > current.reached ? copy.seq : current.reached,
    copies: [
      ...current.copies,
      { store: live.mailbox_id, copy, call: undefined, link: current.link, signIn: current.signIn },
    ],
  };
}
