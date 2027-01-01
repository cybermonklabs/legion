import {
  type IssueRow,
  type IssueRows,
  issueRowsVersion,
  type Role,
} from "../../../shared/issue-rows";
import type { CommentText } from "./comments";
import type { IssueRecord } from "./dispatch";
import { actionsApp, type CheckRun, type PullRecord, splitPull } from "./github";
import { changeOf, type Deploy } from "./installs";
import type { MilestoneNotes } from "./notes";
import type { PlanTask } from "./plan";

const hour = 3_600_000;
const iso = (ms: number) => new Date(ms).toISOString();

const failed = new Set(["FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED"]);
/** Suites that did not run: they mark no time. */
const notRun = new Set(["SKIPPED", "STALE", "NEUTRAL"]);

/** A pull request as the rows name it: `#6145`, with the repository only when it is not legion. */
export function pullLabel(id: string): string {
  const match = /^([\w.-]+)\/([\w.-]+)#(\d+)$/.exec(id);
  if (!match) return id;
  return match[2] === "legion" ? `#${match[3]}` : `${match[2]}#${match[3]}`;
}

export type RowsInput = {
  root: string;
  now: number;
  /**
   * Each session's spans from its own messages, where those were read. A session with none shows
   * spans of its Dispatch records.
   */
  sessionSpans?: ReadonlyMap<string, readonly TranscriptSpan[]>;
  /** True when the sessions read list each subagent under its own key. */
  subagents?: boolean;
  issues: ReadonlyMap<string, IssueRecord>;
  pulls: ReadonlyMap<string, PullRecord>;
  /** The comments of the tree's issues; null when none was read. */
  texts: readonly CommentText[] | null;
  tasks: readonly PlanTask[];
  milestones: MilestoneNotes | null;
  /** Production deploys; null when they were not read. */
  deploys: readonly Deploy[] | null;
  /**
   * The page that shows a session: its id, host and issue, and a window of whole hours that holds
   * every span of its row.
   */
  sessionLink: (session: {
    id: string;
    host: string | null;
    issue: string;
    from: string;
    to: string;
  }) => string;
  /** What the read could not read, and why. */
  unknowns?: readonly { what: string; reason: string }[];
};

/** An agent session's id as Dispatch records it; a service (such as a daemon) has another form. */
export const sessionId = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/**
 * The role a Legion session's title names (`Legion implementer · KEY`), in the chart's words. An
 * architect's title names no role of the list. A map, so that a role such as "constructor" finds
 * nothing where an object would find its own methods.
 */
const roleWords = new Map<string, Role>([
  ["planner", "plan"],
  ["implementer", "implement"],
  ["tester", "test"],
  ["reviewer", "review"],
  ["acceptor", "accept"],
  ["accepter", "accept"],
  ["merger", "merge"],
]);
const legionTitle = /^Legion ([\w-]+) · ([A-Z][A-Z0-9]*-\d+)/;

type Votes = Map<string, number>;
const vote = (votes: Votes, key: string, count = 1) =>
  votes.set(key, (votes.get(key) ?? 0) + count);
/** The keys with the most votes, in name order. */
const leaders = (votes: Votes) => {
  const most = Math.max(...votes.values());
  return [...votes]
    .filter(([, count]) => count === most)
    .map(([key]) => key)
    .sort();
};

/**
 * What a record names, most specific first: plan tasks, issues under the root, milestones. The
 * parent it gives is the first that names any.
 */
type Names = { tasks: Votes; issues: Votes; milestones: Votes };
const names = (): Names => ({ tasks: new Map(), issues: new Map(), milestones: new Map() });
const addNames = (into: Names, from: Names) => {
  for (const tier of ["tasks", "issues", "milestones"] as const)
    for (const [key, count] of from[tier]) vote(into[tier], key, count);
};
/** The parents a record's names give, tied first; empty when it names none. */
const named = (held: Names) =>
  held.tasks.size > 0
    ? leaders(held.tasks)
    : held.issues.size > 0
      ? leaders(held.issues)
      : held.milestones.size > 0
        ? leaders(held.milestones)
        : [];
const parentOf = (held: Names) => named(held)[0] ?? null;

