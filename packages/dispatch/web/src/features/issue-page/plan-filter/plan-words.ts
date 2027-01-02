/** The words the plan chart draws. Their own module so that a reader of the chart alone does not
 *  load the words of the whole issue page (`page-words.ts`, which takes them from here). */
export const PLAN_WORDS = Object.freeze({
  chart: "Timeline",
  cycle: "Steps that need each other",
  /** Before the date of the due mark: the end of the issue's due day. */
  due: "Due",
  no_estimate: "No estimate",
  /** The line that marks now on the chart's axis. */
  now: "Now",
  tasks: "Tasks",
} as const);

/** The outline's own name, which the chart stands in the place of. */
export const TREE_LABEL = "Issue tree";
