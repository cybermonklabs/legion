import type { IssueRecord } from "./dispatch";
import { changeOf, commitHref } from "./installs";
import { type RowsInput, sessionId, type TranscriptSpan } from "./rows";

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
  "issues" | "pulls" | "texts" | "tasks" | "milestones" | "unknowns"
>;

/**
 * The projects (in capitals) and repositories (`owner/name`, in lower case) that a read named and
 * the reader may not see. A text names these in the forms `textCheck` lists; other projects only
 * as capital issue keys. `projects` are those the records name as issues, or whose own file a
 * comment cites; `wordProjects` are those only the records' words name, as a capital key in any
 * text `freeTexts` reads (titles, hosts, slugs, reasons, plan task ids, milestone ids and names, a
 * missing record's what), which a text names only by a key of its own word.
 */
export type HiddenNames = {
  projects: ReadonlySet<string>;
  wordProjects: ReadonlySet<string>;
  repositories: ReadonlySet<string>;
};
const noHiddenNames: HiddenNames = {
  projects: new Set(),
  wordProjects: new Set(),
  repositories: new Set(),
};

/** An issue key in capitals, in any word: `PRIV-2`, `xPRIV-2a`, `v2PRIV-2`, `PRIV-2_notes`. */
const issueKey = /(?<![A-Z])([A-Z][A-Z0-9]*)-\d/g;
const pullId = /(?<![\w.-])([\w.-]+\/[\w.-]+)#\d/g;
/** A repository's address: `github.com/o/n`, `git@github.com:o/n`, `raw.githubusercontent.com/o/n`. */
const githubPath = /(?:github\.com[/:]|githubusercontent\.com\/)([\w.-]+)\/([\w.-]+)/gi;
const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/**
 * The project of an issue key (`PRIV-2`). A key with no number is the project's own (`PRIV`), as
 * a cite of a project's own file (`PRIV/artifact/plan`) names it.
 */
export const projectOf = (key: string) =>
  key.includes("-") ? key.slice(0, key.lastIndexOf("-")) : key;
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
 * not shown, and none of `hidden`: a key of its projects in any case after no letter (`priv-2`,
 * `v2priv-2`), or the project's key alone as a word in capitals (`PRIV`); a key of its word
 * projects in any case at a word's start (`zed-9`, not `a-0` in `0000000a-0000`, `beta-2` or
 * `data-1`); or its repositories in any case (`secret/repo`, `repo#2`).
 */
export function textShown(visibility: Visibility, text: string, hidden = noHiddenNames) {
  return textCheck(visibility, hidden)(text);
}

