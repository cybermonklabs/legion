import type { RowVerdict } from "../witness/row-verdict";

// One verdict of each kind compare-rows.ts prints, and the titles they name. The command row of
// witness-compare-rows.test.ts holds the real reader to print exactly these for its first four
// pairs, and the driver's rows in scripts/e2e/lib/structural-witness-results.test.ts have their
// stand-in reader print them, so that a change to what the reader prints changes what the driver's
// rows read.

export const firstTitle = "concurrent-witness.e2e.ts › witness K-case-100 a-first";
export const secondTitle = "concurrent-witness.e2e.ts › witness K-case-101 a-first";
export const recordedOnly = (title: string) => `${title} [main: recorded only]`;

/** A head row that failed and loses a word the merge base's record does not. */
export const regressionVerdict = {
  class: "recorded only",
  head: "unexpected",
  kind: "regression",
  line: `regression: 1 process(es): ${firstTitle} is recorded only at the merge base and unexpected at the head, unlike the record of the merge base: it loses stored: word CHARLIE`,
  lost: [{ kind: "word", surface: "stored", what: "CHARLIE" }],
  processes: 1,
  title: firstTitle,
} satisfies RowVerdict;

/** A head row that failed with no judgement. */
export const noJudgementVerdict = {
  class: "recorded only",
  head: "unexpected",
  judgement: null,
  kind: "regression",
  line: `regression: 1 process(es): ${secondTitle} is recorded only at the merge base and unexpected at the head, whose record holds no judgement`,
  processes: 1,
  title: secondTitle,
  why: "whose record holds no judgement",
} satisfies RowVerdict;

/** A merge-base row whose record holds no judgement. */
export const unjudgedVerdict = {
  base: "expected",
  kind: "unjudged",
  line: `unjudged row: 1 process(es): ${recordedOnly(firstTitle)} is expected at the merge base, whose record holds no judgement`,
  processes: 1,
  title: recordedOnly(firstTitle),
  why: "whose record holds no judgement",
} satisfies RowVerdict;

/** A head row whose record holds what the merge base's does. */
export const noRegressionVerdict = {
  kind: "no regression",
  processes: 1,
  title: secondTitle,
} satisfies RowVerdict;
