/**
 * The metrics of the record each experiment keeps of itself in MLflow, in the order the page
 * shows them. The reader asks MLflow for each by this name, and the answer holds no other.
 */
export const recordMetrics = [
  "checked.points",
  "total.points",
  "checked.built.functions",
  "checked.built.proofs",
  "checked.built.links",
  "total.functions",
  "functions.proved",
  "functions.linked",
  "functions.not_proved",
  "functions.unmeasured",
  "functions.judged",
] as const;
export type RecordMetric = (typeof recordMetrics)[number];

/**
 * The recorder's marks of a push, read beside the metrics and never shown as one. The first is the
 * revision (`sample.revision12`, the first 12 hex digits of the commit as a number), which it
 * writes for each result with a source that is ok. The second is the marker `ci.not_graded`, 1,
 * which it writes for three things: a result that CI did not grade (its collector evidence is not
 * ok), also where no source of the result is ok; a result that holds the zero a submission's fault
 * scores, beside that result's counts; and two pushes with one push time whose order it could not
 * prove, at their one step, beside any counts already written there. Each mark is written at the
 * push's time and step, as the push's counts are, so a reading that holds only a mark is still a
 * push: one whose grade the record does not hold. Where no CI grade listing is read, a reading
 * that holds the marker gives no grader count, also beside counts (`graderCountsOf`).
 */
export const pushMarks = ["sample.revision12", "ci.not_graded"] as const;
/** A key the tool reads from the record's run: a metric it shows, or a push mark. */
export type StoredMetric = RecordMetric | (typeof pushMarks)[number];
