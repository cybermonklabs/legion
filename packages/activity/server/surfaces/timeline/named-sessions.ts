import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import type { NamedSessionEvidence, NamedSessions } from "../../../shared/timeline";
import type { Migration } from "../../model";
import { type RefreshStep, readFailureCause, surfacePreparation } from "../../model/surface-steps";
import { transcriptCoverage, verifiedWorkCoverage } from "../../model/work-sums";
import { type Bindings, iso, type SelectionRead } from "../../selection";
import {
  type CommitSessionReader,
  type CommitSessions,
  changedNamedMergeReceipts,
  changedNamedTranscripts,
  type NamedCommit,
  type NamedCut,
  type NamedDispatchEvent,
  type NamedHostLoad,
  type NamedPull,
  type NamedTranscript,
  readDispatchNamedEvents,
  readNamedHostLoads,
  readNamedMergeAuthority,
  readNamedMergeReceipts,
  readNamedTranscripts,
} from "../../sources/named-sessions";
import { type StoreReader, visibleSince } from "../../sources/store";
import { keepsRecordedVisibility, recordVisibleProjects } from "../../sources/visibility";

const surface = "timeline named sessions";
const parts = 512;
const noMergeIdentity = "The store did not prove the exact merged commit at this observation.";
const noGithub = "The GitHub commit connection has no configured Activity credential.";
const noMask = "The public Dispatch source cannot prove which authors or claimants were omitted.";
const noPreparation = "Named session evidence has not been prepared for this observation.";
const noClaim = "No verified claim overlaps the selected window and the committed session.";

export const namedSessionMigrations: readonly Migration[] = [
  {
    id: "timeline-named-sessions.001",
    sql: `CREATE TABLE timeline_named_publication (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL,
    projects TEXT, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, issue_keys TEXT NOT NULL,
    dispatch_readable INTEGER NOT NULL CHECK (dispatch_readable IN (0, 1)),
    dispatch_has_mask INTEGER NOT NULL CHECK (dispatch_has_mask IN (0, 1)),
    dispatch_reason TEXT, merge_authority TEXT, merge_reason TEXT, transcript_reason TEXT, host_loads TEXT NOT NULL
  ) STRICT;
  CREATE TABLE timeline_named_dispatch (
    issue_key TEXT NOT NULL, event_id TEXT NOT NULL, at INTEGER NOT NULL, row TEXT NOT NULL,
    PRIMARY KEY (issue_key, event_id)
  ) WITHOUT ROWID, STRICT;
  CREATE TABLE timeline_named_commits (
    repo TEXT NOT NULL, number INTEGER NOT NULL, revision TEXT NOT NULL, row TEXT NOT NULL,
    sessions TEXT, reason TEXT,
    PRIMARY KEY (repo, number, revision)
  ) WITHOUT ROWID, STRICT;
  CREATE TABLE timeline_named_transcripts (
    session_id TEXT PRIMARY KEY, rows TEXT NOT NULL
  ) WITHOUT ROWID, STRICT;`,
  },
  {
    id: "timeline-named-sessions.002",
    sql: `CREATE TABLE timeline_named_hold_enforcement (
    host TEXT PRIMARY KEY, generation_id TEXT NOT NULL, enforced_at TEXT NOT NULL
  ) WITHOUT ROWID, STRICT;`,
  },
];

const publicSession = z.object({
  kind: z.literal("session"),
  id: z.string().uuid(),
  origin: z.object({ machine: z.string().min(1).optional() }).nullish(),
});
const claimActor = z.object({
  kind: z.enum(["session", "user", "system", "role"]),
  id: z.string().min(1),
  origin: z.object({ machine: z.string().min(1).optional() }).nullish(),
});
const claimSide = z.object({
  at: z.string().transform(Date.parse).pipe(z.int()),
  actor: claimActor,
});
const holdConfig = z.array(
  z.object({
    host: z.string().min(1),
    since: z.iso.datetime(),
    reason: z.string().min(1),
    enforcedAt: z.iso.datetime().optional(),
  })
);
export type NamedHostHolds = z.infer<typeof holdConfig>;

export function namedHostHolds(config?: string) {
  if (!config) return [];
  return holdConfig.parse(JSON.parse(config));
}

type Actor = { sessionId: string; host: string | null };
function actor(raw: unknown): Actor | null {
  const parsed = publicSession.safeParse(raw);
  if (!parsed.success) return null;
  return { sessionId: parsed.data.id.toLowerCase(), host: parsed.data.origin?.machine ?? null };
}

type Evidence = { sessionId: string; evidence: NamedSessionEvidence };
type Claim = Actor & { from: number; event: NamedDispatchEvent; verified: boolean };
type CommitResult = { row: NamedCommit; sessions: CommitSessions | null; reason: string | null };
type HostNote = NamedSessions["hosts"][number];
type Checkpoint = {
  generation: string;
  projects: string | null;
  from: number;
  to: number;
  issueKeys: string;
  dispatchReadable: 0 | 1;
  dispatchHasMask: 0 | 1;
  dispatchReason: string | null;
  mergeAuthority: string | null;
  mergeReason: string | null;
  transcriptReason: string | null;
  hostLoads: string;
};

