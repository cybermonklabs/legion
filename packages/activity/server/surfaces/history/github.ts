/**
 * Pull request records from GitHub's GraphQL API, and what each pull request waited on: review,
 * CI and the merge queue. A pull request GitHub did not return is unknown, with GitHub's words.
 */
import type { Interval, Ref, Wait } from "./partition";

const failed = new Set(["FAILURE", "TIMED_OUT", "STARTUP_FAILURE"]);
/** GitHub's app that runs Actions: CI is its check suites and runs. */
export const actionsApp = "github-actions";

/**
 * The check suites read per push with the pull request: most pushes have a few. A push with more
 * (GitHub's `totalCount`) is asked again for `suitesAgain`, and one with more still has its check
 * runs read instead (REST). A heavier first query makes GitHub leave suites out (null) when it
 * runs past its resource limits.
 */
const suitesFirst = 20;
const suitesAgain = 100;
/**
 * Each check suite's times and outcome, its app, and its Actions workflow run: the workflow's
 * name, the run's id, and how many times it ran on the commit (a re-run is a new attempt of the
 * same run, in the same check suite). A suite of another app has no workflow run (null).
 */
const suiteFields =
  "totalCount nodes { createdAt updatedAt status conclusion app { slug } workflowRun { databaseId runAttempt workflow { name } } }";
const commitFields = `totalCount pageInfo { hasPreviousPage startCursor } nodes { commit { oid committedDate checkSuites(first: ${suitesFirst}) { ${suiteFields} } } }`;
const timelineTypes = `itemTypes: [READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT, ADDED_TO_MERGE_QUEUE_EVENT, REMOVED_FROM_MERGE_QUEUE_EVENT, PULL_REQUEST_REVIEW, MERGED_EVENT, CLOSED_EVENT, REOPENED_EVENT]`;
const timelineFields = `pageInfo { hasNextPage endCursor }
    nodes { __typename
      ... on ReadyForReviewEvent { createdAt } ... on ConvertToDraftEvent { createdAt }
      ... on AddedToMergeQueueEvent { createdAt } ... on RemovedFromMergeQueueEvent { createdAt }
      ... on PullRequestReview { submittedAt state author { __typename login } }
      ... on MergedEvent { createdAt } ... on ClosedEvent { createdAt } ... on ReopenedEvent { createdAt } }`;
const fields = `number title url state isDraft createdAt mergedAt closedAt author { login }
  headRefName headRepository { nameWithOwner }
  commits(last: 100) { ${commitFields} }
  timelineItems(first: 100, ${timelineTypes}) { ${timelineFields} }`;

/** One GraphQL query for several pull requests named `owner/repo#number`, each under an alias. */
export function pullQuery(ids: readonly string[]) {
  const aliases = ids.map((_, index) => `p${index}`);
  const parts = ids.map((id, index) => {
    const { owner, name, number } = splitPull(id);
    return `p${index}: repository(owner: ${JSON.stringify(owner)}, name: ${JSON.stringify(name)}) { pullRequest(number: ${number}) { ${fields} } }`;
  });
  return { query: `query { ${parts.join("\n")} }`, aliases };
}

/** A query for the hundred pushes of one pull request before `before`, a commits cursor. */
export function commitsQuery(id: string, before: string) {
  const { owner, name, number } = splitPull(id);
  return `query { repository(owner: ${JSON.stringify(owner)}, name: ${JSON.stringify(name)}) { pullRequest(number: ${number}) { commits(last: 100, before: ${JSON.stringify(before)}) { ${commitFields} } } } }`;
}

/** A query for the next hundred events of one pull request after `after`, a timeline cursor. */
export function timelineQuery(id: string, after: string) {
  const { owner, name, number } = splitPull(id);
  return `query { repository(owner: ${JSON.stringify(owner)}, name: ${JSON.stringify(name)}) { pullRequest(number: ${number}) { timelineItems(first: 100, after: ${JSON.stringify(after)}, ${timelineTypes}) { ${timelineFields} } } } }`;
}

/**
 * A query for the first hundred check suites of some pushes (commit `oids`) of one pull request,
 * each under an alias: for pushes with more suites than the first query read, or none returned.
 */
export function suitesQuery(id: string, oids: readonly string[]) {
  const { owner, name } = splitPull(id);
  const aliases = oids.map((_, index) => `c${index}`);
  const parts = oids.map(
    (oid, index) =>
      `c${index}: object(oid: ${JSON.stringify(oid)}) { ... on Commit { checkSuites(first: ${suitesAgain}) { ${suiteFields} } } }`
  );
  return {
    query: `query { repository(owner: ${JSON.stringify(owner)}, name: ${JSON.stringify(name)}) { ${parts.join("\n")} } }`,
    aliases,
  };
}

/** The pull request with `checkSuites` as the check suites of its push `oid`. */
export function withSuites(pull: PullRecord, oid: string, checkSuites: Suites): PullRecord {
  if (!pull.node) return pull;
  return {
    ...pull,
    node: {
      ...pull.node,
      commits: {
        ...pull.node.commits,
        nodes: pull.node.commits.nodes.map((item) =>
          item.commit.oid === oid ? { commit: { ...item.commit, checkSuites } } : item
        ),
      },
    },
  };
}

