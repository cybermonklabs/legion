import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import { type SenderSession, sessionSenderSql } from "./summary-details";
import { containsGroup } from "./summary-group-sql";
import { type AgentWorkWindow, agentWorkReadySql } from "./window";

export const senderIndexMigration: Migration = {
  id: "agent-work.009",
  sql: `CREATE INDEX agent_work_deliveries_sender_at ON agent_work_deliveries (name, bucket_at)
    WHERE peer_host IS NOT NULL AND peer_session IS NOT NULL;`,
};

/** Resolves counted sender names without scanning all deliveries in the selected quarters. */
export function readPreparedSenderSessions(
  db: Database,
  windowBindings: readonly [string, string, number, number],
  senders: readonly { name: string; count: number }[],
  gaps: readonly AgentWorkWindow[] = []
): SenderSession[] {
  const candidates = senders.filter(({ name }) => name !== "Unknown sender");
  if (candidates.length === 0) return [];
  return db
    .query<SenderSession, [string, string, number, number, string]>(`
      SELECT e.name, min(e.peer_host) AS host, min(e.peer_session) AS session
      FROM json_each(?5) candidate
      CROSS JOIN agent_work_deliveries e
        ON e.name = json_extract(candidate.value, '$.name')
        AND e.bucket_at >= ?3 AND e.bucket_at < ?4
        ${agentWorkReadySql("e.bucket_at", gaps)}
        AND e.peer_host IS NOT NULL AND e.peer_session IS NOT NULL
      CROSS JOIN agent_work_summary_periods p
        ON p.scope_kind = ?1 AND p.scope_id = ?2 AND p.host = e.host AND p.session_id = e.session_id
        AND ${containsGroup}
      WHERE ${sessionSenderSql("e.channel", "e.name", "e.peer_session")}
      GROUP BY e.name
      HAVING sum(e.count) = max(json_extract(candidate.value, '$.count'))
        AND min(e.peer_host) = max(e.peer_host) AND min(e.peer_session) = max(e.peer_session)
    `)
    .all(...windowBindings, JSON.stringify(candidates));
}
