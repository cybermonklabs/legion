import { describe, expect, test } from "bun:test";
import { earlierRow, releaseSmokeFixture, rowLimit, tag, verdict } from "./release-smoke.fixture";

describe.concurrent("release-smoke.sh", () => {
  const { earlier, smoke } = releaseSmokeFixture();

  test.serial(
    "an ordinary row that fails after 31 seconds still records its error",
    async () => {
      const failed = await smoke([tag, earlierRow, "--earlier", earlier], {
        row: "unexpected",
        rowDelay: 31,
      });
      expect(verdict(failed), failed.stderr).toMatchObject({
        code: 1,
        result: "FAIL",
        rows: [`${earlierRow} FAIL`],
      });
      expect(failed.record?.rows[0]?.detail).toContain("the row failed");
    },
    rowLimit("delayed")
  );
});
