import type { Database } from "bun:sqlite";
import { replicaStatusUnavailable } from "../../shared/contract";
import { activityIndexMigrationSql } from "./activity-index";
import {
  experimentLabelTieColumns,
  experimentMembershipColumns,
  experimentMembershipMigrationSql,
} from "./experiments";
import { uncheckedSurfaceHistory } from "./replica-recovery";
import { membershipClaimColumns, sessionSpansMigrationSql } from "./session-spans";
import { workComparisonMigrationSql } from "./work-comparison";
import { workHistoryMigrationSql, workSumsMigrationSql } from "./work-sums";

export interface Migration {
  id: string;
  sql: string;
  /** A query that returns a row when the database already has this change under another id. */
  presentWhen?: string;
}

const tablesAtCore001 = {
  issues: `issue_key TEXT PRIMARY KEY, project TEXT NOT NULL, title TEXT, status TEXT`,
  issue_ancestors: `ancestor TEXT NOT NULL, issue_key TEXT NOT NULL, PRIMARY KEY (ancestor, issue_key)`,
  memberships: `issue_key TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    title TEXT, role TEXT, started_at INTEGER NOT NULL, ended_at INTEGER, evidence TEXT NOT NULL,
    PRIMARY KEY (issue_key, host, session_id)`,
  activity: `host TEXT NOT NULL, session_id TEXT NOT NULL, at INTEGER NOT NULL, count INTEGER NOT NULL CHECK (count > 0),
    PRIMARY KEY (host, session_id, at)`,
  intervals: `host TEXT NOT NULL, session_id TEXT NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER NOT NULL,
    state TEXT NOT NULL, classifier TEXT NOT NULL, PRIMARY KEY (host, session_id, start_at)`,
  interval_revisions: `host TEXT NOT NULL, session_id TEXT NOT NULL, revision TEXT NOT NULL,
    PRIMARY KEY (host, session_id)`,
  markers: `issue_key TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, kind TEXT NOT NULL,
    label TEXT NOT NULL, href TEXT, host TEXT, session_id TEXT, PRIMARY KEY (issue_key, id)`,
  coverage: `source TEXT NOT NULL, host TEXT, through INTEGER, state TEXT NOT NULL, detail TEXT, complete_through INTEGER`,
} as const;

const rejectedLinkColumns = `issue_key TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
  started_at INTEGER, ended_at INTEGER, invalid_key INTEGER NOT NULL, no_host INTEGER NOT NULL,
  unreadable INTEGER NOT NULL`;
const transcriptEndColumns = `host TEXT NOT NULL, session_id TEXT NOT NULL, transcript_to INTEGER,
  PRIMARY KEY (host, session_id)`;

