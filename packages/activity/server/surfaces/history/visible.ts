import type { IssueRecord } from "./dispatch";
import { changeOf } from "./installs";
import type { RowsInput, TranscriptSpan } from "./rows";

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
  | "root"
  | "now"
  | "issues"
  | "pulls"
  | "texts"
  | "tasks"
  | "milestones"
  | "deploys"
  | "unknowns"
  | "sessionSpans"
>;

/** The records that name projects and repositories. */
export type NamingRecords = Pick<
  ReadRecords,
  "issues" | "pulls" | "texts" | "tasks" | "milestones"
>;

/**
 * The projects (in capitals) and repositories (`owner/name`, in lower case) that a read named and
 * the reader may not see. A text names these in any case and in any form; other projects only in
 * capitals.
 */
export type HiddenNames = { projects: ReadonlySet<string>; repositories: ReadonlySet<string> };
const noHiddenNames: HiddenNames = { projects: new Set(), repositories: new Set() };

/** An issue key in capitals, in any word: `PRIV-2`, `xPRIV-2a`, `PRIV-2_notes`. */
const issueKey = /(?<![A-Z0-9])([A-Z][A-Z0-9]*)-\d/g;
const pullId = /(?<![\w.-])([\w.-]+\/[\w.-]+)#\d/g;
/** A repository's address: `github.com/o/n`, `git@github.com:o/n`, `raw.githubusercontent.com/o/n`. */
const githubPath = /(?:github\.com[/:]|githubusercontent\.com\/)([\w.-]+)\/([\w.-]+)/gi;
const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

export const projectOf = (key: string) => key.slice(0, key.lastIndexOf("-"));
export const repositoryOf = (id: string) => id.slice(0, id.lastIndexOf("#")).toLowerCase();

export function issueShown(visibility: Visibility, key: string) {
  return visibility.projects === null || visibility.projects.has(projectOf(key));
}

export function pullShown(visibility: Visibility, id: string) {
  return visibility.repositories === null || visibility.repositories.has(repositoryOf(id));
}

/**
 * True when a free text, such as a session's title, names no issue or repository not shown: no
 * issue key in capitals of a project not shown, no `owner/name#n` or GitHub address of a repository
 * not shown, and none of `hidden` in any case: `priv-2`, `secret/repo`, or `repo#2`.
 */
export function textShown(visibility: Visibility, text: string, hidden = noHiddenNames) {
  return textCheck(visibility, hidden)(text);
}

/** `textShown` for many texts, with its patterns made once. */
export function textCheck(visibility: Visibility, hidden = noHiddenNames) {
  const keys = [...hidden.projects].map((project) => new RegExp(`${escaped(project)}-\\d`, "i"));
  const repositories = [...hidden.repositories].flatMap((repository) => {
    const name = repository.slice(repository.indexOf("/") + 1);
    return [
      new RegExp(`(?<![\\w.-])${escaped(repository)}(?![\\w-])`, "i"),
      new RegExp(`(?<![\\w./-])${escaped(name)}#\\d`, "i"),
    ];
  });
  return (text: string) => {
    if (visibility.projects !== null)
      for (const [, project] of text.matchAll(issueKey))
        if (!visibility.projects.has(project as string)) return false;
    for (const [, id] of text.matchAll(pullId)) if (!pullShown(visibility, `${id}#`)) return false;
    for (const [, owner, name] of text.matchAll(githubPath))
      if (!pullShown(visibility, `${owner}/${(name as string).replace(/\.git$/i, "")}#`))
        return false;
    return ![...keys, ...repositories].some((pattern) => pattern.test(text));
  };
}

/**
 * The projects and repositories the records name that the reader may not see: the issues read and
 * those they name, and every repository of a pull request, a milestone's change or an issue.
 */
