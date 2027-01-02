/**
 * One Dispatch issue's records, from its read (`GET /api/v1/issues/{key}`) and its event log
 * (`GET /api/v1/issues/{key}/events`), in the form the history needs.
 */
import { dispatchLink } from "../overview/checkin/links";
import type { Ref } from "./partition";

/** `proxy` names the agent that acted for the person (its session or key), when the record says so. */
type Actor = {
  kind: string;
  id: string;
  proxy?: string;
  /** Where an agent session ran: its host and its title, when the record says so. */
  origin?: { host?: string; session_title?: string };
};
export type RawEvent = {
  seq: number;
  type: string;
  created_at: string;
  actor: Actor;
  payload: Record<string, unknown>;
};
export type RawIssue = {
  key: string;
  title: string;
  status: string;
  parent: string | null;
  assignee: string | null;
  created_at: string;
  closed_at: string | null;
  primary_artifact_id: string | null;
  plan_artifact_id: string | null;
  external_links: { url: string; kind: string }[];
  pull_request: { repo: string; number: number } | null;
  children: { key: string }[];
  /** The repository whose pull requests a bare `#n` on the issue names, `owner/repo`. */
  resolved_repo?: string | null;
  artifacts: {
    id: string;
    slug: string;
    /** The document's title as Dispatch shows it; a read that leaves it out names it by its slug. */
    name?: string;
    versions: { number: number; created_at: string; authors: Actor[] }[];
  }[];
};

/** The event types the history leaves out of its reads: checks, deliveries and other machinery. */
export const skippedEventTypes = [
  "check.state_changed",
  "comment.delivery",
  "artifact.version",
  "artifact.created",
  "comment.anchor_refreshed",
  "thread.follower_removed",
  "ask.follower_added",
  "ask.follower_removed",
  "block.repaired",
  "document.retired",
  "ask.rewriting",
] as const;
const skipped = new Set<string>(skippedEventTypes);

export type Doc = "spec" | "plan";
export type IssueRecord = {
  key: string;
  title: string;
  parent: string | null;
  assignee: string | null;
  status: string;
  createdAt: number;
  ref: Ref;
  closes: { at: number; closed: boolean }[];
  statusChanges: { at: number; from: string; to: string; ref: Ref }[];
  asks: {
    id: string;
    kind: string;
    question: string;
    /** The person the ask names; null when it names no one and goes to the issue's assignee. */
    askedOf: string | null;
    openedAt: number;
    closedAt: number | null;
    /**
     * How the wait ended: the person answered it themselves (at its first answer or a later one),
     * an agent answered it for the person (a proxy), an agent session answered it with no person
     * named (agent), a person closed it without an answer, or an agent closed it without an
     * answer (withdrawn). Null while it is open.
     */
    end: "answered" | "proxy" | "agent" | "closed" | "withdrawn" | null;
    /** Who answered or closed it: the person, for an answer the person gave themselves. */
    endedBy: string | null;
    ref: Ref;
  }[];
  /** The assignee from each record of the issue that names one, in time order. */
  assignees: { at: number; who: string | null }[];
  versions: { doc: Doc; number: number; at: number; ref: Ref }[];
  approvals: {
    doc: Doc;
    version: number;
    at: number;
    by: string;
    outcome: "approved" | "changes";
    ref: Ref;
  }[];
  comments: { at: number; by: string; ref: Ref }[];
  /** The events by a person or an agent session, and the document versions they wrote. */
  work: { at: number; ref: Ref }[];
  /**
   * The pull requests the issue names now or named before. `links` holds each span in which the
   * issue named it: from a record of its links that holds it (its creation, or an update of its
   * links) or an attribution to it, to the first later record in which neither holds it (a record
   * of its links without it, or an attribution to another issue); `to` is null while it still
   * names it. `linkedAt` is when the first span began. With no record that shows when, `linkedAt`
   * is null and `links` is empty: its time on this issue is not known.
   */
  pulls: { id: string; linkedAt: number | null; links: { from: number; to: number | null }[] }[];
  children: string[];
  /**
   * When each issue that is under this one now was put under it after it was created: the last
   * record that added it here. An issue created under this one joined when it was created.
   */
  childJoins?: { key: string; at: number }[];
  /**
   * The issue's documents, each with its title and its first version's time, oldest first, and
   * the agent session that wrote that version (with its host and title when the record says).
   */
  artifacts?: {
    slug: string;
    title: string;
    at: number;
    ref: Ref;
    by?: { session: string; host: string | null; title: string | null } | null;
  }[];
  /** The repository whose pull requests a bare `#n` on the issue names, `owner/repo`, if known. */
  repository?: string | null;
  /**
   * The agent sessions that wrote to the issue, each with the times of its events, and its host
   * and title from the first of them that names each (absent when none does).
   */
  sessions: { id: string; times: number[]; host?: string | null; title?: string | null }[];
  /** When each session held the issue: from its claim until it released it, or still. */
  claims: { session: string; from: number; to: number | null; ref: Ref }[];
  /** Each role a Legion daemon gave a session on the issue, from when the daemon recorded it. */
  roleHolders?: { session: string; role: string; at: number }[];
  /** Set when the issue's event log was not read: why. Its time then shows as not known. */
  unread?: string;
};

