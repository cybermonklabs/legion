import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, type Page, pageSize, timestampSchema } from "../../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../../http";
import type { ReadModel } from "../../../model";
import { cursorParameter, identifier, param } from "../../../pages";
import { type Bindings, iso, type SelectionRead, withSelection } from "../../../selection";
import { selectionMembers } from "../activity";
import {
  claimContext,
  claimsFor,
  type OverviewSources,
  pullsRefused,
  readOverviewSources,
  tablesObserved,
} from "../claims";
import type { Claims } from "../figures";
import {
  type Checkin,
  type CheckinChange,
  type CheckinComment,
  type CheckinDecision,
  type CheckinInput,
  type CheckinMerged,
  type CheckinOpenPull,
  type CheckinSection,
  checkinPageSchema,
  checkinSchema,
  checkinSectionSchema,
} from "./contract";
import { dispatchLink } from "./links";
import { type PullHoldsReader, readPulls } from "./pulls";

export type { PullHoldsReader } from "./pulls";
export { checkinMigrations, checkinRefresh } from "./storage";

const path = "/api/overview/checkin";
const idSchema = z.string().min(1);
const deployKinds = "'issue.deployed','deploy.recorded'";
const statusKinds = "'issue.created','issue.updated','issue.closed'";
const cursorSchema = z.tuple([
  idSchema,
  idSchema,
  z.union([z.tuple([z.int(), idSchema]), idSchema]),
]);
type Cursor = z.infer<typeof cursorSchema>;
export const checkinParameters = [
  {
    name: "since",
    description:
      "List changes strictly after this UTC checkpoint. Without it, use your last surviving scoped comment or the start of the window.",
  },
  {
    name: "observedAt",
    description:
      "Use source records stored before this UTC time. This does not change the event window.",
  },
] as const;

type Position = { at: number; page_id: string };
type CommentRow = Position & {
  object_id: string;
  issue_key: string;
  text: string;
  actor: string | null;
};
type DecisionRow = CommentRow & { requests: string };
type ChangeRow = Position & {
  issue_key: string;
  kind: string;
  observed: number;
  actor: string | null;
  object_id: string | null;
  text: string;
  prior: string | null;
  state: string | null;
  repo: string | null;
  number: number | null;
  revision: string | null;
  native_at: number | null;
};

function emptyPage<T>(): Page<T> {
  return { rows: [], next: null };
}

function inOpenAsk(row: string) {
  return `coalesce((SELECT a.state FROM checkin_dispatch a
      WHERE a.issue_key = ${row}.issue_key
        AND a.object_id = CASE WHEN substr(${row}.kind,1,4) = 'ask.' THEN ${row}.object_id ELSE ${row}.ask_id END
        AND substr(a.kind,1,4) = 'ask.' AND a.state IS NOT NULL AND a.at < $to AND a.observed < $observed
      ORDER BY a.at DESC,a.seq DESC LIMIT 1) = 'open', 0)`;
}
const dispatchChanges = `dispatch_changes AS (
    SELECT d.*, coalesce(d.native_at,d.at) AS event_at,
      CASE WHEN d.kind IN (${statusKinds}) AND d.state IS NOT NULL THEN
        (SELECT i.state FROM checkin_dispatch i WHERE i.issue_key = d.issue_key
          AND i.kind IN (${statusKinds}) AND i.state IS NOT NULL
          AND (i.at,i.seq) < (d.at,d.seq) AND i.observed < $observed
          ORDER BY i.at DESC,i.seq DESC LIMIT 1) END AS prior
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.observed < $observed AND (
      (d.at > $since AND d.at < $to AND d.native_at IS NULL) OR
      (d.native_at > $since AND d.native_at < $to)
    ) AND NOT ${inOpenAsk("d")}
  )`;
const changesCte = `${dispatchChanges}, changes AS (
    SELECT 'dispatch:' || seq AS page_id, issue_key, kind, event_at AS at, observed, actor, object_id, text,
      prior, CASE WHEN kind IN (${statusKinds}) THEN state END AS state, repo, number, revision, native_at
    FROM dispatch_changes
  )`;
const finishedCte = `${changesCte}, finished AS (
    SELECT * FROM changes WHERE state = 'done' AND prior IS NOT 'done'
  )`;
