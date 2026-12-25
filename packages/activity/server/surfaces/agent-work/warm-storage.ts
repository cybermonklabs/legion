import type { Database } from "bun:sqlite";
import { attributeDeliveries } from "./attribution";
import { hasLaunchKinds } from "./launch-kinds";
import { type AgentWorkSession, agentWorkQuarterMs } from "./source";

type Range = readonly [host: string, sessionId: string, from: number, to?: number];
export interface WarmScope {
  from: number;
  replacements?: readonly { from: number; to: number }[];
  newlyCovered?: readonly { from: number; to: number }[];
  sessions: readonly AgentWorkSession[];
  facts: readonly Range[];
  launches: readonly Range[];
  children: readonly AgentWorkSession[];
  peerChanges: ReadonlySet<string>;
}

const tables = [
  {
    name: "activity",
    at: "bucket_at",
    keys: ["host", "session_id", "bucket_at", "kind", "name"],
    values: ["count", "timed", "duration_ms", "output_tokens", "first_at", "last_at"],
  },
  {
    name: "deliveries",
    at: "bucket_at",
    keys: ["host", "session_id", "bucket_at", "name", "channel"],
    values: [
      "count",
      "peer_session",
      "peer_host",
      "source_issue",
      "target_issue",
      "first_at",
      "last_at",
    ],
  },
  {
    name: "launches",
    at: "started_at",
    keys: ["host", "session_id", "child_session"],
    values: ["started_at", "ended_at", "name"],
  },
] as const;

/** The absence of these two tables marks a full replacement for the summary writer. */
export function clearWarmScope(db: Database) {
  db.exec(`DROP TABLE IF EXISTS temp.agent_work_refresh_sessions;
    DROP TABLE IF EXISTS temp.agent_work_refresh_quarters;`);
}

