import { isListResult, takesListAnswer } from "./answered-list";
import { confirmedFacts } from "./confirmed";
import { SESSION } from "./context";
import { shownIn } from "./dropped";
import { heardOf } from "./ending";
import { type Asked, type Facts, GIVEN_UP_MS, UNREAD } from "./facts";
import type { Seen } from "./judge";
import { burstAfterRead, burstAfterTooLarge } from "./list-burst";
import { namedBy } from "./lists";
import { leadsElsewhere } from "./mailbox";
import { NO_REFUSED_READS } from "./nothing";
import { answeredRow } from "./overtaken";
import { heardAs, isOfNoUse, lowerPlace } from "./page-place";
import { lateFacts, pageFacts, wordsOf } from "./pages";
import { refusedAlone } from "./refusals";
import { refusingAfter } from "./refuse-sent";
import { needsStart, startOwed } from "./restoration";
import { loneFollow, refusedIn } from "./too-large";
import { callKey, type SessionAnswer, type SessionRequest } from "./types";
import { longestOf, namedWait, olderOf } from "./waits";

const receiptsOut = ({ open }: Facts): number =>
  [...open.values()].filter(({ request }) => request.verb === "receipt").length;

function countedAgain({ link, refusedReads }: Facts): Omit<Facts["refusedReads"], "at"> {
  const { least, tries } = refusedReads.link === link ? refusedReads : NO_REFUSED_READS;
  return { least: least + 1, tries: tries + 1, link };
}

function isReplaced(facts: Facts, call: number, { request, verb }: SessionRequest): boolean {
  if (verb === "mail") return call <= facts.invalidatedThrough;
  if (verb !== "list" || "end" in request) return false;
  return needsStart(facts) && (!request.start || (facts.startNeededAfter ?? 0) >= call);
}

/** @internal The tries of one receipt are one call, so the places in the answer to any of them end the pause of the others. A library may
 * also wait that pause out. */
const isSameReceipt = (one: SessionRequest, other: SessionRequest): boolean =>
  one.verb === "receipt" && Bun.deepEquals(one, other);

const signsIn = ({ request: { verb, request } }: Asked): boolean =>
  verb === "list" && !("end" in request) && request.start;

function isRepeat({ listResetThrough, open }: Facts, call: number, other: number): boolean {
  const [asked, one] = [open.get(call), open.get(other)];
  if (asked === undefined || one === undefined || one.link !== asked.link) return false;
  if (signsIn(asked) || signsIn(one))
    return signsIn(asked) && signsIn(one) && one.need === asked.need;
  const { verb, request } = one.request;
  return verb === "list" && !("end" in request) && Math.max(call, other) <= listResetThrough;
}

function pastAnswered(facts: Facts, call: number, answer: SessionAnswer, now: number): Facts {
  const past = facts.pastStarts.get(call);
  if (past === undefined || past.id !== answer.request_id || now >= past.until) return facts;
  const list = "result" in answer && "list" in answer.result ? answer.result.list : undefined;
  const pastStarts = new Map([...facts.pastStarts].filter(([other]) => other !== call));
  return { ...facts, pastStarts, ...namedBy(facts, call, list) };
}

/** @internal Only the first matching answer on the call's own connection may change its observations. After the host's word that
 * ends the session, a `no_list` on a connection that has had its page leaves open whether the next one gets a page. `takesOlder` lets
 * `no_list` to a read from before a sign-in begin another one, and to an older try of a read that has its page the first one, an older try
 * of a refusal settle it, and `bad_request` to a receipt for a mailbox that was left stop the receipts. */