const summariesCte = `summaries AS (
    SELECT d.issue_key,d.object_id,d.at,d.text,d.actor, d.issue_key || '/' || d.object_id AS page_id
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.summary = 1 AND d.object_id IS NOT NULL AND d.at < $since AND d.observed < $observed
      AND NOT ${inOpenAsk("d")}
      AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n
        WHERE n.issue_key = d.issue_key AND n.object_id = d.object_id
          AND n.kind IN ('comment.created','comment.edited','comment.deleted')
          AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $since AND n.observed < $observed)
      AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n
        WHERE n.issue_key = d.issue_key AND n.summary = 1 AND n.object_id IS NOT NULL
          AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $since AND n.observed < $observed
          AND NOT ${inOpenAsk("n")}
          AND NOT EXISTS (SELECT 1 FROM checkin_dispatch end
            WHERE end.issue_key = n.issue_key AND end.object_id = n.object_id
              AND end.kind IN ('comment.created','comment.edited','comment.deleted')
              AND (end.at,end.seq) > (n.at,n.seq) AND end.at < $since AND end.observed < $observed))
  )`;
const decisionsCte = `decisions AS (
    SELECT d.issue_key,d.object_id,d.at,d.text,d.actor,d.requests, d.issue_key || '/' || d.object_id AS page_id
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.requests IS NOT NULL AND d.object_id IS NOT NULL AND d.at > $since AND d.at < $to AND d.observed < $observed
      AND NOT ${inOpenAsk("d")}
      AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n
        WHERE n.issue_key = d.issue_key AND n.object_id = d.object_id
          AND n.kind IN ('comment.created','comment.edited','comment.deleted')
          AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $to AND n.observed < $observed)
  )`;

const sectionFigures = {
  finished: "finished",
  merged: "merged",
  openPulls: "openPulls",
  changes: "records",
  summaries: "records",
  decisions: "records",
} as const satisfies Record<CheckinSection, keyof Claims>;

function checkinHosts(db: Database, selection: SelectionRead) {
  const members = selectionMembers(db, selection);
  return {
    sql: `SELECT host, '' AS session_id FROM coverage WHERE source = 'transcripts' AND host IS NOT NULL
      UNION SELECT host, session_id FROM (${members.sql})`,
    bindings: members.bindings,
  };
}

class CheckinRead {
  readonly observed: number;
  readonly checkpoint: Checkin["checkpoint"];
  readonly requested: number;
  private readonly retainedFrom: number | null;
  private readonly bindings: Bindings;
  private readonly scope: string;
  private sources: OverviewSources;

  constructor(
    private readonly db: Database,
    private readonly selection: SelectionRead,
    private readonly input: CheckinInput,
    private readonly pullReader: PullHoldsReader,
    hosts: boolean
  ) {
    if (input.observedAt !== undefined && input.observedAt > selection.observedAt)
      throw new HttpError(
        409,
        "observation_not_ready",
        "The read model has not reached that observation time."
      );
    this.requested = input.observedAt ?? selection.observedAt;
    if (!Number.isSafeInteger(this.requested) || Math.abs(this.requested) > 8.64e15)
      throw new HttpError(400, "invalid_parameter", "Supply a valid observation time.");
    this.sources = readOverviewSources(db, selection, {
      observedAt: this.requested,
      ...(hosts ? { hosts: () => checkinHosts(db, selection) } : {}),
    });
    this.observed = tablesObserved(this.sources, this.requested);
    this.retainedFrom =
      this.sources.overview.state === "missing"
        ? null
        : (db
            .query<{ retained_from: number }, []>("SELECT retained_from FROM checkin_publication")
            .get()?.retained_from ?? null);
    this.scope = selection.scoped;
    this.bindings = { ...selection.bindings, observed: this.observed };
    const { since, caller, dispatchOrigin } = input;
    if (since !== undefined) {
      const at = timestampSchema.safeParse(since);
      const start = at.success ? Date.parse(at.data) : NaN;
      if (!Number.isSafeInteger(start) || start >= selection.to)
        throw new HttpError(
          400,
          "invalid_checkpoint",
          "Use a UTC checkpoint before the end of the window."
        );
      this.checkpoint = { kind: "explicit", at: iso(start), comment: null };
      this.bindings.since = start;
      return;
    }
    const known = claimsFor(this.sources, claimContext(selection)).checkpoint.state !== "unknown";
    const last = known
      ? this.db
          .query<CommentRow, Bindings>(`WITH ${this.scope}
      SELECT d.* FROM checkin_dispatch d JOIN scoped s USING (issue_key)
      WHERE d.kind = 'comment.created' AND d.actor_kind = 'user' AND d.actor = $caller
        AND d.object_id IS NOT NULL AND d.at < $to AND d.observed < $observed
        AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n WHERE n.issue_key = d.issue_key AND n.object_id = d.object_id
          AND n.kind = 'comment.deleted' AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $to AND n.observed < $observed)
      ORDER BY d.at DESC,d.seq DESC LIMIT 1`)
          .get({ ...this.bindings, caller })
      : null;
    this.bindings.since = last?.at ?? selection.from;
    this.checkpoint = last
      ? {
          kind: "comment",
          at: iso(last.at),
          comment: {
            id: last.object_id,
            issueKey: last.issue_key,
            href: dispatchLink(dispatchOrigin, last.issue_key, "comment", last.object_id),
          },
        }
      : { kind: "window_start", at: iso(selection.from), comment: null };
  }

