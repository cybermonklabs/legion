import { z } from "zod";
import type { StoreReader } from "./store";

/**
 * Whether a reader may add what the store wrote since its kept read to the rows that read left.
 * Each `_public` view of the store keeps a row by the visibility of its project or repository, and
 * a change of visibility writes no row, so a read of the rows written since cannot see one. The
 * kept rows stand only when the store shows the same set as at the kept read (`visible` equals
 * `kept`: none became visible, none was hidden) and everything the kept rows name is still visible
 * (each of `named` is one of `visible`). `kept` is null when the kept read recorded no such set;
 * the reader then reads whole.
 */
export function keepsVisibleRows(
  kept: Iterable<string> | null,
  visible: Iterable<string>,
  named: Iterable<string>
): boolean {
  if (kept === null) return false;
  const before = new Set(kept);
  const now = new Set(visible);
  if (before.size !== now.size) return false;
  for (const key of now) if (!before.has(key)) return false;
  for (const key of named) if (!now.has(key)) return false;
  return true;
}

const recordedProjects = z.array(z.string());

/**
 * `keepsVisibleRows` for a reader that keeps, with its Dispatch rows, the text
 * `recordVisibleProjects` made of the projects visible at their read (`recorded`, null when it
 * kept none). `visible` is what the core's read found now, or null when the core's source shows
 * every project, which keeps the rows.
 */
export function keepsRecordedVisibility(
  recorded: string | null,
  visible: readonly string[] | null
): boolean {
  if (visible === null) return true;
  const kept = recorded === null ? null : recordedProjects.parse(JSON.parse(recorded));
  return keepsVisibleRows(kept, visible, []);
}

/** The text a reader keeps with its Dispatch rows for `keepsRecordedVisibility`. */
export function recordVisibleProjects(visible: readonly string[] | null): string | null {
  return visible === null ? null : JSON.stringify(visible);
}

/**
 * Of `{repositories}` (lower case), those whose GitHub and CI rows the store shows now. Every
 * GitHub and CI view keeps a row by its repository alone, so a workflow run of a repository shows
 * that the views show its rows. A repository with no workflow run is not named, and a reader reads
 * its rows whole.
 */
export const visibleRepositoriesSql = `/* visible repositories */
SELECT DISTINCT repository FROM events.ci_runs_public
WHERE repository IN {repositories:Array(String)}
ORDER BY repository`;

const repositoryRow = z.object({ repository: z.string().min(1) });

/** `visibleRepositoriesSql`'s answer for `repositories`; no read for none. */
export async function visibleRepositories(
  store: StoreReader,
  repositories: readonly string[],
  signal: AbortSignal
): Promise<Set<string>> {
  const visible = new Set<string>();
  if (repositories.length === 0) return visible;
  for await (const repository of store(
    visibleRepositoriesSql,
    { repositories: [...repositories] },
    (raw) => repositoryRow.parse(raw).repository,
    signal,
    30
  ))
    visible.add(repository);
  return visible;
}
