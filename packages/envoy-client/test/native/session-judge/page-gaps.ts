import type { SessionMailPage } from "@legion/contracts/envoy-native";
import { isToldByList } from "./answer-gaps";
import { SESSION } from "./context";
import type { Facts } from "./facts";
import { gapName } from "./host";
import { mayGapsWait } from "./receipts";
import type { MailRequest } from "./types";

const receiptsOf = ({ open }: Pick<Facts, "open">) =>
  [...open].flatMap(([call, { again, request }]) =>
    request.verb === "receipt" ? [{ call, again, gaps: request.request.gaps.map(gapName) }] : []
  );

/** @internal A page that names a saved gap leaves it owed, a dropped page too, and also where a receipt has crossed the page:
 * the service may have judged either of the two first. */
export function crossesGaps(facts: Facts, page: SessionMailPage): Facts {
  const named = new Set(page.gaps.map(gapName).filter((name) => facts.gaps.has(name)));
  if (named.size === 0) return facts;
  const gaps = new Map(facts.gaps);
  for (const name of named) gaps.set(name, false);
  const crossed = new Map(receiptsOf(facts).map((one) => [one.call, one]));
  return {
    ...facts,
    gaps,
    open: new Map(
      [...facts.open].map(([other, asked]) => {
        const names = crossed.get(other)?.gaps.filter((name) => named.has(name)) ?? [];
        return [
          other,
          names.length === 0 ? asked : { ...asked, again: new Set([...asked.again, ...names]) },
        ];
      })
    ),
  };
}

/** @internal A gap that the host has saved goes out with the next receipt. That one goes at once, but for a repeat after a lower
 * answer. */
export function gapDemands(facts: Facts, now: number): readonly string[] {
  const mayWait = (name: string) => facts.namedGaps.has(name) && mayGapsWait(facts, now);
  return [...facts.gaps].some(
    ([name, isOver]) => !isOver && !isToldByList(facts, name) && !mayWait(name)
  )
    ? ["receipts: a gap that the host has saved does not go at once"]
    : [];
}

/** @internal Whether no gap of the own record is left behind this page. A copy that is given again shows nothing of that. */
export function isPastGaps(
  { copies, more, retry_after_ms: wait, through }: SessionMailPage,
  { after }: MailRequest
): boolean {
  const end = through.get(SESSION)?.seq;
  const from = after.get(SESSION);
  if (end === undefined) return false;
  return copies.length > 0 || (from !== undefined && end > from) || !(more || wait !== undefined);
}