type Timed = { at: number; names: Names };
type Segment = { from: number; to: number; names: Names };

/**
 * A session's Dispatch records as spans: records in time order join the span before them until
 * one names another parent than that span's; each span runs from its first record to its last.
 * A record that names nothing joins the span it falls in.
 */
export function recordSegments(records: readonly Timed[], now: number): Segment[] {
  const segments: Segment[] = [];
  let current: Segment | null = null;
  for (const record of [...records].filter((item) => item.at <= now).sort((a, b) => a.at - b.at)) {
    const held = current ? parentOf(current.names) : null;
    const these = named(record.names);
    if (current && held !== null && these.length > 0 && !these.includes(held)) {
      segments.push(current);
      current = null;
    }
    current ??= { from: record.at, to: record.at, names: names() };
    addNames(current.names, record.names);
    current.to = record.at;
  }
  if (current) segments.push(current);
  return segments;
}

/**
 * The rows of one issue's tree for its chart, and what they leave out. Each span of an agent
 * session takes its parent from the records in it: the task whose pull requests, branches or
 * issues they touched most (each record on an issue, claim of an issue, and pull request a
 * comment names counts once; a pull request or issue that several tasks name goes to the one
 * that names the fewest, and splits over ties); with none,
 * the issue under the root they touched most; then the milestone whose change they named most.
 * Where its records name none, a Legion title's issue does; else the parent is null.
 */