/** The pull request with `page`, its later events, after the events already read. */
export function withLaterTimeline(pull: PullRecord, page: PullNode["timelineItems"]): PullRecord {
  if (!pull.node) return pull;
  return {
    ...pull,
    node: {
      ...pull.node,
      timelineItems: {
        pageInfo: page.pageInfo,
        nodes: [...pull.node.timelineItems.nodes, ...page.nodes],
      },
    },
  };
}

/** The pull request with `page`, its earlier pushes, before the pushes already read. */
export function withEarlierCommits(pull: PullRecord, page: PullNode["commits"]): PullRecord {
  if (!pull.node) return pull;
  return {
    ...pull,
    node: {
      ...pull.node,
      commits: {
        totalCount: page.totalCount,
        pageInfo: page.pageInfo,
        nodes: [...page.nodes, ...pull.node.commits.nodes],
      },
    },
  };
}

export function splitPull(id: string) {
  const match = /^([\w.-]+)\/([\w.-]+)#(\d+)$/.exec(id);
  if (!match) throw new Error(`Not a pull request id: ${id}`);
  return { owner: match[1] as string, name: match[2] as string, number: Number(match[3]) };
}

/** One check suite of a push, as GitHub's GraphQL API gives it. */
export type Suite = {
  createdAt: string;
  updatedAt: string;
  status: string;
  conclusion: string | null;
  app: { slug: string } | null;
  /**
   * Its Actions workflow run: the run's id, how many times it ran on this commit (each re-run is
   * a new attempt of this run, in this same suite) and its workflow's name. Null for a suite of
   * another app, which has no workflow run; absent in a record read before it was asked for.
   */
  workflowRun?: {
    databaseId: number;
    runAttempt: number;
    workflow: { name: string } | null;
  } | null;
};
/**
 * A push's check suites. `totalCount` is absent in a record read when only the first 20 suites
 * were asked for. GitHub returns null for them, or for their list, when a query runs past its
 * resource limits.
 */
export type Suites = { totalCount?: number; nodes: (Suite | null)[] | null } | null;

/** The push's check suites, or null when GitHub did not return them, or left one of them out. */
export function suitesOf(commit: { checkSuites: Suites }): Suite[] | null {
  const nodes = commit.checkSuites?.nodes;
  return nodes?.every((item) => item !== null) ? (nodes as Suite[]) : null;
}

/**
 * The check's name: its Actions workflow's name. A suite of another app has no workflow run, so
 * its app's slug names it. Null when the record was read before names were asked for, and for an
 * Actions suite with no workflow run or workflow: its app's slug would name every workflow alike.
 */
export function suiteName(suite: Suite): string | null {
  if (suite.workflowRun === undefined) return null;
  if (suite.workflowRun !== null) return suite.workflowRun.workflow?.name ?? null;
  return suite.app && suite.app.slug !== actionsApp ? suite.app.slug : null;
}

/**
 * What of the pull request GitHub left out: null in place of its list of pushes or of events, or
 * of one of them, as when a query runs past its resource limits. Null when nothing is left out.
 */
export function partsLeftOut(pull: PullRecord): "pushes" | "events" | null {
  const node = pull.node;
  if (!node) return null;
  const pushes = (node.commits as { nodes?: unknown[] | null } | null)?.nodes;
  if (!pushes?.every((item) => (item as { commit?: unknown } | null)?.commit)) return "pushes";
  const events = (node.timelineItems as { nodes?: unknown[] | null } | null)?.nodes;
  if (!events?.every((item) => item !== null && item !== undefined)) return "events";
  return null;
}
type TimelineNode = {
  __typename: string;
  createdAt?: string;
  submittedAt?: string;
  state?: string;
  /** `__typename` is absent in a record read before it was asked for. */
  author?: { login: string; __typename?: string } | null;
};
type PullNode = {
  number: number;
  title: string;
  url: string;
  state: string;
  isDraft: boolean;
  createdAt: string;
  mergedAt: string | null;
  closedAt: string | null;
  /** Who opened it; null when GitHub names no one, absent in a record read before it was asked. */
  author?: { login: string } | null;
  /** Its branch, and the repository that holds it (null once that is deleted); absent in a record read before they were asked. */
  headRefName?: string;
  headRepository?: { nameWithOwner: string } | null;
  commits: {
    totalCount: number;
    pageInfo?: { hasPreviousPage: boolean; startCursor: string | null };
    nodes: {
      commit: {
        oid: string;
        committedDate: string;
        checkSuites: Suites;
      };
    }[];
  };
  timelineItems: {
    /** `endCursor` is absent in a record read before later events were asked for. */
    pageInfo: { hasNextPage: boolean; endCursor?: string | null };
    nodes: TimelineNode[];
  };
};

/** One GitHub Actions check run (one job) of a push, as GitHub's REST API gives it. */
export type CheckRun = {
  startedAt: string | null;
  completedAt: string | null;
  /** `queued`, `in_progress`, `completed` and the like. */
  status: string;
  /** `success`, `failure` and the like; null until it completes. */
  conclusion: string | null;
};

