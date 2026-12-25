import { test } from "bun:test";
import { replaySql } from "../../sources/sql-workload";
import { routes } from "./index";
import { checkRefresh, checkRoutes, runPullsSqlFixture } from "./sql-fixture";

const recordings = new URL("./recorded-sql.json", import.meta.url);

test("prepares the Pulls tables from the recorded responses to the exact refresh SQL", async () => {
  const replay = replaySql(await Bun.file(recordings).json());
  await runPullsSqlFixture(replay.read, checkRefresh);
  replay.assertUsed();
});

test("serves the prepared pull requests on both sides of a review's receipt", async () => {
  const replay = replaySql(await Bun.file(recordings).json());
  await runPullsSqlFixture(replay.read, checkRoutes, routes);
});