export const pullLink = /^https:\/\/github\.com\/([\w.-]+)\/([\w.-]+)\/pull\/(\d+)(?:[/?#].*)?$/;
const time = (value: string) => Date.parse(value);
const working = (actor: Actor) => actor.kind === "user" || actor.kind === "session";
const text = (value: unknown) => (typeof value === "string" ? value : "");

export function issueRecord(
  issue: RawIssue,
  events: readonly RawEvent[],
  origin?: string
): IssueRecord {
  const key = issue.key;
  const issueRef = { label: key, href: dispatchLink(origin, key) };
  const createdAt = time(issue.created_at);
  // Checks, deliveries and other machinery are not work, whoever wrote them: the history leaves
  // them out here too, not only in its reads.
  const sorted = events.filter((item) => !skipped.has(item.type)).sort((a, b) => a.seq - b.seq);

  const closes: IssueRecord["closes"] = [];
  const statusChanges: IssueRecord["statusChanges"] = [];
  let closed = false;
  let status: string | null = null;
  for (const item of sorted) {
    if (item.type !== "issue.updated" && item.type !== "issue.created") continue;
    const at = time(item.created_at);
    const next = text(item.payload.status);
    if (status !== null && next && next !== status)
      statusChanges.push({ at, from: status, to: next, ref: issueRef });
    if (next) status = next;
    const nowClosed = item.payload.closed_at !== null && item.payload.closed_at !== undefined;
    // A close can first show in a later update; the issue's own close time is when it closed.
    if (nowClosed !== closed)
      closes.push({
        at: nowClosed ? Math.min(at, time(text(item.payload.closed_at)) || at) : at,
        closed: nowClosed,
      });
    closed = nowClosed;
  }
  if (issue.closed_at !== null && !closed) closes.push({ at: time(issue.closed_at), closed: true });

  const assignees: IssueRecord["assignees"] = [];
  for (const item of sorted)
    if (
      (item.type === "issue.created" || item.type === "issue.updated") &&
      "assignee" in item.payload
    ) {
      const who = text(item.payload.assignee) || null;
      if (assignees.at(-1)?.who !== who) assignees.push({ at: time(item.created_at), who });
    }

  const asks = new Map<string, IssueRecord["asks"][number]>();
  for (const item of sorted) {
    const id = text(item.payload.id);
    if (item.type === "ask.opened" && id && !asks.has(id)) {
      asks.set(id, {
        id,
        kind: text(item.payload.kind) || "question",
        question: text(item.payload.question),
        askedOf: text(item.payload.asked_of) || null,
        openedAt: time(item.created_at),
        closedAt: null,
        end: null,
        endedBy: null,
        ref: { label: `${key} ask`, href: dispatchLink(origin, key, "ask", id) },
      });
    }
    if (item.type === "ask.answered" || item.type === "ask.resolved") {
      const ask = asks.get(id);
      // An answer through an agent that acts for the person, or by an agent session itself, is
      // not the person's own answer; a close by an agent withdraws the ask.
      const byPerson = item.actor.kind === "user" && !item.actor.proxy;
      const end =
        item.type === "ask.resolved"
          ? byPerson
            ? ("closed" as const)
            : ("withdrawn" as const)
          : byPerson
            ? ("answered" as const)
            : item.actor.kind === "user"
              ? ("proxy" as const)
              : ("agent" as const);
      if (ask && ask.closedAt === null) {
        ask.closedAt = time(item.created_at);
        ask.endedBy = item.actor.id;
        ask.end = end;
      } else if (ask && end === "answered" && ask.end !== "answered") {
        // The person answered it themselves after it ended: the person answered it, and the wait
        // still ended at its first end.
        ask.end = end;
        ask.endedBy = item.actor.id;
      }
    }
  }

  // When each issue under this one now was put here: the last record that added it.
  const joins = new Map<string, number>();
  for (const item of sorted) {
    const child = text(item.payload.child_key);
    if (item.type === "child.added" && child) joins.set(child, time(item.created_at));
    if (item.type === "child.removed" && child) joins.delete(child);
  }
  const childJoins = issue.children
    .filter((child) => joins.has(child.key))
    .map((child) => ({ key: child.key, at: joins.get(child.key) as number }));

  const docOf = new Map<string, Doc>();
  if (issue.primary_artifact_id) docOf.set(issue.primary_artifact_id, "spec");
  if (issue.plan_artifact_id) docOf.set(issue.plan_artifact_id, "plan");
  const versions: IssueRecord["versions"] = [];
  const work: IssueRecord["work"] = [];
  for (const artifact of issue.artifacts) {
    const doc = docOf.get(artifact.id);
    for (const version of artifact.versions) {
      const at = time(version.created_at);
      if (version.authors.some(working))
        work.push({
          at,
          ref: {
            label: `${key} ${artifact.slug} v${version.number}`,
            href: dispatchLink(origin, key, "artifact", artifact.slug),
          },
        });
      if (doc)
        versions.push({
          doc,
          number: version.number,
          at,
          ref: {
            label: `${key} ${doc} v${version.number}`,
            href: dispatchLink(origin, key, "artifact", artifact.slug),
          },
        });
    }
  }
  const artifacts: NonNullable<IssueRecord["artifacts"]> = [];
  for (const artifact of issue.artifacts) {
    const first = artifact.versions.reduce<(typeof artifact.versions)[number] | null>(
      (held, version) => (held === null || version.number < held.number ? version : held),
      null
    );
    if (!first) continue;
    const title = artifact.name || artifact.slug;
    const writer = first.authors.find((author) => author.kind === "session");
    artifacts.push({
      slug: artifact.slug,
      title,
      at: time(first.created_at),
      ref: { label: `${key} ${title}`, href: dispatchLink(origin, key, "artifact", artifact.slug) },
      by: writer
        ? {
            session: writer.id,
            host: writer.origin?.host ?? null,
            title: writer.origin?.session_title ?? null,
          }
        : null,
    });
  }
  artifacts.sort((a, b) => a.at - b.at);

  const approvals: IssueRecord["approvals"] = [];
  const comments: IssueRecord["comments"] = [];
  const pulls = new Set<string>();
  // Which pull requests a record of the issue's links holds, and which are attributed to it, now;
  // and the spans in which either held each.
  const byLinks = new Set<string>();
  const byAttribution = new Set<string>();
  const spans = new Map<string, { from: number; to: number | null }[]>();
  const settle = (id: string, at: number) => {
    const list = spans.get(id) ?? [];
    const last = list.at(-1);
    const named = byLinks.has(id) || byAttribution.has(id);
    if (named && (!last || last.to !== null)) list.push({ from: at, to: null });
    if (!named && last && last.to === null) last.to = at;
    spans.set(id, list);
  };
  const idOf = (match: RegExpExecArray) => `${match[1]}/${match[2]}#${match[3]}`;
  for (const link of issue.external_links) {
    const match = pullLink.exec(link.url);
    if (match) pulls.add(idOf(match));
  }
  if (issue.pull_request) {
    const [owner, repo] = issue.pull_request.repo.split("/");
    if (owner && repo) pulls.add(`${owner}/${repo}#${issue.pull_request.number}`);
  }
  for (const item of sorted) {
    const at = time(item.created_at);
    if (working(item.actor))
      work.push({
        at,
        ref: { label: `${key} event ${item.seq} (${item.type})`, href: issueRef.href },
      });
    const payload = item.payload;
    if (item.type === "artifact.approved" || item.type === "artifact.changes_requested") {
      const doc = docOf.get(text(payload.artifact_id));
      if (doc && payload.kind === "person")
        approvals.push({
          doc,
          version: Number(payload.version),
          at,
          by: item.actor.id,
          outcome: item.type === "artifact.approved" ? "approved" : "changes",
          ref: { label: `${key} ${doc} v${payload.version}`, href: dispatchLink(origin, key) },
        });
    }
    if (item.type === "comment.created" && item.actor.kind === "user") {
      comments.push({
        at,
        by: item.actor.id,
        ref: {
          label: `${key} comment`,
          href: dispatchLink(origin, key, "comment", text(payload.id)),
        },
      });
    }
    // Each record of the issue's links (its creation, or an update of its links) lists them all: a
    // pull request is named from the first that holds it, until one leaves it out.
    if (
      (item.type === "issue.created" || item.type === "issue.updated") &&
      Array.isArray(payload.external_links)
    ) {
      const listed = new Set<string>();
      for (const url of payload.external_links) {
        const match = pullLink.exec(text(url));
        if (match) listed.add(idOf(match));
      }
      for (const id of [...byLinks, ...listed]) {
        if (listed.has(id)) byLinks.add(id);
        else byLinks.delete(id);
        settle(id, at);
      }
    }
    if (item.type === "issue.pull_request_attribution_changed") {
      const [owner, repo] = text(payload.repo).split("/");
      const id = `${payload.repo}#${payload.number}`;
      if (payload.to === key && owner && repo) {
        pulls.add(id);
        byAttribution.add(id);
        settle(id, at);
      } else if (payload.from === key) {
        pulls.delete(id);
        byAttribution.delete(id);
        settle(id, at);
      }
    }
  }

  const sessions = new Map<string, IssueRecord["sessions"][number]>();
  const claims: IssueRecord["claims"] = [];
  const roleHolders = new Map<string, { session: string; role: string; at: number }>();
  for (const item of sorted) {
    if (item.type !== "issue.role_holders_changed" || !Array.isArray(item.payload.holders))
      continue;
    for (const holder of item.payload.holders as unknown[]) {
      if (typeof holder !== "object" || holder === null) continue;
      const { role, session, recorded_at } = holder as Record<string, unknown>;
      if (typeof role !== "string" || typeof session !== "string") continue;
      const at = typeof recorded_at === "string" ? time(recorded_at) : time(item.created_at);
      if (!roleHolders.has(`${session} ${role}`))
        roleHolders.set(`${session} ${role}`, { session, role, at });
    }
  }
  for (const item of sorted) {
    if (item.actor.kind !== "session") continue;
    const at = time(item.created_at);
    const session = sessions.get(item.actor.id) ?? { id: item.actor.id, times: [] };
    session.times.push(at);
    // The first event that says where the session ran and what it is called says so for all.
    session.host ??= item.actor.origin?.host || undefined;
    session.title ??= item.actor.origin?.session_title || undefined;
    sessions.set(item.actor.id, session);
    const held = claims.at(-1);
    if (item.type === "issue.claimed") {
      if (held && held.to === null) held.to = at;
      claims.push({ session: item.actor.id, from: at, to: null, ref: issueRef });
    }
    if (
      item.type === "issue.released" &&
      held &&
      held.to === null &&
      held.session === item.actor.id
    )
      held.to = at;
  }

  return {
    key,
    title: issue.title,
    parent: issue.parent,
    assignee: issue.assignee,
    status: issue.status,
    createdAt,
    ref: issueRef,
    closes,
    statusChanges,
    asks: [...asks.values()],
    assignees,
    versions,
    approvals,
    comments,
    work: work.sort((a, b) => a.at - b.at),
    // A pull request moved to another issue stays here with its spans: its time here was this
    // issue's.
    pulls: [
      ...new Set([...pulls, ...[...spans].filter(([, list]) => list.length > 0).map(([id]) => id)]),
    ].map((id) => {
      const links = spans.get(id) ?? [];
      return { id, linkedAt: links[0]?.from ?? null, links };
    }),
    children: issue.children.map((child) => child.key),
    artifacts,
    repository: issue.resolved_repo ?? null,
    childJoins,
    sessions: [...sessions.values()].map(({ id, times, host, title }) => ({
      id,
      times,
      ...(host ? { host } : {}),
      ...(title ? { title } : {}),
    })),
    claims,
    roleHolders: [...roleHolders.values()],
    // Every issue has at least its creation event: with none, its history cannot be known.
    ...(sorted.length === 0
      ? { unread: "Dispatch returned no events for it, not even its creation" }
      : {}),
  };
}