/**
 * One push's Actions check runs, read at `readAt`; or, when GitHub did not return them, its
 * words, and the push's CI time stays the span of its check suites.
 */
export type PushRuns = { readAt: string; runs: CheckRun[] } | { readAt: string; error: string };

/**
 * One attempt of an Actions workflow run, as GitHub's REST API gives it: from when it started
 * (queue time included) to its last update, and how it ended.
 */
export type RunAttempt = {
  attempt: number;
  startedAt: string;
  updatedAt: string;
  /** `queued`, `in_progress`, `completed` and the like. */
  status: string;
  /** `success`, `failure` and the like; null until it completes. */
  conclusion: string | null;
};

/**
 * Every attempt of one workflow run, oldest first, read at `readAt`; or, when GitHub did not
 * return them, its words.
 */
export type RunAttempts =
  | { readAt: string; attempts: RunAttempt[] }
  | { readAt: string; error: string };

export type PullRecord = {
  id: string;
  /** GitHub's answer, or null with `error` when GitHub did not return the pull request. */
  node: PullNode | null;
  error: string | null;
  url: string;
  /**
   * By commit `oid`: the check runs of each push whose Actions suites span over an hour, or whose
   * suites were not all read.
   */
  checkRuns?: Record<string, PushRuns>;
  /**
   * By commit `oid`: GitHub's words for each push whose check suites it did not return, when
   * asked twice. Such a record is not cached, so the next read asks again.
   */
  suitesErrors?: Record<string, string>;
  /**
   * When GitHub left out earlier commits: the push times read from the Actions runs of its branch
   * (each pushed commit's first run), with whether GitHub listed no more; or GitHub's words.
   */
  pushTimes?:
    | { readAt: string; times: string[]; complete: boolean }
    | { readAt: string; error: string };
  /**
   * By workflow run id: every attempt of each Actions workflow run that ran more than once on its
   * commit. Its check suite shows only the last attempt, from the first one's start.
   */
  attempts?: Record<string, RunAttempts>;
};

export function parsePull(id: string, node: unknown, error: string | null = null): PullRecord {
  const { owner, name, number } = splitPull(id);
  const url = `https://github.com/${owner}/${name}/pull/${number}`;
  if (node === null || typeof node !== "object")
    return { id, node: null, error: error ?? "GitHub returned no pull request.", url };
  return { id, node: node as PullNode, error: null, url };
}

const time = (value: string) => Date.parse(value);

/** When the pull request merged, or closed without a merge; null while open. */
export function pullEnd(pull: PullRecord): number | null {
  const node = pull.node;
  if (!node) return null;
  const end = node.mergedAt ?? node.closedAt;
  return end === null ? null : time(end);
}

/**
 * Whether GitHub's error says the link is not a pull request at all (no repository, no such
 * pull request, or pull requests turned off), rather than that the read failed.
 */
export function notAPull(error: string | null): boolean {
  return /Could not resolve to a (PullRequest|Repository)|Pull requests are disabled|NOT_FOUND/i.test(
    error ?? ""
  );
}

/** Overlapping or touching intervals as one; an open one (`to` null) runs on. Sorted by start. */
function joined(intervals: readonly Interval[]): Interval[] {
  const out: Interval[] = [];
  for (const item of [...intervals].sort((a, b) => a.from - b.from)) {
    const last = out.at(-1);
    if (last && (last.to === null || item.from <= last.to))
      last.to = last.to === null || item.to === null ? null : Math.max(last.to, item.to);
    else out.push({ ...item });
  }
  return out;
}

/** The parts of each interval outside every cut. An open interval or cut (`to` null) runs on. */
function outside(intervals: readonly Interval[], cuts: readonly Interval[]): Interval[] {
  let parts = [...intervals];
  for (const cut of cuts) {
    parts = parts.flatMap((part) => {
      const kept: Interval[] = [];
      if (part.from < cut.from)
        kept.push({
          from: part.from,
          to: part.to === null ? cut.from : Math.min(part.to, cut.from),
        });
      if (cut.to !== null && (part.to === null || part.to > cut.to))
        kept.push({ from: Math.max(part.from, cut.to), to: part.to });
      return kept;
    });
  }
  return parts;
}

/** How long the intervals cover together; an open one (`to` null) runs to `now`. */
function covered(intervals: readonly Interval[], now: number): number {
  return joined(intervals).reduce(
    (sum, item) => sum + Math.max(0, (item.to ?? now) - item.from),
    0
  );
}

/** An Actions suite that ran: completed or still going, neither skipped nor stale. */
const suiteRan = (item: Suite) =>
  item.app?.slug === actionsApp &&
  item.conclusion !== "SKIPPED" &&
  item.conclusion !== "STALE" &&
  (item.status === "COMPLETED" || item.status === "IN_PROGRESS");

/** Each push at the start of its first check suite, else (none, or none returned) at its commit time. */
function pushTimes(node: PullNode): number[] {
  return node.commits.nodes.map(({ commit }) => {
    const starts = (suitesOf(commit) ?? []).map((item) => time(item.createdAt));
    return starts.length > 0 ? Math.min(...starts) : time(commit.committedDate);
  });
}

