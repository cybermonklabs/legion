/**
 * The launcher's rule for an experiment ID (its spec, "The experiment ID"). The label parser and the
 * answer schemas both use this one value, so they cannot disagree on an ID.
 */
export const experimentIdRule = /^[a-z][a-z0-9-]{1,29}$/;
const labelPrefix = "experiment:";

/**
 * The experiment ID of a top-level experiment route's ID, or null when it breaks the launcher's
 * rule. The route takes the ID itself (`exp-b`), not the `linux-exp-<id>` name of its
 * repository.
 */
export function experimentId(value: string): string | null {
  return experimentIdRule.test(value) ? value : null;
}

/**
 * The experiment ID that a project issue's label `experiment:<id>` names, or null when the label
 * has another form or its ID breaks the launcher's rule. Such a label names no experiment, so no
 * repository either.
 */
export function labelExperimentId(label: string): string | null {
  return label.startsWith(labelPrefix) ? experimentId(label.slice(labelPrefix.length)) : null;
}