export function issueRows(input: RowsInput): IssueRows {
  const { root, now, issues, pulls, texts, tasks, milestones, deploys } = input;
  const rootRecord = issues.get(root);
  const treeIssues = [...issues.values()];

  // What each task, issue and milestone owns.
  const tasksOfPull = new Map<string, Set<string>>();
  const tasksOfIssue = new Map<string, Set<string>>();
  const add = (map: Map<string, Set<string>>, id: string, key: string) => {
    const held = map.get(id) ?? new Set();
    held.add(key);
    map.set(id, held);
  };
  const byBranch = new Map<string, string[]>();
  for (const [id, record] of pulls) {
    const branch = record.node?.headRefName;
    if (branch) byBranch.set(branch, [...(byBranch.get(branch) ?? []), id]);
  }
  for (const task of tasks) {
    for (const id of task.pulls) add(tasksOfPull, id, task.key);
    for (const branch of task.branches)
      for (const id of byBranch.get(branch) ?? []) add(tasksOfPull, id, task.key);
    for (const key of task.issues)
      if (key !== root && issues.has(key)) add(tasksOfIssue, key, task.key);
  }
  // An issue under the root is the task's too when it named one of the task's pull requests.
  const issueOfPull = new Map<string, string>();
  for (const record of treeIssues)
    if (record.key !== root)
      for (const link of record.pulls) {
        if (!issueOfPull.has(link.id)) issueOfPull.set(link.id, record.key);
        for (const task of tasksOfPull.get(link.id) ?? []) add(tasksOfIssue, record.key, task);
      }
  // A pull request or issue several tasks name belongs to the one that names the fewest: a task
  // that names much of the tree does not take what a narrower task names.
  const size = new Map<string, number>();
  for (const held of [...tasksOfPull.values(), ...tasksOfIssue.values()])
    for (const key of held) size.set(key, (size.get(key) ?? 0) + 1);
  const owners = (held: ReadonlySet<string> | undefined) => {
    if (!held || held.size === 0) return [];
    const least = Math.min(...[...held].map((key) => size.get(key) ?? 0));
    return [...held].filter((key) => (size.get(key) ?? 0) === least).sort();
  };
  const milestoneOfPull = new Map<string, string>();
  for (const item of milestones?.items ?? []) {
    if (!item.ref) continue;
    const change = changeOf(item.ref.href);
    if (change && "pull" in change)
      milestoneOfPull.set(`${change.repository}#${change.pull}`, item.id);
  }
  const parentOfPull = (id: string) =>
    owners(tasksOfPull.get(id))[0] ?? issueOfPull.get(id) ?? milestoneOfPull.get(id) ?? null;

  // What a record names.
  const share = (votes: Votes, keys: readonly string[], count: number) => {
    for (const key of keys) vote(votes, key, count / keys.length);
  };
  const onIssue = (key: string, count: number, into = names()) => {
    share(into.tasks, owners(tasksOfIssue.get(key)), count);
    if (key !== root && issues.has(key)) vote(into.issues, key, count);
    return into;
  };
  const onPull = (id: string, into: Names) => {
    share(into.tasks, owners(tasksOfPull.get(id)), 1);
    const issue = issueOfPull.get(id);
    if (issue) vote(into.issues, issue, 1);
    const milestone = milestoneOfPull.get(id);
    if (milestone) vote(into.milestones, milestone, 1);
  };

  // Each session's records.
  type Session = {
    records: Timed[];
    wrote: Votes;
    host: string | null;
    title: string | null;
    /** The roles Legion daemons gave the session. */
    held: { role: string; at: number }[];
  };
  const sessions = new Map<string, Session>();
  const sessionOf = (id: string) => {
    let held = sessions.get(id);
    if (!held) {
      held = { records: [], wrote: new Map(), host: null, title: null, held: [] };
      sessions.set(id, held);
    }
    return held;
  };
  for (const record of treeIssues) {
    for (const { id, times, host, title } of record.sessions) {
      const session = sessionOf(id);
      session.host ??= host ?? null;
      session.title ??= title ?? null;
      for (const at of times) session.records.push({ at, names: onIssue(record.key, 1) });
      vote(session.wrote, record.key, times.length);
    }
    for (const claim of record.claims)
      sessionOf(claim.session).records.push({
        at: claim.from,
        names: onIssue(record.key, 1),
      });
    // A role a daemon gave the session on an issue ties it to that issue when it was given.
    for (const holder of record.roleHolders ?? []) {
      const session = sessionOf(holder.session);
      session.held.push({ role: holder.role, at: holder.at });
      session.records.push({ at: holder.at, names: onIssue(record.key, 1) });
    }
    for (const artifact of record.artifacts ?? []) {
      if (!artifact.by) continue;
      const session = sessionOf(artifact.by.session);
      session.host ??= artifact.by.host;
      session.title ??= artifact.by.title;
    }
  }
  for (const text of texts ?? []) {
    if (text.byKind !== "session") continue;
    const held = onIssue(text.issue, 1);
    for (const id of text.pulls) onPull(id, held);
    sessionOf(text.by).records.push({ at: text.at, names: held });
  }

  const rows: IssueRow[] = [];
  const counts = { untied: 0, recordSpans: 0, untiedRecordSpans: 0, transcriptSpans: 0 };
  const active = { all: 0, untied: 0 };
  const services: string[] = [];
  const segmentsOf = new Map<string, { from: number; to: number; parent: string | null }[]>();
  for (const [id, session] of [...sessions].sort((a, b) => a[0].localeCompare(b[0]))) {
    if (!session.records.some((record) => record.at <= now)) continue;
    if (!sessionId.test(id)) {
      services.push(id);
      continue;
    }
    // Where no record of a span names a parent, a Legion title's issue does.
    const title = legionTitle.exec(session.title ?? "");
    const fallback = title ? parentOf(onIssue(title[2] as string, 1)) : null;
    const segments = recordSegments(session.records, now).map((segment) => ({
      from: segment.from,
      to: segment.to,
      parent: parentOf(segment.names) ?? fallback,
    }));
    segmentsOf.set(id, segments);
    const own = input.sessionSpans?.get(id);
    const spans = own
      ? own.map((span) => {
          const from = Date.parse(span.from);
          const to = span.to === null ? now : Date.parse(span.to);
          const inside = names();
          for (const record of session.records)
            if (record.at >= from && record.at <= to) addNames(inside, record.names);
          const parent =
            parentOf(inside) ??
            segments.find((segment) => segment.from <= from && from <= segment.to)?.parent ??
            fallback;
          if (span.state === "active") {
            active.all += to - from;
            if (parent === null) active.untied += to - from;
          }
          return { ...span, parent, basis: "transcript" as const };
        })
      : segments.map((segment) => ({
          from: iso(segment.from),
          to: iso(segment.to),
          state: "unknown" as const,
          parent: segment.parent,
          basis: "record" as const,
        }));
    if (own) counts.transcriptSpans += spans.length;
    else {
      counts.recordSpans += spans.length;
      counts.untiedRecordSpans += spans.filter((span) => span.parent === null).length;
    }
    if (spans.every((span) => span.parent === null)) counts.untied += 1;
    // The link's window: the whole hours from the row's first span start to its last span end,
    // or the session's records when its transcript gave no span.
    const bounds =
      spans.length > 0
        ? spans.map((span) => ({
            from: Date.parse(span.from),
            to: span.to === null ? now : Date.parse(span.to),
          }))
        : segments;
    const first = Math.min(...bounds.map((span) => span.from));
    const last = Math.max(...bounds.map((span) => span.to));
    const windowFrom = Math.floor(first / hour) * hour;
    const windowTo = Math.max(windowFrom + hour, Math.ceil(last / hour) * hour);
    rows.push({
      kind: "agent",
      key: id,
      label: session.title,
      link: input.sessionLink({
        id,
        host: session.host,
        issue: leaders(session.wrote)[0] ?? root,
        from: iso(windowFrom),
        to: iso(windowTo),
      }),
      role:
        roleWords.get(title?.[1] ?? "") ??
        roleWords.get(session.held.sort((a, b) => a.at - b.at).at(-1)?.role ?? "") ??
        "unknown",
      spans,
    });
  }

  // The checks of each pull request an issue of the tree named: one span per attempt.
  const linked = [...new Set(treeIssues.flatMap((record) => record.pulls.map((link) => link.id)))];
  const unread: string[] = [];
  const suitesUnread: string[] = [];
  let reran = 0;
  for (const id of linked.sort()) {
    const record = pulls.get(id);
    if (!record?.node) {
      unread.push(id);
      continue;
    }
    // A push whose check suites GitHub did not return has its check runs read in their place; it
    // has no span only when those were not read either.
    const runsUnread = Object.keys(record.suitesErrors ?? {}).some((oid) => {
      const runs = record.checkRuns?.[oid];
      return runs === undefined || !("runs" in runs);
    });
    if (runsUnread) suitesUnread.push(id);
    const spans = checkSpans(record);
    if (spans.length === 0) continue;
    reran += spans.filter((span) => span.reran).length;
    const parent = parentOfPull(id);
    const { owner, name, number } = splitPull(id);
    rows.push({
      kind: "ci",
      key: `ci:${id}`,
      label: `${pullLabel(id)} checks`,
      link: `https://github.com/${owner}/${name}/pull/${number}/checks`,
      repo: `${owner}/${name}`,
      number,
      spans: spans.map((span) => ({ ...span, parent })),
    });
  }

  // Documents: each at its first version, under the parent of its writer's span at that time,
  // else of the issue it is on.
  for (const record of treeIssues)
    for (const artifact of record.artifacts ?? []) {
      const writer = artifact.by
        ? segmentsOf
            .get(artifact.by.session)
            ?.find((segment) => segment.from <= artifact.at && artifact.at <= segment.to)?.parent
        : null;
      const parent =
        writer ??
        (record.key === root ? null : (owners(tasksOfIssue.get(record.key))[0] ?? record.key));
      rows.push({
        kind: "document",
        key: `${record.key}/${artifact.slug}`,
        label: artifact.title,
        link: artifact.ref.href,
        spans: [{ from: iso(artifact.at), to: iso(artifact.at), state: "written", parent }],
      });
    }

  // Production deploys while the issue was open.
  const from = rootRecord?.createdAt ?? Number.NEGATIVE_INFINITY;
  for (const deploy of (deploys ?? []).filter((item) => item.at >= from && item.at <= now))
    rows.push({
      kind: "deploy",
      key: `${deploy.program}@${deploy.commit.slice(0, 12)}@${iso(deploy.at)}`,
      label: `${deploy.program} ${deploy.commit.slice(0, 8)}`,
      link: deploy.href,
      spans: [{ from: iso(deploy.at), to: iso(deploy.at), state: "installed", parent: null }],
    });

  // The label of each parent that is not a task of the current plan.
  const current = new Set(tasks.filter((task) => task.current).map((task) => task.key));
  const planned = new Set(tasks.map((task) => task.key));
  const parents: Record<string, string> = {};
  for (const row of rows)
    for (const span of row.spans) {
      const key = span.parent;
      if (key === null || current.has(key) || key in parents) continue;
      const milestone = milestones?.items.find((item) => item.id === key);
      parents[key] = planned.has(key)
        ? `${key}, a task of an earlier version of the plan`
        : milestone
          ? `${key}: ${milestone.name}`
          : `${key}: ${issues.get(key)?.title ?? "not read"}`;
    }

  const round = (ms: number) => Math.round((ms / hour) * 10) / 10;
  const agents = rows.filter((row) => row.kind === "agent");
  const unspanned = agents.filter((row) => !input.sessionSpans?.has(row.key)).length;
  const roleless = agents.filter((row) => row.role === "unknown").length;
  const unreadIssues = treeIssues
    .filter((record) => record.unread !== undefined)
    .map((record) => record.key);
  const missing = [
    {
      what: "Pull request rows",
      reason: "Not sent: the tracker draws them from its own records.",
    },
    ...(input.subagents
      ? []
      : [
          {
            what: "Subagents",
            reason: "Subagents are not listed as their own keys, so the agent count is low.",
          },
        ]),
    ...(roleless > 0
      ? [
          {
            what: `The role of ${roleless} agent sessions`,
            reason:
              "A role shows only where a Legion session's title, or else the newest role a Legion daemon gave it on an issue of the tree, is one of plan, implement, test, review, accept or merge; an architect's is none of them. The others say unknown.",
          },
        ]
      : []),
    ...(treeIssues.length > 0 && treeIssues.every((record) => record.roleHolders === undefined)
      ? [
          {
            what: "The roles Legion daemons gave sessions",
            reason: "The records read kept none, so roles come from session titles alone.",
          },
        ]
      : []),
    ...(unspanned > 0
      ? [
          {
            what: `When ${unspanned} agent sessions were active or idle, and their hours`,
            reason:
              "No span of their own messages falls on the issues shown: either those messages were not read, or none of them was on these issues. Their spans come from their Dispatch records (basis record): each shows that the session was there, from its first to its last record that names the same parent, not how long it worked.",
          },
        ]
      : []),
    ...(services.length > 0
      ? [
          {
            what: `${services.length} services that wrote records`,
            reason: `Not agent sessions, so no row: ${services.slice(0, 5).join(", ")}.`,
          },
        ]
      : []),
    ...(reran > 0
      ? [
          {
            what: `When the first attempt ended in ${reran} check spans whose checks ran again`,
            reason:
              "Their attempts were not read: each such span ends at the other checks' last result, or at its start, and says reran: true.",
          },
        ]
      : []),
    {
      what: "Check suites of GitHub apps other than Actions",
      reason:
        "Not CI runs, so they give no span: such an app, a gate or a scanner, can keep its suite open for days.",
    },
    ...(unread.length > 0
      ? [
          {
            what: `The checks of ${unread.length} linked pull requests`,
            reason: `Their records were not read: ${unread.slice(0, 5).join(", ")}${unread.length > 5 ? ", and more" : ""}.`,
          },
        ]
      : []),
    ...(suitesUnread.length > 0
      ? [
          {
            what: `Some checks of ${suitesUnread.length} linked pull requests`,
            reason: `GitHub did not return the check suites of some of their pushes, so those pushes have no span: ${suitesUnread.slice(0, 5).join(", ")}${suitesUnread.length > 5 ? ", and more" : ""}.`,
          },
        ]
      : []),
    ...(unreadIssues.length > 0
      ? [
          {
            what: `The records of ${unreadIssues.length} issues`,
            reason: `Their event logs were not read, so their sessions' work on them is not in the rows: ${unreadIssues.slice(0, 5).join(", ")}${unreadIssues.length > 5 ? ", and more" : ""}.`,
          },
        ]
      : []),
    ...(texts === null
      ? [
          {
            what: "Comments",
            reason: "No comment was read, so no comment ties a session to a task.",
          },
        ]
      : []),
    ...(counts.untied > 0
      ? [
          {
            what: `The parent of ${counts.untied} agent sessions`,
            reason: `No record in their spans names a task's pull request, branch or issue, an issue under ${root}, or a milestone's change, and no Legion title names one: every span's parent is null.`,
          },
        ]
      : []),
    {
      what: "Later versions of documents",
      reason: "A document shows at its first version only.",
    },
    ...(deploys === null
      ? [{ what: "Production deploys", reason: "The deploy records were not read." }]
      : [
          {
            what: "The parent of a deploy",
            reason: "Not set: which task each build carries is not read.",
          },
        ]),
    ...(input.unknowns ?? []),
  ];
  return {
    version: issueRowsVersion,
    issue: root,
    as_of: iso(now),
    rows,
    parents,
    attribution: {
      agent_sessions: agents.length,
      unattributed_sessions: counts.untied,
      record_spans: counts.recordSpans,
      unattributed_record_spans: counts.untiedRecordSpans,
      transcript_spans: counts.transcriptSpans,
      ...(counts.transcriptSpans > 0
        ? { active_hours: round(active.all), unattributed_active_hours: round(active.untied) }
        : {}),
      rule: `Each span's parent comes from the session's records in it: the plan task whose pull requests, branches or issues they touched most (each record on an issue, claim of an issue and pull request a comment names counts 1; a pull request or issue that several tasks name goes to the task that names the fewest, split over ties); with none, the issue under ${root} they touched most; then the milestone whose change they named most. Where they name none, the issue a Legion session title names; else null. A record span runs from the first to the last record that names the same parent. Hours come only from transcript spans and sum each session's active spans, so sessions at work at once add up.`,
    },
    missing,
  };
}