/**
 * Each push's Actions suites that ran, each from its creation until it ended or the next push,
 * whichever came first; one still going runs to `end`, or on while `end` is null.
 */
function suiteSpans(node: PullNode, pushedAt: readonly number[], end: number | null): Interval[][] {
  return node.commits.nodes.map(({ commit }, index) => {
    const nextPush = pushedAt[index + 1] ?? null;
    return (suitesOf(commit) ?? []).filter(suiteRan).flatMap((item) => {
      const from = time(item.createdAt);
      const ended = item.status === "COMPLETED" ? time(item.updatedAt) : end;
      const stops = [ended, nextPush].filter((value): value is number => value !== null);
      const to = stops.length > 0 ? Math.min(...stops) : null;
      return to === null || to > from ? [{ from, to }] : [];
    });
  });
}

/**
 * A push whose Actions suites span more than this has its check runs read: a suite runs from its
 * creation to its last update, which can hold hours, even days, in which no job ran (after a
 * failed job, until someone ran it again).
 */
const longSuiteMs = 60 * 60 * 1000;

/**
 * Whether the record holds fewer of the push's check suites than GitHub listed: more than one
 * page, or, in a record read when only the first 20 were asked for, 20 of them; or none at all,
 * as GitHub returned none (null).
 */
export function suitesCut(
  checkSuites: { totalCount?: number; nodes: readonly unknown[] | null } | null
) {
  if (!checkSuites?.nodes?.every((item) => item !== null)) return true;
  return checkSuites.totalCount === undefined
    ? checkSuites.nodes.length >= 20
    : checkSuites.totalCount > checkSuites.nodes.length;
}

/**
 * The pushes (commit oids) whose check runs to read: each push whose Actions suites span more
 * than an hour, or whose suites were not all read, unless its check runs were read after its
 * last suite update with every run done. `now` ends a suite still going.
 */
export function pushesToRead(pull: PullRecord, now: number): string[] {
  const node = pull.node;
  if (!node) return [];
  const spans = suiteSpans(node, pushTimes(node), pullEnd(pull));
  return node.commits.nodes.flatMap(({ commit }, index) => {
    if (covered(spans[index] ?? [], now) <= longSuiteMs && !suitesCut(commit.checkSuites))
      return [];
    const read = pull.checkRuns?.[commit.oid];
    const current =
      read !== undefined &&
      "runs" in read &&
      read.runs.every((run) => run.status === "completed") &&
      (suitesOf(commit) ?? [])
        .filter(suiteRan)
        .every((item) => time(item.updatedAt) <= time(read.readAt));
    return current ? [] : [commit.oid];
  });
}

/**
 * The Actions workflow runs whose attempts to read: each run of a push that ran more than once on
 * its commit, unless every one of its attempts was read, each done. `count` is how many attempts
 * GitHub lists for it.
 */
export function attemptsToRead(pull: PullRecord): { run: number; count: number }[] {
  const node = pull.node;
  if (!node) return [];
  return node.commits.nodes.flatMap(({ commit }) =>
    (commit.checkSuites?.nodes ?? []).flatMap((item) => {
      const run = item?.workflowRun;
      if (!run || run.runAttempt <= 1) return [];
      const read = pull.attempts?.[String(run.databaseId)];
      const current =
        read !== undefined &&
        "attempts" in read &&
        read.attempts.length === run.runAttempt &&
        read.attempts.every((attempt) => attempt.status === "completed");
      return current ? [] : [{ run: run.databaseId, count: run.runAttempt }];
    })
  );
}

/**
 * The pull request's waits: review, CI and merge queue. A pull request GitHub did not return is
 * unknown from its link on, unless GitHub says it is not a pull request at all.
 */
