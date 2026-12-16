/** Two helpers of the browser suite's harness that import no Playwright, so a plain Bun test can
 *  call them: `median`, which the timing specs read their samples with, and `dependencyProjects`,
 *  the setup projects `e2e/shard-reporter.ts` leaves out of a shard's row lists. */

/** The median of `values`, which must not be empty. */
export function median(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1
    ? (sorted[middle] as number)
    : ((sorted[middle - 1] as number) + (sorted[middle] as number)) / 2;
}

/** The projects a run holds as setup or teardown of another: each name in any project's
 *  `dependencies` or `teardown`. Playwright 1.64.1 runs such a project in full on every shard: it
 *  marks every project its closure reaches below the top as a dependency (`buildProjectsClosure`,
 *  lib/runner/index.js:2183-2203), so a row of it would read as run on every shard. */
export function dependencyProjects(
  projects: readonly { readonly dependencies?: readonly string[]; readonly teardown?: string }[]
): Set<string> {
  const names = new Set<string>();
  for (const project of projects) {
    for (const name of project.dependencies ?? []) names.add(name);
    if (project.teardown !== undefined) names.add(project.teardown);
  }
  return names;
}
