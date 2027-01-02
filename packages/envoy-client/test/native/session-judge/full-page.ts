import type { SessionMailPage, SessionReceiptRequest } from "@legion/contracts/envoy-native";
import { isToldByList } from "./answer-gaps";
import { SESSION } from "./context";
import type { Facts, Slept } from "./facts";
import { gapName, type Host } from "./host";
import { NO_REFUSED_READS } from "./nothing";
import { crossesGaps } from "./page-gaps";
import { namedWait } from "./waits";

export const isOwnLoss = ({ kind, session }: SessionMailPage["gaps"][number]): boolean =>
  kind === "lost" && session === SESSION;

/** @internal The library may have dropped the page before, and give the gap of this one once the recovery is over. */
export const broughtAgain = (gaps: Slept["gaps"], page: SessionMailPage): Slept["gaps"] => {
  const names = new Set(page.gaps.map(gapName));
  return new Map(
    [...gaps].map(([name, word]) => [name, word === "if given" && names.has(name) ? "may" : word])
  );
};

/** @internal A page of a full record brings its gaps alone. It moves no number and no place, and is no first page. One that is `isLate`
 * comes after its read has ended, and says nothing of what the reads owe. The library may drop that one, and one where another log
 * or mailbox has been named since the read went out: a later page can bring the gap once the recovery is over. This page ends each try of
 * its read, so the library may drop the page of another try, and no read has to name its number. */
export function fullPageFacts(
  facts: Facts,
  call: number,
  page: SessionMailPage,
  {
    host: { isAsked },
    isLate,
    now,
  }: {
    readonly host: Pick<Host, "isAsked">;
    readonly isLate: boolean;
    readonly now: number;
  }
): Facts {
  const names = page.gaps.map(gapName);
  const next = crossesGaps(facts, page);
  const { slept } = next;
  const isEarly = facts.signedInOn !== facts.link;
  const isOpen =
    (isEarly || slept.isLost || slept.from !== undefined) && call > facts.invalidatedThrough;
  const isTaken = isOpen && !isLate && call > Math.max(facts.listResetThrough, facts.movedAt);
  const isLeft = page.mailbox_id !== facts.store && call < facts.storeFrom;
  const words = page.gaps
    .filter((gap) => isOwnLoss(gap) && (isEarly || isOpen || isAsked || slept.isLost))
    .map(gapName)
    .filter((name) => !facts.gaps.has(name) && !isToldByList(facts, name))
    .map((name) => {
      if (!isOpen || isLate || facts.broughtGaps.has(name)) return [name, "may"] as const;
      return [name, isTaken ? "has to" : "if given"] as const;
    });
  return {
    ...next,
    ...namedWait(next, call, page, now),
    ...(isLate
      ? {}
      : {
          had: { ...facts.had, since: facts.newest + 1 },
          hasGapWord: false,
          fullOn: facts.link,
          refusedReads: { ...NO_REFUSED_READS, link: facts.link },
        }),
    broughtGaps: new Set([...next.broughtGaps, ...names]),
    fullGaps: isLeft ? next.fullGaps : new Set([...next.fullGaps, ...names]),
    slept: {
      ...slept,
      gaps: new Map([...words, ...broughtAgain(slept.gaps, page)]),
      early: isEarly ? new Set([...slept.early, ...words.map(([name]) => name)]) : slept.early,
    },
  };
}

/** @internal Before the first page of a connection a receipt can name only such gaps, and nothing beside them. */
export const isForFull = (
  { fullGaps }: Pick<Facts, "fullGaps">,
  { gaps, handled, places }: Pick<SessionReceiptRequest, "gaps" | "handled" | "places">
): boolean =>
  gaps.length > 0 &&
  handled === null &&
  places.size === 0 &&
  gaps.every((gap) => fullGaps.has(gapName(gap)));

/** @internal The receipt names the mailbox of that page, and is owed on its connection. On a later one, or in another mailbox, these gaps go
 * with the first page, as others do. */
export const fullDemands = (facts: Facts): readonly string[] =>
  facts.fullOn === facts.link &&
  [...facts.fullGaps].some((name) => facts.gaps.get(name) === false && !isToldByList(facts, name))
    ? ["receipts: a saved gap of a full record waits for the first page"]
    : [];