export function pullWaits(pull: PullRecord, now: number, linkedAt?: number): Wait[] {
  const node = pull.node;
  const ref = { label: pull.id, href: pull.url };
  if (!node) {
    if (notAPull(pull.error)) return [];
    return [
      {
        state: "unknown",
        from: linkedAt ?? now,
        to: null,
        what: `Pull request ${pull.id}`,
        subject: pull.id,
        who: null,
        reason: `GitHub did not return this pull request: ${pull.error}`,
        ref,
      },
    ];
  }
  const end = pullEnd(pull);
  const opened = time(node.createdAt);
  const waits: Wait[] = [];
  const events = node.timelineItems.nodes;
  const make = (
    state: Wait["state"],
    from: number,
    to: number | null,
    what: string,
    reason: string | null = null
  ): Wait => ({
    state,
    from,
    to,
    what,
    subject: node.title,
    who: null,
    reason,
    ref,
  });
  /** For a push whose check suites GitHub did not return: that, with GitHub's words if any. */
  const notReturned = (oid: string) => {
    const words = pull.suitesErrors?.[oid]?.replace(/\.$/, "");
    return `GitHub returned no groups of checks for it${words ? ` (${words})` : ""}`;
  };

  // Pushes: each commit at the start of its first check suite, else at its commit time.
  const commits = node.commits.nodes;
  const pushedAt = pushTimes(node);
  const truncated = node.commits.totalCount > commits.length;
  // Each push's Actions check runs when they were read and GitHub listed any; else none, and the
  // push's check suites stand for them.
  const runsOf = commits.map(({ commit }) => {
    const read = pull.checkRuns?.[commit.oid];
    return read && "runs" in read ? read.runs : [];
  });
  // The end of each failed Actions check run of each push whose check runs were read.
  const failedRuns = runsOf.map((runs) =>
    runs.flatMap((run) =>
      run.completedAt !== null && failed.has(run.conclusion?.toUpperCase() ?? "")
        ? [time(run.completedAt)]
        : []
    )
  );
  // When each push's failed Actions run ended: each failed suite's last update; for a push whose
  // check runs were read, the end of each failed check run, so that the idle time after the first
  // failure waits for a fix and a later update of the suite (a job re-run) does not move it. A push
  // whose suites GitHub did not return has none here: whether a re-run fixed its failed check runs
  // is not known (below).
  const failedAt = commits.map(({ commit }, index) => {
    const suites = (suitesOf(commit) ?? []).filter(
      (item) =>
        item.app?.slug === actionsApp &&
        item.status === "COMPLETED" &&
        item.conclusion !== null &&
        failed.has(item.conclusion)
    );
    if (suites.length === 0) return [];
    const ends = failedRuns[index] ?? [];
    return ends.length > 0 ? ends : suites.map((item) => time(item.updatedAt));
  });

  // Review and merge, in one pass over the pull request's events. It waits for review while it
  // is ready and the last word is the author's: from ready, and from the first push after a
  // review that asked for changes or a reviewer's comment, until the next approval, request for
  // changes or reviewer's comment. It waits to merge from an approval until the next push, a
  // request for changes, a failed run, a return to draft, or its end; an approval while the last
  // run had failed waits on CI instead. After a push that follows an approval it waits on nobody
  // the records name. While it is a draft it waits on its author.
  type Step = {
    at: number;
    kind: "ready" | "draft" | "approved" | "changes" | "comment" | "push" | "failed";
  };
  const steps: Step[] = [];
  // A comment is a reviewer's when GitHub names an author other than the pull request's, and
  // not a bot (a bot's comment, such as a code scanner's, is not a review); with no author read
  // (an older record) no comment counts.
  const reviewer = (author: TimelineNode["author"]) =>
    node.author !== undefined &&
    author?.__typename !== "Bot" &&
    (node.author === null || author?.login !== node.author.login);
  for (const item of events) {
    if (item.__typename === "ReadyForReviewEvent")
      steps.push({ at: time(item.createdAt as string), kind: "ready" });
    if (item.__typename === "ConvertToDraftEvent")
      steps.push({ at: time(item.createdAt as string), kind: "draft" });
    if (item.__typename === "PullRequestReview" && item.submittedAt) {
      if (item.state === "APPROVED") steps.push({ at: time(item.submittedAt), kind: "approved" });
      if (item.state === "CHANGES_REQUESTED")
        steps.push({ at: time(item.submittedAt), kind: "changes" });
      if (item.state === "COMMENTED" && reviewer(item.author))
        steps.push({ at: time(item.submittedAt), kind: "comment" });
    }
  }
  for (const at of pushedAt) if (at > opened) steps.push({ at, kind: "push" });
  // A failed run counts only while its push is the latest one.
  for (const [index, ends] of failedAt.entries()) {
    const nextPush = pushedAt[index + 1];
    for (const at of ends)
      if (nextPush === undefined || nextPush > at) steps.push({ at, kind: "failed" });
  }
  steps.sort((a, b) => a.at - b.at);
  const firstDraftStep = steps.find((step) => step.kind === "ready" || step.kind === "draft")?.kind;
  let draft = firstDraftStep === "ready" || (firstDraftStep === undefined && node.isDraft);
  let phase: "review" | "author" | "approved" | "changed" = "review";
  let red = false;
  let open: { state: "review" | "approved"; from: number } | null = null;
  const settle = (at: number) => {
    const state = draft
      ? null
      : phase === "review"
        ? "review"
        : phase === "approved" && !red
          ? "approved"
          : null;
    if (open && open.state === state) return;
    if (open && open.from < at)
      waits.push(
        make(
          open.state,
          open.from,
          at,
          open.state === "review" ? "Waited for review" : "Approved, nothing pushed since"
        )
      );
    open = state ? { state, from: at } : null;
  };
  settle(opened);
  const drafts: Interval[] = [];
  let draftSince: number | null = draft ? opened : null;
  for (const step of steps) {
    if (end !== null && step.at >= end) break;
    if (step.kind === "ready") {
      draft = false;
      if (draftSince !== null) drafts.push({ from: draftSince, to: step.at });
      draftSince = null;
      // Marking it ready is the author's answer to the reviewer's last word, as a push is.
      if (phase === "author") phase = "review";
    } else if (step.kind === "draft") {
      draft = true;
      draftSince ??= step.at;
    } else if (step.kind === "approved") phase = "approved";
    else if (step.kind === "changes") phase = "author";
    else if (step.kind === "comment") {
      // A reviewer's comment is the reviewer's word; it does not take back an approval.
      if (phase === "review") phase = "author";
    } else if (step.kind === "failed") red = true;
    else {
      // A push: the author answered a request for changes, or changed what was approved.
      red = false;
      if (phase === "author") phase = "review";
      else if (phase === "approved") phase = "changed";
    }
    settle(step.at);
  }
  if (draftSince !== null) drafts.push({ from: draftSince, to: end });
  for (const item of drafts) waits.push(make("draft", item.from, item.to, "A draft, not ready"));
  const last = open as { state: "review" | "approved"; from: number } | null;
  if (last && (end === null || last.from < end))
    waits.push(
      make(
        last.state,
        last.from,
        end,
        last.state === "review" ? "Waited for review" : "Approved, nothing pushed since"
      )
    );
  // With pushes not read, an approval before the first push read may have had pushes after it.
  if (truncated) {
    const firstRead = pushedAt[0] ?? end ?? now;
    for (let index = waits.length - 1; index >= 0; index--) {
      const item = waits[index] as Wait;
      if (item.state === "approved" && item.from < firstRead) waits.splice(index, 1);
    }
  }

  // Checks running: for a push whose check runs were read, each Actions job from its start until
  // it ended (on, while it runs), stopped at the next push; a job that never started adds no time.
  // For any other push, each Actions suite from its creation until it ended or the next push,
  // whichever came first; a skipped, stale or never started suite adds no time. Overlapping runs
  // show as one wait. A suite's span can hold time in which no job ran, so time that comes from
  // suites spanning over an hour says so. A push whose suites were not all read (or that GitHub
  // returned none for) and whose check runs were not read is not known. A failed run then waits
  // for a fix (the next push), overlapping failures as one wait; for a push whose suites GitHub
  // did not return, whether a re-run fixed its failed check runs is not known.
  if (truncated) {
    waits.push({
      ...make(
        "unknown",
        opened,
        pushedAt[0] ?? end ?? now,
        `CI of ${pull.id}`,
        `GitHub returned the last ${commits.length} of ${node.commits.totalCount} pushes; CI before them is not read.`
      ),
      hides: "ci",
    });
  }
  const spans = suiteSpans(node, pushedAt, end);
  const running: (Interval & { span: string | null })[] = [];
  const failures: Interval[] = [];
  for (const [index, { commit }] of commits.entries()) {
    const nextPush = pushedAt[index + 1] ?? null;
    const runs = runsOf[index] ?? [];
    for (const run of runs) {
      if (run.startedAt === null || run.conclusion === "skipped" || run.conclusion === "stale")
        continue;
      if (run.status !== "completed" && run.status !== "in_progress") continue;
      const from = time(run.startedAt);
      const ended = run.status === "completed" ? time(run.completedAt ?? run.startedAt) : end;
      const stops = [ended, nextPush].filter((value): value is number => value !== null);
      const to = stops.length > 0 ? Math.min(...stops) : null;
      if (to === null || to > from) running.push({ from, to, span: null });
    }
    if (runs.length === 0) {
      const read = pull.checkRuns?.[commit.oid];
      const why =
        read === undefined
          ? "its check runs were not read"
          : "error" in read
            ? `GitHub did not return its check runs (${read.error})`
            : "GitHub listed no Actions check runs for it";
      const push = `Push ${commit.oid.slice(0, 7)}`;
      const got = suitesOf(commit);
      const listed = got
        ? `GitHub listed ${commit.checkSuites?.totalCount ?? "more than 20"} groups of checks and the page read ${got.length}`
        : notReturned(commit.oid);
      if (suitesCut(commit.checkSuites)) {
        const from = pushedAt[index] as number;
        const stops = [nextPush, end].filter((value): value is number => value !== null);
        const to = stops.length > 0 ? Math.min(...stops) : null;
        if (to === null || to > from)
          waits.push({
            ...make(
              "unknown",
              from,
              to,
              `Checks of ${pull.id}`,
              `${push}: ${listed}, and ${why}, so the time its checks ran is not known.`
            ),
            hides: "ci",
          });
      } else {
        const suites = spans[index] ?? [];
        const span =
          covered(suites, now) > longSuiteMs
            ? `${push}: ${why}. This time runs from when its checks were queued to when the last one ended, which can hold hours in which no check ran.`
            : null;
        running.push(...suites.map((item) => ({ ...item, span })));
      }
    }
    for (const doneAt of failedAt[index] ?? []) {
      // It waits for a newer push only when none had started before the run ended.
      const until = [nextPush, end].filter((value): value is number => value !== null);
      const stop = until.length > 0 ? Math.min(...until) : null;
      if (stop === null || stop > doneAt) failures.push({ from: doneAt, to: stop });
    }
    const unsure = suitesOf(commit) === null ? (failedRuns[index] ?? []) : [];
    if (unsure.length > 0) {
      const from = Math.min(...unsure);
      const until = [nextPush, end].filter((value): value is number => value !== null);
      const to = until.length > 0 ? Math.min(...until) : null;
      if (to === null || to > from)
        waits.push({
          ...make(
            "unknown",
            from,
            to,
            `Checks of ${pull.id}`,
            `Push ${commit.oid.slice(0, 7)}: a check failed, and ${notReturned(commit.oid)}, so whether a re-run fixed it is not known.`
          ),
          hides: "ci",
        });
    }
  }
  for (const run of joined(running)) {
    // A joined wait may hold idle time when any of its parts comes from a long suite span.
    const span = running.find(
      (part) => part.span && part.from >= run.from && (run.to === null || part.from <= run.to)
    )?.span;
    waits.push(
      make(
        "ci",
        run.from,
        run.to,
        span ? "Checks ran (may include idle time)" : "Checks ran",
        span ?? null
      )
    );
  }
  // A failed check nobody fixed; while the pull request is a draft it waits on its author instead.
  for (const run of outside(joined(failures), drafts))
    waits.push(make("failed", run.from, run.to, "A check failed, waiting for a fix"));

  // The merge queue: from each entry until it left the queue or merged.
  let entered: number | null = null;
  for (const item of events) {
    if (item.__typename === "AddedToMergeQueueEvent") entered = time(item.createdAt as string);
    if (item.__typename === "RemovedFromMergeQueueEvent" && entered !== null) {
      waits.push(make("queue", entered, time(item.createdAt as string), "In the merge queue"));
      entered = null;
    }
  }
  if (entered !== null) waits.push(make("queue", entered, end, "In the merge queue"));

  // With later events not read (GitHub returned only the first pages), what the pull request
  // waited on after the last event read is not known: reviews, drafts and the merge queue stop
  // there, and an unknown wait runs from there to its end. CI comes from the pushes and stays.
  if (node.timelineItems.pageInfo.hasNextPage) {
    const times = events.map((item) => time((item.submittedAt ?? item.createdAt) as string));
    const cut = times.length > 0 ? Math.max(...times) : opened;
    const fromEvents = new Set<Wait["state"]>(["review", "approved", "draft", "queue"]);
    for (let index = waits.length - 1; index >= 0; index--) {
      const item = waits[index] as Wait;
      if (!fromEvents.has(item.state)) continue;
      if (item.from >= cut) waits.splice(index, 1);
      else if (item.to === null || item.to > cut) waits[index] = { ...item, to: cut };
    }
    if (end === null || cut < end)
      waits.push(
        make(
          "unknown",
          cut,
          end,
          `Reviews of ${pull.id}`,
          `GitHub returned the first ${events.length} events of this pull request; reviews, drafts and merge queue entries after them are not read.`
        )
      );
  }

  // A closed pull request waits on nothing until it reopens: each wait counts only while it was
  // open, and a run after its merge or close counts for nothing.
  const lives: Interval[] = [];
  let since: number | null = opened;
  const closes = events
    .filter((item) => /^(Closed|Merged|Reopened)Event$/.test(item.__typename))
    .map((item) => ({
      at: time(item.createdAt as string),
      reopened: item.__typename === "ReopenedEvent",
    }))
    .sort((a, b) => a.at - b.at);
  for (const item of closes) {
    if (!item.reopened && since !== null) {
      lives.push({ from: since, to: item.at });
      since = null;
    } else if (item.reopened && since === null) since = item.at;
  }
  if (since !== null) lives.push({ from: since, to: end });
  return waits.flatMap((item) =>
    lives.flatMap((life) => {
      const from = Math.max(item.from, life.from);
      const to =
        item.to === null ? life.to : life.to === null ? item.to : Math.min(item.to, life.to);
      return to !== null && to <= from ? [] : [{ ...item, from, to }];
    })
  );
}