/** A span of a session's own messages. */
export type TranscriptSpan = { from: string; to: string | null; state: "active" | "idle" };
export type CheckSpan = {
  from: string;
  to: string | null;
  state: "pass" | "fail" | "cancelled" | "unknown";
  attempt: number;
  reran?: true;
};

/** The state of one run of a check: how a suite or an attempt ended, in capitals. */
const stateOf = (conclusion: string): CheckSpan["state"] =>
  failed.has(conclusion) ? "fail" : conclusion === "CANCELLED" ? "cancelled" : "pass";

/** One suite's run in a push's first attempt; `end` and `state` are null when not known. */
type FirstRun = {
  from: number;
  end: number | null;
  done: boolean;
  state: CheckSpan["state"] | null;
};

type Suite = NonNullable<
  NonNullable<NonNullable<PullRecord["node"]>["commits"]["nodes"][number]>["commit"]["checkSuites"]
>["nodes"];

/**
 * The first run of each Actions suite of a push. Each later attempt of a workflow run again on the
 * push goes to `later` as a span of its own, when its attempts were read; when they were not, the
 * suite gives its first run a start only.
 */
function suiteRuns(
  record: PullRecord,
  nodes: Suite,
  open: boolean,
  later: Omit<CheckSpan, "attempt">[]
): FirstRun[] {
  const suites = (nodes ?? []).filter(
    (suite): suite is NonNullable<typeof suite> =>
      suite !== null &&
      suite.app?.slug === actionsApp &&
      (suite.status === "COMPLETED"
        ? !notRun.has(suite.conclusion ?? "")
        : open && suite.status === "IN_PROGRESS")
  );
  return suites.map((suite) => {
    const run = suite.workflowRun;
    if (!run || run.runAttempt <= 1)
      return {
        from: Date.parse(suite.createdAt),
        end: Date.parse(suite.updatedAt),
        done: suite.status === "COMPLETED",
        state: suite.status === "COMPLETED" ? stateOf(suite.conclusion ?? "") : null,
      };
    const read = record.attempts?.[String(run.databaseId)];
    if (!read || !("attempts" in read) || read.attempts.length !== run.runAttempt)
      return { from: Date.parse(suite.createdAt), end: null, done: true, state: null };
    const attempts = read.attempts.map((attempt) => {
      const done = attempt.status === "completed" && attempt.conclusion !== null;
      return {
        from: Date.parse(attempt.startedAt),
        end: Date.parse(attempt.updatedAt),
        done,
        state: done ? stateOf((attempt.conclusion ?? "").toUpperCase()) : null,
      };
    });
    for (const attempt of attempts.slice(1))
      if (attempt.done || open)
        later.push({
          from: iso(attempt.from),
          to: attempt.done ? iso(attempt.end) : null,
          state: attempt.state ?? "unknown",
        });
    return attempts[0] as FirstRun;
  });
}

