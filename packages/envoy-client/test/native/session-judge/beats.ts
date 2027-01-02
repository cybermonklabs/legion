import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import { type Facts, UNREAD } from "./facts";
import { namesLog } from "./live";
import { namesStore } from "./mailbox";
import { momentOf } from "./nothing";
import { startsAnew } from "./receipts";
import { hears, type Moment } from "./removals";
import { needsStart } from "./restoration";
import { begins, moves } from "./standstill";
import { callKey } from "./types";

export const beatSent = (facts: Facts, beat: number, now: number): Facts => ({
  ...facts,
  beats: new Map(facts.beats).set(beat, momentOf(facts)),
  stands: begins(facts.stands, "heartbeat", now),
});

/** @internal A call that the service has called malformed goes again as the regular heartbeat goes out, whatever pause a useless answer
 * to it has begun. A read may go then, or once the pause of those that have found no list is over. */
export const regularSent = (facts: Facts, now: number): Facts => ({
  ...facts,
  bad: new Map(),
  freed: new Set(),
  refusedReads: facts.bad.has("mail") ? { ...facts.refusedReads, least: 0 } : facts.refusedReads,
  receipts: facts.bad.has("receipt") ? startsAnew(facts.receipts, now) : facts.receipts,
  open: new Map(
    [...facts.open].filter(
      ([, { id, request }]) => id !== UNREAD || !facts.bad.has(callKey(request))
    )
  ),
});

export function heartbeatFacts(
  before: Facts,
  mail: HeartbeatMail | undefined,
  beat: number | undefined,
  now: number
): Facts {
  const beats = new Map(before.beats);
  const sent = (beat === undefined ? undefined : beats.get(beat)) ?? momentOf(before);
  if (beat !== undefined) beats.delete(beat);
  const stands =
    mail?.state === "known"
      ? moves(before.stands, "heartbeat", false, now)
      : begins(before.stands, "heartbeat", now);
  const facts = {
    ...before,
    beats,
    stands,
  };
  if (mail?.state !== "known") return facts;
  const listed = sent.answers === facts.listAnswers ? heardOfList(facts, mail, sent) : facts;
  const next = namesStore(listed, mail.mailbox_id, sent);
  if (listed.left.has(mail.mailbox_id)) return next;
  const heard = mail.newest.get(SESSION) ?? 0n;
  return {
    ...next,
    causes: next.causes + 1,
    hasGapWord: next.hasGapWord || mail.gaps,
    highestHeard: heard > next.highestHeard ? heard : next.highestHeard,
  };
}

function heardOfList(
  facts: Facts,
  {
    log_id,
    list_seq,
    list_write,
    replaces_wanted,
    taken_off,
  }: Extract<HeartbeatMail, { state: "known" }>,
  sent: Moment
): Facts {
  const isOver = facts.ending?.isStop === false;
  const next = isOver ? facts : namesLog(facts, log_id, "heartbeat");
  const { ownList } = facts;
  const isOther =
    ownList !== null &&
    ownList.log_id === log_id &&
    (ownList.list_seq !== list_seq || ownList.write !== list_write);
  return {
    ...next,
    otherNamedAt: isOther ? facts.newest : facts.otherNamedAt,
    startNeededAfter:
      replaces_wanted && !isOver && !needsStart(next) ? facts.newest : next.startNeededAfter,
    removals: hears(facts.removals, {
      takenOff: taken_off,
      at: { log_id, list_seq },
      sent,
      open: facts.trying,
    }),
  };
}
