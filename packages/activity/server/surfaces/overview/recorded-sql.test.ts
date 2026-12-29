import { test } from "bun:test";
import { replaySql } from "../../sources/sql-workload";
import {
  checkCheckin,
  checkNextCheckin,
  checkNextWork,
  checkWork,
  runOverviewSqlFixture,
} from "./sql-fixture";

const recordings = new URL("./recorded-sql.json", import.meta.url);

async function replay(checks: Parameters<typeof runOverviewSqlFixture>[1]) {
  const replay = replaySql(await Bun.file(recordings).json());
  await runOverviewSqlFixture(replay.read, checks);
  replay.assertUsed();
}

test("prepares the check-in's Dispatch records from the recorded responses to the exact refresh SQL", () =>
  replay({ first: checkCheckin }));

test("dates a prerequisite from the first snapshot that holds its link, from the recorded work SQL", () =>
  replay({ first: checkWork }));

test("a refresh after a kept one reads only the work records written since it, and its rows equal a refresh that kept nothing, from the recorded work SQL", () =>
  replay({ next: checkNextWork }));

test("a refresh after a kept one reads the check-in receipts since it in one window read, from the recorded SQL", () =>
  replay({ next: checkNextCheckin }));
