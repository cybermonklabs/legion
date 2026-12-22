/** What compare-rows.ts reads and prints. It stands apart from compare-rows.ts, whose modules reach
 *  the web app, because scripts/e2e/lib, whose typecheck the web app is not part of, types the
 *  driver's stand-in reader by it. */

import type { Duplicate, Extra, Loss } from "./judge";

/** One side's row: its title, Playwright's status, and the directory each witness record its last
 *  result attaches was kept in, null for one whose path leaves its Job's results. */
export interface RowSide {
  readonly title: string;
  readonly status: string;
  readonly records: readonly (string | null)[];
}

/** A merge-base row of class `recorded only` and the head's row of its title, which `title` is,
 *  without the merge base's class. */
export interface RowPair {
  readonly processes: 1 | 2;
  readonly title: string;
  readonly head: RowSide;
  readonly base: RowSide;
}

export type LossName = Pick<Loss, "surface" | "kind" | "what">;
export type TextName =
  | Pick<Duplicate, "surface" | "kind" | "text">
  | Pick<Extra, "surface" | "kind" | "text">;

/** A surface whose words stand in another order at the head: each side's words that its text
 *  holds once. */
export interface OrderChange {
  readonly surface: string;
  readonly head: readonly string[];
  readonly base: readonly string[];
}

/** What the head's record holds beyond the merge base's: each part that differs, and only those. */
export interface Differences {
  readonly lost?: readonly LossName[];
  readonly duplicated?: readonly TextName[];
  readonly extra?: readonly TextName[];
  readonly errors?: readonly string[];
  readonly order?: readonly OrderChange[];
}

interface Judged {
  readonly processes: 1 | 2;
  readonly title: string;
}

/** A row pair's verdict. A regression names the head's status and what differs, or, where the
 *  head's record holds no judgement, why; an unjudged row names the side whose record falls short,
 *  that side's title and status, and why. Each but no regression carries the line to print. */
export type RowVerdict =
  | (Judged & { readonly kind: "no regression" })
  | (Judged & {
      readonly kind: "regression";
      readonly head: string;
      readonly class: "recorded only";
      readonly line: string;
    } & (Differences | { readonly judgement: null; readonly why: string }))
  | (Judged & { readonly kind: "unjudged"; readonly why: string; readonly line: string } & (
        | { readonly base: string }
        | { readonly head: string }
      ));
