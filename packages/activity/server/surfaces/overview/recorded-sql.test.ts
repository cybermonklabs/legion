import { test } from "bun:test";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { replaySql } from "../../sources/sql-workload";
import { checkCheckin, checkDiscovery, checkWork, runOverviewSqlFixture } from "./sql-fixture";

const recordings = new URL("./recorded-sql.json", import.meta.url);
const directories = temporaryDirectories("overview-recorded-sql", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});

async function replay(check: Parameters<typeof runOverviewSqlFixture>[2]) {
  const replay = replaySql(await Bun.file(recordings).json());
  await runOverviewSqlFixture(replay.read, directories(), check);
  replay.assertUsed();
}

test("prepares the check-in's Dispatch records from the recorded responses to the exact refresh SQL", () =>
  replay(checkCheckin));

test("dates a prerequisite from the first snapshot that holds its link, from the recorded work SQL", () =>
  replay(checkWork));

test("finds each Discovery lead from the recorded responses to the exact check SQL", () =>
  replay(checkDiscovery));
