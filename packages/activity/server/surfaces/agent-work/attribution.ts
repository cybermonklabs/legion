import type { Database } from "bun:sqlite";
import { belongingPeriods } from "../../model/session-spans";
import type { AgentWorkSession } from "./source";

const direct = "d.channel IN ('envoy-agent', 'codex-agent')";
const affected = "SELECT host,session_id,bucket_at,name,channel FROM agent_work_delivery_updates";

function issueAt(host: string, session: string) {
  return `(SELECT CASE WHEN count(DISTINCT p.issue_key) = 1 AND
      max(p.from_at <= d.first_at AND p.to_at > d.last_at) = 1 THEN min(p.issue_key) END
    FROM agent_work_issue_periods p WHERE p.host = ${host} AND p.session_id = ${session}
      AND p.from_at <= d.last_at AND p.to_at > d.first_at)`;
}

/** Resolves direct delivery endpoints using the core memberships published in this transaction. */
export function attributeDeliveries(
  db: Database,
  changed: readonly AgentWorkSession[] | null,
  changedPeers: ReadonlySet<string>,
  hosts: ReadonlyMap<string, string[]>
) {
  if (!db.query("SELECT 1 FROM agent_work_deliveries LIMIT 1").get()) return;
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_issue_periods (
      host TEXT, session_id TEXT, issue_key TEXT, from_at INTEGER, to_at INTEGER,
      PRIMARY KEY (host,session_id,from_at,to_at,issue_key)
    ) WITHOUT ROWID;
    DELETE FROM agent_work_issue_periods;`);
  let members = "SELECT * FROM memberships";
  if (changed) {
    db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_delivery_updates (
        host TEXT,session_id TEXT,bucket_at INTEGER,name TEXT,channel TEXT,
        PRIMARY KEY (host,session_id,bucket_at,name,channel)
      ) WITHOUT ROWID;
      CREATE TEMP TABLE IF NOT EXISTS agent_work_delivery_members (
        host TEXT,session_id TEXT,PRIMARY KEY (host,session_id)
      ) WITHOUT ROWID;
      DELETE FROM agent_work_delivery_updates;
      DELETE FROM agent_work_delivery_members;`);
    const update = "INSERT OR IGNORE INTO agent_work_delivery_updates";
    const columns = "d.host,d.session_id,d.bucket_at,d.name,d.channel";
    const recipients = db.query(`${update} SELECT ${columns} FROM agent_work_deliveries d
      WHERE d.host = ? AND d.session_id = ?`);
    const senders = db.query(`${update} SELECT ${columns} FROM agent_work_deliveries d
      WHERE d.peer_host = ? AND d.peer_session = ?`);
    for (const pair of changed) {
      recipients.run(...pair);
      senders.run(...pair);
    }
    const peerRows = db.query(
      `${update} SELECT ${columns} FROM agent_work_deliveries d WHERE d.peer_session = ?`
    );
    const resolve = db.query(`UPDATE agent_work_deliveries SET peer_host =
      CASE WHEN host IN (SELECT value FROM json_each(?)) THEN host ELSE ? END WHERE peer_session = ?`);
    for (const peer of changedPeers) {
      const candidates = hosts.get(peer) ?? [];
      peerRows.run(peer);
      resolve.run(
        JSON.stringify(candidates),
        candidates.length === 1 ? (candidates[0] ?? null) : null,
        peer
      );
    }
    db.run(`INSERT OR IGNORE INTO agent_work_delivery_members
      SELECT host,session_id FROM agent_work_delivery_updates
      UNION ALL SELECT d.peer_host,d.peer_session FROM agent_work_delivery_updates u
      CROSS JOIN agent_work_deliveries d USING (host,session_id,bucket_at,name,channel)
      WHERE ${direct} AND d.peer_host IS NOT NULL AND d.peer_session IS NOT NULL`);
    members = `SELECT m.* FROM agent_work_delivery_members u
      CROSS JOIN memberships m ON m.host=u.host AND m.session_id=u.session_id`;
  }
  db.run(`INSERT OR IGNORE INTO agent_work_issue_periods SELECT host,session_id,issue_key,from_at,to_at
    FROM (${belongingPeriods(members, "issue")})`);
  db.run(`UPDATE agent_work_deliveries AS d SET target_issue = ${issueAt("d.host", "d.session_id")},
    source_issue = CASE WHEN ${direct} AND d.peer_host IS NOT NULL AND d.peer_session IS NOT NULL
      THEN ${issueAt("d.peer_host", "d.peer_session")} END
    ${changed ? `WHERE (d.host,d.session_id,d.bucket_at,d.name,d.channel) IN (${affected})` : ""}`);
}