/** Recorded work on the pull request: its opening, each push and each review, each with its link. */
export function pullWork(pull: PullRecord): { at: number; ref: Ref }[] {
  const node = pull.node;
  if (!node) return [];
  const ref = (what: string) => ({ label: `${pull.id} ${what}`, href: pull.url });
  const items = [{ at: time(node.createdAt), ref: ref("opened") }];
  for (const { commit } of node.commits.nodes) {
    const starts = (suitesOf(commit) ?? []).map((item) => time(item.createdAt));
    items.push({
      at: starts.length > 0 ? Math.min(...starts) : time(commit.committedDate),
      ref: ref(`push ${commit.oid.slice(0, 7)}`),
    });
  }
  for (const item of node.timelineItems.nodes)
    if (item.__typename === "PullRequestReview" && item.submittedAt)
      items.push({ at: time(item.submittedAt), ref: ref("review") });
  return items.sort((a, b) => a.at - b.at);
}

/** A time a pull request stood still while open: no push and no review. */
export type Standstill = {
  from: number;
  to: number;
  /** True when it still stands still at `to`, the time of the read. */
  open: boolean;
  /** What came last before it: a push, an approval, a review, its opening or its reopening. */
  after: string;
};

/** Push times read apart from the commits, such as from the Actions runs of the branch. */
export type PushTimes = {
  times: readonly number[];
  /** False when GitHub listed more than was read: pushes before the earliest read are not known. */
  complete: boolean;
};