export function hiddenNames(input: NamingRecords, visibility: Visibility): HiddenNames {
  const keys = new Set<string>();
  const ids = new Set<string>();
  for (const [key, record] of input.issues) {
    keys.add(key);
    if (record.parent) keys.add(record.parent);
    for (const child of record.children) keys.add(child);
    for (const link of record.pulls) ids.add(link.id);
    if (record.repository) ids.add(`${record.repository}#`);
  }
  for (const id of input.pulls.keys()) ids.add(id);
  for (const text of input.texts ?? []) {
    keys.add(text.issue);
    for (const cite of text.cites) keys.add(cite.split("/")[0] as string);
    for (const id of text.pulls) ids.add(id);
  }
  for (const task of input.tasks) {
    for (const key of task.issues) keys.add(key);
    for (const id of task.pulls) ids.add(id);
  }
  for (const item of input.milestones?.items ?? []) {
    const change = item.ref && changeOf(item.ref.href);
    if (change) ids.add(`${change.repository}#`);
  }
  return {
    projects: new Set(
      [...keys].filter((key) => !issueShown(visibility, key)).map((key) => projectOf(key))
    ),
    repositories: new Set(
      [...ids].filter((id) => !pullShown(visibility, id)).map((id) => repositoryOf(id))
    ),
  };
}

/** Every repository the records name, in lower case: those `visibleInputs` asks the visibility about. */
export function namedRepositories(input: NamingRecords): string[] {
  return [...hiddenNames(input, { projects: null, repositories: new Set() }).repositories].sort();
}

/** A service's id names its project after a colon: `legion-daemon:DEMO`. */
const serviceProject = /:([A-Za-z][A-Za-z0-9]*)$/;

/**
 * The records a reader may see. An issue of a project not shown is left out with everything on
 * it: its title, its comments, its documents, the sessions' records on it and the pull requests
 * only it names. A shown issue under it hangs from the nearest shown issue above it. A pull request
 * of a repository not shown is left out wherever it is named. A text names something left out when
 * `textShown` says so, with the projects and repositories the records name that are not shown. A
 * session title that does is left out, and so is a service whose id names a project not shown; an
 * issue title, milestone name, plan task id or milestone id that does gives way to the issue key,
 * the milestone id, `task#n` or `milestone#n`. A document whose title or slug does is "A document"
 * under the key `KEY/document#n` (its place among the issue's documents), and links to its issue.
 * A session's transcript span stays only when its records in the span are on shown issues; with
 * none in it, when the last record before it (else the first after it) is. An unknown that names
 * something left out is left out, and its reason gives way to a fixed text when only the reason
 * does. What is left out is gone from the records, so the rows neither show it nor count it. Fixed
 * texts say that an issue left out was not read, and that repositories were left out. The caller
 * checks that the root is shown.
 */