export const tables = {
  issues: tablesAtCore001.issues,
  issue_ancestors: tablesAtCore001.issue_ancestors,
  memberships: tablesAtCore001.memberships,
  activity: tablesAtCore001.activity,
  interval_revisions: tablesAtCore001.interval_revisions,
  markers: tablesAtCore001.markers,
  coverage: tablesAtCore001.coverage,
  experiment_memberships: experimentMembershipColumns,
  experiment_label_ties: experimentLabelTieColumns,
  experiment_cut_notes: `host TEXT NOT NULL, session_id TEXT NOT NULL, reason TEXT NOT NULL,
    PRIMARY KEY (host, session_id)`,
  session_work_coverage: `host TEXT NOT NULL, session_id TEXT NOT NULL, complete_through INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)`,
  membership_claims: membershipClaimColumns,
  /**
   * Each issue with public events: where its newest event and its newest snapshot stand in the
   * order of its events (`IssueRecord.order`). `snapshot_event` null: no snapshot.
   */
  issue_events: `issue_key TEXT PRIMARY KEY, newest_event TEXT NOT NULL, snapshot_event TEXT`,
  /**
   * The classifier revision read's answer for each member session (`IntervalRevision`), as the
   * store gave it: `interval_revisions` holds the revision the writer counts, which can be older.
   */
  revision_answers: `host TEXT NOT NULL, session_id TEXT NOT NULL, revision TEXT NOT NULL,
    certified INTEGER NOT NULL, refused INTEGER NOT NULL, PRIMARY KEY (host, session_id)`,
  /** Every claim of an issue by a session that the claims read gave (`ClaimRecord`). */
  issue_claims: `issue_key TEXT NOT NULL, session_id TEXT NOT NULL, at INTEGER NOT NULL,
    PRIMARY KEY (issue_key, session_id, at)`,
  /**
   * Each link in the window that the membership read refused (`RejectedLink`), with its stored span
   * (null when the row was unreadable), so a refresh that keeps the window's links keeps these too.
   */
  rejected_links: rejectedLinkColumns,
  /**
   * Each session of a link that a read of named sessions gave, with its transcript end at that
   * read's cut (`MembershipRecord.transcriptTo`; null: none).
   */
  transcript_ends: transcriptEndColumns,
  /**
   * The projects whose Dispatch rows the store showed at the generation's reads (`VisibleProject`).
   * A writer from before this table leaves it empty, so the next refresh reads them all again.
   */
  visible_projects: `project TEXT PRIMARY KEY, issue_key TEXT NOT NULL`,
  /**
   * Each host whose transcript coverage the store gave with a load that has not committed, and that
   * load's start (`CoverageRecord.heldSince`). The coverage row keeps only the words, and a reason
   * that names the host's missing sessions needs the time.
   */
  transcript_holds: `host TEXT PRIMARY KEY, held_since INTEGER NOT NULL`,
  /**
   * Each issue in the read model with the parent its own newest snapshot names. `parent` is null
   * for an issue with no parent; `parent_known` is 0 when the issue has no snapshot, so its parent
   * is unknown. The walk that writes `issue_ancestors` takes each issue's parent from
   * `issue_parents`, where a newer snapshot of an issue below it can name another.
   */
  issue_tree_nodes: `issue_key TEXT PRIMARY KEY, project TEXT NOT NULL, title TEXT, status TEXT,
    parent TEXT, parent_known INTEGER NOT NULL CHECK (parent_known IN (0, 1))`,
  /**
   * For each issue that a snapshot names, as its own issue or on its ancestor chain, the newest
   * such snapshot that the refreshes read (`event`, as `issue_events` orders it, and `owner`, the
   * issue whose snapshot it is) and the issue's parent by it: the next issue on the chain, or null
   * when the issue is the last (`IssueParentRecord`). `parent_known` is 0, and `parent` null,
   * when the chain stops at the issue before a top-level issue. Beside it, the newest snapshot
   * that says the issue's parent (`known_event`, `known_owner`) and that parent (`known_parent`),
   * all null when no snapshot read says it. A refresh keeps each of the two until it reads a
   * newer snapshot of its kind that names the issue, so a move that a snapshot showed stays when
   * the snapshot is replaced. The walk over these parents writes `issue_ancestors`.
   */
  issue_parents: `issue_key TEXT PRIMARY KEY, parent TEXT,
    parent_known INTEGER NOT NULL CHECK (parent_known IN (0, 1)), event TEXT, owner TEXT NOT NULL,
    known_parent TEXT, known_event TEXT, known_owner TEXT,
    CHECK (known_owner IS NOT NULL OR (known_parent IS NULL AND known_event IS NULL))`,
} as const;

export const tableColumns: Record<keyof typeof tables, string> = {
  issues: "issue_key, project, title, status",
  issue_ancestors: "ancestor, issue_key",
  memberships: "issue_key, host, session_id, title, role, started_at, ended_at, evidence",
  experiment_memberships:
    "experiment_id, host, session_id, title, role, started_at, ended_at, evidence",
  experiment_label_ties: "experiment_id, issue_key, host, session_id, role, started_at, ended_at",
  experiment_cut_notes: "host, session_id, reason",
  activity: "host, session_id, at, count",
  interval_revisions: "host, session_id, revision",
  markers: "issue_key, id, at, kind, label, href, host, session_id",
  coverage: "source, host, through, state, detail, complete_through",
  session_work_coverage: "host, session_id, complete_through",
  membership_claims: "issue_key, host, session_id, from_at, to_at",
  issue_events: "issue_key, newest_event, snapshot_event",
  revision_answers: "host, session_id, revision, certified, refused",
  issue_claims: "issue_key, session_id, at",
  rejected_links:
    "issue_key, host, session_id, started_at, ended_at, invalid_key, no_host, unreadable",
  transcript_ends: "host, session_id, transcript_to",
  visible_projects: "project, issue_key",
  transcript_holds: "host, held_since",
  issue_tree_nodes: "issue_key, project, title, status, parent, parent_known",
  issue_parents:
    "issue_key, parent, parent_known, event, owner, known_parent, known_event, known_owner",
};

// An earlier artifact keeps raw intervals in these tables. They stay so that a rolled-back
// writer can refill them; this writer keeps them empty.
export const rawWorkTables = [
  "intervals",
  "outside_intervals",
  "work_index_prefix",
  "work_index_states",
] as const;

