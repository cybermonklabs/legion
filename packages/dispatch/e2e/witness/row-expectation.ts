/** What a witness row asserts of its run. It stands apart from `expectations.ts`, which decides it
 *  for each row, because the run plan and the record carry it and `expectations.ts` imports the
 *  run plan. */

import type { PlacementExpectation } from "./placement";

/** What a row asserts of its run:
 *
 *  - `preserved`: no loss, less the words its order deletes on purpose and the losses the spec
 *    leaves as `main` gives them (`WitnessCase.asAtMain`), and its placement where it names one:
 *    the change's result, a carried word among them;
 *  - `one copy`: the same, for two header-row promotions that a page of this release dedupes (R2);
 *  - `doubled header`: no loss, and the header cells `AA1` and `AA2` (`doubledHeader`);
 *  - `lost as at main`: exactly the words `main` lost, on every surface the judge read; or, where
 *    the case names `main`'s measured result (`WitnessCase.atMergeBase`), or the merge base's
 *    records give one (`measuredAtMergeBase`), exactly its losses and its placement: at the merge
 *    base, in every run of a case this release leaves as `main` gives it
 *    (`WitnessCase.keepsMainResult`), in every row of a case `knownLoss` lists, whose measured
 *    result names no placement but its losses, duplicates and extras, each held exactly, and in
 *    each row of the no-marker limit, whose reconnecting page takes b's answer (`noMarkerLimited`,
 *    `expectations.ts`);
 *  - `deletion control`: the same delete as with the change: its placement, its deleted words, and
 *    no word a step deletes on purpose standing anywhere;
 *  - `typed-word loss asserted; rest recorded`: the marker-only producer's page-before-api row at
 *    the merge base, which has no main record, asserts only that the typist's net added words are
 *    absent; its other observations have no main oracle;
 *  - `lost to a limit`: that row where `main`'s result is measured at the merge base: exactly its
 *    losses on every surface, and its placement;
 *  - `recorded only`: its verdict is recorded and the row passes;
 *  - `not producible`: the schema result. */
export type RowClass =
  | "preserved"
  | "one copy"
  | "doubled header"
  | "lost as at main"
  | "deletion control"
  | "typed-word loss asserted; rest recorded"
  | "lost to a limit"
  | "recorded only"
  | "not producible";

export interface RowExpectation {
  readonly class: RowClass;
  /** Which line of the table, decision or record gives it. */
  readonly why: string;
  readonly placement?: PlacementExpectation;
  /** For `lost as at main` from the witness child's record: the words `main` lost on every
   *  surface; for `typed-word loss asserted; rest recorded`: the typed words asserted absent. */
  readonly lost?: readonly string[];
  /** The losses every surface shows beyond `lost`'s words, each `<kind> <what>` as the judge
   *  names it: for `preserved`, those the spec leaves as `main` gives them
   *  (`WitnessCase.asAtMain`); otherwise the measured result's (`WitnessCase.atMergeBase`). */
  readonly namedLosses?: readonly string[];
  /** Each duplicate the judge reads on every surface: for a measured result, as
   *  `MeasuredResult.duplicated` names it; for `preserved`, the fragments a decision of the spec
   *  leaves (`WitnessCase.keptFragments`). No other duplicate stands. */
  readonly duplicated?: readonly string[];
  /** Where set, each extra the judge reads on every surface, as `MeasuredResult.extra` names it:
   *  no other extra, a kept deleted word included, stands. Unset, a placement or the row's class
   *  says which words stand. */
  readonly extra?: readonly string[];
  /** Whether the row requires the server to refuse its API write with
   *  `409 EDIT_LOST_TO_CONCURRENT_CHANGE`, as `main`'s does. */
  readonly refused?: true;
}
