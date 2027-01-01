import type { SessionLiveCopy, SessionMailCopy } from "@legion/contracts/envoy-native";
import { isOnlyLive } from "./delivery";
import { shownIn, UNNAMED, without } from "./dropped";
import type { Facts, NumberedCopy } from "./facts";
import type { Seen } from "./judge";
import { doubtedBy, knownDone, movesTo, takenAgain } from "./mailbox";
import { spotOf } from "./page-place";
import { readingOf } from "./reading";
import { isPageOpen, isPageWaiting } from "./waits";

const signsInAnew = ({ link, open }: Facts): boolean =>
  [...open.values()].some(
    ({ link: own, request }) =>
      own === link &&
      request.verb === "list" &&
      !("end" in request.request) &&
      request.request.start &&
      request.request.base === null
  );

/** @internal Another log than that of the list begins a sign-in without a base, and an answer to a call from before settles
 * nothing any more. A page of a read from before may be dropped, so the next read may name the number of before. While such a
 * sign-in or a lost list is open, the name begins nothing new, and before the first list of the program it says nothing. While
 * the host is asked for its topics, only a live copy begins one. Its base may be null, since the copy names another log, or
 * the list that waited for the host, since a sign-in after `changed` stays owed on the answered base. A sign-in without a base
 * that is out already serves for the log that a heartbeat names. A late copy of a log that has begun one before, and that no answer
 * has confirmed, begins no other. */
export function namesLog(facts: Facts, log: string, by: "heartbeat" | "live copy"): Facts {
  if (facts.isRecovering || facts.listAnswers === 0) return facts;
  if (facts.question === "open" && by === "heartbeat") return facts;
  if (by === "heartbeat" && signsInAnew(facts)) return { ...facts, logHeard: log };
  if (!facts.holdsList || facts.logHeard === log) return { ...facts, logHeard: log };
  if (by === "live copy" && facts.askedLogs.has(log)) return facts;
  return {
    ...facts,
    logHeard: log,
    askedLogs: facts.question === "open" ? facts.askedLogs : new Set([...facts.askedLogs, log]),
    holdsList: false,
    startNeededAfter: facts.newest,
    listResetThrough: facts.newest,
    otherLogAt: facts.newest,
    had: { ...facts.had, since: facts.newest + 1 },
    trying: new Set(),
  };
}

function shownAway(
  { shownAway: before }: Facts,
  id: string | undefined,
  { seq, store }: NumberedCopy
): Facts["shownAway"] {
  const last = id === undefined ? undefined : before.get(id);
  return id === undefined || (last?.store === store && last.seq >= seq)
    ? before
    : new Map(before).set(id, { store, seq });
}

/** @internal A live entry of a gap has no id. It can hold the place until a page of a later read has gone over its number. */
export function liveHeard(
  facts: Facts,
  {
    store,
    seq,
    id: word,
  }: { readonly store: string; readonly seq: bigint; readonly id: string | undefined }
): Facts {
  const id = word === UNNAMED ? undefined : word;
  const shows = (now: Facts): Facts["dropped"] =>
    shownIn(now, [{ store, seq, id: word ?? UNNAMED, isLoose: word === undefined }]);
  if (facts.left.has(store))
    return {
      ...doubtedBy(facts, store),
      dropped: shows(facts),
      shownAway: shownAway(facts, id, { store, seq }),
    };
  const next = movesTo(facts, store);
  const isFirstAfterMove = next !== facts && next.left.size > 0;
  return {
    ...next,
    causes: next.causes + 1,
    completed: id === undefined ? next.completed : knownDone(next, id),
    taken: id === undefined ? next.taken : takenAgain(next, id, { store, seq }),
    dropped: shows(next),
    highestHeard: isFirstAfterMove || seq <= next.highestHeard ? next.highestHeard : seq,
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
            after: next.newest,
            behind: [],
            ...(isOnlyLive(next, id) ? {} : { isPaged: true }),
          }),
  };
}

/** @internal Where the mailbox has gone back, a live copy can go over a number under which another message is known. Then no receipt
 * passes it before a page of a later read has gone over it. A finished message may hold it so, and need not. */
function otherAt(
  { completed, copies, settled }: Facts,
  store: string,
  { message_id: own, seq }: Pick<SessionMailCopy, "message_id" | "seq">,
  reached: bigint
): Parameters<typeof shownIn>[1] {
  const others = copies.filter(
    (one) =>
      one.store === store &&
      one.copy.message_id !== own &&
      one.copy.seq > reached &&
      one.copy.seq <= seq
  );
  const isOfTwo = others.some(
    ({ copy: { message_id: id } }) => !completed.has(id) && !settled.has(id)
  );
  return others.length === 0 ? [] : [{ store, seq, id: UNNAMED, isOfTwo }];
}

export function liveFacts(
  facts: Facts,
  live: SessionLiveCopy,
  own: boolean,
  { host, now }: Seen,
  hostCalls: number,
  isFirstOfStore: boolean
): Facts {
  if (!own) return facts;
  const { copy } = live;
  const heard = "log_id" in copy ? namesLog(facts, copy.log_id, "live copy") : facts;
  if (facts.left.has(live.mailbox_id)) return heard;
  const current = movesTo(heard, live.mailbox_id);
  if (current !== heard) return current;
  const observed = {
    ...current,
    highestHeard:
      (isFirstOfStore && current.left.size > 0) || copy.seq <= current.highestHeard
        ? current.highestHeard
        : copy.seq,
  };
  const reading = readingOf(current);
  const first = current.firstList?.list;
  const waiting = [...current.putOff].some(([id]) => {
    const heard = current.heard.get(id);
    const isGone =
      current.settled.has(id) ||
      [...current.refusing.values()].some(({ store, seq }) =>
        current.copies.some(
          (one) => one.store === store && one.copy.seq === seq && one.copy.message_id === id
        )
      ) ||
      current.copies.every((one) => one.copy.message_id !== id || one.isPast);
    return (
      heard === undefined ||
      (!isGone &&
        heard.store === live.mailbox_id &&
        heard.link === current.link &&
        heard.rights === current.rights)
    );
  });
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
    isPageOpen(current) ||
    isPageWaiting(current, now)
  )
    return observed;
  if (copy.kind === "unreadable" && copy.word === undefined) return observed;
  return {
    ...observed,
    liveThrough: { seq: copy.seq, log_id: copy.log_id, log_seq: copy.log_seq },
    reached: copy.seq > current.reached ? copy.seq : current.reached,
    dropped: shownIn(
      {
        ...current,
        dropped: without(current.dropped, { store: live.mailbox_id, seq: copy.seq }),
      },
      otherAt(current, live.mailbox_id, copy, reading.seq)
    ),
    spots: new Set([...current.spots, spotOf(live.mailbox_id, copy)]),
    copies: [
      ...current.copies,
      {
        store: live.mailbox_id,
        copy,
        call: undefined,
        link: current.link,
        signIn: current.signIn,
        isPutOff: false,
        isPast: false,
        isBefore: false,
      },
    ],
  };
}