const core: Migration = {
  id: "core.001",
  sql: `
    CREATE TABLE generation (
      singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
      id TEXT, start_at INTEGER, end_at INTEGER, observed_at INTEGER, published_at INTEGER, refresh_error TEXT
    ) STRICT;
    INSERT INTO generation (singleton) VALUES (1);
    ${Object.entries(tablesAtCore001)
      .map(([name, columns]) => `CREATE TABLE ${name} (${columns}) STRICT;`)
      .join("\n")}
    CREATE INDEX issues_project ON issues (project, issue_key);
    CREATE INDEX memberships_issue_role_page ON memberships (issue_key, role, started_at, host, session_id);
    CREATE INDEX activity_time ON activity (at);
    CREATE INDEX intervals_end ON intervals (end_at);
    CREATE INDEX markers_issue_time ON markers (issue_key, at, id);
    CREATE INDEX coverage_source_host ON coverage (source, host);
  `,
};

const transcriptCoverage: Migration = {
  id: "core.002",
  sql: `
    CREATE TABLE outside_intervals (
      host TEXT NOT NULL, session_id TEXT NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER NOT NULL,
      PRIMARY KEY (host, session_id, start_at)
    ) STRICT;
    CREATE INDEX outside_intervals_end ON outside_intervals (end_at);
    CREATE TABLE classifier_coverage (host TEXT PRIMARY KEY, versions TEXT NOT NULL) STRICT;
    CREATE INDEX markers_session ON markers (host, session_id);
    ALTER TABLE generation ADD COLUMN transcript_coverage_ready INTEGER NOT NULL DEFAULT 0;
  `,
};

const timelineIndexes: Migration = {
  id: "core.004",
  sql: `
    CREATE TABLE timeline_index_generation (
      singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
      generation_id TEXT NOT NULL
    ) STRICT;
    ${activityIndexMigrationSql}
  `,
};

const experiments: Migration = { id: "core.005", sql: experimentMembershipMigrationSql };