  claims(): Claims {
    return claimsFor(this.sources, {
      ...claimContext(this.selection),
      checkpoint: Date.parse(this.checkpoint.at),
      retainedFrom: this.retainedFrom,
    });
  }

  hosts(): Coverage[] {
    return this.sources.hosts.filter(({ source }) => source === "transcripts");
  }

  key(section: CheckinSection) {
    return JSON.stringify([
      section,
      this.selection.receipt.scope,
      this.input.window,
      this.input.caller,
      this.checkpoint.at,
      this.checkpoint.kind,
      this.observed,
    ]);
  }

  private count(cte: string, table: string) {
    return (
      this.db
        .query<{ n: number }, Bindings>(
          `WITH ${this.scope}, ${cte} SELECT count(*) AS n FROM ${table}`
        )
        .get(this.bindings)?.n ?? 0
    );
  }

  counts(): Checkin["counts"] {
    if (this.claims().records.state === "unknown") return null;
    const counts = this.db
      .query<
        {
          changes: number;
          comments: number;
          stateChanges: number;
          finished: number;
          deployed: number;
        },
        Bindings
      >(
        `WITH ${this.scope}, ${changesCte}
      SELECT count(*) AS changes, count(*) FILTER (WHERE kind = 'comment.created') AS comments,
        count(*) FILTER (WHERE prior IS NOT NULL AND state IS NOT NULL AND prior != state) AS stateChanges,
        count(*) FILTER (WHERE state = 'done' AND prior IS NOT 'done') AS finished,
        count(*) FILTER (WHERE native_at IS NOT NULL AND kind IN (${deployKinds})) AS deployed FROM changes`
      )
      .get(this.bindings) ?? { changes: 0, comments: 0, stateChanges: 0, finished: 0, deployed: 0 };
    return {
      ...counts,
      summaries: this.count(summariesCte, "summaries"),
      decisions: this.count(decisionsCte, "decisions"),
    };
  }

  pulls(after: { open?: string; merged?: string } = {}) {
    if (this.claims().merged.state === "unknown") return null;
    const { overview } = this.sources;
    const current = overview.state === "current" && overview.completeFrom === null;
    const pulls = readPulls(
      this.db,
      this.selection,
      {
        reader: this.pullReader,
        since: Date.parse(this.checkpoint.at) + 1,
        observedAt: this.requested,
        dispatchOrigin: this.input.dispatchOrigin,
        credits: current,
        prerequisites: current,
      },
      after
    );
    if (pulls === null) this.sources = pullsRefused(this.sources);
    return pulls;
  }

  tokenFor(section: CheckinSection, position: Position | string) {
    const fields: Cursor = [
      this.selection.receipt.generation,
      this.key(section),
      typeof position === "string" ? position : [position.at, position.page_id],
    ];
    return Buffer.from(JSON.stringify(fields)).toString("base64url");
  }

  merged(cursor?: Cursor): Page<CheckinMerged> {
    const pulls = this.pulls({ merged: positionToken(cursor) });
    if (pulls === null) return emptyPage();
    const { merged } = pulls;
    return { rows: merged.rows, next: merged.next && this.tokenFor("merged", merged.next) };
  }

