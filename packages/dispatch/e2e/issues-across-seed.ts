import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";

import { createIssue, createProject, patchIssue, putIssueState } from "./api";

const FILLERS = { CORE: 28, OPS: 29, WEB: 28, DATA: 27 } as const;

export async function seedIssuesAcross(signal: AbortSignal): Promise<void> {
  await Promise.all([
    createProject({ key: "WEB", name: "Web" }),
    createProject({ key: "DATA", name: "Data" }),
  ]);
  const [release, recovery, search] = await Promise.all([
    createIssue({ project: "CORE", title: "Release the cross-project dashboard", priority: 1 }),
    createIssue({ project: "OPS", title: "Exercise the recovery drill", priority: 2 }),
    createIssue({ project: "WEB", title: "Refresh the issues search", priority: 2 }),
  ]);
  const [dashboard, backup, indexing] = await Promise.all([
    createIssue({
      project: "WEB",
      title: "Draw the release dashboard",
      parent: release.key,
      labels: ["release"],
    }),
    createIssue({
      project: "DATA",
      title: "Restore the backup snapshot",
      parent: recovery.key,
      labels: ["verification"],
    }),
    createIssue({
      project: "DATA",
      title: "Index issue titles",
      parent: search.key,
      labels: ["search"],
    }),
  ]);
  const [metrics, rehearsal] = await Promise.all([
    createIssue({
      project: "DATA",
      title: "Collect the release metrics",
      parent: dashboard.key,
      labels: ["verification"],
    }),
    createIssue({
      project: "CORE",
      title: "Record the recovery rehearsal",
      parent: backup.key,
      labels: ["recovery"],
    }),
  ]);
  await Promise.all([
    patchIssue(release.key, { blocked_by: [backup.key], status: "todo" }),
    patchIssue(backup.key, { blocked_by: [indexing.key], status: "todo" }),
    patchIssue(dashboard.key, { blocked_by: [rehearsal.key], status: "todo" }),
    patchIssue(rehearsal.key, { blocked_by: [search.key], status: "todo" }),
    patchIssue(metrics.key, { status: "todo" }),
    patchIssue(indexing.key, { status: "todo" }),
    patchIssue(recovery.key, { status: "todo" }),
    patchIssue(search.key, { status: "todo" }),
    putIssueState(indexing.key, { pinned: true }),
    putIssueState(release.key, { pinned: true }),
  ]);
  const work = Object.entries(FILLERS).flatMap(([project, count]) =>
    Array.from({ length: count }, (_, index) => ({ project, index }))
  );
  for (let offset = 0; offset < work.length; offset += 10) {
    signal.throwIfAborted();
    await Promise.all(
      work.slice(offset, offset + 10).map(async ({ project, index }) => {
        const label = index % 2 === 0 ? "verification" : "release";
        const created = await createIssue(
          {
            project,
            title: `${project} ${label} task ${index + 1}`,
            labels: [label],
            priority: index % 3 === 0 ? 2 : undefined,
          },
          { login: index % 2 === 0 ? "alice" : "bob" }
        );
        const status = ISSUE_STATUSES[index % ISSUE_STATUSES.length];
        if (status !== undefined && status !== "triage") await patchIssue(created.key, { status });
      })
    );
  }
  signal.throwIfAborted();
}