export function answerFacts(
  before: Facts,
  call: number,
  given: SessionAnswer,
  reads: readonly number[],
  seen: Seen,
  takesOlder = false
): Facts {
  const asked = before.ending?.isOut ? undefined : before.open.get(call);
  if (asked === undefined) return pastAnswered(before, call, given, seen.now);
  if (asked.id !== given.request_id || asked.link !== before.link) return before;
  const request = asked.request;
  const key = callKey(request);
  const answer = heardAs(given, request);
  const isMalformed = "refusal" in answer && answer.refusal.code === "bad_request";
  const isListMalformed =
    isMalformed && request.verb === "list" && isReplaced(before, call, request);
  const facts = isListMalformed ? { ...before, isListMalformed } : before;
  const unread = { ...facts, open: new Map(facts.open).set(call, { ...asked, id: UNREAD }) };
  if (request.verb === "mail" && seen.now - asked.at >= GIVEN_UP_MS) return unread;
  if (isOfNoUse(answer, request) || (isMalformed && asked.isRepeated)) return unread;
  const isList = request.verb === "list" && !("end" in request.request);
  const saysList =
    isList &&
    ("refusal" in answer ? answer.refusal.code === "list_too_large" : isListResult(answer.result));
  const isDefinite = saysList && call > facts.listResetThrough;
  const lastAnswered = facts.answeredCalls.get(key) ?? 0;
  const ended = [...facts.open].filter(
    ([id, one]) =>
      id === call ||
      (isDefinite &&
        one.link === facts.link &&
        one.request.verb === "list" &&
        !("end" in one.request.request)) ||
      (saysList && isRepeat(facts, call, id))
  );
  const endedCalls = new Set(ended.map(([id]) => id));
  let next: Facts = {
    ...facts,
    ...(request.verb === "mail" ? { burst: burstAfterRead(facts.burst) } : {}),
    open: new Map([...facts.open].filter(([id]) => !endedCalls.has(id))),
    pastStarts: new Map([
      ...[...facts.pastStarts].filter(([, { until }]) => until > seen.now),
      ...ended.flatMap(([id, one]) =>
        id !== call && signsIn(one) && !isRepeat(facts, call, id)
          ? [[id, { id: one.id, until: seen.now + GIVEN_UP_MS }] as const]
          : []
      ),
    ]),
  };
  const otherStore =
    "refusal" in answer && answer.refusal.code === "other_mailbox"
      ? answer.refusal.mailbox_id
      : undefined;
  const isNoListForRead =
    request.verb === "mail" && "refusal" in answer && answer.refusal.code === "no_list";
  const isOlder =
    lastAnswered > call && !(takesOlder && (request.verb === "refuse" || isNoListForRead));
  if (!isDefinite && (saysList || isOlder)) {
    if (saysList) next = { ...next, ending: heardOf(next, call) };
    if (otherStore !== undefined) return leadsElsewhere(next, otherStore, asked);
    if ("refusal" in answer && answer.refusal.retry_after_ms !== undefined) {
      const ms = answer.refusal.retry_after_ms;
      const wait = { call, at: seen.now, ms };
      const isSure = request.verb === "receipt";
      return { ...next, waits: longestOf(next.waits, isSure ? key : olderOf(key), wait) };
    }
    if (isList && (lastAnswered < call || signsIn(asked))) {
      const list = "result" in answer && "list" in answer.result ? answer.result.list : undefined;
      const answeredCalls = new Map(next.answeredCalls).set(key, Math.max(lastAnswered, call));
      return { ...next, answeredCalls, ...namedBy(next, call, list) };
    }
    if (request.verb !== "mail" || !("result" in answer) || !("copies" in answer.result))
      return next;
    const isOver = ([id, one]: readonly [number, Asked]) =>
      one.id === UNREAD && id <= next.pagedAt && callKey(one.request) === key;
    const open = new Map([...next.open].filter((one) => !isOver(one)));
    return lateFacts({ ...next, open }, call, answer.result, request.request, seen);
  }
  if (isDefinite) next = { ...next, listAnswers: next.listAnswers + 1, trying: new Set() };
  const answeredCalls = new Map(next.answeredCalls).set(key, Math.max(lastAnswered, ...endedCalls));
  const isLast = ![...next.open.values()].some((one) => callKey(one.request) === key);
  if (request.verb === "refuse" && isLast) answeredCalls.delete(key);
  const isObsolete = !["list", "receipt"].includes(request.verb) && call <= next.movedAt;
  const isSettled =
    "result" in answer ||
    (request.verb !== "receipt" && !["unavailable", "bad_request"].includes(answer.refusal.code));
  if (isSettled || (request.verb === "receipt" && otherStore !== undefined)) {
    const isPage = "result" in answer && call > next.invalidatedThrough;
    const isKept =
      request.verb === "mail"
        ? !isPage || call < facts.droppedThrough
        : request.verb === "receipt" || (request.verb === "list" && !isDefinite);
    const isNewer = (id: number) => isKept && id > call;
    const isPaused = ([, one]: readonly [number, Asked]) =>
      one.id === UNREAD && !isObsolete && callKey(one.request) === key;
    const isFreed = request.verb === "receipt" && "refusal" in answer;
    const kept = [...next.open].filter((one) => isNewer(one[0]) || !isPaused(one));
    next = {
      ...next,
      open: new Map(
        kept.map((one) =>
          isPaused(one) && (isFreed || isSameReceipt(one[1].request, request))
            ? [one[0], { ...one[1], mayGoAgain: true as const }]
            : one
        )
      ),
    };
    if (request.verb !== "mail") next = { ...next, answeredCalls };
    if (request.verb === "mail" && "result" in answer && !isPage && call >= next.newestRead)
      next = { ...next, refusedReads: NO_REFUSED_READS };
    if (request.verb === "mail" && isPage && call <= next.movedAt)
      next = { ...next, refusedReads: { ...next.refusedReads, least: 0 } };
  }
  if ("refusal" in answer) {
    const { code, retry_after_ms } = answer.refusal;
    const isPaged = request.verb === "mail" && call <= next.pagedAt;
    if (code === "unavailable")
      return {
        ...next,
        sent: new Map(
          [...next.sent].filter(([other, one]) => other !== key || one.at !== asked.at)
        ),
        waits: longestOf(next.waits, key, {
          call,
          at: seen.now,
          ms: retry_after_ms ?? 1_000,
          target: asked.target,
        }),
      };
    next = { ...next, progress: next.progress + 1 };
    if (code === "list_too_large" && request.verb === "list" && !("end" in request.request)) {
      const topic = loneFollow(request.request);
      const open = seen.host.changes.filter(({ id }) => asked.wishes.has(id));
      return {
        ...next,
        overtaken: answeredRow(next.overtaken, seen.now),
        burst: burstAfterTooLarge(next.burst, request.request),
        tooLarge: refusedIn(next.tooLarge, request.request, open),
        refusals: topic === undefined ? next.refusals : refusedAlone(next.refusals, topic, open),
        deferred: new Map([...next.deferred].filter(([one]) => one !== topic)),
      };
    }
    if (otherStore !== undefined) {
      const row = next.refusedReads;
      const isOlderRead = call <= next.invalidatedThrough;
      const ended = isOlderRead ? { ...row, least: 0 } : NO_REFUSED_READS;
      const refusedReads = request.verb === "mail" ? ended : row;
      return leadsElsewhere({ ...next, refusedReads }, otherStore, asked);
    }
    if (code === "no_list" && request.verb === "mail") {
      const isRepeated = [...next.open].some(
        ([id, { request: one }]) =>
          (one.verb === "mail" && id > call && call <= next.invalidatedThrough) ||
          (one.verb === "list" &&
            !("end" in one.request) &&
            one.request.start &&
            (id > call || call <= next.invalidatedThrough))
      );
      const isBeforeSignIn = call <= next.invalidatedThrough && call < (next.storedList?.call ?? 0);
      const isNew = call > Math.max(next.invalidatedThrough, next.movedAt);
      const { least } = next.refusedReads;
      if (isPaged && !takesOlder) return next;
      if ((isRepeated || isBeforeSignIn) && !takesOlder)
        return isNew && least < 2
          ? { ...next, refusedReads: { ...countedAgain(next), least, at: seen.now } }
          : next;
      const hasPageAtEnd = next.ending !== undefined && next.pageThrough !== undefined;
      return {
        ...next,
        startNeededAfter: hasPageAtEnd && !takesOlder ? next.startNeededAfter : next.newest,
        invalidatedThrough: next.newest,
        refusedReads: isNew ? { ...countedAgain(next), at: seen.now } : next.refusedReads,
      };
    }
    if (code === "no_list") return next;
    const mayCount = takesOlder && request.verb === "receipt";
    const isOfLeft = request.verb === "receipt" && request.request.mailbox_id !== next.store;
    if (((isObsolete || isOfLeft) && !mayCount) || isPaged) return next;
    return isReplaced(next, call, request)
      ? { ...unread, progress: next.progress }
      : { ...next, bad: new Map(next.bad).set(key, Math.max(call, next.bad.get(key) ?? 0)) };
  }
  next = {
    ...next,
    progress: next.progress + 1,
    bad:
      lastAnswered > call || call < (next.bad.get(key) ?? 0)
        ? next.bad
        : new Map([...next.bad].filter(([other]) => other !== key)),
  };
  if (request.verb === "refuse") {
    if (
      asked.store !== next.store ||
      request.request.mailbox_id !== next.store ||
      asked.target === undefined
    )
      return next;
    return {
      ...next,
      settled: new Set([...next.settled, asked.target]),
      refusing: refusingAfter(next, key, asked.target),
    };
  }
  if (request.verb === "list" && !("end" in request.request) && isListResult(answer.result))
    return takesListAnswer(next, call, request.request, answer.result, {
      asked,
      needsStart: startOwed(facts) && request.request.start,
      seen,
    });
  if (request.verb === "mail" && "copies" in answer.result) {
    if (
      answer.result.gaps_full !== true &&
      request.request.mailbox_id === undefined &&
      (asked.store === "" || call <= facts.pagedAt) &&
      request.request.after.size === 0 &&
      facts.store !== "" &&
      answer.result.mailbox_id !== facts.store
    )
      return {
        ...lowerPlace(next, answer.result),
        ...namedWait(next, call, answer.result, seen.now),
        dropped: shownIn(next, wordsOf(answer.result)),
        resolveAfter:
          call <= next.movedAt && next.left.has(answer.result.mailbox_id)
            ? next.resolveAfter
            : call,
        openAt: next.newest,
      };
    return pageFacts({ ...next, answeredCalls }, call, answer.result, {
      ...seen,
      read: request.request,
      sent: asked.moment,
    });
  }
  if (request.verb === "receipt" && "places" in answer.result)
    return confirmedFacts(
      next,
      answer.result.mailbox_id,
      answer.result.places.get(SESSION)?.seq ?? 0n,
      request.request,
      reads,
      { since: asked.at, at: seen.now, most: receiptsOut(facts) - 1 },
      asked
    );
  return next;
}