/** A push's Actions check runs (its jobs, of every attempt), where they were read. */
function jobRuns(runs: readonly CheckRun[], open: boolean): FirstRun[] {
  return runs.flatMap((run) => {
    const done = run.status === "completed";
    const conclusion = (run.conclusion ?? "").toUpperCase();
    if (run.startedAt === null || (done ? notRun.has(conclusion) : !open)) return [];
    const from = Date.parse(run.startedAt);
    return [
      {
        from,
        end: done && run.completedAt ? Date.parse(run.completedAt) : from,
        done,
        state: done ? stateOf(conclusion) : null,
      },
    ];
  });
}

/**
 * One span per run of a push's GitHub Actions checks, numbered in time order as `attempt`. Where
 * the push's check runs (its jobs) were read, they give the times; else its Actions suites do, and
 * each later attempt of a workflow run again on the push is a span of its own when its attempts
 * were read (when they were not, that suite gives its span a start only, and the span says
 * `reran`). Checks that start after every earlier check of the push ended open another span; a
 * check whose end is not known ends no span, so the checks after it join its span. A
 * span failed when any of its checks failed, else is unknown while one runs (only an open pull
 * request's check can still run), else cancelled when any was, else passed. Other apps' suites,
 * such as a gate that stays open for days, are not CI runs.
 */
