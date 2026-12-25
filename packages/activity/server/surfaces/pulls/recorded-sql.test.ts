import { test } from "bun:test";
import { routes } from "./index";
import { checkRefresh, checkRoutes, replayPullsSql, runPullsSqlFixture } from "./sql-fixture";

test("publishes the Pulls tables from the recorded answers to the exact refresh SQL, and serves them on both sides of a review's receipt", async () => {
  const replay = await replayPullsSql();
  await runPullsSqlFixture(
    replay.read,
    async (fixture) => {
      checkRefresh(fixture);
      await checkRoutes(fixture);
    },
    routes
  );
  replay.assertUsed();
});
