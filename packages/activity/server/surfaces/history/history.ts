/**
 * The history of one issue and the issues under it: for each issue a lane of what it waited on and
 * a lane of when work was recorded, side by side; the longest waits; the scope and rework over
 * time; why it is late, from a milestone history read with it; and a summary whose every number is
 * a fact with the records it comes from.
 */
import type { History, HistoryMark, HistoryRow } from "../../../shared/history";
import type { IssueRecord } from "./dispatch";
import {
  notAPull,
  type PullRecord,
  pullEnd,
  pullStandstill,
  pullWaits,
  pullWork,
  pushTimesOf,
  type Standstill,
} from "./github";
import {
  type Cause,
  type Interval,
  lifetimesFrom,
  longestWaits,
  partition,
  type Ref,
  type Span,
  type Wait,
} from "./partition";

const hour = 3_600_000;
const day = 24 * hour;
const iso = (ms: number) => new Date(ms).toISOString();
/** How an ask an agent closed without an answer ended; it is not a wait for an answer. */
const withdrawn = "withdrawn by an agent, not answered";
/** Whom an ask waited on when the records name no recipient and the issue has no assignee. */
const nobody = "nobody the records name";
const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

export function duration(ms: number) {
  if (ms >= 2 * day) {
    const value = Math.round(ms / day);
    return { value, unit: "days" as const, text: `${value} days` };
  }
  const value = Math.round(ms / hour);
  return { value, unit: "hours" as const, text: `${value} ${value === 1 ? "hour" : "hours"}` };
}

/** A moment as the page writes it: "5 Jan 04:00 UTC". */
export function readTime(ms: number) {
  const at = new Date(ms);
  const clock = at.toISOString().slice(11, 16);
  return `${at.getUTCDate()} ${months[at.getUTCMonth()]} ${clock} UTC`;
}

/** A person's name from their address: `avery.lee@example.test` reads "Avery Lee". */
export function personName(address: string | null): string | null {
  if (!address) return null;
  const local = address.split("@")[0] ?? address;
  return local
    .split(/[._-]+/)
    .filter(Boolean)
    .map((part) => part[0]?.toUpperCase() + part.slice(1))
    .join(" ");
}

type Work = { at: number; ref: Ref };

type Input = {
  root: string;
  issues: ReadonlyMap<string, IssueRecord>;
  pulls: ReadonlyMap<string, PullRecord>;
  now: number;
  workHours: number;
  /** Records that could not be read, and why. */
  unknowns?: { what: string; reason: string }[];
  /** Why the issue is late and its milestones, from a milestone history read with the records. */
  causes?: History["causes"];
  milestones?: History["milestones"];
  /** The agents' working hours, from a measurement read with the records. */
  hours?: History["hours"];
};

type Built = {
  record: IssueRecord;
  depth: number;
  lives: Interval[];
  waits: Wait[];
  work: Work[];
  marks: HistoryMark[];
  spans: Span[];
  workSpans: Span[];
  openMs: number;
};

/** The parts of each wait that fall in a time its issue was open. */
function clipped(waits: readonly Wait[], lives: readonly Interval[], now: number): Wait[] {
  const parts: Wait[] = [];
  for (const item of waits) {
    for (const life of lives) {
      const from = Math.max(item.from, life.from);
      const lifeEnd = life.to ?? now;
      const end = item.to === null ? lifeEnd : Math.min(item.to, lifeEnd);
      if (end <= from) continue;
      parts.push({ ...item, from, to: item.to === null && life.to === null ? null : end });
    }
  }
  return parts;
}

/** The assignee of an issue at a moment: the last record before it that names one. */
function assigneeAt(record: IssueRecord, at: number): string | null {
  const before = record.assignees.filter((item) => item.at <= at).at(-1);
  return before ? before.who : (record.assignees[0]?.who ?? record.assignee);
}

/** How an ask a person closed without an answer ended, in a wait or a detail line. */
export const closedBy = (person: string) => `closed by ${person} without an answer`;

/** How many asks a person closed without an answer, in the summary. */
export const closedCount = (closer: string, count: number) =>
  `${closer} closed ${count} without an answer`;

/** The legend words for the asks a person closed without an answer. */
export const closedText = "closed by a person without an answer";

/**
 * The longest wait for an answer leaves out the asks an agent withdrew, which did not wait for
 * one, and says so: one of them can be open longer.
 */
export const longestWords = "the longest of those not withdrawn by an agent";
export const longestText = "the longest wait for an answer, of those not withdrawn by an agent";