function checkpoint(db: Database) {
  return db
    .query<Checkpoint, []>(`SELECT generation_id AS generation, projects, from_at AS \`from\`,
    to_at AS \`to\`, issue_keys AS issueKeys, dispatch_readable AS dispatchReadable,
    dispatch_has_mask AS dispatchHasMask, dispatch_reason AS dispatchReason, merge_authority AS mergeAuthority,
    merge_reason AS mergeReason,
    transcript_reason AS transcriptReason, host_loads AS hostLoads FROM timeline_named_publication`)
    .get();
}

function eventOrder(a: NamedDispatchEvent, b: NamedDispatchEvent) {
  return a.at - b.at || a.eventId.length - b.eventId.length || a.eventId.localeCompare(b.eventId);
}

function retainedEvents(rows: Iterable<NamedDispatchEvent>, from: number) {
  const recent: NamedDispatchEvent[] = [];
  const prior = new Map<string, NamedDispatchEvent>();
  for (const row of rows) {
    if (row.at >= from) recent.push(row);
    else if (row.kind !== "comment.created") {
      const last = prior.get(row.issueKey);
      if (!last || eventOrder(last, row) < 0) prior.set(row.issueKey, row);
    }
  }
  return [...prior.values(), ...recent];
}

function dispatchEvidence(rows: NamedDispatchEvent[], from: number, to: number) {
  const evidence: Evidence[] = [];
  const active = new Map<string, Claim>();
  const claimReasons = {
    withheld: "The public Dispatch records omit one or more claimants.",
    unverified: "The public Dispatch records cannot verify one or more claim changes.",
  };
  const unknownHolders = new Map<string, keyof typeof claimReasons>();
  let commentsReason: string | null = null;
  let claimsReason: string | null = null;
  let hasIdentityOmission = false;
  const conclude = (current: Claim, end: number, verified: boolean) => {
    const start = Math.max(current.from, from);
    end = Math.min(end, to);
    if (start >= end) return;
    const { issueKey, eventId, writtenAt } = current.event;
    evidence.push({
      sessionId: current.sessionId,
      evidence: {
        kind: "claim",
        issueKey,
        eventId,
        at: iso(current.from),
        observedAt: iso(writtenAt),
        from: iso(start),
        to: iso(end),
        verified: current.verified && verified,
        host: current.host,
      },
    });
  };
  for (const row of rows.sort(eventOrder)) {
    const { issueKey, eventId, writtenAt, at, withheld } = row;
    if (at >= to) continue;
    const content = JSON.parse(row.payload) as Record<string, unknown>;
    if (row.kind === "comment.created") {
      if (at < from) continue;
      if (withheld.includes("actor") || withheld.includes("payload.author")) {
        commentsReason = "The public Dispatch records omit one or more comment authors.";
        hasIdentityOmission = true;
        continue;
      }
      if (row.actorKind !== "session") continue;
      const author = actor(content.author);
      if (!author || author.sessionId !== row.actorId.toLowerCase()) {
        commentsReason = "The public Dispatch records cannot confirm one or more comment authors.";
        continue;
      }
      const commentId = withheld.includes("payload.id")
        ? null
        : z.string().min(1).safeParse(content.id);
      evidence.push({
        sessionId: author.sessionId,
        evidence: {
          kind: "comment",
          issueKey,
          eventId,
          at: iso(at),
          observedAt: iso(writtenAt),
          host: author.host,
          href: commentId?.success
            ? `dispatch://${issueKey}/comment/${encodeURIComponent(commentId.data)}`
            : null,
        },
      });
      continue;
    }
    const old = active.get(issueKey);
    const currentCut = withheld.includes("payload.claim");
    const previousCut = withheld.includes("payload.previous_claim");
    const prior = previousCut ? undefined : claimSide.safeParse(content.previous_claim).data;
    const next = currentCut ? undefined : claimSide.safeParse(content.claim).data;
    const released = row.kind === "issue.released" || row.kind === "issue.unclaimed";
    const replaced = row.kind === "issue.claimed";
    const closed = row.kind === "issue.closed";
    const initial =
      replaced && content.reason === "claimed" && !withheld.includes("payload.reason");
    const endpoint =
      (closed || released || replaced) && (!replaced || next !== undefined || currentCut);
    const hasActivePredecessor = old !== undefined && old.from <= at;
    const priorMatches =
      prior === undefined ||
      old === undefined ||
      (prior.at === old.from && actor(prior.actor)?.sessionId === old.sessionId);
    const complete = (initial || closed || prior !== undefined || previousCut) && priorMatches;
    const unknownHolder = unknownHolders.get(issueKey);
    if (at > from && unknownHolder !== undefined) {
      claimsReason ??= claimReasons[unknownHolder];
      hasIdentityOmission ||= unknownHolder === "withheld";
    }
    if (endpoint) unknownHolders.delete(issueKey);
    if (replaced && next === undefined) {
      unknownHolders.set(issueKey, currentCut ? "withheld" : "unverified");
    }
    if (at < from && released && !complete) unknownHolders.set(issueKey, "unverified");
    const claimantWithheld = currentCut || previousCut;
    if ((!complete || claimantWithheld || !endpoint) && at >= from) {
      claimsReason = claimantWithheld ? claimReasons.withheld : claimReasons.unverified;
      hasIdentityOmission ||= claimantWithheld;
    }
    if (old) conclude(old, at, endpoint && complete);
    else if (prior !== undefined && prior.at < at) {
      const predecessor = actor(prior.actor);
      if (predecessor)
        conclude({ ...predecessor, from: prior.at, event: row, verified: true }, at, endpoint);
    }
    active.delete(issueKey);
    if (replaced && next !== undefined) {
      const holder = actor(next.actor);
      if (holder) {
        if (next.at > at || (initial && hasActivePredecessor)) {
          claimsReason = claimReasons.unverified;
        }
        active.set(issueKey, { ...holder, from: next.at, event: row, verified: next.at <= at });
      }
    }
  }
  for (const current of active.values()) conclude(current, to, true);
  for (const reason of unknownHolders.values()) {
    claimsReason ??= claimReasons[reason];
    hasIdentityOmission ||= reason === "withheld";
  }
  return { evidence, commentsReason, claimsReason, hasIdentityOmission };
}