const sessionWorkCoverage: Migration = {
  id: "core.006",
  sql: `CREATE TABLE session_work_coverage (
    host TEXT NOT NULL, session_id TEXT NOT NULL, complete_through INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)
  ) STRICT;`,
};
const certifiedGeneration: Migration = {
  id: "core.007",
  sql: "ALTER TABLE generation ADD COLUMN certified_generation_id TEXT;",
};
const residualGaps: Migration = {
  id: "core.009",
  sql: `
    ALTER TABLE outside_intervals ADD COLUMN state TEXT NOT NULL DEFAULT 'outside_classifier';
    UPDATE generation SET certified_generation_id = NULL;
  `,
};
const versionedWorkIndexes: Migration = {
  id: "core.010",
  sql: `
    DROP TABLE IF EXISTS work_index_prefix;
    DROP TABLE IF EXISTS work_index_states;
    CREATE TABLE work_index_prefix (
      host TEXT NOT NULL, session_id TEXT NOT NULL, state TEXT NOT NULL, classifier_tag TEXT NOT NULL,
      at INTEGER NOT NULL, slope INTEGER NOT NULL, elapsed INTEGER NOT NULL,
      PRIMARY KEY (host, session_id, state, classifier_tag, at)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX work_index_prefix_at ON work_index_prefix (at);
    CREATE TABLE work_index_states (
      host TEXT NOT NULL, session_id TEXT NOT NULL, state TEXT NOT NULL, classifier_tag TEXT NOT NULL,
      first_at INTEGER NOT NULL, last_at INTEGER NOT NULL,
      PRIMARY KEY (host, session_id, state, classifier_tag)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX work_index_states_last ON work_index_states (last_at);
    DELETE FROM timeline_index_generation;
  `,
};
const terminalWorkIndexes: Migration = {
  id: "core.011",
  sql: `ALTER TABLE work_index_states ADD COLUMN last_elapsed INTEGER NOT NULL DEFAULT 0;
    DELETE FROM timeline_index_generation;`,
};
// An earlier reader counts work only when `certified_generation_id` names the generation.
// Clearing it makes that reader report unmeasured work, not zero, over the emptied tables.
const workSums: Migration = {
  id: "core.012",
  sql: `
    ${workSumsMigrationSql}
    ALTER TABLE generation ADD COLUMN work_sums_generation_id TEXT;
    UPDATE generation SET certified_generation_id = NULL;
    ${rawWorkTables.map((table) => `DELETE FROM ${table};`).join("\n")}
  `,
};
// A rolled-back writer publishes generations without refreshing `uncounted_work`; the stamp
// tells a reader whether those rows describe the current generation.
const uncountedWork: Migration = {
  id: "core.013",
  sql: `
    CREATE TABLE uncounted_work (
      host TEXT NOT NULL, session_id TEXT NOT NULL, cause TEXT NOT NULL,
      PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT;
    ALTER TABLE generation ADD COLUMN uncounted_work_generation_id TEXT;
  `,
};
// A rolled-back writer publishes without refreshing `session_spans`; the stamp tells a reader and
// the next incremental refresh whether those rows describe the current generation.
const sessionSpans: Migration = { id: "core.014", sql: sessionSpansMigrationSql };
// The store's claim periods of root claim rows.
const membershipClaims: Migration = {
  id: "core.015",
  sql: `CREATE TABLE membership_claims (${membershipClaimColumns}) STRICT;`,
};
// A writer from before the claims table publishes without refreshing it, so the stamp tells a
// reader and the next incremental refresh whether its rows describe the current generation. A
// migration already applied never changes, so the stamp is a migration of its own; a file that
// an earlier build of this change migrated has the column inside core.015 already.
const membershipClaimsStamp: Migration = {
  id: "core.016",
  sql: "ALTER TABLE generation ADD COLUMN membership_claims_generation_id TEXT;",
  presentWhen:
    "SELECT 1 FROM pragma_table_info('generation') WHERE name = 'membership_claims_generation_id'",
};
// Projects whose stage marks the last refreshes could not read, and since when, so a note can say
// since when the marks are missing. The writer deletes a project's row when its read works again.
const stageMarksMissing: Migration = {
  id: "core.017",
  sql: `CREATE TABLE stage_marks_missing (
    project TEXT PRIMARY KEY, since INTEGER NOT NULL
  ) WITHOUT ROWID, STRICT;`,
};
// Issues whose stage visits the store refused for memory, with the time of the refusal and the
// release that asked: a refresh does not ask for them again at once, because each refused read
// costs the shared store the memory it was short of. `stageRetryMs` and a new release bring an
// issue back, so no one has to act for its marks to return.
const stageIssuesRefused: Migration = {
  id: "core.021",
  sql: `CREATE TABLE stage_issues_refused (
    project TEXT NOT NULL, issue_key TEXT NOT NULL, refused_at INTEGER NOT NULL,
    revision TEXT NOT NULL, PRIMARY KEY (project, issue_key)
  ) WITHOUT ROWID, STRICT;`,
};
// How long each recent refresh took, from its cut to its publication, for the receipt's age limit.
// A writer from before this table publishes without a row, which only leaves the times older.
const refreshTimes: Migration = {
  id: "refresh-times.001",
  sql: `CREATE TABLE refresh_times (
    id INTEGER PRIMARY KEY, took_ms INTEGER NOT NULL CHECK (took_ms >= 0)
  ) STRICT;`,
};

// Each surface's last good preparation and its last failure (surface-steps.ts): a surface's step
// never stops the generation, so its page says from when its data is, and why.
const surfacePreparations: Migration = {
  id: "core.018",
  sql: `CREATE TABLE surface_preparations (
    surface TEXT PRIMARY KEY,
    generation_id TEXT,
    observed_at INTEGER,
    complete_from INTEGER,
    failed_at INTEGER,
    reason TEXT
  ) WITHOUT ROWID, STRICT;`,
};

const workHistory: Migration = {
  id: "core.019",
  sql: workHistoryMigrationSql + workComparisonMigrationSql,
};

// Sessions a refresh kept with their last data because the store showed no row of a committed batch
// for them at the cut (their newest batch was loading, or a later batch replaced their committed
// rows). A session leaves after three refreshes or an hour.
const heldSessions: Migration = {
  id: "core.020",
  sql: `CREATE TABLE held_sessions (
    host TEXT NOT NULL, session_id TEXT NOT NULL,
    first_held_at INTEGER NOT NULL, refreshes INTEGER NOT NULL, data_at INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;`,
};

const surfaceHistoryStatus: Migration = {
  id: "surface-history.001",
  sql: `CREATE TABLE surface_history_status (
    surface TEXT PRIMARY KEY,
    last_attempt_at INTEGER,
    failed_waits INTEGER NOT NULL,
    last_failed_at INTEGER,
    reason TEXT
  ) WITHOUT ROWID, STRICT;`,
};