/** How an ask ended, in words: "answered by Avery Lee"; null while it is open. */
export function askEnded(ask: IssueRecord["asks"][number]): string | null {
  const person = personName(ask.endedBy) ?? "a person";
  switch (ask.end) {
    case "answered":
      return `answered by ${person}`;
    case "proxy":
      return `answered by an agent for ${person}`;
    case "agent":
      return "answered by an agent session";
    case "closed":
      return closedBy(person);
    case "withdrawn":
      return withdrawn;
    case null:
      return null;
  }
}

/**
 * The work lane: when work was recorded, each span with the first and the last event that mark
 * it, and when nothing was, each span with the event before it and the event after it.
 */
function workLane(lives: Interval[], work: readonly Work[], now: number, workHours: number) {
  const sorted = [...work].sort((a, b) => a.at - b.at);
  const reach = workHours * hour;
  // The index of the first event for which `holds` is true; `holds` turns true once, in time order.
  const firstWhere = (holds: (at: number) => boolean) => {
    let low = 0;
    let high = sorted.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (holds((sorted[middle] as Work).at)) high = middle;
      else low = middle + 1;
    }
    return low;
  };
  const event = (what: string, item: Work | undefined): Cause[] =>
    item
      ? [
          {
            from: item.at,
            to: item.at,
            what,
            subject: item.ref.label,
            who: null,
            reason: null,
            ref: item.ref,
          },
        ]
      : [];
  return partition({
    lifetimes: lives,
    waits: [],
    work: sorted.map((item) => item.at),
    now,
    workHours,
  }).map((span) => {
    if (span.state === "work") {
      // The events that mark the span: within `workHours` before its start, up to its end.
      const first = sorted[firstWhere((at) => at + reach > span.from)];
      const last = sorted[firstWhere((at) => at >= span.to) - 1];
      return { ...span, causes: [...event("First event", first), ...event("Last event", last)] };
    }
    const before = sorted[firstWhere((at) => at > span.from) - 1];
    const after = sorted[firstWhere((at) => at >= span.to)];
    return { ...span, causes: [...event("Event before", before), ...event("Event after", after)] };
  });
}