export function visibleInputs<T extends ReadRecords>(input: T, visibility: Visibility): T {
  const { issues } = input;
  const shown = (key: string) => issueShown(visibility, key);
  const pull = (id: string) => pullShown(visibility, id);
  const hidden = hiddenNames(input, visibility);
  const says = textCheck(visibility, hidden);
  const sessionShown = (id: string) => {
    const project = serviceProject.exec(id)?.[1]?.toUpperCase();
    return (
      says(id) &&
      (project === undefined || visibility.projects === null || visibility.projects.has(project))
    );
  };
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
      // A title that names something left out gives way to the key.
      title: says(record.title) ? record.title : key,
      parent: shownAbove(key),
      children,
      ...(record.childJoins && {
        childJoins: record.childJoins.filter((join) => children.includes(join.key)),
      }),
      pulls: record.pulls.filter((link) => pull(link.id)),
      sessions: record.sessions
        .filter((session) => sessionShown(session.id))
        .map((session) =>
          session.title && !says(session.title) ? { ...session, title: null } : session
        ),
      claims: record.claims.filter((claim) => sessionShown(claim.session)),
      ...(record.roleHolders && {
        roleHolders: record.roleHolders.filter((holder) => sessionShown(holder.session)),
      }),
      ...(record.artifacts && {
        artifacts: record.artifacts.map((artifact, index) => {
          const by =
            artifact.by?.title && !says(artifact.by.title)
              ? { by: { ...artifact.by, title: null } }
              : {};
          if (says(artifact.title) && says(artifact.slug)) return { ...artifact, ...by };
          // The slug is made from the name, so it goes with it, and so does the link that holds it.
          return {
            ...artifact,
            ...by,
            slug: `document#${index + 1}`,
            title: "A document",
            ref: { label: `${key} document`, href: record.ref.href },
          };
        }),
      }),
    });
  }
  const unknowns: { what: string; reason: string }[] = [];
  let issueLeftOut = false;
  for (const unknown of input.unknowns ?? []) {
    if (!says(unknown.what)) {
      issueLeftOut ||= unknown.what.startsWith("Issue ");
      continue;
    }
    unknowns.push(
      says(unknown.reason)
        ? unknown
        : {
            what: unknown.what,
            reason: "Not read, for a reason that names what Activity does not show.",
          }
    );
  }
  if (issueLeftOut)
    unknowns.push({
      what: "Issues under an issue Activity does not show",
      reason: "That issue was not read, so the issues under it are not in the rows.",
    });
  if (hidden.repositories.size > 0)
    unknowns.push({
      what: "Records of repositories Activity does not show",
      reason:
        "A repository's pull requests, checks, deploys and milestone changes show only where the store shows a workflow run of it; the others are left out and not counted.",
    });
  const milestoneIds = new Map(
    (input.milestones?.items ?? []).map((item, index) => [
      item.id,
      says(item.id) ? item.id : `milestone#${index + 1}`,
    ])
  );
  return {
    ...input,
    issues: visible,
    pulls: new Map([...input.pulls].filter(([id]) => pull(id))),
    texts:
      input.texts?.flatMap((text) =>
        shown(text.issue) && (text.byKind !== "session" || sessionShown(text.by))
          ? [
              {
                ...text,
                pulls: text.pulls.filter(pull),
                cites: text.cites.filter((cite) => shown(cite.split("/")[0] as string)),
              },
            ]
          : []
      ) ?? null,
    tasks: input.tasks.map((task, index) => ({
      ...task,
      key: says(task.key) ? task.key : `task#${index + 1}`,
      pulls: task.pulls.filter(pull),
      issues: task.issues.filter(shown),
    })),
    milestones: input.milestones && {
      ...input.milestones,
      items: input.milestones.items.map((item) => {
        const id = milestoneIds.get(item.id) ?? item.id;
        const named = { ...item, id, name: says(item.name) ? item.name : id };
        // A milestone's change is a pull request or a release tag of a repository.
        const change = item.ref && changeOf(item.ref.href);
        return change && !pull(`${change.repository}#`) ? { ...named, ref: null } : named;
      }),
    },
    deploys: issueRepositoryShown(input, visibility) ? input.deploys : [],
    ...(input.unknowns && { unknowns }),
    ...(input.sessionSpans && { sessionSpans: shownSpans(input, visibility, sessionShown) }),
  };
}

/**
 * Each session's transcript spans that hold its work on shown issues: a span stays when a record
 * in it is on a shown issue, or when none is on an issue not shown and the record nearest before
 * it (else after it) is on a shown issue.
 */
function shownSpans(
  input: ReadRecords,
  visibility: Visibility,
  sessionShown: (id: string) => boolean
): NonNullable<ReadRecords["sessionSpans"]> {
  const times = new Map<string, { at: number; shown: boolean }[]>();
  const add = (session: string, at: number, issue: string) =>
    times.set(session, [
      ...(times.get(session) ?? []),
      { at, shown: issueShown(visibility, issue) },
    ]);
  for (const [key, record] of input.issues) {
    for (const { id, times: at } of record.sessions) for (const time of at) add(id, time, key);
    for (const claim of record.claims) add(claim.session, claim.from, key);
    for (const holder of record.roleHolders ?? []) add(holder.session, holder.at, key);
  }
  for (const text of input.texts ?? [])
    if (text.byKind === "session") add(text.by, text.at, text.issue);
  const kept = new Map<string, readonly TranscriptSpan[]>();
  for (const [id, spans] of input.sessionSpans ?? []) {
    if (!sessionShown(id)) continue;
    const records = (times.get(id) ?? []).sort((a, b) => a.at - b.at);
    const stays = spans.filter((span) => {
      const from = Date.parse(span.from);
      const to = span.to === null ? input.now : Date.parse(span.to);
      const inside = records.filter((record) => record.at >= from && record.at <= to);
      if (inside.some((record) => record.shown)) return true;
      if (inside.length > 0) return false;
      const near =
        records.filter((record) => record.at < from).at(-1) ??
        records.find((record) => record.at > to);
      return near?.shown ?? false;
    });
    if (stays.length > 0) kept.set(id, stays);
  }
  return kept;
}

/** Deploys are of the root's repository: they show when it does, or when it is not known. */
function issueRepositoryShown(input: ReadRecords, visibility: Visibility) {
  const repository = input.issues.get(input.root)?.repository;
  return !repository || visibility.repositories === null
    ? true
    : visibility.repositories.has(repository.toLowerCase());
}
