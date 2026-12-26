import { test } from "bun:test";
import { replaySql } from "../../sources/sql-workload";
import { checkCheckin, checkWork, runOverviewSqlFixture } from "./sql-fixture";

const recordings = new URL("./recorded-sql.json", import.meta.url);

async function replay(check: Parameters<typeof runOverviewSqlFixture>[1]) {
  const replay = replaySql(await Bun.file(recordings).json());
  await runOverviewSqlFixture(replay.read, check);
  replay.assertUsed();
}

test("prepares the check-in's Dispatch records from the recorded responses to the exact refresh SQL", () =>
  replay(checkCheckin));

test("dates a prerequisite from the first snapshot that holds its link, from the recorded work SQL", () =>
  replay(checkWork));