const issueEvents: Migration = {
  id: "core.022",
  sql: `CREATE TABLE issue_events (
    issue_key TEXT PRIMARY KEY, newest_event TEXT NOT NULL, snapshot_event TEXT
  ) STRICT;
  ALTER TABLE generation ADD COLUMN issue_events_generation_id TEXT;`,
};

const revisionAnswers: Migration = {
  id: "core.023",
  sql: `CREATE TABLE revision_answers (
    host TEXT NOT NULL, session_id TEXT NOT NULL, revision TEXT NOT NULL,
    certified INTEGER NOT NULL, refused INTEGER NOT NULL, PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  ALTER TABLE generation ADD COLUMN revision_answers_generation_id TEXT;`,
};

const issueClaims: Migration = {
  id: "core.024",
  sql: `CREATE TABLE issue_claims (
    issue_key TEXT NOT NULL, session_id TEXT NOT NULL, at INTEGER NOT NULL,
    PRIMARY KEY (issue_key, session_id, at)
  ) WITHOUT ROWID, STRICT;
  ALTER TABLE generation ADD COLUMN issue_claims_generation_id TEXT;`,
};

const waitingMembers: Migration = {
  id: "core.025",
  sql: `CREATE TABLE waiting_members (
    host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  ALTER TABLE generation ADD COLUMN experiment_keys_generation_id TEXT;`,
};

const waitingRows: Migration = {
  id: "core.026",
  sql: `CREATE TABLE waiting_memberships (${tablesAtCore001.memberships}) STRICT;
  CREATE TABLE waiting_membership_claims (${membershipClaimColumns}) STRICT;
  CREATE TABLE waiting_experiment_memberships (${experimentMembershipColumns}) STRICT;
  ALTER TABLE generation ADD COLUMN waiting_rows_generation_id TEXT;
  ALTER TABLE generation ADD COLUMN experiment_definition TEXT;`,
};

const linkRows: Migration = {
  id: "core.027",
  sql: `CREATE TABLE rejected_links (${rejectedLinkColumns}) STRICT;
  CREATE TABLE transcript_ends (${transcriptEndColumns}) WITHOUT ROWID, STRICT;
  ALTER TABLE generation ADD COLUMN link_rows_generation_id TEXT;`,
};

const visibleProjects: Migration = {
  id: "core.028",
  sql: `CREATE TABLE visible_projects (project TEXT PRIMARY KEY, issue_key TEXT NOT NULL) WITHOUT ROWID, STRICT;`,
};

const cutHeldSessions: Migration = {
  id: "core.029",
  sql: `CREATE TABLE cut_held_sessions (
    host TEXT NOT NULL, session_id TEXT NOT NULL, data_at INTEGER,
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;`,
};

const sessionCutNotes: Migration = {
  id: "core.030",
  sql: `CREATE TABLE session_cut_notes (
    host TEXT NOT NULL, session_id TEXT NOT NULL, generation_id TEXT NOT NULL,
    state TEXT NOT NULL, reason TEXT NOT NULL, data_at INTEGER,
    PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;`,
};

const replicaProof: Migration = {
  id: "core.031",
  sql: "ALTER TABLE generation ADD COLUMN replica_proof_generation_id TEXT",
};

const replicaReadCheckpoint: Migration = {
  id: "core.032",
  sql: `ALTER TABLE generation ADD COLUMN replica_read_generation_id TEXT;
    CREATE TABLE surface_replica_reads (surface TEXT PRIMARY KEY, generation_id TEXT NOT NULL)
      WITHOUT ROWID, STRICT;`,
};

const experimentCutNotes: Migration = {
  id: "core.033",
  sql: `CREATE TABLE experiment_cut_notes (${tables.experiment_cut_notes}) WITHOUT ROWID, STRICT;
    ALTER TABLE generation ADD COLUMN experiment_cut_notes_generation_id TEXT;`,
};

const experimentReadRefusals: Migration = {
  id: "experiment-read-refusals.001",
  sql: `CREATE TABLE experiment_read_refusals (
    kind TEXT PRIMARY KEY CHECK (kind IN ('core', 'foreground', 'history')),
    generation_id TEXT NOT NULL,
    observed_at INTEGER NOT NULL,
    refusals TEXT NOT NULL CHECK (json_valid(refusals))
  ) WITHOUT ROWID, STRICT;`,
};