export function assembleHistory({
  root,
  issues,
  pulls,
  now,
  workHours,
  unknowns = [],
  causes = null,
  milestones = null,
  hours = null,
}: Input): History {
  const top = issues.get(root);
  if (!top) throw new Error(`No records for ${root}.`);
  const owner = personName(top.assignee);

  const built = new Map<string, Built>();
  const build = (record: IssueRecord, depth: number): Built => {
    const lives = lifetimesFrom(record.createdAt, record.closes);
    // A wait on a person names the person the ask names, else the issue's assignee at the time;
    // with neither, it says that the records name nobody.
    const waits: Wait[] = record.asks.map((ask) => ({
      state: "person",
      from: ask.openedAt,
      to: ask.closedAt,
      what:
        ask.kind === "approval" ? `Approval request on ${record.key}` : `Question on ${record.key}`,
      subject: ask.question || (ask.kind === "approval" ? "Approval request" : "Question"),
      who: personName(ask.askedOf ?? assigneeAt(record, ask.openedAt)) ?? nobody,
      reason: null,
      ended: askEnded(ask),
      ref: ask.ref,
    }));
    if (record.unread !== undefined)
      waits.push({
        state: "unknown",
        from: record.createdAt,
        to: null,
        what: `Records of ${record.key}`,
        subject: "Its event log was not read",
        who: null,
        reason: record.unread,
        ref: record.ref,
      });
    const work: Work[] = [...record.work];
    const marks: HistoryMark[] = [];
    for (const version of record.versions)
      marks.push({
        kind: version.doc,
        at: iso(version.at),
        label: `${version.doc === "spec" ? "Spec" : "Plan"} version ${version.number}`,
        ref: version.ref,
      });
    for (const approval of record.approvals)
      marks.push({
        kind: approval.outcome,
        at: iso(approval.at),
        label: `${personName(approval.by)} ${approval.outcome === "approved" ? "approved" : "asked for changes to"} ${approval.doc} version ${approval.version}`,
        ref: approval.ref,
      });
    for (const change of record.statusChanges)
      marks.push({
        kind: "status",
        at: iso(change.at),
        label: `Status ${change.from} to ${change.to}`,
        ref: change.ref,
      });
    for (const comment of record.comments)
      marks.push({
        kind: "comment",
        at: iso(comment.at),
        label: `Comment by ${personName(comment.by)}`,
        ref: comment.ref,
      });
    for (const link of record.pulls) {
      const found = pulls.get(link.id);
      if (!found) continue;
      // A pull request's waits count only while the issue named it: before that, or after it moved
      // to another issue, what it waited on was not this issue's. When the records do not show
      // when the issue named it, none count.
      if (link.linkedAt !== null)
        for (const item of pullWaits(found, now, link.linkedAt))
          for (const span of link.links) {
            const from = Math.max(item.from, span.from);
            const to =
              span.to === null ? item.to : item.to === null ? span.to : Math.min(item.to, span.to);
            if (to === null || to > from)
              waits.push(
                span.to !== null && to === span.to && item.to !== span.to
                  ? { ...item, from, to, ended: "the pull request moved to another issue" }
                  : { ...item, from, to }
              );
          }
      work.push(...pullWork(found));
      const end = pullEnd(found);
      if (end !== null && found.node) {
        const merged = found.node.mergedAt !== null;
        marks.push({
          kind: merged ? "merged" : "unmerged",
          at: iso(end),
          label: `${merged ? "Merged" : "Closed without merge"}: ${found.node.title}`,
          ref: { label: found.id, href: found.url },
        });
      }
    }
    marks.sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
    const spans = partition({ lifetimes: lives, waits, work: [], now, workHours }).filter(
      (span) => span.state !== "idle"
    );
    const workSpans = workLane(lives, work, now, workHours);
    const openMs = lives.reduce((sum, life) => sum + Math.min(life.to ?? now, now) - life.from, 0);
    return { record, depth, lives, waits, work, marks, spans, workSpans, openMs };
  };

  // The issue, then each issue under it, the one open longest first among its siblings. Each
  // issue joined the tree when it was created under its parent or put under it, and not before
  // its parent joined.
  const order: Built[] = [];
  const joinedAt = new Map<string, number>([[root, top.createdAt]]);
  const visit = (key: string, depth: number) => {
    const record = issues.get(key);
    if (!record || built.has(key)) return;
    const item = build(record, depth);
    built.set(key, item);
    order.push(item);
    const parentJoined = joinedAt.get(key) ?? record.createdAt;
    const children = record.children
      .map((child) => issues.get(child))
      .filter((child): child is IssueRecord => child !== undefined)
      .map((child) => ({ child, item: build(child, depth + 1) }))
      .sort((a, b) => b.item.openMs - a.item.openMs);
    for (const { child } of children) {
      const put = record.childJoins?.find((join) => join.key === child.key)?.at;
      if (!joinedAt.has(child.key))
        joinedAt.set(child.key, Math.max(parentJoined, put ?? child.createdAt));
      visit(child.key, depth + 1);
    }
  };
  visit(root, 0);
  const rootBuilt = built.get(root) as Built;
  const joined = (item: Built) => joinedAt.get(item.record.key) ?? item.record.createdAt;

  // The whole tree: every wait while its own issue was open, and every work record, on the
  // issue's own life. A moment counts as a wait when at least one issue had that wait open.
  const allSpans = partition({
    lifetimes: rootBuilt.lives,
    waits: order.flatMap((item) => clipped(item.waits, item.lives, now)),
    work: [],
    now,
    workHours,
  }).filter((span) => span.state !== "idle");
  const allWork = workLane(
    rootBuilt.lives,
    order.flatMap((item) => item.work),
    now,
    workHours
  );

  const causeOut = (cause: Cause) => ({
    what: cause.what,
    subject: cause.subject,
    who: cause.who,
    reason: cause.reason,
    ended: cause.ended ?? null,
    from: iso(cause.from),
    to: cause.to === null ? null : iso(cause.to),
    ref: cause.ref,
  });
  const spanOut = (span: Span) => ({
    state: span.state,
    from: iso(span.from),
    to: iso(span.to),
    open: span.open,
    causes: span.causes.map(causeOut),
  });
  const toRow = (
    item: Built,
    lanes: { spans: Span[]; work: Span[]; waits: readonly Wait[] },
    marks: HistoryMark[],
    sessions: Pick<HistoryRow, "presence" | "unattributed">,
    claims: IssueRecord["claims"]
  ): HistoryRow => ({
    key: item.record.key,
    title: item.record.title,
    parent: item.record.parent,
    depth: item.depth,
    status: item.record.status,
    openMs: item.openMs,
    href: item.record.ref.href,
    lives: item.lives.map((life) => ({
      from: iso(life.from),
      to: life.to === null ? null : iso(life.to),
    })),
    spans: lanes.spans.map(spanOut),
    waits: lanes.waits.map((wait) => ({ state: wait.state, ...causeOut(wait) })),
    work: lanes.work.map(spanOut),
    marks,
    ...sessions,
    claims: claims.map((claim) => ({
      session: claim.session,
      from: iso(claim.from),
      to: claim.to === null ? null : iso(claim.to),
      ref: claim.ref,
    })),
  });

  // Facts: every number the summary says, with its records.
  const facts: History["facts"] = [];
  const countFact = (id: string, text: string, value: number, refs: Ref[]) =>
    facts.push({ id, text, value, unit: "count", exact: value, refs });
  const tenths = (ms: number) => {
    const value = Math.round(ms / (day / 10)) / 10;
    return value % 1 === 0 ? String(value) : value.toFixed(1);
  };

  const closed = rootBuilt.lives.at(-1)?.to ?? null;
  const openMs = rootBuilt.openMs;
  const inDays = openMs >= 2 * day;
  const openHours = Math.round(openMs / hour);
  facts.push({
    id: "open",
    text: closed === null ? "Open" : "Took",
    value: inDays ? Number(tenths(openMs)) : openHours,
    unit: inDays ? "days" : "hours",
    exact: openMs,
    refs: [top.ref],
  });
  const openWords = inDays
    ? `${tenths(openMs)} days`
    : `${openHours} ${openHours === 1 ? "hour" : "hours"}`;
  const summary = [`${closed === null ? "Open" : "Took"} ${openWords}.`];

  // Why it is late, from the milestone history: the time past the first date, by cause.
  if (causes !== null) {
    facts.push({
      id: "overdue",
      text: "past the first date given for the whole issue",
      value: Math.round((causes.overdueHours / 24) * 10) / 10,
      unit: "days",
      exact: Math.round(causes.overdueHours * hour),
      refs: [causes.firstDueRef, causes.source],
    });
    const byCause = new Map<string, { hours: number; refs: Ref[] }>();
    for (const period of causes.periods) {
      const group = byCause.get(period.cause) ?? { hours: 0, refs: [] };
      group.hours += period.hours;
      group.refs.push(...period.refs);
      byCause.set(period.cause, group);
    }
    for (const [cause, group] of byCause)
      facts.push({
        id: `cause:${cause}`,
        text: `past the first date, on ${cause}`,
        value: Math.round((group.hours / 24) * 10) / 10,
        unit: "days",
        exact: Math.round(group.hours * hour),
        refs: group.refs,
      });
  }

  // Rework and scope.
  const spec = top.versions.filter((version) => version.doc === "spec");
  const firstApproval = top.approvals
    .filter((approval) => approval.doc === "spec" && approval.outcome === "approved")
    .reduce<number | null>(
      (min, approval) => (min === null || approval.at < min ? approval.at : min),
      null
    );
  const afterApproval =
    firstApproval === null ? [] : spec.filter((version) => version.at > firstApproval);
  const second: string[] = [];
  if (spec.length > 0) {
    countFact(
      "specVersions",
      `spec versions, read ${readTime(now)}`,
      spec.length,
      spec.map((version) => version.ref)
    );
    const versions = `The spec has ${spec.length} ${spec.length === 1 ? "version" : "versions"} (read ${readTime(now)})`;
    if (firstApproval !== null) {
      countFact(
        "specAfterApproval",
        "spec versions after its first approval",
        afterApproval.length,
        afterApproval.map((version) => version.ref)
      );
      second.push(`${versions}, ${afterApproval.length} of them after its first approval`);
    } else second.push(`${versions} and was never approved`);
  }
  const under = order.slice(1);
  if (under.length > 0) {
    // An issue counts from the time it joined the tree, not from its creation: one created
    // elsewhere and put under it later was not under it before.
    const at = firstApproval ?? top.createdAt;
    const before = under.filter((item) => joined(item) <= at);
    countFact(
      "issuesAtApproval",
      "issues under it at the first spec approval",
      before.length,
      before.map((item) => item.record.ref)
    );
    countFact(
      "issuesNow",
      "issues under it now",
      under.length,
      under.map((item) => item.record.ref)
    );
    if (under.length > before.length)
      second.push(`the issues under it grew from ${before.length} to ${under.length}`);
  }
  // The pull requests linked to the tree when it was read; a link GitHub says is not a pull
  // request is not one. Agents still link new ones, so the count is as of the read.
  const links = [...new Set(order.flatMap((item) => item.record.pulls.map((link) => link.id)))]
    .map((id) => pulls.get(id))
    .filter((found): found is PullRecord => found !== undefined);
  const linked = links.filter((found) => !notAPull(found.error));
  // A link that names no pull request GitHub can be asked for was not asked (the read names it,
  // with that reason, under Not shown). It may be a pull request, so it counts as linked and not
  // read, with the issue that names it as its record.
  const unaskable = new Map<string, Ref>();
  for (const item of order)
    for (const link of item.record.pulls)
      if (!pulls.has(link.id) && !unaskable.has(link.id))
        unaskable.set(link.id, { label: link.id, href: item.record.ref.href });
  // A pull request GitHub did not return is not known to be merged or not: it counts apart.
  const read = linked.filter((found) => found.node !== null);
  const unread = linked.filter((found) => found.node === null);
  const linkedCount = linked.length + unaskable.size;
  const unreadCount = unread.length + unaskable.size;
  const unmerged = read.filter(
    (found) => found.node !== null && found.node.mergedAt === null && found.node.closedAt !== null
  );
  const refsOf = (items: readonly PullRecord[]) =>
    items.map((found) => ({ label: found.id, href: found.url }));
  countFact(
    "pulls",
    `pull requests linked to it or the issues under it when read, ${readTime(now)}`,
    linkedCount,
    [...refsOf(linked), ...unaskable.values()]
  );
  countFact(
    "unmerged",
    unreadCount > 0
      ? `pull requests closed without merge, of the ${read.length} read`
      : "pull requests closed without merge",
    unmerged.length,
    refsOf(unmerged)
  );
  countFact("pullsUnread", "linked pull requests that could not be read", unreadCount, [
    ...refsOf(unread),
    ...unaskable.values(),
  ]);
  if (unmerged.length > 0 || unreadCount > 0) {
    const pullWords = (count: number) => `pull ${count === 1 ? "request" : "requests"}`;
    // GitHub's words for the ones it did not return, so that the count carries its reason.
    const why = [...new Set(unread.flatMap((found) => (found.error ? [found.error] : [])))];
    const because =
      why.length === 0
        ? ""
        : ` (GitHub: ${why.slice(0, 2).join("; ")}${why.length > 2 ? `; ${why.length - 2} more under Not shown` : ""})`;
    second.push(
      unreadCount === 0
        ? `${unmerged.length} of the ${linkedCount} ${pullWords(linkedCount)} linked when read closed without merge`
        : read.length > 0
          ? `${unmerged.length} of the ${read.length} linked ${pullWords(read.length)} read closed without merge, and ${unreadCount} could not be read${because}`
          : `${unreadCount === 1 ? "the one linked pull request could not be read" : `none of the ${unreadCount} linked pull requests could be read`}${because}, so whether ${unreadCount === 1 ? "it" : "any"} closed without merge is not known`
    );
  }
  if (second.length > 0) {
    const line = second.join("; ");
    summary.push(`${line[0]?.toUpperCase()}${line.slice(1)}.`);
  }

  // The longest time a pull request of it stood still while open, with no push and no review,
  // counted only while an issue of the tree named it: a cause the first state that applies can
  // hide, as other pull requests waited at the same time. Where GitHub left out earlier commits
  // and the push times of its branch do not reach back, a time before them is not known.
  const named = new Map<string, { from: number; to: number | null }[]>();
  for (const item of order)
    for (const link of item.record.pulls)
      named.set(link.id, [...(named.get(link.id) ?? []), ...link.links]);
  const stills = read.flatMap((found) => {
    const result = pullStandstill(found, now, pushTimesOf(found), named.get(found.id) ?? []);
    return result ? [{ found, ...result }] : [];
  });
  let still: { found: PullRecord; longest: Standstill } | null = null;
  for (const { found, longest } of stills)
    if (
      longest &&
      (still === null || longest.to - longest.from > still.longest.to - still.longest.from)
    )
      still = { found, longest };
  if (still) {
    const { found, longest } = still;
    const ms = longest.to - longest.from;
    const hours = Math.round(ms / hour);
    facts.push({
      id: "standstill",
      text: "hours the longest-standing pull request of it stood still while open, with no push and no review",
      value: hours,
      unit: "hours",
      exact: ms,
      refs: [{ label: found.id, href: found.url }],
    });
    summary.push(
      `The longest a pull request of it stood still while open, with no push and no review: ${hours} ${hours === 1 ? "hour" : "hours"}, ${found.id}, from ${readTime(longest.from)} to ${longest.open ? "now" : readTime(longest.to)}, after ${longest.after}.`
    );
  }
  const pushesUnknown = stills.flatMap(({ found, pushesFrom }) => {
    if (pushesFrom === null || !found.node) return [];
    const { nodes, totalCount } = found.node.commits;
    const entry = found.pushTimes;
    const runs = !entry
      ? "the Actions runs of its branch were not read"
      : "error" in entry
        ? `the Actions runs of its branch could not be read (${entry.error})`
        : "GitHub lists more Actions runs of its branch than were read";
    return [
      {
        what: `Pushes of ${found.id} before ${readTime(pushesFrom)}`,
        reason: `GitHub lists only ${nodes.length} of its ${totalCount} commits, and ${runs}; a time it stood still before then is not known.`,
      },
    ];
  });

  // The questions and approval requests to the person most of them went to, by how each ended:
  // that person answered it (first or later), an agent answered it for that person, another
  // person answered it, a person closed it without an answer, an agent withdrew it,
  // or it still waits; how many went to others; and the longest wait for an answer. A withdrawn
  // ask is not a wait for an answer. One still open counts to now.
  const asksOf = (items: readonly Built[]) =>
    items.flatMap((item) =>
      item.record.asks.map((ask) => {
        const who = ask.askedOf ?? assigneeAt(item.record, ask.openedAt);
        return { ...ask, who, ms: (ask.closedAt ?? now) - ask.openedAt };
      })
    );
  const asks = asksOf(order);
  if (asks.length > 0) {
    const perPerson = new Map<string | null, number>();
    for (const ask of asks) perPerson.set(ask.who, (perPerson.get(ask.who) ?? 0) + 1);
    const [mainWho] = [...perPerson].reduce((most, item) =>
      item[1] > most[1] || (item[1] === most[1] && item[0] === top.assignee) ? item : most
    );
    const person = personName(mainWho) ?? "a person";
    const refs = (items: readonly { ref: Ref }[]) => items.map((item) => item.ref);
    const split = (items: typeof asks) => {
      const theirs = items.filter((ask) => ask.who === mainWho);
      return {
        theirs,
        own: theirs.filter((ask) => ask.end === "answered" && ask.endedBy === mainWho),
        proxy: theirs.filter((ask) => ask.end === "proxy"),
        agent: theirs.filter((ask) => ask.end === "agent"),
        other: theirs.filter((ask) => ask.end === "answered" && ask.endedBy !== mainWho),
        closed: theirs.filter((ask) => ask.end === "closed"),
        withdrawn: theirs.filter((ask) => ask.end === "withdrawn"),
        open: theirs.filter((ask) => ask.closedAt === null),
        none: theirs.filter(
          (ask) => ask.end !== "answered" && ask.end !== "proxy" && ask.end !== "agent"
        ),
        elsewhere: items.filter((ask) => ask.who !== mainWho),
      };
    };
    const all = split(asks);
    const root = split(asksOf([rootBuilt]));
    for (const [prefix, where, counts] of [
      ["asks", "", all],
      ["asksRoot", ` on ${top.key} itself`, root],
    ] as const) {
      for (const [id, text, items] of [
        ["", `questions and approval requests to ${person}`, counts.theirs],
        ["Answered", `answered by ${person}`, counts.own],
        ["Proxy", `answered by an agent for ${person}`, counts.proxy],
        ["Agent", "answered by an agent session on its own", counts.agent],
        ["Other", "answered by another person", counts.other],
        ["Closed", closedText, counts.closed],
        ["Withdrawn", "withdrawn by an agent without an answer", counts.withdrawn],
        ["Open", "still waiting", counts.open],
        ["NotAnswered", "not answered: closed, withdrawn or still waiting", counts.none],
        ["Elsewhere", "questions and approval requests to other people", counts.elsewhere],
      ] as const)
        countFact(`${prefix}${id}`, `${text}${where}`, items.length, refs(items));
    }
    const closers = new Set(all.closed.map((ask) => ask.endedBy));
    const closer = closers.size === 1 && [...closers][0] === mainWho ? person : "a person";
    const parts = [
      all.own.length > 0 ? `${person} answered ${all.own.length}` : null,
      all.proxy.length > 0 ? `an agent answered ${all.proxy.length} for ${person}` : null,
      all.agent.length > 0 ? `agent sessions answered ${all.agent.length}` : null,
      all.other.length > 0 ? `another person answered ${all.other.length}` : null,
      all.closed.length > 0 ? closedCount(closer, all.closed.length) : null,
      all.withdrawn.length > 0 ? `agents withdrew ${all.withdrawn.length}` : null,
      all.open.length > 0
        ? `${all.open.length} still ${all.open.length === 1 ? "waits" : "wait"}`
        : null,
    ].filter((part): part is string => part !== null);
    const listed =
      parts.length > 1 ? `${parts.slice(0, -1).join(", ")} and ${parts.at(-1)}` : (parts[0] ?? "");
    const others = new Set(all.elsewhere.map((ask) => ask.who));
    const elsewhere =
      all.elsewhere.length === 0
        ? ""
        : `; ${all.elsewhere.length} more went to ${others.size === 1 ? (personName([...others][0] ?? null) ?? "a person") : "other people"}`;
    const toWhom = all.theirs.every((ask) => ask.askedOf === null)
      ? `the owner, ${person}`
      : person;
    const sentence = `${all.theirs.length} ${all.theirs.length === 1 ? "question or approval request" : "questions and approval requests"} went to ${toWhom}: ${listed}${elsewhere}`;
    // The longest wait for an answer: an ask an agent withdrew did not wait for one.
    const waited = asks.filter((ask) => ask.end !== "withdrawn");
    if (waited.length === 0) summary.push(`${sentence}.`);
    else {
      const longest = waited.reduce((most, ask) => (ask.ms > most.ms ? ask : most));
      const minutes = Math.max(1, Math.round(longest.ms / 60_000));
      const most =
        longest.ms < 2 * hour
          ? {
              value: minutes,
              unit: "minutes" as const,
              text: `${minutes} ${minutes === 1 ? "minute" : "minutes"}`,
            }
          : duration(longest.ms);
      facts.push({
        id: "askLongest",
        text: longestText,
        value: most.value,
        unit: most.unit,
        exact: longest.ms,
        refs: [longest.ref],
      });
      const whom =
        longest.who === mainWho ? "" : `, to ${personName(longest.who) ?? "another person"},`;
      summary.push(
        `${sentence}; ${longestWords}${whom} ${
          longest.closedAt === null
            ? `has waited ${most.text} and still waits`
            : `waited ${most.text} until it was ${askEnded(longest)}`
        }.`
      );
    }
  }

  // Agent sessions: a claim is the one record that ties a session to an issue, so a session's
  // writes show on the row of the issue it claimed first, and each row shows every claim on its
  // issue. A session that claimed no issue of the tree is not attributed: its writes show on the
  // issue's own row, which lists it as such. A row shows when its sessions wrote, each event
  // counting for `workHours`, within the row's open times; the whole tree's row shows every session.
  const homeOf = new Map<string, string>();
  const claimsInTree = order
    .flatMap((item) => item.record.claims.map((claim) => ({ ...claim, key: item.record.key })))
    .sort((a, b) => a.from - b.from);
  for (const claim of claimsInTree)
    if (!homeOf.has(claim.session)) homeOf.set(claim.session, claim.key);
  const timesOf = new Map<string, number[]>();
  for (const item of order)
    for (const session of item.record.sessions) {
      const times = timesOf.get(session.id);
      if (times) times.push(...session.times);
      else timesOf.set(session.id, [...session.times]);
    }
  const presenceOf = (sessionIds: readonly string[], lives: readonly Interval[]) => {
    const windows = sessionIds
      .flatMap((id) =>
        (timesOf.get(id) ?? []).map((at) => ({
          id,
          from: at,
          to: Math.min(at + workHours * hour, now),
        }))
      )
      .sort((a, b) => a.from - b.from);
    const merged: { from: number; to: number; sessions: Set<string> }[] = [];
    for (const window of windows) {
      const last = merged.at(-1);
      if (last && window.from <= last.to) {
        last.to = Math.max(last.to, window.to);
        last.sessions.add(window.id);
      } else merged.push({ from: window.from, to: window.to, sessions: new Set([window.id]) });
    }
    return merged.flatMap((span) =>
      lives.flatMap((life) => {
        const from = Math.max(span.from, life.from);
        const to = Math.min(span.to, life.to ?? now, now);
        return to > from
          ? [{ from: iso(from), to: iso(to), sessions: [...span.sessions].sort() }]
          : [];
      })
    );
  };
  const unattributed = [...timesOf.keys()].filter((id) => !homeOf.has(id)).sort();
  const homed = (key: string) => [
    ...[...homeOf].filter(([, home]) => home === key).map(([id]) => id),
    ...(key === top.key ? unattributed : []),
  ];
  countFact("sessions", "agent sessions wrote to it or the issues under it", timesOf.size, []);
  countFact(
    "sessionsUnattributed",
    `agent sessions that claimed none of these issues: they show on ${top.key} as not attributed to an issue`,
    unattributed.length,
    []
  );

  // Scope over time: issues added when they joined the tree, and done when they closed, not
  // before they joined.
  const steps = new Map<number, { added: number; done: number }>();
  for (const item of under) {
    const at = joined(item);
    const added = steps.get(at) ?? { added: 0, done: 0 };
    added.added += 1;
    steps.set(at, added);
    const last = item.lives.at(-1);
    if (last?.to !== null && last?.to !== undefined) {
      const doneAt = Math.max(last.to, at);
      const done = steps.get(doneAt) ?? { added: 0, done: 0 };
      done.done += 1;
      steps.set(doneAt, done);
    }
  }
  let added = 0;
  let done = 0;
  const issueSeries = [...steps]
    .sort((a, b) => a[0] - b[0])
    .map(([at, step]) => {
      added += step.added;
      done += step.done;
      return { at: iso(at), added, done };
    });

  // The longest waits; an ask an agent withdrew did not wait for an answer, and a draft waits on
  // no one but its author: the lanes show both.
  const waits = longestWaits(
    order.map((item) => ({
      key: item.record.key,
      lifetimes: item.lives,
      waits: item.waits.filter((wait) => wait.ended !== withdrawn && wait.state !== "draft"),
    })),
    now,
    10
  );

  return {
    issue: {
      key: top.key,
      title: top.title,
      status: top.status,
      href: top.ref.href,
      createdAt: iso(top.createdAt),
      closedAt: closed === null ? null : iso(closed),
      owner,
    },
    readAt: iso(now),
    refresh: null,
    workHours,
    summary,
    causes,
    milestones,
    hours,
    facts,
    all: {
      ...toRow(
        rootBuilt,
        { spans: allSpans, work: allWork, waits: [] },
        [],
        { presence: presenceOf([...timesOf.keys()], rootBuilt.lives), unattributed: [] },
        []
      ),
      key: `${top.key}-all`,
      title: "All of it",
      depth: 0,
    },
    rows: order.map((item) =>
      toRow(
        item,
        { spans: item.spans, work: item.workSpans, waits: clipped(item.waits, item.lives, now) },
        item.marks,
        {
          presence: presenceOf(homed(item.record.key), item.lives),
          unattributed: item === rootBuilt ? unattributed : [],
        },
        item.record.claims
      )
    ),
    waits: waits.map((item) => ({
      state: item.state as History["waits"][number]["state"],
      key: item.key,
      what: item.what,
      subject: item.subject,
      who: item.who,
      ended: item.ended ?? null,
      from: iso(item.from),
      to: iso(item.to ?? now),
      open: item.open,
      ms: item.ms,
      ref: item.ref,
    })),
    scope: {
      issues: issueSeries,
      spec: spec.map((version) => ({
        at: iso(version.at),
        number: version.number,
        afterApproval: firstApproval !== null && version.at > firstApproval,
      })),
      firstApproval: firstApproval === null ? null : iso(firstApproval),
      unmerged: unmerged.map((found) => ({
        at: iso(pullEnd(found) ?? now),
        label: found.id,
        title: found.node?.title ?? found.id,
        href: found.url,
      })),
    },
    unknowns: [
      // Agent hours come only from a measurement read with the records; without one, or when
      // the reader already said why it was not read, they are unknown.
      ...(hours !== null || unknowns.some((item) => item.what === "Agent working hours")
        ? []
        : [
            {
              what: "Agent working hours",
              reason:
                "Not read: no measurement of agent hours was read with these records, and Dispatch and GitHub do not record them.",
            },
          ]),
      // Sessions that claimed none of the issues are drawn on the issue's own row, so they are
      // not among what the page does not show.
      ...unknowns,
      ...order
        .filter((item) => item.record.unread !== undefined)
        .map((item) => ({
          what: `Issue ${item.record.key}`,
          reason: `${item.record.unread}; its ${item.openMs >= day ? `${tenths(item.openMs)} days` : `${Math.max(1, Math.round(item.openMs / hour))} hours`} open show as not known.`,
        })),
      ...order
        .filter((item) => item.record.unread === undefined)
        .flatMap((item) =>
          item.record.pulls
            .filter((link) => link.linkedAt === null && pulls.get(link.id)?.node)
            .map((link) => ({
              what: `Pull request ${link.id} on ${item.record.key}`,
              reason:
                "The issue's records do not show when it named this pull request, so its waits there are not counted.",
            }))
        ),
      ...links
        .filter((found) => found.node === null)
        .map((found) => ({
          what: `Pull request ${found.id}`,
          reason: notAPull(found.error)
            ? `GitHub says it is not a pull request (${found.error}); it adds no time to the bars.`
            : `GitHub did not return it (${found.error}); its time shows as not known.`,
        })),
      ...pushesUnknown,
    ],
  };
}