  openPulls(cursor?: Cursor): Page<CheckinOpenPull> {
    const pulls = this.pulls({ open: positionToken(cursor) });
    if (pulls === null) return emptyPage();
    const { open } = pulls;
    return { rows: open.rows, next: open.next && this.tokenFor("openPulls", open.next) };
  }

  private page<Row extends Position, Value>(
    section: CheckinSection,
    cte: string,
    table: string,
    ascending: boolean,
    cursor: Cursor | undefined,
    map: (row: Row) => Value
  ): Page<Value> {
    if (this.claims()[sectionFigures[section]].state === "unknown") return emptyPage();
    const after = cursor && Array.isArray(cursor[2]) ? cursor[2] : undefined;
    const filter = after ? `WHERE (at,page_id) ${ascending ? ">" : "<"} ($afterAt,$afterId)` : "";
    const order = ascending ? "ASC" : "DESC";
    const rows = this.db
      .query<Row, Bindings>(`WITH ${this.scope}, ${cte}
      SELECT * FROM ${table} ${filter} ORDER BY at ${order},page_id ${order} LIMIT ${pageSize + 1}`)
      .all(after ? { ...this.bindings, afterAt: after[0], afterId: after[1] } : this.bindings);
    const end = rows.length > pageSize ? rows[pageSize - 1] : undefined;
    if (end) rows.pop();
    return { rows: rows.map(map), next: end ? this.tokenFor(section, end) : null };
  }

  changes(cursor?: Cursor): Page<CheckinChange> {
    return this.page("changes", changesCte, "changes", true, cursor, (row: ChangeRow) =>
      this.change(row)
    );
  }

  finished(cursor?: Cursor): Page<CheckinChange> {
    return this.page("finished", finishedCte, "finished", true, cursor, (row: ChangeRow) =>
      this.change(row)
    );
  }

  private change(row: ChangeRow): CheckinChange {
    const comment = row.kind.startsWith("comment.");
    const ask = row.kind.startsWith("ask.");
    const artifact = row.kind.startsWith("artifact.");
    const deployment =
      (row.kind === "issue.deployed" || row.kind === "deploy.recorded") && row.native_at !== null
        ? { repository: row.repo, revision: row.revision, number: row.number }
        : null;
    return {
      id: row.page_id,
      kind: row.kind,
      at: iso(row.at),
      observedAt: iso(row.observed),
      issueKey: row.issue_key,
      href: dispatchLink(
        this.input.dispatchOrigin,
        row.issue_key,
        comment ? "comment" : ask ? "ask" : artifact ? "artifact" : undefined,
        row.object_id ?? undefined
      ),
      text: row.text,
      actor: row.actor,
      commentId: comment ? row.object_id : null,
      previousStatus: row.prior,
      status: row.state,
      deployment,
    };
  }

  private comment(row: CommentRow): CheckinComment {
    return {
      id: row.object_id,
      issueKey: row.issue_key,
      at: iso(row.at),
      href: dispatchLink(this.input.dispatchOrigin, row.issue_key, "comment", row.object_id),
      text: row.text,
      actor: row.actor,
    };
  }

  summaries(cursor?: Cursor): Page<CheckinComment> {
    return this.page("summaries", summariesCte, "summaries", false, cursor, (row: CommentRow) =>
      this.comment(row)
    );
  }

  decisions(cursor?: Cursor): Page<CheckinDecision> {
    return this.page("decisions", decisionsCte, "decisions", true, cursor, (row: DecisionRow) => ({
      ...this.comment(row),
      requests: JSON.parse(row.requests),
    }));
  }
}

function positionToken(cursor: Cursor | undefined) {
  return cursor && typeof cursor[2] === "string" ? cursor[2] : undefined;
}

/**
 * Reads the check-in for a selection inside its `withSelection` transaction, with each figure's
 * claim. A list whose claim is unknown is empty and its count is null.
 * Every list starts strictly after the checkpoint: the explicit `since`, else the caller's last
 * surviving comment in scope, else the window start.
 * The lists leave out an ask that is open at the cut, and every comment in its thread, because
 * the ask waits in its recipient's Dispatch inbox with its replies.
 * The agent coverage names every host with transcript records and every host of the selection's
 * sessions, because an agent on any host can finish work in the scope, and a host whose records
 * stop before the cutoff hides that work.
 * A continuation is bound to its generation, section, scope, window selector, caller, checkpoint
 * and observation time; a pull request list wraps the Pulls reader's own continuation.
 */