/** `textShown` for many texts, with its patterns made once. */
export function textCheck(visibility: Visibility, hidden = noHiddenNames) {
  const keys = [
    ...[...hidden.projects].flatMap((project) => [
      new RegExp(`(?<![A-Za-z])${escaped(project)}-\\d`, "i"),
      // A project's key alone names it too, as a Legion controller's title does.
      new RegExp(`(?<![A-Za-z0-9])${escaped(project)}(?![A-Za-z0-9])`),
    ]),
    // A capital key in the records' words makes its project a word project; a key of its own
    // word names it.
    ...[...hidden.wordProjects].map(
      (project) => new RegExp(`(?<![A-Za-z0-9])${escaped(project)}-\\d`, "i")
    ),
  ];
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

/** The slug Dispatch makes of a name: in lower case, each run of other characters one dash. */
export const slugOf = (name: string) =>
  name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");

/**
 * `textCheck` for a document's slug, which Dispatch keeps when the document is renamed: it also
 * finds `hidden` in the slug's form, where `secret/repo` is `secret-repo`, `repo#2` is `repo-2`
 * and the key `PRIV` of a project the records name as an issue, or whose own file a comment
 * cites, is the word `priv`. A slug is in lower case, so such a project's key is found in it after
 * a letter too (`xpriv-2a`), where `textCheck` finds it only in capitals.
 */
export function slugCheck(visibility: Visibility, hidden = noHiddenNames) {
  const says = textCheck(visibility, hidden);
  const word = (form: string) => `(?<![a-z0-9])${escaped(form)}`;
  const forms = [
    ...[...hidden.projects].flatMap((project) => [
      new RegExp(`${word(slugOf(project))}(?![a-z0-9])`),
      new RegExp(`${escaped(slugOf(project))}-\\d`),
    ]),
    ...[...hidden.repositories].flatMap((repository) => [
      new RegExp(`${word(slugOf(repository))}(?![a-z0-9])`),
      new RegExp(`${word(slugOf(repository.slice(repository.indexOf("/") + 1)))}-\\d`),
    ]),
  ];
  return (slug: string) => says(slug) && !forms.some((pattern) => pattern.test(slug));
}

/**
 * The words of the records a reader reads: titles, document names and slugs, session titles and
 * hosts, plan task ids, milestone ids and names, a missing record's what and reason.
 */
function freeTexts(input: NamingRecords): string[] {
  const texts: string[] = [];
  for (const record of input.issues.values()) {
    texts.push(record.title);
    for (const session of record.sessions) texts.push(session.title ?? "", session.host ?? "");
    for (const artifact of record.artifacts ?? [])
      texts.push(artifact.title, artifact.slug, artifact.by?.title ?? "", artifact.by?.host ?? "");
  }
  for (const task of input.tasks) texts.push(task.key);
  for (const item of input.milestones?.items ?? []) texts.push(item.id, item.name);
  for (const unknown of input.unknowns ?? []) texts.push(unknown.what, unknown.reason);
  return texts.filter((text) => text !== "");
}

/**
 * The projects and repositories the records name that the reader may not see: the issues read and
 * those they name, the projects whose own files a comment cites, every repository of a pull
 * request, a milestone's change or an issue, and the repositories of the `owner/name#n` and GitHub
 * addresses in the records' words. The projects of the capital issue keys in the records' words
 * that no record names as an issue or by a cite are word projects.
 */
export function hiddenNames(input: NamingRecords, visibility: Visibility): HiddenNames {
  const keys = new Set<string>();
  const words = new Set<string>();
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
  for (const text of freeTexts(input)) {
    for (const [, project] of text.matchAll(issueKey)) words.add(project as string);
    for (const [, id] of text.matchAll(pullId)) ids.add(`${id}#`);
    for (const [, owner, name] of text.matchAll(githubPath))
      ids.add(`${owner}/${(name as string).replace(/\.git$/i, "")}#`);
  }
  const projects = new Set([...keys].map(projectOf));
  const notShown = (project: string) =>
    visibility.projects !== null && !visibility.projects.has(project);
  return {
    projects: new Set([...projects].filter(notShown)),
    wordProjects: new Set([...words].filter((word) => !projects.has(word) && notShown(word))),
    repositories: new Set(
      [...ids].filter((id) => !pullShown(visibility, id)).map((id) => repositoryOf(id))
    ),
  };
}

/**
 * Every repository the records name, in lower case: those `visibleInputs` asks the visibility
 * about. The repository of a deploy's link is asked about too, so that a link to another
 * repository the reader may see stays; that name hides no other text.
 */
export function namedRepositories(input: NamingRecords & Pick<ReadRecords, "deploys">): string[] {
  const named = hiddenNames(input, { projects: null, repositories: new Set() }).repositories;
  const links = (input.deploys ?? []).flatMap((deploy) =>
    [...deploy.href.matchAll(githubPath)].map(([, owner, name]) =>
      `${owner}/${(name as string).replace(/\.git$/i, "")}`.toLowerCase()
    )
  );
  return [...new Set([...named, ...links])].sort();
}

/** A service's id names its project after a colon: `legion-daemon:DEMO`. */
const serviceProject = /:([A-Za-z][A-Za-z0-9]*)$/;
/** A program that runs one project's work is named for it: `legion-ossv` runs OSSV's. */
const programProject = /^legion-([a-z0-9]+)$/i;
const iso = (ms: number) => new Date(ms).toISOString();

/**
 * The records a reader may see. An issue of a project not shown is left out with everything on
 * it: its title, its comments, its documents, the sessions' records on it and the pull requests
 * only it names. A shown issue under it hangs from the nearest shown issue above it. A pull request
 * of a repository not shown is left out wherever it is named. A text names something left out when
 * `textShown` says so, with the projects and repositories the records name that are not shown. A
 * session title or host that does is left out, and so is a service whose id names a project not
 * shown; an issue title, milestone name, plan task id or milestone id that does gives way to the
 * issue key, the milestone id, `task#n` or `milestone#n`. A document whose title does, or whose slug
 * does in the slug's form (`slugCheck`), is "A document" under the key `KEY/document#n` (its place
 * among the issue's documents), and links to its issue. A deploy of a program named for a project
 * not shown is left out, and a deploy whose link names something left out links to its commit in
 * the root's repository instead, or is left out when the root names no repository. A session's
 * transcript span keeps the stretches that go with its records on shown issues, as `shownSpans`
 * cuts them. An unknown that names something left out is left out, and its reason gives way to a
 * fixed text when only the reason does. What is left out is gone from the records, so the rows
 * neither show it nor count it. Fixed texts say that an issue left out was not read, and that the
 * records the reader sees named repositories left out. The caller checks that the root is shown.
 */
export function visibleInputs<T extends ReadRecords>(input: T, visibility: Visibility): T {
  const { issues } = input;
  const shown = (key: string) => issueShown(visibility, key);
  const pull = (id: string) => pullShown(visibility, id);
  const hidden = hiddenNames(input, visibility);
  const says = textCheck(visibility, hidden);
  const saysSlug = slugCheck(visibility, hidden);
  // An agent session's id is a UUID, which names nothing; only a service's id can name a project.
  const sessionShown = (id: string) => {
    if (sessionId.test(id)) return true;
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
        .map((session) => ({
          ...session,
          ...(session.title && !says(session.title) && { title: null }),
          ...(session.host && !says(session.host) && { host: null }),
        })),
      claims: record.claims.filter((claim) => sessionShown(claim.session)),
      ...(record.roleHolders && {
        roleHolders: record.roleHolders.filter((holder) => sessionShown(holder.session)),
      }),
      ...(record.artifacts && {
        artifacts: record.artifacts.map((artifact, index) => {
          const by = artifact.by && {
            by: {
              ...artifact.by,
              ...(artifact.by.title && !says(artifact.by.title) && { title: null }),
              ...(artifact.by.host && !says(artifact.by.host) && { host: null }),
            },
          };
          if (says(artifact.title) && saysSlug(artifact.slug)) return { ...artifact, ...by };
          // The slug is made from the name, and Dispatch keeps it when the document is renamed, so
          // it goes with the name, and so does the link that holds it.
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
  // Asked of the records the reader sees, so that it says nothing of the issues left out.
  const seen = {
    ...input,
    issues: new Map([...issues].filter(([key]) => shown(key))),
    pulls: new Map(),
    texts: input.texts?.filter((text) => shown(text.issue)) ?? null,
    unknowns: [],
  };
  if (hiddenNames(seen, visibility).repositories.size > 0)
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
    deploys: issueRepositoryShown(input, visibility)
      ? (input.deploys
          ?.filter((deploy) => {
            const project = programProject.exec(deploy.program)?.[1]?.toUpperCase();
            return (
              project === undefined ||
              visibility.projects === null ||
              visibility.projects.has(project)
            );
          })
          // A deploy of the root's repository can link to another repository's run of it.
          .flatMap((deploy) => {
            if (says(deploy.href)) return [deploy];
            const repository = issues.get(input.root)?.repository;
            return repository ? [{ ...deploy, href: commitHref(repository, deploy.commit) }] : [];
          }) ?? null)
      : [],
    ...(input.unknowns && { unknowns }),
    ...(input.sessionSpans && { sessionSpans: shownSpans(input, visibility, sessionShown) }),
  };
}

/**
 * Each session's transcript spans, cut to its work on shown issues. Each stretch of a span goes
 * with the record that starts it: the stretch before the span's first record goes with the last
 * record before the span, else with the first record in it or after it. The stretches that go with
 * records on issues not shown are cut out. Records at one instant are in a fixed order: a record on
 * a shown issue first, so that a record on a hidden issue at that instant starts the next stretch,
 * and that stretch is not counted. When no record comes before the span, the stretch before such
 * an instant goes with its last record, so a hidden one there takes it too.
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
    const records = (times.get(id) ?? []).sort(
      (a, b) => a.at - b.at || Number(b.shown) - Number(a.shown)
    );
    const stays = spans.flatMap((span) => {
      const from = Date.parse(span.from);
      const to = span.to === null ? input.now : Date.parse(span.to);
      const inside = records.filter((record) => record.at >= from && record.at <= to);
      const lastAt = (at: number | undefined) =>
        records.filter((record) => record.at === at).at(-1);
      const first =
        records.filter((record) => record.at < from).at(-1) ??
        lastAt(inside[0]?.at) ??
        lastAt(records.find((record) => record.at > to)?.at);
      if (first === undefined) return [];
      const starts = [{ at: from, shown: first.shown }, ...inside];
      const pieces: { start: number; end: number }[] = [];
      starts.forEach((record, index) => {
        if (!record.shown) return;
        const start = record.at;
        const end = starts[index + 1]?.at ?? to;
        const last = pieces.at(-1);
        if (last && last.end === start) last.end = end;
        else if (end > start) pieces.push({ start, end });
      });
      return pieces.map(({ start, end }) => ({
        ...span,
        from: start === from ? span.from : iso(start),
        to: end === to ? span.to : iso(end),
      }));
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