// A generation whose writer kept no label ties has no stamp; its label rows keep their own bounds.
const experimentLabelTies: Migration = {
  id: "experiment-label-ties.001",
  sql: `CREATE TABLE experiment_label_ties (${experimentLabelTieColumns}) STRICT;
    CREATE TABLE waiting_experiment_label_ties (${experimentLabelTieColumns}) STRICT;
    ALTER TABLE generation ADD COLUMN experiment_label_ties_generation_id TEXT;`,
};

const issueTimeline: Migration = {
  id: "core.034",
  sql: `CREATE TABLE issue_timeline_checkpoint (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL,
    visibility_generation TEXT NOT NULL, cursor TEXT NOT NULL, observed_at INTEGER NOT NULL
  ) STRICT;
  CREATE TABLE issue_timeline_versions (
    project TEXT NOT NULL, issue_key TEXT NOT NULL, version TEXT NOT NULL, marks TEXT NOT NULL,
    PRIMARY KEY (project, issue_key)
  ) WITHOUT ROWID, STRICT;`,
};

const issueTimelineVisibility: Migration = {
  id: "core.035",
  sql: `CREATE TABLE issue_timeline_visibility_hold (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1), generation_id TEXT NOT NULL
  ) STRICT;
  CREATE VIEW visible_markers AS SELECT m.* FROM markers m
  WHERE (m.id NOT GLOB 'stage-*' AND m.id NOT GLOB 'pull-*')
    OR NOT EXISTS (
      SELECT 1 FROM issue_timeline_visibility_hold h JOIN generation g ON g.id = h.generation_id
    );`,
};

const issueTimelineProjectHolds: Migration = {
  id: "issue-timeline-project-holds.001",
  sql: `CREATE TABLE issue_timeline_project_holds (
    project TEXT PRIMARY KEY, withdrawal TEXT NOT NULL, active INTEGER NOT NULL CHECK (active IN (0, 1))
  ) WITHOUT ROWID, STRICT;
  CREATE INDEX IF NOT EXISTS issue_timeline_versions_by_issue ON issue_timeline_versions (issue_key);
  CREATE VIEW issue_timeline_marker_projects AS
    SELECT m.issue_key, m.id, m.at, v.project
    FROM markers m JOIN issue_timeline_versions v USING (issue_key), json_each(v.marks) mark
    WHERE m.id = mark.value ->> '$.id' AND m.at = mark.value ->> '$.at'
      AND m.kind = mark.value ->> '$.kind' AND m.label = mark.value ->> '$.label'
      AND m.href IS mark.value ->> '$.href';
  DROP VIEW visible_markers;
  CREATE VIEW visible_markers AS SELECT m.* FROM markers m
  WHERE (m.id NOT GLOB 'stage-*' AND m.id NOT GLOB 'pull-*')
    OR (
      NOT EXISTS (
        SELECT 1 FROM issue_timeline_visibility_hold h JOIN generation g ON g.id = h.generation_id
      )
      AND NOT EXISTS (
        SELECT 1 FROM issue_timeline_project_holds h WHERE h.active = 1 AND (
          h.project IN (SELECT i.project FROM issues i WHERE i.issue_key = m.issue_key)
          OR h.project IN (
            SELECT p.project FROM issue_timeline_marker_projects p
            WHERE p.issue_key = m.issue_key AND p.id = m.id
          )
        )
      )
    );`,
};

const issueTimelineWithdrawalScope: Migration = {
  id: "issue-timeline-withdrawal-scope.001",
  sql: `CREATE TABLE issue_timeline_withdrawal_scope (
    issue_key TEXT NOT NULL, mark_id TEXT NOT NULL, project TEXT NOT NULL,
    withdrawal TEXT NOT NULL, sequence INTEGER NOT NULL,
    PRIMARY KEY (issue_key, mark_id, project)
  ) WITHOUT ROWID, STRICT;
  CREATE INDEX issue_timeline_withdrawal_scope_sequence ON issue_timeline_withdrawal_scope (sequence);
  CREATE VIEW issue_timeline_held_scope AS
    SELECT i.issue_key, '' AS mark_id, h.project, h.withdrawal
    FROM issue_timeline_project_holds h CROSS JOIN issues i ON i.project = h.project
    WHERE h.active = 1
    UNION ALL
    SELECT p.issue_key, p.id, h.project, h.withdrawal
    FROM issue_timeline_project_holds h
    CROSS JOIN issue_timeline_marker_projects p ON p.project = h.project
    WHERE h.active = 1;
  INSERT INTO issue_timeline_withdrawal_scope
    SELECT issue_key, mark_id, project, withdrawal, 1 FROM issue_timeline_held_scope;`,
};

