import type { Facts } from "./facts";
import { gapName, type Host } from "./host";
import type { SessionNews } from "./types";

/** @internal The gap that an answer brought with its list. `isMarked` says that the host's mark of the ask for its list stood then. */
export interface AnswerGap {
  readonly name: string;
  readonly isMarked: boolean;
}

/** @internal Until that save is over the gap counts as known: no page gives it, and no receipt names it. */
export const isToldByList = ({ expected }: Pick<Facts, "expected">, name: string): boolean =>
  expected.some(({ gap }) => gap?.name === name);

/** @internal `at` is the place of the saved list among the expected ones. */
export function answerGapFaults(
  { expected }: Pick<Facts, "expected">,
  { gap }: SessionNews,
  at: number,
  { isAsked }: Pick<Host, "isAsked">
): readonly string[] {
  const own = expected[at]?.gap;
  const name = gap && gapName(gap);
  const isLeftOut = expected
    .slice(0, at + 1)
    .some((one) => one.gap !== undefined && one.gap.name !== name);
  const faults = isLeftOut
    ? ["follows: a list is saved without the gap that its answer brought"]
    : [];
  if (gap === undefined) return faults;
  if (own?.name !== name)
    return [...faults, "3: a save tells a gap that did not come with its list, or tells it again"];
  if (gap.followsSlept !== true && own?.isMarked && isAsked)
    return [...faults, "follows: the gap of a list does not say that the follows slept"];
  return gap.followsSlept === true && !own?.isMarked && !isAsked
    ? [...faults, "follows: the gap of a list says that they slept, and no ask for the list stood"]
    : faults;
}

export function answerGapSaved(facts: Facts, { gap }: SessionNews): Facts {
  if (gap === undefined) return facts;
  const name = gapName(gap);
  const { gaps, slept } = facts;
  return {
    ...facts,
    gaps: new Map(gaps).set(name, gaps.get(name) ?? false),
    putOff: new Map([...facts.putOff].filter(([other]) => other !== name)),
    slept:
      gap.followsSlept === true
        ? {
            ...slept,
            isLost: false,
            from: undefined,
            isShown: false,
            gaps: new Map(slept.gaps).set(name, "told"),
          }
        : slept,
  };
}