export function readCheckin(
  db: Database,
  selection: SelectionRead,
  input: CheckinInput,
  pulls: PullHoldsReader
): Checkin {
  const read = new CheckinRead(db, selection, input, pulls, true);
  const pullLists = read.pulls();
  const claims = read.claims();
  const page = <Row>(section: CheckinSection, list: Page<Row>): Page<Row> => ({
    rows: list.rows,
    next: list.next && read.tokenFor(section, list.next),
  });
  return {
    checkpoint: read.checkpoint,
    asOf: iso(selection.to),
    observedAt: iso(read.observed),
    pullsObservedAt: iso(read.requested),
    claims: {
      hosts: claims.hosts,
      merged: claims.merged,
      finished: claims.finished,
      doneThrough: claims.doneThrough,
      openPulls: claims.openPulls,
      notMergedThrough: claims.notMergedThrough,
      records: claims.records,
      recordsThrough: claims.recordsThrough,
      checkpoint: claims.checkpoint,
    },
    coverage: [...(pullLists?.coverage ?? []), ...read.hosts()],
    counts: read.counts(),
    pullCounts: pullLists?.counts ?? null,
    finished: read.finished(),
    merged: pullLists ? page("merged", pullLists.merged) : emptyPage(),
    openPulls: pullLists ? page("openPulls", pullLists.open) : emptyPage(),
    changes: read.changes(),
    summaries: read.summaries(),
    decisions: read.decisions(),
  };
}

function parseCursor(opaque: string): Cursor {
  const invalid = new HttpError(
    400,
    "invalid_cursor",
    "Use the cursor from the previous check-in page."
  );
  if (!/^[A-Za-z0-9_-]+$/.test(opaque)) throw invalid;
  let fields: unknown;
  try {
    fields = JSON.parse(Buffer.from(opaque, "base64url").toString("utf8"));
  } catch {
    throw invalid;
  }
  const cursor = cursorSchema.safeParse(fields);
  if (!cursor.success) throw invalid;
  return cursor.data;
}

export function checkinRoutes({
  model,
  dispatchOrigin,
  pulls,
}: {
  model: ReadModel;
  dispatchOrigin?: string;
  pulls: PullHoldsReader;
}): Route[] {
  return [
    defineRoute({
      path,
      schema: checkinSchema,
      experiments: true,
      summary:
        "Read what got done since a checkpoint, the open pull requests with what holds each one, the changes, earlier summaries and decisions requested in comments.",
      parameters: [
        ...checkinParameters,
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle({ url, selection, caller }) {
        const since = param(url, "since", timestampSchema);
        const observed = param(url, "observedAt", timestampSchema);
        const generation = param(url, "generation", identifier);
        return withSelection(
          model,
          selection,
          (read) =>
            readCheckin(
              model.db,
              read,
              {
                since,
                caller,
                dispatchOrigin,
                observedAt: observed === undefined ? undefined : Date.parse(observed),
                window: selection.window,
              },
              pulls
            ),
          generation
        );
      },
    }),
    {
      path: `${path}/page`,
      schema: checkinPageSchema,
      experiments: true,
      summary: "Read the next page of one check-in section, with the claim of its figure.",
      parameters: [
        ...checkinParameters,
        cursorParameter,
        { name: "section", description: "The check-in section to continue.", required: true },
      ],
      handle({ url, selection, caller }) {
        const section = param(url, "section", checkinSectionSchema, true) as CheckinSection;
        const cursor = parseCursor(param(url, "cursor", idSchema, true));
        const since = param(url, "since", timestampSchema);
        const observedAt = param(url, "observedAt", timestampSchema);
        return withSelection(
          model,
          selection,
          (selected) => {
            const read = new CheckinRead(
              model.db,
              selected,
              {
                since,
                caller,
                dispatchOrigin,
                observedAt: observedAt === undefined ? undefined : Date.parse(observedAt),
                window: selection.window,
              },
              pulls,
              false
            );
            if (cursor[1] !== read.key(section))
              throw new HttpError(
                400,
                "invalid_cursor",
                "Use the cursor with the same check-in selection and section."
              );
            const page = read[section](cursor);
            const figure = sectionFigures[section];
            return { section, claims: { [figure]: read.claims()[figure] }, page };
          },
          cursor[0]
        );
      },
    },
  ];
}
