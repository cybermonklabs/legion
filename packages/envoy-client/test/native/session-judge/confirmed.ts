import type { SessionReceiptRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import type { Asked, Facts, NumberedCopy } from "./facts";
import { gapName, withOne } from "./host";
import { receiptAnswered } from "./receipts";

/** @internal What the answer to a receipt confirms: the messages up to its place, its gaps and what the host has handled last. The number of
 * a message that the host never got is forgotten once the place has passed it and no read is open. */
export function confirmedFacts(
  facts: Facts,
  store: string,
  place: bigint,
  { gaps, handled, places }: Pick<SessionReceiptRequest, "gaps" | "handled" | "places">,
  reads: readonly number[],
  times: { readonly since: number; readonly at: number; readonly most: number },
  { again, shown }: Pick<Asked, "again" | "shown">
): Facts {
  const settled = shown !== undefined && shown < place ? shown : place;
  const taken = new Map(facts.taken);
  for (const [id, known] of taken) {
    const highest = facts.highestById.get(id);
    if (
      known.confirmed !== undefined ||
      known.store !== store ||
      (highest?.store === store ? highest.seq : known.seq) > settled
    )
      continue;
    taken.set(id, { ...known, confirmed: "known" });
  }
  const isOver = ([id, highest]: readonly [string, NumberedCopy]): boolean =>
    !facts.taken.has(id) && reads.length === 0 && highest.store === store && highest.seq <= settled;
  const saved = new Map(facts.gaps);
  const confirmed = new Set(gaps.map(gapName).filter((name) => !again.has(name)));
  for (const name of confirmed) if (saved.has(name)) saved.set(name, true);
  return {
    ...facts,
    taken,
    highestById: new Map([...facts.highestById].filter((one) => !isOver(one))),
    namedDone: handled === null ? facts.namedDone : withOne(facts.namedDone, handled.message_id),
    ...(store === facts.store
      ? {
          confirmedPlace: settled,
          receipts: receiptAnswered(facts.receipts, places.get(SESSION)?.seq, place, times),
        }
      : {}),
    gaps: saved,
    fullGaps: new Set([...facts.fullGaps].filter((name) => !confirmed.has(name))),
    broughtGaps: new Set([...facts.broughtGaps].filter((name) => !confirmed.has(name))),
    copies: facts.copies.filter(
      (one) =>
        one.store !== store ||
        one.copy.seq > settled ||
        !(facts.completed.has(one.copy.message_id) || facts.settled.has(one.copy.message_id)) ||
        reads.some((call) => one.call !== undefined && call <= one.call)
    ),
  };
}