/** Declares the authoritative source and launch ranges for one incremental publication. */
export function stageWarmScope(db: Database, scope: WarmScope) {
  db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_refresh_sessions (
      host TEXT, session_id TEXT, PRIMARY KEY (host,session_id)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_refresh_quarters (
      host TEXT, session_id TEXT, bucket_at INTEGER, PRIMARY KEY (host,session_id,bucket_at)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_fact_ranges (
      host TEXT,session_id TEXT,from_at INTEGER,to_at INTEGER, PRIMARY KEY (host,session_id,from_at)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_launch_ranges (
      host TEXT,session_id TEXT,from_at INTEGER,to_at INTEGER, PRIMARY KEY (host,session_id,from_at)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_changed_children (
      host TEXT,session_id TEXT, PRIMARY KEY (host,session_id)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_next_launch_roles (
      host TEXT, session_id TEXT, child_session TEXT, role TEXT,
      PRIMARY KEY (host,session_id,child_session)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE IF NOT EXISTS agent_work_next_launch_kinds (
      host TEXT, session_id TEXT, child_session TEXT, kind TEXT,
      PRIMARY KEY (host,session_id,child_session)
    ) WITHOUT ROWID;
    DELETE FROM agent_work_refresh_sessions;
    DELETE FROM agent_work_refresh_quarters;
    DELETE FROM agent_work_fact_ranges;
    DELETE FROM agent_work_launch_ranges;
    DELETE FROM agent_work_changed_children;
    DELETE FROM agent_work_next_launch_roles;
    DELETE FROM agent_work_next_launch_kinds;`);
  const session = db.query("INSERT INTO agent_work_refresh_sessions VALUES (?,?)");
  for (const pair of scope.sessions) session.run(...pair);
  const facts = db.query("INSERT INTO agent_work_fact_ranges VALUES (?,?,?,?)");
  for (const [host, id, from, to] of scope.facts) facts.run(host, id, from, to ?? null);
  const launches = db.query("INSERT INTO agent_work_launch_ranges VALUES (?,?,?,?)");
  for (const [host, id, from, to] of scope.launches) launches.run(host, id, from, to ?? null);
  const child = db.query("INSERT INTO agent_work_changed_children VALUES (?,?)");
  for (const pair of scope.children) child.run(...pair);
  for (const { name, at, keys, values } of tables) {
    const columns = [...keys, ...values].join(",");
    for (const stage of ["old", "next"]) {
      db.exec(`CREATE TEMP TABLE IF NOT EXISTS agent_work_${stage}_${name} (${columns},
        PRIMARY KEY (${keys.join(",")})) WITHOUT ROWID;
        DELETE FROM agent_work_${stage}_${name};`);
    }
    const live = `agent_work_${name}`;
    const old = `INSERT OR IGNORE INTO agent_work_old_${name} SELECT d.* FROM`;
    const ranges = name === "launches" ? "agent_work_launch_ranges" : "agent_work_fact_ranges";
    db.run(`${old} ${live} d WHERE d.${at} < ?`, [scope.from]);
    for (const { from, to } of scope.replacements ?? [])
      db.run(`${old} ${live} d WHERE d.${at} >= ? AND d.${at} < ?`, [from, to]);
    db.run(
      `${old} ${ranges} r CROSS JOIN ${live} d USING (host,session_id)
      WHERE d.${at} >= r.from_at AND d.${at} < coalesce(r.to_at, 9223372036854775807)`
    );
  }
  db.run(`INSERT OR IGNORE INTO agent_work_old_launches SELECT d.* FROM agent_work_changed_children c
    CROSS JOIN agent_work_launches d ON d.host = c.host AND d.child_session = c.session_id`);
  for (const join of [
    "d.host = s.host AND d.session_id = s.session_id",
    "d.peer_host = s.host AND d.peer_session = s.session_id",
  ]) {
    db.run(`INSERT OR IGNORE INTO agent_work_old_deliveries SELECT d.* FROM agent_work_refresh_sessions s
      CROSS JOIN agent_work_deliveries d ON ${join}`);
  }
  const peer =
    db.query(`INSERT OR IGNORE INTO agent_work_old_deliveries SELECT * FROM agent_work_deliveries
    WHERE peer_session = ?`);
  for (const id of scope.peerChanges) peer.run(id);
}

/** Inserts prepared replacements into temporary tables without touching published facts. */
export function warmInsert(sql: string) {
  return sql.replace("INSERT INTO agent_work_", "INSERT INTO agent_work_next_");
}

/** Publishes only actual changes and records all affected quarter and endpoint keys. */
export function publishWarmScope(
  db: Database,
  generation: string,
  scope: WarmScope,
  hosts: ReadonlyMap<string, string[]>
) {
  if (scope.replacements?.length || scope.launches.some((range) => range[3] !== undefined))
    db.run(`INSERT OR IGNORE INTO agent_work_old_launches
      SELECT d.* FROM agent_work_next_launches n CROSS JOIN agent_work_launches d
        USING (host, session_id, child_session)`);
  const replaced = (scope.replacements ?? [])
    .map(() => "(d.bucket_at >= ? AND d.bucket_at < ?)")
    .join(" OR ");
  db.run(
    `INSERT OR IGNORE INTO agent_work_next_deliveries SELECT d.* FROM agent_work_old_deliveries d
    WHERE d.bucket_at >= ? AND NOT EXISTS (SELECT 1 FROM agent_work_fact_ranges r
      WHERE r.host = d.host AND r.session_id = d.session_id AND r.from_at <= d.bucket_at
      AND d.bucket_at < coalesce(r.to_at, 9223372036854775807))
      ${replaced ? `AND NOT (${replaced})` : ""}`,
    [scope.from, ...(scope.replacements ?? []).flatMap(({ from, to }) => [from, to])]
  );
  attributeDeliveries(db, generation, "agent_work_next_deliveries", scope.peerChanges, hosts);

  for (const { name, at, keys, values } of tables) {
    const live = `agent_work_${name}`;
    const old = `agent_work_old_${name}`;
    const next = `agent_work_next_${name}`;
    const keyList = keys.join(",");
    const compare = (left: string, right: string) =>
      values.map((column) => `${left}.${column} IS NOT ${right}.${column}`).join(" OR ");
    const select = (side: string) => {
      const bucket =
        name === "launches"
          ? `${side}.${at} - ((${side}.${at} % ${agentWorkQuarterMs} + ${agentWorkQuarterMs}) % ${agentWorkQuarterMs})`
          : `${side}.${at}`;
      return `SELECT ${side}.host,${side}.session_id,${bucket}`;
    };
    const left = `${old} o LEFT JOIN ${next} n USING (${keyList}) WHERE n.host IS NULL OR ${compare("o", "n")}`;
    const right = `${next} n LEFT JOIN ${old} o USING (${keyList}) WHERE o.host IS NULL OR ${compare("n", "o")}`;
    db.run(`INSERT OR IGNORE INTO agent_work_refresh_quarters ${select("o")} FROM ${left}
      UNION ALL ${select("n")} FROM ${right}`);
    for (const { from, to } of scope.newlyCovered ?? []) {
      const bounds = `n.${at} >= ?1 AND n.${at} < ?2`;
      const peers =
        name === "deliveries"
          ? `UNION ALL SELECT n.peer_host,n.peer_session,n.bucket_at FROM ${next} n
          WHERE ${bounds} AND n.peer_host IS NOT NULL AND n.peer_session IS NOT NULL`
          : "";
      db.run(
        `INSERT OR IGNORE INTO agent_work_refresh_quarters
        ${select("n")} FROM ${next} n WHERE ${bounds} ${peers}`,
        [from, to]
      );
    }
    if (name === "deliveries") {
      db.run(`INSERT OR IGNORE INTO agent_work_refresh_quarters
        SELECT o.peer_host,o.peer_session,o.bucket_at FROM ${old} o LEFT JOIN ${next} n USING (${keyList})
        WHERE o.peer_host IS NOT NULL AND o.peer_session IS NOT NULL AND (n.host IS NULL OR ${compare("o", "n")})
        UNION ALL
        SELECT n.peer_host,n.peer_session,n.bucket_at FROM ${next} n LEFT JOIN ${old} o USING (${keyList})
        WHERE n.peer_host IS NOT NULL AND n.peer_session IS NOT NULL AND (o.host IS NULL OR ${compare("n", "o")})`);
    }
    db.run(`DELETE FROM ${live} WHERE (${keyList}) IN
      (SELECT ${keys.map((field) => `o.${field}`).join(",")} FROM ${old} o LEFT JOIN ${next} n USING (${keyList}) WHERE n.host IS NULL)`);
    const columns = [...keys, ...values];
    db.run(`INSERT INTO ${live} (${columns.join(",")})
      SELECT ${columns.map((field) => `n.${field}`).join(",")} FROM ${right}
      ON CONFLICT (${keyList}) DO UPDATE SET ${values.map((field) => `${field}=excluded.${field}`).join(",")}`);
  }
  const metadata = hasLaunchKinds(db) ? ["roles", "kinds"] : ["roles"];
  for (const type of metadata)
    db.exec(`DELETE FROM agent_work_launch_${type} WHERE (host,session_id,child_session)
        IN (SELECT host,session_id,child_session FROM agent_work_old_launches
          UNION ALL SELECT host,session_id,child_session FROM agent_work_next_launches);
      INSERT INTO agent_work_launch_${type} SELECT * FROM agent_work_next_launch_${type};`);
}
