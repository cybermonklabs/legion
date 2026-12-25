import { Database } from "bun:sqlite";
import { closeSync, openSync } from "node:fs";
import type {
  ControllerResponse,
  ControllerResponseInput,
  DiscoveryCandidate,
  DiscoveryDecision,
  DiscoveryDecisionInput,
  DiscoveryLead,
  DiscoveryScan,
} from "./contract";

export function openCandidateWriter(path: string): Database {
  const fd = openSync(path, "a", 0o600);
  closeSync(fd);
  const db = new Database(path, { readwrite: true });
  try {
    db.exec("PRAGMA busy_timeout = 250; PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;");
    db.exec(`CREATE TABLE IF NOT EXISTS discovery_leads (id TEXT PRIMARY KEY, candidate TEXT NOT NULL) STRICT;
      CREATE TABLE IF NOT EXISTS discovery_latest (
        singleton INTEGER PRIMARY KEY CHECK (singleton = 1), scan TEXT NOT NULL, ids TEXT NOT NULL
      ) STRICT;
      CREATE TABLE IF NOT EXISTS discovery_decisions (
        lead_id TEXT PRIMARY KEY REFERENCES discovery_leads(id), receipt TEXT NOT NULL
      ) STRICT;
      CREATE TABLE IF NOT EXISTS discovery_controller_responses (
        lead_id TEXT PRIMARY KEY REFERENCES discovery_leads(id), receipt TEXT NOT NULL
      ) STRICT;`);
    return db;
  } catch (cause) {
    db.close();
    throw cause;
  }
}

export function saveScan(db: Database, scan: DiscoveryScan, candidates: DiscoveryCandidate[]) {
  db.transaction(() => {
    const put = db.query(
      `INSERT INTO discovery_leads VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET candidate = excluded.candidate`
    );
    for (const candidate of candidates) put.run(candidate.id, JSON.stringify(candidate));
    db.query(`INSERT INTO discovery_latest VALUES (1, ?, ?) ON CONFLICT (singleton) DO UPDATE SET
      scan = excluded.scan, ids = excluded.ids`).run(
      JSON.stringify(scan),
      JSON.stringify(candidates.map(({ id }) => id))
    );
  }).immediate();
}

export function latestScan(db: Database): DiscoveryScan | null {
  const row = db.query<{ scan: string }, []>("SELECT scan FROM discovery_latest").get();
  return row ? (JSON.parse(row.scan) as DiscoveryScan) : null;
}

type Receipts = { decision: string | null; controller: string | null };

function cameBack(earlier: string | null): DiscoveryLead["cameBack"] {
  if (earlier === null) return null;
  const row = JSON.parse(earlier) as {
    leadId: string;
    occurredAt: string;
    decision: DiscoveryDecision | null;
    controller: ControllerResponse | null;
  };
  if (row.decision)
    return {
      leadId: row.leadId,
      occurredAt: row.occurredAt,
      outcome: row.decision.action === "confirm" ? "confirmed" : "dismissed",
      by: row.decision.maker,
      at: row.decision.decidedAt,
    };
  if (!row.controller) return null;
  return {
    leadId: row.leadId,
    occurredAt: row.occurredAt,
    outcome: row.controller.outcome,
    by: `controller session ${row.controller.controllerSession}`,
    at: row.controller.answeredAt ?? row.controller.recordedAt,
  };
}

/**
 * The leads of the latest scan, or the one lead `leadId` of it, in scan order, each with its
 * decision, its controller answer and whether it came back.
 * A lead came back when an earlier lead of the same check and subject already has an answer.
 * Answers are few, so the lookup starts from them rather than from every saved lead.
 */
export function latestLeads(db: Database, leadId?: string): DiscoveryLead[] {
  const rows = db
    .query<{ candidate: string; earlier: string | null } & Receipts, [string | null]>(`
    WITH decided AS MATERIALIZED (
      SELECT e.id, json_extract(e.candidate, '$.check') AS check_name,
        json_extract(e.candidate, '$.subject') AS subject,
        json_extract(e.candidate, '$.occurredAt') AS occurred, d.receipt AS decision, c.receipt AS controller
      FROM (SELECT lead_id FROM discovery_decisions UNION SELECT lead_id FROM discovery_controller_responses) AS x
      JOIN discovery_leads AS e ON e.id = x.lead_id
      LEFT JOIN discovery_decisions AS d ON d.lead_id = e.id
      LEFT JOIN discovery_controller_responses AS c ON c.lead_id = e.id
    )
    SELECT l.candidate, d.receipt AS decision, c.receipt AS controller,
      (SELECT json_object('leadId', p.id, 'occurredAt', p.occurred,
          'decision', json(p.decision), 'controller', json(p.controller))
        FROM decided AS p
        WHERE p.subject IS NOT NULL AND p.id != l.id
          AND p.check_name = json_extract(l.candidate, '$.check')
          AND p.subject = json_extract(l.candidate, '$.subject')
          AND p.occurred < json_extract(l.candidate, '$.occurredAt')
        ORDER BY p.occurred DESC LIMIT 1) AS earlier
    FROM discovery_latest AS s JOIN json_each(s.ids) AS keys JOIN discovery_leads AS l ON l.id = keys.value
    LEFT JOIN discovery_decisions AS d ON d.lead_id = l.id
    LEFT JOIN discovery_controller_responses AS c ON c.lead_id = l.id
    WHERE ?1 IS NULL OR l.id = ?1 ORDER BY keys.key`)
    .all(leadId ?? null);
  return rows.map(({ candidate, decision, controller, earlier }) => ({
    ...(JSON.parse(candidate) as DiscoveryCandidate),
    decision: decision === null ? null : (JSON.parse(decision) as DiscoveryDecision),
    controllerResponse: controller === null ? null : (JSON.parse(controller) as ControllerResponse),
    cameBack: cameBack(earlier),
  }));
}

/** Saves the first decision on a lead. Returns null, and keeps the saved decision, when the lead
 * already has one. */
export function saveDecision(
  db: Database,
  input: DiscoveryDecisionInput,
  maker: string
): DiscoveryDecision | null {
  const receipt: DiscoveryDecision = {
    leadId: input.leadId,
    action: input.action,
    maker,
    decidedAt: new Date().toISOString(),
    reason: input.action === "dismiss" ? input.reason : null,
  };
  const saved = db
    .query("INSERT INTO discovery_decisions VALUES (?, ?) ON CONFLICT (lead_id) DO NOTHING")
    .run(receipt.leadId, JSON.stringify(receipt));
  return saved.changes === 1 ? receipt : null;
}

/** Saves the first controller answer to a lead, and refuses a second one. */
export function recordControllerResponse(
  path: string,
  { leadId, ...input }: ControllerResponseInput
): ControllerResponse {
  using db = new Database(path, { readwrite: true });
  db.exec("PRAGMA busy_timeout = 250; PRAGMA foreign_keys = ON;");
  return db
    .transaction(() => {
      if (!db.query("SELECT 1 FROM discovery_leads WHERE id = ?").get(leadId))
        throw new Error("No saved Discovery lead has that ID.");
      const response: ControllerResponse = { ...input, recordedAt: new Date().toISOString() };
      const saved = db
        .query(
          "INSERT INTO discovery_controller_responses VALUES (?, ?) ON CONFLICT (lead_id) DO NOTHING"
        )
        .run(leadId, JSON.stringify(response));
      if (saved.changes !== 1) throw new Error("The lead already has a controller answer.");
      return response;
    })
    .immediate();
}
