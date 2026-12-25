import type { Database } from "bun:sqlite";
import { belongingPeriods } from "../../model/session-spans";

const direct = "d.channel IN ('envoy-agent', 'codex-agent')";

function issueAt(host: string, session: string) {
  return `(SELECT CASE WHEN count(DISTINCT p.issue_key) = 1 AND
      max(p.from_at <= d.first_at AND p.to_at > d.last_at) = 1 THEN min(p.issue_key) END
    FROM agent_work_issue_periods p WHERE p.host = ${host} AND p.session_id = ${session}
      AND p.from_at <= d.last_at AND p.to_at > d.first_at)`;
}

/** Resolves delivery endpoints using the current core's membership periods. */
export function attributeDeliveries(
  db: Database,
  generation: string,
  table: "agent_work_deliveries" | "agent_work_next_deliveries",
  changedPeers: ReadonlySet<string>,
  hosts: ReadonlyMap<string, string[]>
) {
  if (!db.query(`SELECT 1 FROM ${table} LIMIT 1`).get()) return;
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_issue_periods (
      host TEXT, session_id TEXT, issue_key TEXT, from_at INTEGER, to_at INTEGER,
      PRIMARY KEY (host,session_id,from_at,to_at,issue_key)
    ) WITHOUT ROWID;
    DELETE FROM agent_work_issue_periods;`);
  let members = "SELECT * FROM memberships";
  if (table === "agent_work_next_deliveries") {
    if (changedPeers.size > 0) {
      const resolve = db.query(`UPDATE ${table} SET peer_host = ? WHERE peer_session = ?`);
      for (const peer of changedPeers) {
        const candidates = hosts.get(peer) ?? [];
        resolve.run(candidates.length === 1 ? (candidates[0] ?? null) : null, peer);
      }
    }
    members = `SELECT m.* FROM (
      SELECT DISTINCT host,session_id FROM ${table}
      UNION SELECT peer_host,peer_session FROM ${table} d
      WHERE ${direct} AND d.peer_host IS NOT NULL AND d.peer_session IS NOT NULL
    ) u CROSS JOIN memberships m ON m.host=u.host AND m.session_id=u.session_id`;
  }
  db.run(`INSERT OR IGNORE INTO agent_work_issue_periods SELECT host,session_id,issue_key,from_at,to_at
    FROM (${belongingPeriods(db, generation, members, "issue")})`);
  db.run(`UPDATE ${table} AS d SET target_issue = ${issueAt("d.host", "d.session_id")},
    source_issue = CASE WHEN ${direct} AND d.peer_host IS NOT NULL AND d.peer_session IS NOT NULL
      THEN ${issueAt("d.peer_host", "d.peer_session")} END`);
}