function commitKey(row: NamedCommit) {
  return JSON.stringify([row.repo, row.number, row.revision, row.nativeAt]);
}

function pullKey(pull: NamedPull) {
  return JSON.stringify([pull.repo, pull.number]);
}

type MergeAuthority = { repos: string[]; credits: [string, string][] };

async function currentMergeAuthority(
  store: StoreReader,
  bounds: NamedCut,
  projects: readonly string[] | null,
  signal: AbortSignal
): Promise<MergeAuthority> {
  const rows = await readNamedMergeAuthority(store, bounds, projects, signal);
  const repos: string[] = [];
  const credits = new Map<string, string[]>();
  for (const row of rows) {
    if (row.kind === "repo") repos.push(row.repo);
    else {
      const key = pullKey(row);
      const fact = JSON.stringify([row.issueKey, row.nativeAt]);
      const grouped = credits.get(key);
      if (grouped) grouped.push(fact);
      else credits.set(key, [fact]);
    }
  }
  return {
    repos: [...new Set(repos)].sort(),
    credits: [...credits].map(([key, values]) => [key, JSON.stringify(values.sort())]),
  };
}

async function retainedMergeReceipts(
  db: Database,
  store: StoreReader,
  bounds: NamedCut,
  projects: readonly string[] | null,
  signal: AbortSignal,
  current: MergeAuthority,
  kept: MergeAuthority,
  since: number,
  previousTo: number
) {
  const existing = db.query<{ row: string }, []>("SELECT row FROM timeline_named_commits").all();
  const rows = new Map<string, NamedCommit>();
  for (const { row } of existing) {
    const receipt: NamedCommit = JSON.parse(row);
    if (receipt.nativeAt >= bounds.from && receipt.nativeAt < bounds.to)
      rows.set(pullKey(receipt), receipt);
  }
  const changed = new Map(
    (await changedNamedMergeReceipts(store, bounds, since, previousTo, signal)).map((key) => [
      pullKey(key),
      key,
    ])
  );
  const before = new Map(kept.credits);
  const now = new Map(current.credits);
  for (const key of new Set([...before.keys(), ...now.keys()])) {
    if (before.get(key) === now.get(key)) continue;
    const [repo, number]: [string, number] = JSON.parse(key);
    changed.set(key, { repo, number });
  }
  const keys = [...changed.values()];
  for (const key of changed.keys()) rows.delete(key);
  for (let start = 0; start < keys.length; start += parts) {
    const receipts = await readNamedMergeReceipts(
      store,
      bounds,
      projects,
      signal,
      keys.slice(start, start + parts)
    );
    for (const receipt of receipts) rows.set(pullKey(receipt), receipt);
  }
  return [...rows.values()];
}

async function readCommitEvidence(
  db: Database,
  rows: NamedCommit[],
  read: CommitSessionReader | undefined,
  signal: AbortSignal
) {
  if (read === undefined) {
    return rows.map(
      (row): CommitResult => ({
        row,
        sessions: null,
        reason: row.revision ? noGithub : noMergeIdentity,
      })
    );
  }
  const kept = db
    .query<{ row: string; sessions: string | null }, []>(
      "SELECT row, sessions FROM timeline_named_commits WHERE sessions IS NOT NULL"
    )
    .all();
  const committed = new Map(
    kept.map(({ row, sessions }) => [
      commitKey(JSON.parse(row)),
      JSON.parse(sessions ?? "[]") as CommitSessions,
    ])
  );
  const upcoming = rows.values();
  const results: CommitResult[] = [];
  await Promise.all(
    Array.from({ length: Math.min(6, rows.length) }, async () => {
      for (const row of upcoming) {
        const cached = committed.get(commitKey(row));
        if (cached) results.push({ row, sessions: cached, reason: null });
        else if (!row.revision) results.push({ row, sessions: null, reason: noMergeIdentity });
        else {
          try {
            results.push({ row, sessions: await read(row, signal), reason: null });
          } catch (error) {
            results.push({
              row,
              sessions: null,
              reason: signal.aborted
                ? "GitHub did not finish the merged commit connection in this refresh."
                : error instanceof Error && error.message.startsWith("GitHub")
                  ? error.message
                  : "Activity could not read the authorized GitHub commit connection.",
            });
          }
        }
      }
    })
  );
  return results;
}

