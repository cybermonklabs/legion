import { Database } from "bun:sqlite";
import { mkdirSync } from "node:fs";
import { dirname } from "node:path";
import { discoveryFact } from "./discovery-facts";

export type Evidence = { label: string; url: string };
export type Episode = {
  key: string;
  title: string;
  reason: string;
  issueKey?: string;
  occurredAt: string;
  evidence: Evidence[];
};
export type Decision = "confirmed" | "dismissed";
export type DiscoveryScope = "all" | "tree";
export type Candidate = Omit<Episode, "key"> & {
  id: number;
  status: "candidate" | Decision;
  discoveredAt: string;
};
export type DiscoveryRun = {
  from: string;
  to: string;
  added: number;
  issueKeys?: readonly string[];
  checks: { question: string; hits?: number; error?: string }[];
};
type DbCandidate = Omit<Candidate, "evidence"> & { evidence: string };

export interface DiscoveryStore {
  record(episodes: readonly Episode[]): number;
  list(issueKeys?: readonly string[]): Candidate[];
  resolve(id: number, status: Decision): boolean;
  lastRun(scope?: DiscoveryScope): DiscoveryRun | null;
  recordRun(run: DiscoveryRun, scope?: DiscoveryScope): void;
  close(): void;
}

export function openDiscovery(path: string): DiscoveryStore {
  if (path !== ":memory:") mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const db = new Database(path, { strict: true });
  db.exec(`PRAGMA busy_timeout=5000;
    CREATE TABLE IF NOT EXISTS candidates (
      id INTEGER PRIMARY KEY, key TEXT NOT NULL UNIQUE, title TEXT NOT NULL, reason TEXT NOT NULL,
      occurredAt TEXT NOT NULL, discoveredAt TEXT NOT NULL, evidence TEXT NOT NULL,
      status TEXT NOT NULL DEFAULT 'candidate' CHECK(status IN ('candidate','confirmed','dismissed'))
    );
    CREATE TABLE IF NOT EXISTS candidate_issues (
      id INTEGER PRIMARY KEY REFERENCES candidates(id), issueKey TEXT NOT NULL
    );
    CREATE INDEX IF NOT EXISTS candidate_issues_issue ON candidate_issues(issueKey);
    CREATE TABLE IF NOT EXISTS latest_run (id INTEGER PRIMARY KEY CHECK(id=1), summary TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS latest_tree_run (id INTEGER PRIMARY KEY CHECK(id=1), summary TEXT NOT NULL);`);
  const insert =
    db.query(`INSERT INTO candidates (key,title,reason,occurredAt,discoveredAt,evidence)
    VALUES ($key,$title,$reason,$occurredAt,$discoveredAt,$evidence) ON CONFLICT(key) DO NOTHING`);
  const insertIssue = db.query("INSERT INTO candidate_issues (id,issueKey) VALUES (?,?)");
  return {
    record: db.transaction((episodes: readonly Episode[]) => {
      const discoveredAt = new Date().toISOString();
      let inserted = 0;
      for (const { key, title, reason, occurredAt, evidence, issueKey } of episodes) {
        const result = insert.run({
          key,
          title,
          reason,
          occurredAt,
          discoveredAt,
          evidence: JSON.stringify(evidence),
        });
        inserted += result.changes;
        if (issueKey && result.changes) insertIssue.run(result.lastInsertRowid, issueKey);
      }
      return inserted;
    }),
    list(issueKeys): Candidate[] {
      const rows = db
        .query<DbCandidate, [string | null]>(
          `SELECT c.id,c.title,c.reason,c.occurredAt,c.discoveredAt,c.evidence,c.status,i.issueKey
        FROM candidates c LEFT JOIN candidate_issues i ON c.id=i.id
        WHERE ?1 IS NULL OR i.issueKey IN (SELECT value FROM json_each(?1))
        ORDER BY c.occurredAt DESC,c.id DESC LIMIT 200`
        )
        .all(issueKeys ? JSON.stringify(issueKeys) : null);
      return rows.map((row) => {
        const evidence = JSON.parse(row.evidence) as Evidence[];
        return {
          ...row,
          reason: discoveryFact(row.title, row.reason, evidence),
          issueKey: row.issueKey ?? undefined,
          evidence: [...new Map(evidence.map((link) => [link.url, link])).values()],
        };
      });
    },
    resolve(id: number, status: Decision) {
      return (
        db.query("UPDATE candidates SET status=? WHERE id=? AND status='candidate'").run(status, id)
          .changes > 0
      );
    },
    lastRun(scope = "all") {
      const table = scope === "tree" ? "latest_tree_run" : "latest_run";
      const row = db
        .query<{ summary: string }, []>(`SELECT summary FROM ${table} WHERE id=1`)
        .get();
      return row ? (JSON.parse(row.summary) as DiscoveryRun) : null;
    },
    recordRun(run: DiscoveryRun, scope = "all") {
      const table = scope === "tree" ? "latest_tree_run" : "latest_run";
      db.query(
        `INSERT INTO ${table} (id,summary) VALUES (1,?) ON CONFLICT(id) DO UPDATE SET summary=excluded.summary`
      ).run(JSON.stringify(run));
    },
    close() {
      db.close();
    },
  };
}
