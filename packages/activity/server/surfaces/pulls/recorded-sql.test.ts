import { expect, test } from "bun:test";
import { routes } from "./index";
import { checkRefresh, checkRoutes, replayPullsSql, runPullsSqlFixture } from "./sql-fixture";
import { at, eightReceiptStep } from "./sql-fixture-scenarios";
import { publishSteps, repo } from "./sql-fixture-store";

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

test("publishes all eight newest receipts, including the two check-linked jobs the old read missed", async () => {
  const replay = await replayPullsSql(eightReceiptStep.state);
  await publishSteps(
    () => replay.read,
    [eightReceiptStep],
    ({ db }) => {
      const rows = db
        .query<{ repo: string; number: number; newest: number }, []>(
          "SELECT repo, number, newest FROM pulls_newest ORDER BY repo, number"
        )
        .all();
      const receiptAt = (minute: number) => at(1350 + minute);
      expect(rows).toEqual([
        { repo, number: 71, newest: receiptAt(30) },
        { repo, number: 72, newest: receiptAt(160) },
        { repo, number: 73, newest: receiptAt(30) },
        { repo, number: 74, newest: receiptAt(161) },
        { repo, number: 75, newest: receiptAt(100) },
        { repo, number: 76, newest: receiptAt(30) },
        { repo, number: 77, newest: receiptAt(105) },
        { repo, number: 78, newest: receiptAt(115) },
      ]);
      const old = new Map([
        [71, receiptAt(30)],
        [72, receiptAt(30)],
        [73, receiptAt(30)],
        [74, receiptAt(100)],
        [75, receiptAt(100)],
        [76, receiptAt(30)],
        [77, receiptAt(105)],
        [78, receiptAt(115)],
      ]);
      expect(
        rows.filter(({ number, newest }) => newest !== old.get(number)).map(({ number }) => number)
      ).toEqual([72, 74]);
    }
  );
  replay.assertUsed();
});