const transcriptHolds: Migration = {
  id: "transcript-holds.001",
  sql: `CREATE TABLE transcript_holds (${tables.transcript_holds}) STRICT;`,
};

const replicaCoverageNotices: Migration = {
  id: "core.036",
  sql: `CREATE TABLE replica_coverage_notices (
    surface TEXT NOT NULL, source TEXT NOT NULL, PRIMARY KEY (surface, source)
  ) WITHOUT ROWID, STRICT;
  INSERT INTO replica_coverage_notices
    SELECT DISTINCT '', source FROM coverage
    WHERE state = 'unknown' AND detail = '${replicaStatusUnavailable}';`,
};

const replicaRecovery: Migration = {
  id: "core.037",
  sql: `CREATE TABLE replica_pending_reads (
    surface TEXT NOT NULL, source TEXT NOT NULL, PRIMARY KEY (surface, source)
  ) WITHOUT ROWID, STRICT;
  CREATE TABLE replica_retained_sessions (
    source TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    PRIMARY KEY (host, session_id, source)
  ) WITHOUT ROWID, STRICT;
  INSERT INTO replica_pending_reads SELECT surface, source FROM replica_coverage_notices
    WHERE surface = '';
  INSERT INTO replica_pending_reads
    SELECT p.surface, n.source FROM replica_coverage_notices n CROSS JOIN surface_preparations p
    WHERE n.surface = '' AND p.generation_id IS NOT NULL;
  DELETE FROM replica_coverage_notices WHERE surface = '';`,
};

const replicaRecoveryOwnership: Migration = {
  id: "core.038",
  sql: "ALTER TABLE generation ADD COLUMN replica_recovery_generation_id TEXT",
};

const surfaceHistoryReplicaProof: Migration = {
  id: "core.039",
  sql: `CREATE TABLE surface_history_unverified (surface TEXT PRIMARY KEY) WITHOUT ROWID, STRICT;
  CREATE TRIGGER mark_surface_history_unverified
    AFTER INSERT ON surface_history_unverified
    BEGIN
      DELETE FROM surface_replica_reads WHERE surface = NEW.surface;
      UPDATE generation SET replica_proof_generation_id = NULL;
      INSERT INTO coverage (source, state, detail)
        SELECT NEW.surface || ' history', 'unknown', '${uncheckedSurfaceHistory}'
        WHERE NOT EXISTS (
          SELECT 1 FROM coverage
          WHERE source = NEW.surface || ' history' AND detail = '${uncheckedSurfaceHistory}'
        );
    END;
  CREATE TRIGGER revoke_surface_history_proof
    AFTER UPDATE OF complete_from ON surface_preparations
    WHEN OLD.complete_from IS NOT NULL
      AND OLD.generation_id = NEW.generation_id
      AND OLD.observed_at IS NEW.observed_at
      AND OLD.surface = NEW.surface
      AND EXISTS (SELECT 1 FROM generation WHERE id = NEW.generation_id)
    BEGIN
      INSERT OR REPLACE INTO surface_history_unverified (surface) VALUES (NEW.surface);
    END;
  CREATE TRIGGER retain_unverified_surface_history
    AFTER UPDATE OF published_at ON generation
    WHEN OLD.id = NEW.id AND EXISTS (SELECT 1 FROM surface_history_unverified)
    BEGIN
      UPDATE generation SET replica_proof_generation_id = NULL
        WHERE replica_proof_generation_id IS NOT NULL;
      INSERT INTO coverage (source, state, detail)
        SELECT h.surface || ' history', 'unknown', '${uncheckedSurfaceHistory}'
        FROM surface_history_unverified h WHERE NOT EXISTS (
          SELECT 1 FROM coverage
          WHERE source = h.surface || ' history' AND detail = '${uncheckedSurfaceHistory}'
        );
    END;
  INSERT INTO surface_history_unverified (surface)
    SELECT p.surface FROM surface_preparations p
    JOIN surface_replica_reads r ON r.surface = p.surface AND r.generation_id = p.generation_id
    CROSS JOIN generation g
    WHERE g.replica_recovery_generation_id = g.id AND p.surface IN ('pulls', 'experiment');`,
};

// The writer's commits within one generation also change answers: history parts, refusals and
// visibility holds commit between publications. A shared answer cache keys on this count.
const commitStamp: Migration = {
  id: "core.040",
  sql: "ALTER TABLE generation ADD COLUMN commit_stamp INTEGER NOT NULL DEFAULT 0",
};

