import { test } from "bun:test";
import { verifySkillTranscriptCoverage } from "../../sources/sql-controls";
import { type Recording, replaySql } from "../../sources/sql-workload";

test("replays observed ClickHouse results for Skills evidence", async () => {
  const file = Bun.file(new URL("./skills-recorded-sql.json", import.meta.url));
  const recordings: Recording[] = await file.json();
  const replay = replaySql(recordings);
  await verifySkillTranscriptCoverage((sql) => replay.read(sql, []));
  replay.assertUsed();
});