function mergeEvidence(
  results: readonly CommitResult[],
  from: number,
  to: number,
  selected?: Set<string>
) {
  const evidence: Evidence[] = [];
  let reason: string | null = null;
  for (const { row, sessions, reason: failure } of results) {
    if (row.nativeAt < from || row.nativeAt >= to) continue;
    for (const issueKey of row.issueKeys) {
      if (selected && !selected.has(issueKey)) continue;
      const issueRelation =
        row.creditedIssueKeys === undefined
          ? "unverified"
          : row.creditedIssueKeys.includes(issueKey)
            ? "credited"
            : "titleMention";
      reason ??= failure;
      for (const { sessionId, revision } of sessions ?? []) {
        evidence.push({
          sessionId,
          evidence: {
            kind: "mergedCommit",
            issueKey,
            issueRelation,
            repo: row.repo,
            number: row.number,
            revision,
            at: iso(row.nativeAt),
            observedAt: iso(row.observedAt),
          },
        });
      }
    }
  }
  return { evidence, reason };
}

export function namedSessionRefresh(
  store: StoreReader,
  readCommits: CommitSessionReader | undefined,
  holds: NamedHostHolds
): RefreshStep {
  return {
    surface,
    async prepare(cut, signal, context) {
      const { db, last } = context;
      const observedAt = cut.observedAt ?? cut.to;
      const bounds = { from: cut.from, to: cut.to, observedAt };
      const visible = context.generation.visibleProjects?.() ?? null;
      const issueKeys = cut.issueKeys ?? [];
      const issueKeyText = JSON.stringify([...issueKeys].sort());
      const prior = checkpoint(db);
      const lastObservedAt = last?.observedAt ?? null;
      const resume =
        !context.resetCheckpoint &&
        prior !== null &&
        prior.generation === last?.generation &&
        lastObservedAt !== null &&
        lastObservedAt <= observedAt &&
        prior.from <= cut.from &&
        prior.to <= cut.to &&
        prior.issueKeys === issueKeyText &&
        keepsRecordedVisibility(prior.projects, visible);
      const since = resume && lastObservedAt !== null ? visibleSince(lastObservedAt) : null;
      const retained = new Map<string, NamedDispatchEvent>();
      let dispatchReadable = false;
      let dispatchHasMask = false;
      let dispatchReason: string | null = null;
      try {
        if (resume)
          for (const { row } of db
            .query<{ row: string }, []>("SELECT row FROM timeline_named_dispatch")
            .all()) {
            const event: NamedDispatchEvent = JSON.parse(row);
            retained.set(JSON.stringify([event.issueKey, event.eventId]), event);
          }
        const answer = await readDispatchNamedEvents(
          store,
          {
            ...bounds,
            since: prior?.dispatchReadable === 1 ? since : null,
            previousTo: resume ? prior.to : cut.from,
            projects: visible,
            issueKeys,
            previousMaskAvailable: prior?.dispatchHasMask === 1,
          },
          signal
        );
        if (!answer.incremental) retained.clear();
        for (const event of answer.rows) {
          if (
            event.at >= cut.to ||
            event.writtenAt >= observedAt ||
            (visible && !visible.includes(event.project))
          )
            continue;
          if (issueKeys.length > 0 && !issueKeys.includes(event.issueKey)) continue;
          const key = JSON.stringify([event.issueKey, event.eventId]);
          const kept = retained.get(key);
          if (kept === undefined || event.writtenAt >= kept.writtenAt) retained.set(key, event);
        }
        dispatchReadable = true;
        dispatchHasMask = answer.maskAvailable;
        if (!answer.maskAvailable) dispatchReason = noMask;
      } catch (error) {
        signal.throwIfAborted();
        retained.clear();
        dispatchReason = `Activity could not read public Dispatch authors and claims because ${readFailureCause(error)}.`;
      }
      const events = retainedEvents(retained.values(), cut.from);
      let commits: CommitResult[] = [];
      let mergeAuthority: string | null = null;
      let mergeReason = readCommits ? null : noGithub;
      try {
        const authority = await currentMergeAuthority(store, bounds, visible, signal);
        const kept: MergeAuthority | null =
          since !== null && prior?.mergeAuthority != null ? JSON.parse(prior.mergeAuthority) : null;
        const receipts =
          kept !== null &&
          since !== null &&
          prior !== null &&
          JSON.stringify(kept.repos) === JSON.stringify(authority.repos)
            ? await retainedMergeReceipts(
                db,
                store,
                bounds,
                visible,
                signal,
                authority,
                kept,
                since,
                prior.to
              )
            : await readNamedMergeReceipts(store, bounds, visible, signal);
        const remaining = Math.max(1, context.budgetEndsAt - Date.now() - 20_000);
        commits = await readCommitEvidence(
          db,
          receipts.filter(
            (row) =>
              row.observedAt < observedAt && row.nativeAt >= cut.from && row.nativeAt < cut.to
          ),
          readCommits,
          AbortSignal.any([signal, AbortSignal.timeout(remaining)])
        );
        mergeAuthority = JSON.stringify(authority);
      } catch (error) {
        signal.throwIfAborted();
        mergeReason = `Activity could not verify public pull request merge receipts because ${readFailureCause(error)}.`;
      }
      const candidates = [
        ...dispatchEvidence(events, cut.from, cut.to).evidence,
        ...mergeEvidence(commits, cut.from, cut.to).evidence,
      ];
      const ids = [...new Set(candidates.map(({ sessionId }) => sessionId))];
      const priorTranscripts =
        since === null
          ? new Map<string, NamedTranscript[]>()
          : new Map(
              db
                .query<{ sessionId: string; rows: string }, []>(
                  "SELECT session_id AS sessionId, rows FROM timeline_named_transcripts"
                )
                .all()
                .map(({ sessionId, rows }) => [sessionId, JSON.parse(rows) as NamedTranscript[]])
            );
      const transcripts = new Map<string, NamedTranscript[]>();
      let transcriptReason: string | null = null;
      for (let start = 0; start < ids.length; start += parts) {
        const page = ids.slice(start, start + parts);
        try {
          const known = page.filter((id) => priorTranscripts.has(id));
          const changed =
            since === null || known.length === 0
              ? new Set<string>()
              : new Set(
                  (await changedNamedTranscripts(store, known, since, observedAt, signal)).map(
                    ({ sessionId }) => sessionId
                  )
                );
          const keys = page.filter((id) => !priorTranscripts.has(id) || changed.has(id));
          const requested = new Map(keys.map((id) => [id, [] as NamedTranscript[]]));
          if (keys.length > 0) {
            for (const row of await readNamedTranscripts(store, keys, observedAt, signal)) {
              requested.get(row.sessionId)?.push(row);
            }
          }
          for (const id of page) {
            const rows = requested.get(id) ?? priorTranscripts.get(id);
            if (rows !== undefined) transcripts.set(id, rows);
          }
        } catch (error) {
          signal.throwIfAborted();
          transcriptReason = `Activity could not check some named session transcripts because ${readFailureCause(error)}.`;
        }
      }
      const hosts = new Set<string>();
      for (const { evidence } of candidates)
        if ("host" in evidence && evidence.host) hosts.add(evidence.host);
      for (const rows of transcripts.values()) for (const row of rows) hosts.add(row.host);
      const loads = new Map<string, NamedHostLoad>();
      let loadsReason: string | null = null;
      if (hosts.size > 0)
        try {
          for (const row of await readNamedHostLoads(store, [...hosts], observedAt, signal))
            loads.set(row.host, row);
        } catch (error) {
          signal.throwIfAborted();
          loadsReason = `Activity could not check the host load because ${readFailureCause(error)}.`;
        }
      const previousNotes = resume
        ? new Map((JSON.parse(prior.hostLoads) as HostNote[]).map((note) => [note.host, note]))
        : new Map<string, HostNote>();
      const holdEnforcement = new Map<string, string>();
      const loadNotes = [...hosts].flatMap((host): HostNote[] => {
        const load = loads.get(host);
        const hold = holds.find(
          (held) => held.host === host && Date.parse(held.since) < observedAt
        );
        const through = load?.loadedAt == null ? null : iso(load.loadedAt);
        if (hold) {
          if (hold.enforcedAt !== undefined && Date.parse(hold.enforcedAt) < observedAt)
            holdEnforcement.set(host, hold.enforcedAt);
          return [{ host, through, state: "held", since: hold.since, reason: hold.reason }];
        }
        if (load?.heldSince != null)
          return [
            {
              host,
              through,
              state: "held",
              since: iso(load.heldSince),
              reason: "A transcript load has not committed.",
            },
          ];
        if (through === null) {
          const previous = previousNotes.get(host);
          return [
            {
              host,
              through,
              state: "unread",
              since: previous?.state === "unread" ? previous.since : iso(observedAt),
              reason:
                loadsReason ?? "The store has no committed load for this host at the observation.",
            },
          ];
        }
        return [];
      });
      return (writer, generation) => {
        writer.exec(
          `DELETE FROM timeline_named_dispatch; DELETE FROM timeline_named_commits;
          DELETE FROM timeline_named_transcripts; DELETE FROM timeline_named_hold_enforcement;`
        );
        const eventInsert = writer.prepare("INSERT INTO timeline_named_dispatch VALUES (?,?,?,?)");
        for (const row of events)
          eventInsert.run(row.issueKey, row.eventId, row.at, JSON.stringify(row));
        const commitInsert = writer.prepare(
          "INSERT INTO timeline_named_commits VALUES (?,?,?,?,?,?)"
        );
        for (const { row, sessions, reason } of commits)
          commitInsert.run(
            row.repo,
            row.number,
            row.revision,
            JSON.stringify(row),
            sessions === null ? null : JSON.stringify(sessions),
            reason
          );
        const transcriptInsert = writer.prepare(
          "INSERT INTO timeline_named_transcripts VALUES (?,?)"
        );
        for (const [id, rows] of transcripts) transcriptInsert.run(id, JSON.stringify(rows));
        const enforcementInsert = writer.prepare(
          "INSERT INTO timeline_named_hold_enforcement VALUES (?,?,?)"
        );
        for (const [host, enforcedAt] of holdEnforcement)
          enforcementInsert.run(host, generation, enforcedAt);
        writer.run(
          "INSERT OR REPLACE INTO timeline_named_publication VALUES (1,?,?,?,?,?,?,?,?,?,?,?,?)",
          [
            generation,
            recordVisibleProjects(visible),
            cut.from,
            cut.to,
            issueKeyText,
            Number(dispatchReadable),
            Number(dispatchHasMask),
            dispatchReason,
            mergeAuthority,
            mergeReason,
            transcriptReason,
            JSON.stringify(loadNotes),
          ]
        );
        return undefined;
      };
    },
  };
}

