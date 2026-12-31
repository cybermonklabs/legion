/**
 * Pull request records from GitHub's GraphQL API, and what each pull request waited on: review,
 * CI and the merge queue. A pull request GitHub did not return is unknown, with GitHub's words.
 */
import type { Interval, Ref, Wait } from "./partition";

const failed = new Set(["FAILURE", "TIMED_OUT", "STARTUP_FAILURE"]);
const actionsApp = "github-actions";

const commitFields = `totalCount pageInfo { hasPreviousPage startCursor } nodes { commit { oid committedDate checkSuites(first: 20) { nodes { createdAt updatedAt status conclusion app { slug } } } } }`;
const timelineTypes = `itemTypes: [READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT, ADDED_TO_MERGE_QUEUE_EVENT, REMOVED_FROM_MERGE_QUEUE_EVENT, PULL_REQUEST_REVIEW, MERGED_EVENT, CLOSED_EVENT, REOPENED_EVENT]`;
const timelineFields = `pageInfo { hasNextPage endCursor }
    nodes { __typename
      ... on ReadyForReviewEvent { createdAt } ... on ConvertToDraftEvent { createdAt }
      ... on AddedToMergeQueueEvent { createdAt } ... on RemovedFromMergeQueueEvent { createdAt }
      ... on PullRequestReview { submittedAt state author { __typename login } }
      ... on MergedEvent { createdAt } ... on ClosedEvent { createdAt } ... on ReopenedEvent { createdAt } }`;
const fields = `number title url state isDraft createdAt mergedAt closedAt author { login }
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

type Suite = {
  createdAt: string;
  updatedAt: string;
  status: string;
  conclusion: string | null;
  app: { slug: string } | null;
};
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
  commits: {
    totalCount: number;
    pageInfo?: { hasPreviousPage: boolean; startCursor: string | null };
    nodes: { commit: { oid: string; committedDate: string; checkSuites: { nodes: Suite[] } } }[];
  };
  timelineItems: {
    /** `endCursor` is absent in a record read before later events were asked for. */
    pageInfo: { hasNextPage: boolean; endCursor?: string | null };
    nodes: TimelineNode[];
  };
};

export type PullRecord = {
  id: string;
  /** GitHub's answer, or null with `error` when GitHub did not return the pull request. */
  node: PullNode | null;
  error: string | null;
  url: string;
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

  // Pushes: each commit at the start of its first check run, else at its commit time.
  const commits = node.commits.nodes;
  const pushedAt = commits.map(({ commit }) => {
    const starts = commit.checkSuites.nodes.map((item) => time(item.createdAt));
    return starts.length > 0 ? Math.min(...starts) : time(commit.committedDate);
  });
  const truncated = node.commits.totalCount > commits.length;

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
  for (const [index, { commit }] of commits.entries())
    for (const item of commit.checkSuites.nodes) {
      const nextPush = pushedAt[index + 1];
      const at = time(item.updatedAt);
      if (item.app?.slug !== actionsApp || item.status !== "COMPLETED" || item.conclusion === null)
        continue;
      if (failed.has(item.conclusion) && (nextPush === undefined || nextPush > at))
        steps.push({ at, kind: "failed" });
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

  // CI: each Actions run from its start until it ended or the next push, whichever came first,
  // overlapping runs as one wait; a run that never started (queued, or marked stale) adds no
  // time. A failed run then waits for the next push, overlapping failures as one wait.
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
  const running: Interval[] = [];
  const failures: Interval[] = [];
  for (const [index, { commit }] of commits.entries()) {
    const nextPush = pushedAt[index + 1] ?? null;
    for (const item of commit.checkSuites.nodes) {
      // A skipped run did not run, nor did one that never started.
      if (item.app?.slug !== actionsApp || item.conclusion === "SKIPPED") continue;
      if (item.conclusion === "STALE") continue;
      if (item.status !== "COMPLETED" && item.status !== "IN_PROGRESS") continue;
      const from = time(item.createdAt);
      const ended = item.status === "COMPLETED" ? time(item.updatedAt) : end;
      const stops = [ended, nextPush].filter((value): value is number => value !== null);
      const to = stops.length > 0 ? Math.min(...stops) : null;
      if (to === null || to > from) running.push({ from, to });
      if (item.status === "COMPLETED" && item.conclusion !== null && failed.has(item.conclusion)) {
        // It waits for a newer push only when none had started before the run ended.
        const doneAt = time(item.updatedAt);
        const until = [nextPush, end].filter((value): value is number => value !== null);
        const stop = until.length > 0 ? Math.min(...until) : null;
        if (stop === null || stop > doneAt) failures.push({ from: doneAt, to: stop });
      }
    }
  }
  for (const run of joined(running)) waits.push(make("ci", run.from, run.to, "CI ran"));
  // A failed check nobody fixed; while the pull request is a draft it waits on its author instead.
  for (const run of outside(joined(failures), drafts))
    waits.push(make("failed", run.from, run.to, "A check failed, not fixed"));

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
    const starts = commit.checkSuites.nodes.map((item) => time(item.createdAt));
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
