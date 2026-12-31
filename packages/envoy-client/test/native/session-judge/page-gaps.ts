import type { SessionMailPage } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import { gapName } from "./host";
import { joinedLosses } from "./list-loss";

const receiptsOf = ({ open }: Pick<Facts, "open">) =>
  [...open].flatMap(([call, { again, request }]) =>
    request.verb === "receipt" ? [{ call, again, gaps: request.request.gaps.map(gapName) }] : []
  );

/** @internal A page that names a saved gap leaves it owed, a dropped page too, and also where a receipt has crossed the page:
 * the service may have judged either of the two first. */
export function crossesGaps(facts: Facts, call: number, page: SessionMailPage): Facts {
  const named = new Set(page.gaps.map(gapName).filter((name) => facts.gaps.has(name)));
  if (named.size === 0) return facts;
  const gaps = new Map(facts.gaps);
  for (const name of named) gaps.set(name, false);
  const crossed = new Map(receiptsOf(facts).map((one) => [one.call, one]));
  return {
    ...facts,
    gaps,
    lostLists: joinedLosses(facts.lostLists, call, named),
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

/** @internal A gap that the host has saved goes out with the next receipt, and that one goes at once. */
export function gapDemands(facts: Facts): readonly string[] {
  return [...facts.gaps.values()].includes(false)
    ? ["receipts: a gap that the host has saved does not go at once"]
    : [];
}
