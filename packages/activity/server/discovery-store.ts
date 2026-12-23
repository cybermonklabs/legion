import { Database } from "bun:sqlite";
import { mkdirSync } from "node:fs";
import { dirname } from "node:path";

export type Evidence = { label: string; url: string };
export type Episode = {
  key: string;
  title: string;
  reason: string;
  occurredAt: string;
  evidence: Evidence[];
};
export type Decision = "confirmed" | "dismissed";
export type Candidate = Omit<Episode, "key"> & {
  id: number;
  status: "candidate" | Decision;
  discoveredAt: string;
};
export type DiscoveryRun = {
  from: string;
  to: string;
  added: number;
  checks: { question: string; hits?: number; error?: string }[];
};
type DbCandidate = Omit<Candidate, "evidence"> & { evidence: string };

export interface DiscoveryStore {
  record(episodes: readonly Episode[]): number;
  list(): Candidate[];
  resolve(id: number, status: Decision): boolean;
  lastRun(): DiscoveryRun | null;
  recordRun(run: DiscoveryRun): void;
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
    CREATE TABLE IF NOT EXISTS latest_run (id INTEGER PRIMARY KEY CHECK(id=1), summary TEXT NOT NULL);`);
  const insert =
    db.query(`INSERT INTO candidates (key,title,reason,occurredAt,discoveredAt,evidence)
    VALUES ($key,$title,$reason,$occurredAt,$discoveredAt,$evidence) ON CONFLICT(key) DO NOTHING`);
  return {
    record: db.transaction((episodes: readonly Episode[]) => {
      const discoveredAt = new Date().toISOString();
      let inserted = 0;
      for (const { key, title, reason, occurredAt, evidence } of episodes) {
        inserted += insert.run({
          key,
          title,
          reason,
          occurredAt,
          discoveredAt,
          evidence: JSON.stringify(evidence),
        }).changes;
      }
      return inserted;
    }),
    list(): Candidate[] {
      return db
        .query<DbCandidate, []>(`SELECT id,title,reason,occurredAt,discoveredAt,evidence,status
        FROM candidates ORDER BY occurredAt DESC,id DESC LIMIT 200`)
        .all()
        .map((row) => ({ ...row, evidence: JSON.parse(row.evidence) as Evidence[] }));
    },
    resolve(id: number, status: Decision) {
      return (
        db.query("UPDATE candidates SET status=? WHERE id=? AND status='candidate'").run(status, id)
          .changes > 0
      );
    },
    lastRun() {
      const row = db
        .query<{ summary: string }, []>("SELECT summary FROM latest_run WHERE id=1")
        .get();
      return row ? (JSON.parse(row.summary) as DiscoveryRun) : null;
    },
    recordRun(run: DiscoveryRun) {
      db.query(
        "INSERT INTO latest_run (id,summary) VALUES (1,?) ON CONFLICT(id) DO UPDATE SET summary=excluded.summary"
      ).run(JSON.stringify(run));
    },
    close() {
      db.close();
    },
  };
}
