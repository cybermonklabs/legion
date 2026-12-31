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
] as const;
export type RecordMetric = (typeof recordMetrics)[number];