// The issue tree: each issue's parent from its own snapshot. A writer from before this table, or
// an older writer after it, leaves the stamp behind, so the next refresh reads every issue again.
const issueTree: Migration = {
  id: "core.issue-tree.001",
  sql: `CREATE TABLE issue_tree_nodes (${tables.issue_tree_nodes}) WITHOUT ROWID, STRICT;
  CREATE INDEX issue_tree_nodes_parent ON issue_tree_nodes (parent, issue_key);
  ALTER TABLE generation ADD COLUMN issue_tree_generation_id TEXT;`,
};

// For each issue that a snapshot names, the newest such snapshot and the issue's parent by it.
// Builds of this change before this migration kept each snapshot's chain in `issue_chains`
// instead, which nothing reads now. The generation ID is new, so the next refresh reads every
// issue again, and so does a refresh after a writer that leaves it behind.
const issueParents: Migration = {
  id: "core.issue-parents.001",
  sql: `DROP TABLE IF EXISTS issue_chains;
  CREATE TABLE issue_parents (issue_key TEXT PRIMARY KEY, parent TEXT,
    parent_known INTEGER NOT NULL CHECK (parent_known IN (0, 1)), event TEXT, owner TEXT NOT NULL) WITHOUT ROWID, STRICT;
  ALTER TABLE generation ADD COLUMN issue_parents_generation_id TEXT;`,
};

// Adds each issue's newest snapshot that says its parent to `issue_parents`, with an index on
// that parent for the issue-tree check and an index of the rows that can have an unknown parent.
// The rows of an earlier build of this change lack the new columns, so the table starts empty and
// the stamp is cleared: the next refresh reads every issue again.
const issueKnownParents: Migration = {
  id: "core.issue-parents.002",
  sql: `DROP TABLE issue_parents;
  CREATE TABLE issue_parents (${tables.issue_parents}) WITHOUT ROWID, STRICT;
  CREATE INDEX issue_parents_known_parent ON issue_parents (known_parent, issue_key);
  CREATE INDEX issue_parents_unknown ON issue_parents (issue_key)
    WHERE parent_known = 0 OR known_owner IS NULL;
  UPDATE generation SET issue_parents_generation_id = NULL;`,
};

export function migrate(db: Database, migrations: readonly Migration[] = []): void {
  const registered = [
    core,
    transcriptCoverage,
    timelineIndexes,
    experiments,
    sessionWorkCoverage,
    certifiedGeneration,
    residualGaps,
    versionedWorkIndexes,
    terminalWorkIndexes,
    workSums,
    uncountedWork,
    sessionSpans,
    membershipClaims,
    membershipClaimsStamp,
    stageMarksMissing,
    stageIssuesRefused,
    refreshTimes,
    surfacePreparations,
    workHistory,
    surfaceHistoryStatus,
    heldSessions,
    issueEvents,
    revisionAnswers,
    issueClaims,
    waitingMembers,
    waitingRows,
    linkRows,
    visibleProjects,
    cutHeldSessions,
    sessionCutNotes,
    replicaProof,
    replicaReadCheckpoint,
    experimentCutNotes,
    experimentReadRefusals,
    experimentLabelTies,
    issueTimeline,
    issueTimelineVisibility,
    issueTimelineProjectHolds,
    issueTimelineWithdrawalScope,
    transcriptHolds,
    replicaCoverageNotices,
    replicaRecovery,
    replicaRecoveryOwnership,
    surfaceHistoryReplicaProof,
    commitStamp,
    issueTree,
    issueParents,
    issueKnownParents,
    ...migrations,
  ];
  const ids = new Set<string>();
  for (const { id } of registered) {
    if (ids.has(id)) throw new Error(`Duplicate migration: ${id}`);
    ids.add(id);
  }
  db.transaction(function applyMigrations() {
    db.run(`CREATE TABLE IF NOT EXISTS schema_migrations (id TEXT PRIMARY KEY) STRICT`);
    const applied = db.query<{ id: string }, []>("SELECT id FROM schema_migrations").all();
    const seen = new Set(applied.map(({ id }) => id));
    const record = db.query("INSERT INTO schema_migrations (id) VALUES (?)");
    for (const { id, sql, presentWhen } of registered) {
      if (seen.has(id)) continue;
      if (presentWhen === undefined || !db.query(presentWhen).get()) db.exec(sql);
      record.run(id);
    }
  }).immediate();
}