type NamedWork = Pick<
  NamedSessions["rows"][number]["ownWork"][number],
  "timeByPart" | "partialWorkSessions"
>;
type ReadWork = (
  periods: readonly { host: string; sessionId: string; from: number; to: number }[]
) => ReadonlyMap<string, NamedWork>;

type NamedSessionRead = { namedSessions: NamedSessions; holdCoverage: Coverage[] };

function empty(
  reason: string,
  membershipReason: string | null,
  scopeReason: string | null
): NamedSessionRead {
  const source = { readable: false, reason };
  return {
    namedSessions: {
      named: null,
      absentFromActivity: null,
      withoutCommittedTranscript: null,
      membershipReason,
      scopeReason,
      sources: {
        dispatchClaims: source,
        dispatchComments: source,
        mergedCommits: source,
        transcripts: source,
      },
      hosts: [],
      rows: [],
    },
    holdCoverage: [],
  };
}

export function readNamedSessions(
  db: Database,
  selection: SelectionRead,
  population: { sql: string; bindings: Bindings },
  readWork: ReadWork,
  membershipReason: string | null,
  visibilityHeld: boolean
): NamedSessionRead | undefined {
  const { receipt, from, to, scoped, bindings } = selection;
  const tree = receipt.coverage.find(({ source }) => source === "issue tree");
  const roots = receipt.scope.kind === "roots";
  const treeIncomplete = tree?.state !== "complete" && (roots || tree !== undefined);
  const scopeReason = treeIncomplete
    ? (tree?.detail ?? "Activity cannot verify the full selected issue tree.")
    : null;
  const preparation = surfacePreparation(db, surface);
  if (preparation === null) return undefined;
  if (preparation.generation !== receipt.generation)
    return empty(noPreparation, membershipReason, scopeReason);
  const published = checkpoint(db);
  if (published?.generation !== receipt.generation || from < published.from || to > published.to)
    return empty(noPreparation, membershipReason, scopeReason);
  const keys = db
    .query<{ issueKey: string }, Bindings>(
      `WITH ${scoped} SELECT issue_key AS issueKey FROM scoped`
    )
    .all(bindings)
    .map(({ issueKey }) => issueKey);
  if (visibilityHeld) {
    return empty(
      "Activity cannot prove public visibility for the selected issue records.",
      membershipReason,
      scopeReason
    );
  }
  const selected = new Set(keys);
  const recorded = new Set<string>(JSON.parse(published.issueKeys));
  if (recorded.size > 0 && keys.some((key) => !recorded.has(key)))
    return empty(noPreparation, membershipReason, scopeReason);
  const events = db
    .query<{ row: string }, [string, number]>(`SELECT row FROM timeline_named_dispatch
    WHERE issue_key IN (SELECT value FROM json_each(?1)) AND at < ?2`)
    .all(JSON.stringify(keys), to)
    .map(({ row }) => JSON.parse(row) as NamedDispatchEvent);
  const dispatch = dispatchEvidence(events, from, to);
  const commits = db
    .query<{ row: string; sessions: string | null; reason: string | null }, []>(
      "SELECT row, sessions, reason FROM timeline_named_commits"
    )
    .all()
    .map(
      ({ row, sessions, reason }): CommitResult => ({
        row: JSON.parse(row),
        sessions: sessions === null ? null : JSON.parse(sessions),
        reason,
      })
    );
  const merge = mergeEvidence(commits, from, to, selected);
  const dispatchReadable = published.dispatchReadable === 1;
  const mergeReason = merge.reason ?? published.mergeReason;
  const sources = {
    dispatchComments: {
      readable: dispatchReadable,
      reason: dispatch.commentsReason ?? published.dispatchReason,
    },
    dispatchClaims: {
      readable: dispatchReadable,
      reason: dispatch.claimsReason ?? published.dispatchReason,
    },
    mergedCommits: { readable: mergeReason === null, reason: mergeReason },
    transcripts: { readable: true, reason: null as string | null },
  };
  const named = new Map<string, NamedSessionEvidence[]>();
  for (const { sessionId, evidence } of [...dispatch.evidence, ...merge.evidence]) {
    const list = named.get(sessionId);
    if (list) list.push(evidence);
    else named.set(sessionId, [evidence]);
  }
  const ids = JSON.stringify([...named.keys()]);
  const matches =
    named.size === 0
      ? []
      : db
          .query<{ sessionId: string; host: string }, Bindings>(`
    WITH ${scoped}, population AS (${population.sql})
    SELECT DISTINCT host, session_id AS sessionId FROM population
    WHERE from_at < $to AND to_at > $from AND session_id IN (SELECT value FROM json_each($namedSessions))
  `)
          .all({ ...population.bindings, namedSessions: ids });
  const activityHosts = new Map<string, string[]>();
  for (const { sessionId, host } of matches) {
    const hosts = activityHosts.get(sessionId);
    if (hosts) hosts.push(host);
    else activityHosts.set(sessionId, [host]);
  }
  const transcripts = new Map(
    db
      .query<{ sessionId: string; rows: string }, [string]>(
        "SELECT session_id AS sessionId, rows FROM timeline_named_transcripts WHERE session_id IN (SELECT value FROM json_each(?))"
      )
      .all(ids)
      .map(({ sessionId, rows }) => [sessionId, JSON.parse(rows) as NamedTranscript[]])
  );
  const committed = [...transcripts.values()]
    .flat()
    .filter((row) => row.state === "exact" || row.state === "approximate");
  const ownPeriods = committed.flatMap((row) =>
    row.from === null || row.to === null || row.from >= to || row.to <= from
      ? []
      : [{ ...row, from: row.from, to: row.to }]
  );
  const own = readWork(ownPeriods);
  const ambiguousIdentity = "The session ID matches more than one recorded host.";
  const hosts = new Set<string>();
  const rows = [...named]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([sessionId, evidence]): NamedSessions["rows"][number] => {
      const namedHosts = new Set(
        evidence.flatMap((row) => ("host" in row && row.host !== null ? [row.host] : []))
      );
      const linked = activityHosts.get(sessionId) ?? [];
      const imported = transcripts.get(sessionId);
      const recordedHosts = new Set([...linked, ...(imported?.map(({ host }) => host) ?? [])]);
      const matchingHosts = [...recordedHosts].filter((host) => namedHosts.has(host));
      const corroboratingHost = matchingHosts.length === 1 ? matchingHosts[0] : undefined;
      const ambiguous = recordedHosts.size > 1 && corroboratingHost === undefined;
      const acceptsHost = (host: string) =>
        corroboratingHost === undefined || host === corroboratingHost;
      const linkedHosts = linked.filter(acceptsHost);
      const sessionTranscripts = imported?.filter(({ host }) => acceptsHost(host));
      const found =
        sessionTranscripts?.filter(({ state }) => state === "exact" || state === "approximate") ??
        [];
      for (const row of sessionTranscripts ?? []) hosts.add(row.host);
      for (const host of namedHosts) hosts.add(host);
      const unverified =
        sessionTranscripts === undefined ||
        sessionTranscripts.some(({ state }) => state === "replaced" || state === "rowless");
      const transcript = ambiguous
        ? "unverified"
        : found.length > 0
          ? "committed"
          : unverified
            ? "unverified"
            : "missing";
      const transcriptReason = ambiguous
        ? ambiguousIdentity
        : transcript === "committed"
          ? null
          : sessionTranscripts === undefined
            ? (published.transcriptReason ??
              "Activity did not obtain a committed transcript answer for this session.")
            : sessionTranscripts.some(({ state }) => state === "replaced")
              ? "A later batch replaced the row, so the store cannot verify the earlier transcript."
              : sessionTranscripts.length > 0
                ? "A committed batch names this session, but the store retained no committed session row."
                : "The store has no session row in a batch committed before the observation.";
      const ownWork = found.map(({ host, from: startedAt, to: endedAt }) => {
        const work = own.get(JSON.stringify([host, sessionId]));
        return {
          host,
          startedAt: startedAt === null ? null : iso(startedAt),
          endedAt: endedAt === null ? null : iso(endedAt),
          timeByPart: work?.timeByPart ?? null,
          partialWorkSessions: work?.partialWorkSessions ?? 1,
        };
      });
      const sessionPeriods = ownPeriods.filter(
        (period) => period.sessionId === sessionId && acceptsHost(period.host)
      );
      const issueAttribution = [...new Set(evidence.map(({ issueKey }) => issueKey))].map(
        (issueKey) => {
          const claims = evidence.filter(
            (row) => row.issueKey === issueKey && row.kind === "claim" && row.verified
          );
          const verified = claims.flatMap((row) => {
            if (row.kind !== "claim") return [];
            return sessionPeriods.flatMap((period) => {
              if (
                (row.host !== null && period.host !== row.host) ||
                (row.host === null && found.length !== 1)
              )
                return [];
              const from = Math.max(period.from, Date.parse(row.from));
              const to = Math.min(period.to, Date.parse(row.to));
              return from < to ? [{ ...period, from, to }] : [];
            });
          });
          const active =
            !ambiguous &&
            membershipReason === null &&
            verified.length > 0 &&
            sources.dispatchClaims.reason === null
              ? [...readWork(verified).values()]
              : [];
          const available =
            active.length > 0 &&
            active.every(({ timeByPart }) => timeByPart !== null) &&
            db
              .query<{ uncovered: number }, [string]>(`
          WITH ${verifiedWorkCoverage}, ${transcriptCoverage}
          SELECT count(*) AS uncovered
          FROM json_each(?) p WHERE NOT EXISTS (
            SELECT 1 FROM verified_work_coverage w JOIN transcript_coverage t USING (host)
            WHERE w.host = p.value ->> '$.host' AND w.session_id = p.value ->> '$.sessionId'
              AND w.recovery_unavailable = 0
              AND w.complete_through >= p.value ->> '$.to'
              AND t.transcript_through >= p.value ->> '$.to'
              AND (w.retained_from IS NULL OR w.retained_from <= p.value ->> '$.from')
              AND (w.retained_to IS NULL OR w.retained_to >= p.value ->> '$.to')
          )
        `)
              .get(JSON.stringify(verified))?.uncovered === 0;
          const roles = available
            ? db
                .query<{ role: string | null }, [string, string, string]>(`
            SELECT DISTINCT role FROM memberships WHERE issue_key = ?1 AND session_id = ?2
              AND host IN (SELECT value FROM json_each(?3))
          `)
                .all(issueKey, sessionId, JSON.stringify(verified.map(({ host }) => host)))
            : [];
          const role = roles.length === 1 ? (roles[0]?.role ?? null) : null;
          return {
            issueKey,
            activeMs: available
              ? active.reduce((sum, row) => sum + (row.timeByPart?.work ?? 0), 0)
              : null,
            usd: null,
            role,
            reason:
              membershipReason ??
              sources.dispatchClaims.reason ??
              (ambiguous ? ambiguousIdentity : null) ??
              (verified.length === 0
                ? noClaim
                : !available
                  ? "The session's measured work does not cover the verified claim period."
                  : role === null
                    ? "Cost and role attribution are not certified for this claim period."
                    : "The store has no certified cost for this claim period."),
          };
        }
      );
      const inActivity = ambiguous ? null : linkedHosts.length > 0;
      return {
        sessionId,
        inActivity,
        activityReason: ambiguous
          ? ambiguousIdentity
          : inActivity
            ? null
            : "Activity has no selected membership for this session in the window.",
        transcript,
        transcriptReason,
        evidence,
        ownWork,
        issueAttribution,
      };
    });
  const observed =
    !(roots && treeIncomplete) &&
    dispatchReadable &&
    !dispatch.hasIdentityOmission &&
    sources.mergedCommits.readable &&
    (rows.length > 0 ||
      (sources.dispatchClaims.reason === null && sources.dispatchComments.reason === null));
  const absent = rows.filter(({ inActivity }) => inActivity === false);
  const activityUnknown = rows.some(({ inActivity }) => inActivity === null);
  const transcriptUnknown = absent.some(({ transcript }) => transcript === "unverified");
  if (transcriptUnknown) {
    sources.transcripts = {
      readable: false,
      reason:
        published.transcriptReason ??
        "The store cannot establish the committed transcript status of some named sessions.",
    };
  }
  const notes = (JSON.parse(published.hostLoads) as HostNote[]).filter(({ host }) =>
    hosts.has(host)
  );
  const holdCoverage: Coverage[] = [];
  if (
    notes.some(({ state }) => state === "held") &&
    db.query("SELECT 1 FROM sqlite_schema WHERE name = 'timeline_named_hold_enforcement'").get()
  ) {
    const markers = db
      .query<{ host: string; enforcedAt: string }, [string]>(
        `SELECT host, enforced_at AS enforcedAt
         FROM timeline_named_hold_enforcement WHERE generation_id = ?`
      )
      .all(receipt.generation);
    const enforcedByHost = new Map(markers.map(({ host, enforcedAt }) => [host, enforcedAt]));
    for (const { host, through } of notes) {
      const enforcedAt = enforcedByHost.get(host);
      if (enforcedAt !== undefined)
        holdCoverage.push({
          source: "named session transcript holds",
          host,
          through,
          state: "partial",
          detail: `Transcript hold enforced at ${enforcedAt}.`,
        });
    }
  }
  return {
    namedSessions: {
      named: observed ? rows.length : null,
      absentFromActivity: observed && !activityUnknown ? absent.length : null,
      withoutCommittedTranscript:
        observed && !activityUnknown && sources.transcripts.readable
          ? absent.filter(({ transcript }) => transcript === "missing").length
          : null,
      membershipReason,
      ...(activityUnknown && { activityComparisonReason: ambiguousIdentity }),
      scopeReason,
      sources,
      hosts: notes,
      rows,
    },
    holdCoverage,
  };
}
