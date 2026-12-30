import type { HeartbeatMail, SessionLiveCopy } from "@legion/contracts/envoy-native";
import { type Facts, movesTo, readingOf, waitUntil } from "./facts";
import { SESSION } from "./context";
import type { Seen } from "./judge";

export function heartbeatFacts(facts: Facts, mail: HeartbeatMail | undefined): Facts {
  if (mail?.state !== "known") return { ...facts, bad: new Set() };
  if (facts.left.has(mail.mailbox_id)) return { ...facts, bad: new Set(), isDoubted: true };
  const next = movesTo(facts, mail.mailbox_id);
  const heard = mail.newest.get(SESSION) ?? 0n;
  return {
    ...next,
    bad: new Set(),
    causes: next.causes + 1,
    logHeard: mail.log_id,
    startNeededAfter:
      mail.replaces_wanted || (facts.logHeard !== undefined && facts.logHeard !== mail.log_id)
        ? facts.newest
        : facts.startNeededAfter,
    listResetThrough:
      !facts.slept.isLost && facts.logHeard !== undefined && facts.logHeard !== mail.log_id
        ? facts.newest
        : facts.listResetThrough,
    highestHeard: heard > next.highestHeard ? heard : next.highestHeard,
  };
}

export function liveHeard(facts: Facts, store: string, seq: bigint, id: string | undefined): Facts {
  if (facts.left.has(store)) return { ...facts, isDoubted: true };
  const next = movesTo(facts, store);
  return {
    ...next,
    causes: next.causes + 1,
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
  hostCalls: number
): Facts {
  if (!own || facts.left.has(live.mailbox_id)) return facts;
  const current = movesTo(facts, live.mailbox_id);
  if (current !== facts) return current;
  const { copy } = live;
  const isOtherLog =
    "log_id" in copy &&
    current.firstList !== undefined &&
    copy.log_id !== current.firstList.list.log_id;
  const observed = {
    ...current,
    highestHeard: copy.seq > current.highestHeard ? copy.seq : current.highestHeard,
    startNeededAfter: isOtherLog ? current.newest : current.startNeededAfter,
    listResetThrough:
      isOtherLog && !current.slept.isLost ? current.newest : current.listResetThrough,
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
    copies: [
      ...current.copies,
      { store: live.mailbox_id, copy, call: undefined, link: current.link, signIn: current.signIn },
    ],
  };
}
