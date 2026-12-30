import type { Database } from "bun:sqlite";

/**
 * Counts a writer commit in the read model's commit stamp. It runs inside the write transaction
 * of the change it marks: a reader of the read model then sees the change and the new stamp
 * together or neither, so an answer kept under a stamp never describes rows of another commit.
 */
export function stampCommit(db: Database): void {
  if (!db.inTransaction)
    throw new Error("A commit stamp must be written in the transaction of the change it marks.");
  db.run("UPDATE generation SET commit_stamp = commit_stamp + 1");
}

/**
 * The read model's state for a cache key: its generation and the count of the writer's commits.
 * A publication gives a new generation; a history part, a refusal or a visibility hold commits
 * within one generation and moves the count. Null before the first generation.
 */
export function commitStamp(db: Database): string | null {
  const row = db
    .query<{ id: string | null; count: number }, []>(
      "SELECT id, commit_stamp AS count FROM generation"
    )
    .get();
  return row?.id == null ? null : `${row.id}/${row.count}`;
}