export function checkSpans(record: PullRecord): CheckSpan[] {
  const node = record.node;
  if (!node) return [];
  const open = node.state === "OPEN";
  const spans: CheckSpan[] = [];
  for (const item of node.commits.nodes) {
    if (!item) continue;
    const runs = record.checkRuns?.[item.commit.oid];
    const own: Omit<CheckSpan, "attempt">[] = [];
    const first: FirstRun[] =
      runs && "runs" in runs && runs.runs.length > 0
        ? jobRuns(runs.runs, open)
        : suiteRuns(record, item.commit.checkSuites?.nodes ?? [], open, own);
    // Checks that start after every earlier check of the push ended open a span of their own, so
    // no span holds a time when none of its checks ran. A run whose end is not known (a suite that
    // ran again, whose attempts were not read) may have run past any later start, so it ends none.
    const groups: FirstRun[][] = [];
    for (const run of [...first].sort((a, b) => a.from - b.from)) {
      const last = groups.at(-1);
      const reach = last
        ? last.some((held) => !held.done || held.end === null)
          ? Number.POSITIVE_INFINITY
          : Math.max(...last.map((held) => held.end as number))
        : Number.NEGATIVE_INFINITY;
      if (last && run.from <= reach) last.push(run);
      else groups.push([run]);
    }
    for (const group of groups) {
      const from = Math.min(...group.map((run) => run.from));
      const ends = group.flatMap((run) => (run.end === null ? [] : [run.end]));
      const running = group.some((run) => !run.done);
      const states = group.flatMap((run) => (run.state === null ? [] : [run.state]));
      const state = states.includes("fail")
        ? "fail"
        : running || states.length === 0
          ? "unknown"
          : states.includes("cancelled")
            ? "cancelled"
            : "pass";
      own.push({
        from: iso(from),
        to: running && state !== "fail" ? null : iso(ends.length > 0 ? Math.max(...ends) : from),
        state,
        ...(group.some((run) => run.end === null) ? { reran: true as const } : {}),
      });
    }
    own
      .sort((a, b) => Date.parse(a.from) - Date.parse(b.from))
      .forEach((span, index) => {
        spans.push({ ...span, attempt: index + 1 });
      });
  }
  return spans
    .map((span) => ({
      ...span,
      from: iso(Date.parse(span.from)),
      to: span.to && iso(Date.parse(span.to)),
    }))
    .sort((a, b) => Date.parse(a.from) - Date.parse(b.from) || a.attempt - b.attempt);
}
