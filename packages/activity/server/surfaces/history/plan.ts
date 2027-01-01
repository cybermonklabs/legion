import { z } from "zod";
import type { DispatchGet } from "./collect";

/**
 * A task of an issue's plan: its `plan_task` block id, and what its text names that work on it
 * touches: pull requests (`owner/repo#n`), branch names and issue keys.
 */
export type PlanTask = {
  key: string;
  pulls: string[];
  branches: string[];
  issues: string[];
  /** True when the plan's newest version read holds the task. */
  current?: boolean;
};

const opening = /^(:{3,})plan_task\{#([\w.-]+)/;
const anyOpening = /^:{3,}[A-Za-z]/;
const closing = /^:{3,}\s*$/;

/**
 * The plan's tasks in document order. A task's text runs from its `:::plan_task{#id}` line to the
 * line that closes it; directives inside it open and close in pairs. `#n` names a pull request of
 * `repository` when that is known; `owner/repo#n` and a GitHub pull request URL always do.
 */
export function planTasks(markdown: string, repository: string | null): PlanTask[] {
  const tasks: PlanTask[] = [];
  const lines = markdown.split("\n");
  for (let index = 0; index < lines.length; index++) {
    const open = opening.exec(lines[index] ?? "");
    if (!open) continue;
    const body: string[] = [lines[index] ?? ""];
    let depth = 1;
    let end = index + 1;
    for (; end < lines.length && depth > 0; end++) {
      const line = lines[end] ?? "";
      if (anyOpening.test(line)) depth += 1;
      else if (closing.test(line)) depth -= 1;
      if (depth > 0) body.push(line);
    }
    tasks.push({ key: open[2] as string, ...namedIn(body.join("\n"), repository) });
    index = end - 1;
  }
  return tasks;
}

function namedIn(text: string, repository: string | null) {
  const pulls = new Set<string>();
  for (const match of text.matchAll(/github\.com\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)/g))
    pulls.add(`${match[1]}/${match[2]}#${match[3]}`);
  for (const match of text.matchAll(/(?<![\w/.-])([\w.-]+)\/([\w.-]+)#(\d+)\b/g))
    pulls.add(`${match[1]}/${match[2]}#${match[3]}`);
  if (repository)
    for (const match of text.matchAll(/(?<![\w/#&-])#(\d+)\b/g))
      pulls.add(`${repository}#${match[1]}`);
  const branches = new Set<string>();
  for (const match of text.matchAll(/`([\w.-]+\/[\w./-]+)`/g)) branches.add(match[1] as string);
  const issues = new Set<string>();
  for (const match of text.matchAll(/\b([A-Z][A-Z0-9]*-\d+)\b/g)) issues.add(match[1] as string);
  return { pulls: [...pulls], branches: [...branches], issues: [...issues] };
}

/**
 * Joins the tasks of several versions of a plan, oldest first: each task once, with all its
 * versions named, and current when the last version holds it.
 */
export function joinTasks(versions: readonly (readonly PlanTask[])[]): PlanTask[] {
  const joined = new Map<
    string,
    { pulls: Set<string>; branches: Set<string>; issues: Set<string> }
  >();
  for (const tasks of versions)
    for (const task of tasks) {
      const held = joined.get(task.key) ?? {
        pulls: new Set(),
        branches: new Set(),
        issues: new Set(),
      };
      for (const id of task.pulls) held.pulls.add(id);
      for (const name of task.branches) held.branches.add(name);
      for (const key of task.issues) held.issues.add(key);
      joined.set(task.key, held);
    }
  const last = new Set((versions.at(-1) ?? []).map((task) => task.key));
  return [...joined].map(([key, held]) => ({
    key,
    pulls: [...held.pulls],
    branches: [...held.branches],
    issues: [...held.issues],
    current: last.has(key),
  }));
}

const versionsIn = z.object({
  versions: z.array(z.object({ number: z.number(), created_at: z.string() })),
});
const markdownIn = z.object({ markdown: z.string() });

/**
 * The tasks of every version of `issue`'s plan that was the last of its day (UTC), joined: a task
 * a later version dropped still names what its work touched. A plan Dispatch does not return is
 * an unknown, with no task.
 */
export async function readPlanTasks(
  dispatch: DispatchGet,
  issue: string,
  repository: string | null,
  slug = "plan-md"
): Promise<{
  tasks: PlanTask[];
  versions: number;
  unknown: { what: string; reason: string } | null;
}> {
  const base = `/api/v1/issues/${encodeURIComponent(issue)}/artifacts/${encodeURIComponent(slug)}`;
  try {
    const { versions } = versionsIn.parse(await dispatch(base));
    const lastOfDay = new Map<string, number>();
    for (const version of versions) {
      const day = new Date(Date.parse(version.created_at)).toISOString().slice(0, 10);
      lastOfDay.set(day, Math.max(lastOfDay.get(day) ?? 0, version.number));
    }
    const read: PlanTask[][] = [];
    for (const number of [...lastOfDay.values()].sort((a, b) => a - b)) {
      const { markdown } = markdownIn.parse(await dispatch(`${base}/versions/${number}`));
      read.push(planTasks(markdown, repository));
    }
    return { tasks: joinTasks(read), versions: read.length, unknown: null };
  } catch (error) {
    const message = error instanceof Error ? error.message.split("\n")[0] : String(error);
    return {
      tasks: [],
      versions: 0,
      unknown: {
        what: `The plan of ${issue}`,
        reason: `Dispatch did not return ${slug}: ${message}`,
      },
    };
  }
}
