import type { Call } from "../events";
import type { Statement } from "../judging";
import { SESSION } from "../messages";
import type { Due } from "./dues";
import type { Facts } from "./facts";
import { isSigningIn, type Known } from "./known";
import { MOST_OPEN } from "./known-mail";
import type { MakeRules } from "./rules";


type MailCall = Extract<Call, { readonly verb: "mail" }>;

/** Each reason for a read that the library has. `most` counts what a library may also leave out. */
export function reasonsToRead({ mail }: Known, reach: number): string[] {
  const reasons: string[] = [];
  if (!mail.hasPage) reasons.push("first page");
  if (mail.isReset) reasons.push("put off");
  if (reach > (mail.number ?? 0)) reasons.push("higher number");
  if (mail.more) reasons.push("more");
  if (mail.isCut) reasons.push("cut");
  if (mail.gapsHeardAt !== undefined) reasons.push("gap");
  if (mail.owesAgain) reasons.push("recovery");
  return reasons;
}

function nextRead(facts: Facts): Due | undefined {
  const { known } = facts;
  if (known === undefined || known.connection === undefined || !known.hasBeat) return undefined;
  const { mail, list, closing, lanes } = known;
  if (closing !== undefined || isSigningIn(known) || list.holdsReads || mail.hasLatePage) {
    return undefined;
  }
  const reasons = reasonsToRead(known, mail.reach);
  if (reasons.length === 0) return undefined;
  const isFirst = !mail.hasPage || mail.isReset;
  if (!isFirst && (mail.queue.length > 0 || mail.open.size >= MOST_OPEN)) return undefined;
  const isGap = reasons.length === 1 && reasons[0] === "gap";
  const statement: Statement = isGap ? "gap" : mail.isReset ? "put off" : "read";
  return {
    statement,
    key: `${mail.reading}`,
    after: mail.isReset ? mail.resetMost : 0,
    lane: lanes.mail,
    text: `no read goes for: ${reasons.join(", ")}`,
  };
}

/** When a read goes, and what it says of the numbers that the library knows. */
export const readRules: MakeRules = (facts, report, dues) => {
  let wentOnAt = -1;
  dues.watch(() => nextRead(facts));

  const checkNumbers = ({ mail }: Known, { request }: MailCall): void => {
    const after = request.after.get(SESSION);
    const reach = Number(request.reach ?? 0n);
    if (after !== undefined) {
      const least = mail.hasPage && !mail.isReset ? (mail.number ?? 0) : mail.lateNumber;
      if (least === 0) {
        report("after", "has to", `the read names ${after}, and no page has named its place since`);
      } else if (Number(after) > Math.max(least, mail.lateNumber)) {
        report("after", "must not", `the read names ${after}, and its place is ${least}`);
      }
    }
    if (request.mailbox_id !== undefined && request.mailbox_id !== mail.mailbox) return;
    if (reach > mail.reachMost) {
      report("reach", "must not", `the read reaches for ${reach}, and ${mail.reachMost} is known`);
    }
    const from = Number(after ?? mail.answered?.seq ?? 0);
    if (mail.reach > from && reach < mail.reach) {
      report("reach", "has to", `the read reaches for ${reach}, and ${mail.reach} is known`);
    }
  };

  return (event) => {
    const { known } = facts;
    if (known === undefined) return;
    if (event.kind === "live") {
      wentOnAt = facts.liveFaults(event).length === 0 ? facts.now() : wentOnAt;
    }
    if (event.kind !== "call" || event.call.verb !== "mail") return;
    const { mail } = known;
    checkNumbers(known, event.call);
    const isUseless = reasonsToRead(known, mail.reachMost).length === 0 && !mail.hasLatePage;
    if (!isUseless) return;
    if (wentOnAt === facts.now()) {
      report("live", "must not", "a read goes for a live copy that went on");
    } else report("read", "must not", "a read goes without a reason");
  };
};
