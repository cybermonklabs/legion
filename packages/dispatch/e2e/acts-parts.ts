/**
 * A30's acts split across four Jobs (`issue-page-acts.multiprocess.e2e.ts`, check `c-acts`,
 * Verification version 20). One Job sampling all 36 acts takes longer than the 43,200 s the
 * cluster's `build-jobs` policy allows the `build` class: at the paces measured, the rounds and a
 * second set do not fit. The acts are split into four parts that start together, each Job taking
 * both builds round-robin for its own acts, so each act's comparison stays inside one Job and one
 * node. The rule itself (`acts-interval.ts`: at least 10 rounds, on until each act's paired 95 %
 * interval is within 5 % on either side, up to 100; the second set; the verdict) does not change.
 *
 * The four parts are by size and by kind, and each act is in exactly one:
 *
 * - `1440-loads` and `390-loads`: at that size, the cold load and the longest task after the view
 *   row of each of the five views (10 acts; one cold load gives both acts of its view).
 * - `1440-keys` and `390-keys`: at that size, Enter in Spec and in Conversation, and the press of
 *   each of the six view controls (8 acts). The presses are one part, since a press is read in a
 *   chain from the view before it, or at 390×844 the press of Spec from a fresh load of plain
 *   Conversation drawn to every level (`takeActs`, Verification version 25).
 *
 * Pure: the part names and their acts are built from the names the row takes its acts by
 * (`ACT_NAMES`, `actKey`, `ACTS_SIZES`), never retyped, and a unit test holds that the four parts
 * hold every act of `actKeys` once (`__tests__/acts-parts.test.ts`).
 */

import {
  ACT_NAMES,
  ACTS_SIZES,
  actKey,
  actKeys,
  ENTER_VIEWS,
  PRESSED_VIEWS,
  VIEWS,
  type ViewSize,
} from "./issue-page-views";

/** The two kinds of act a size holds, each a part of its own at each size. */
const KINDS = ["loads", "keys"] as const;

type Kind = (typeof KINDS)[number];

/** A part's name: its size's width in px and its kind, `1440-loads`. */
function partNameOf(size: ViewSize, kind: Kind): string {
  return `${size.width}-${kind}`;
}

/** The four parts' names, in a fixed order: each size's loads, then each size's keys
 *  (`1440-loads`, `390-loads`, `1440-keys`, `390-keys`). */
export const ACTS_PARTS: readonly string[] = KINDS.flatMap((kind) =>
  ACTS_SIZES.map((size) => partNameOf(size, kind))
);

/** What a run that names no part takes and prints for its part: every act, in one Job. */
export const ALL_ACTS = "all";

/** The keys of the acts of `kind` at `size`, in the order `actKeys` gives them. */
function keysOf(size: ViewSize, kind: Kind): string[] {
  const acts =
    kind === "loads"
      ? VIEWS.flatMap((view) => [ACT_NAMES.coldLoad(view), ACT_NAMES.longestTask(view)])
      : [...ENTER_VIEWS.map(ACT_NAMES.enter), ...PRESSED_VIEWS.map(ACT_NAMES.press)];
  return acts.map((act) => actKey(act, size));
}

/** The keys of the acts of part `part`, in the order `actKeys` gives them. Refuses a name that is
 *  no part's, naming the four that are. */
export function actsOfPart(part: string): string[] {
  for (const size of ACTS_SIZES) {
    for (const kind of KINDS) {
      if (partNameOf(size, kind) === part) return keysOf(size, kind);
    }
  }
  throw new Error(
    `VIEWS_ACTS_PART is "${part}", which is no part of A30: its parts are ${ACTS_PARTS.join(", ")}, and unset takes every act`
  );
}

/**
 * The acts a run of the row takes, by the value of `VIEWS_ACTS_PART`: where it is unset or empty,
 * every act of every size (`ALL_ACTS`), as a run of one Job takes them; where it names a part,
 * that part's acts alone. A name that is no part's is refused (`actsOfPart`).
 */
export function actsOfRun(part: string | undefined): { acts: string[]; part: string } {
  const named = (part ?? "").trim();
  if (named === "") return { acts: ACTS_SIZES.flatMap(actKeys), part: ALL_ACTS };
  return { acts: actsOfPart(named), part: named };
}
