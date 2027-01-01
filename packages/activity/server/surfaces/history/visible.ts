import type { IssueRecord } from "./dispatch";
import { changeOf } from "./installs";
import type { RowsInput } from "./rows";

/**
 * What a reader may see: the issues of the projects Activity shows, and the pull requests of the
 * repositories it shows. Null shows every project or every repository.
 */
export type Visibility = {
  /** Project keys, such as DEMO. */
  projects: ReadonlySet<string> | null;
  /** Repositories as `owner/name`, in lower case. */
  repositories: ReadonlySet<string> | null;
};

/** The records `visibleInputs` filters: those of a read, before they are made into rows. */
export type ReadRecords = Pick<
  RowsInput,
  "root" | "issues" | "pulls" | "texts" | "tasks" | "milestones" | "deploys" | "unknowns"
>;

const issueKey = /\b([A-Z][A-Z0-9]*)-\d+\b/g;
const pullId = /\b([\w.-]+\/[\w.-]+)#\d+\b/g;

export const projectOf = (key: string) => key.slice(0, key.lastIndexOf("-"));
export const repositoryOf = (id: string) => id.slice(0, id.lastIndexOf("#")).toLowerCase();

export function issueShown(visibility: Visibility, key: string) {
  return visibility.projects === null || visibility.projects.has(projectOf(key));
}

export function pullShown(visibility: Visibility, id: string) {
  return visibility.repositories === null || visibility.repositories.has(repositoryOf(id));
}

/** True when a free text, such as a session's title, names no issue or pull request not shown. */
export function textShown(visibility: Visibility, text: string) {
  for (const [, project] of text.matchAll(issueKey))
    if (visibility.projects !== null && !visibility.projects.has(project as string)) return false;
  for (const [id] of text.matchAll(pullId)) if (!pullShown(visibility, id)) return false;
  return true;
}

/**
 * The records a reader may see. An issue of a project not shown is left out with everything on
 * it: its title, its comments, its documents, the sessions' records on it and the pull requests
 * only it names. A shown issue under it hangs from the nearest shown issue above it. A pull request
 * of a repository not shown is left out wherever it is named. A session title, document author
 * title or note that names something left out is left out. What is left out is gone from the
 * records, so the rows neither show it nor count it. The caller checks that the root is shown.
 */
export function visibleInputs<T extends ReadRecords>(input: T, visibility: Visibility): T {
  const { issues } = input;
  const shown = (key: string) => issueShown(visibility, key);
  const pull = (id: string) => pullShown(visibility, id);
  /** The shown issues under `key`, through the issues not shown between. */
  const shownUnder = (key: string, seen = new Set<string>()): string[] =>
    (issues.get(key)?.children ?? []).flatMap((child) => {
      if (seen.has(child)) return [];
      seen.add(child);
      return shown(child) ? [child] : shownUnder(child, seen);
    });
  /** The nearest shown issue above `key`; null when there is none. */
  const shownAbove = (key: string) => {
    const seen = new Set<string>([key]);
    let parent = issues.get(key)?.parent ?? null;
    while (parent !== null && !shown(parent) && !seen.has(parent)) {
      seen.add(parent);
      parent = issues.get(parent)?.parent ?? null;
    }
    return parent !== null && shown(parent) ? parent : null;
  };
  const visible = new Map<string, IssueRecord>();
  for (const [key, record] of issues) {
    if (!shown(key)) continue;
    const children = shownUnder(key);
    visible.set(key, {
      ...record,
      parent: shownAbove(key),
      children,
      ...(record.childJoins && {
        childJoins: record.childJoins.filter((join) => children.includes(join.key)),
      }),
      pulls: record.pulls.filter((link) => pull(link.id)),
      ...(record.artifacts && {
        artifacts: record.artifacts.map((artifact) =>
          artifact.by?.title && !textShown(visibility, artifact.by.title)
            ? { ...artifact, by: { ...artifact.by, title: null } }
            : artifact
        ),
      }),
    });
  }
  return {
    ...input,
    issues: visible,
    pulls: new Map([...input.pulls].filter(([id]) => pull(id))),
    texts:
      input.texts?.flatMap((text) =>
        shown(text.issue)
          ? [
              {
                ...text,
                pulls: text.pulls.filter(pull),
                cites: text.cites.filter((cite) => shown(cite.split("/")[0] as string)),
              },
            ]
          : []
      ) ?? null,
    tasks: input.tasks.map((task) => ({
      ...task,
      pulls: task.pulls.filter(pull),
      issues: task.issues.filter(shown),
    })),
    milestones: input.milestones && {
      ...input.milestones,
      items: input.milestones.items.map((item) => {
        // A milestone's change is a pull request or a release tag of a repository.
        const change = item.ref && changeOf(item.ref.href);
        return change && !pull(`${change.repository}#`) ? { ...item, ref: null } : item;
      }),
    },
    deploys: issueRepositoryShown(input, visibility) ? input.deploys : [],
    unknowns: input.unknowns?.filter(
      ({ what, reason }) => textShown(visibility, what) && textShown(visibility, reason)
    ),
  };
}

/** Deploys are of the root's repository: they show when it does, or when it is not known. */
function issueRepositoryShown(input: ReadRecords, visibility: Visibility) {
  const repository = input.issues.get(input.root)?.repository;
  return !repository || visibility.repositories === null
    ? true
    : visibility.repositories.has(repository.toLowerCase());
}