/**
 * The longest time the pull request stood still while it was open: no push and no review, from
 * the later of the two up to the next of either, or to its merge or close, or to `now`. A push is
 * the time its first check suite was made, else its commit's date; `apart` adds push times read
 * apart, which reach pushes GitHub left out of the commits. A review counts as `pullWaits` counts
 * one: any approval or request for changes (agents' reviews come from bot accounts), and a comment
 * only from someone other than its author who is not a bot (such as a code scanner). With
 * later events not read, no standstill past the last event read counts, because a review may come
 * after it. With `within`, only the time inside those spans counts (the spans in which an issue
 * named the pull request); a span's `to` is null while it lasts.
 *
 * `pushesFrom` is null when every push is known. Else GitHub left out earlier commits and the push
 * times read apart do not reach back, so it is the time of the earliest push read, and no
 * standstill before it counts. Null when GitHub did not return the pull request.
 */
export function pullStandstill(
  pull: PullRecord,
  now: number,
  apart: PushTimes | null = null,
  within: readonly { from: number; to: number | null }[] | null = null
): { longest: Standstill | null; pushesFrom: number | null } | null {
  const node = pull.node;
  if (!node) return null;
  const opened = time(node.createdAt);
  const points: { at: number; what: string }[] = [{ at: opened, what: "its opening" }];
  for (const { commit } of node.commits.nodes) {
    const starts = (suitesOf(commit) ?? []).map((item) => time(item.createdAt));
    points.push({
      at: starts.length > 0 ? Math.min(...starts) : time(commit.committedDate),
      what: "a push",
    });
  }
  for (const at of apart?.times ?? []) points.push({ at, what: "a push" });
  for (const item of node.timelineItems.nodes) {
    if (item.__typename !== "PullRequestReview" || !item.submittedAt) continue;
    const decides = item.state === "APPROVED" || item.state === "CHANGES_REQUESTED";
    const comments =
      item.state === "COMMENTED" &&
      node.author !== undefined &&
      item.author?.__typename !== "Bot" &&
      (node.author === null || item.author?.login !== node.author.login);
    if (decides || comments)
      points.push({
        at: time(item.submittedAt),
        what: item.state === "APPROVED" ? "an approval" : "a review",
      });
  }
  points.sort((a, b) => a.at - b.at);
  const known = node.commits.totalCount <= node.commits.nodes.length || apart?.complete === true;
  const firstPush = points.find((point) => point.what === "a push")?.at ?? null;
  const pushesFrom = known ? null : (firstPush ?? now);
  const events = node.timelineItems.nodes;
  const eventsTo = node.timelineItems.pageInfo.hasNextPage
    ? Math.max(
        opened,
        ...events.map((item) => time((item.submittedAt ?? item.createdAt) as string))
      )
    : null;
  // The times it was open: from its opening, each close ends one and each reopening starts one.
  const end = pullEnd(pull);
  const lives: { from: number; to: number; open: boolean }[] = [];
  let since: number | null = opened;
  for (const item of events
    .filter((e) => /^(Closed|Merged|Reopened)Event$/.test(e.__typename))
    .map((e) => ({ at: time(e.createdAt as string), reopened: e.__typename === "ReopenedEvent" }))
    .sort((a, b) => a.at - b.at)) {
    if (!item.reopened && since !== null) {
      lives.push({ from: since, to: item.at, open: false });
      since = null;
    } else if (item.reopened && since === null) since = item.at;
  }
  if (since !== null) lives.push({ from: since, to: end ?? now, open: end === null });
  const spans = within ?? [{ from: opened, to: null }];
  let longest: Standstill | null = null;
  for (const life of lives) {
    let last = { at: life.from, what: life.from === opened ? "its opening" : "its reopening" };
    for (const point of [...points.filter((p) => p.at > life.from && p.at < life.to), null]) {
      const to = point?.at ?? life.to;
      const from = last.at;
      const counted =
        (pushesFrom === null || from >= pushesFrom) && (eventsTo === null || to <= eventsTo);
      for (const span of counted ? spans : []) {
        const pieceFrom = Math.max(from, span.from);
        const pieceTo = Math.min(to, span.to ?? to);
        if (
          pieceTo > pieceFrom &&
          (longest === null || pieceTo - pieceFrom > longest.to - longest.from)
        )
          longest = {
            from: pieceFrom,
            to: pieceTo,
            open: point === null && life.open && pieceTo === to,
            after: pieceFrom === from ? last.what : "the issue named it",
          };
      }
      if (point) last = point;
    }
  }
  return { longest, pushesFrom };
}

/**
 * Whether the push times of its branch are to be read: GitHub left out earlier commits, the branch
 * and its repository are known, and no answer read after the pull request ended is kept.
 */
export function pushTimesToRead(pull: PullRecord): boolean {
  const node = pull.node;
  if (!node || node.commits.totalCount <= node.commits.nodes.length) return false;
  if (!node.headRefName || !node.headRepository) return false;
  const entry = pull.pushTimes;
  if (!entry || "error" in entry) return true;
  const end = node.mergedAt ?? node.closedAt;
  return end === null || time(entry.readAt) < time(end);
}

/** The push times read apart, for `pullStandstill`; null when none were read. */
export function pushTimesOf(pull: PullRecord): PushTimes | null {
  const entry = pull.pushTimes;
  return entry && "times" in entry
    ? { times: entry.times.map(time), complete: entry.complete }
    : null;
}
