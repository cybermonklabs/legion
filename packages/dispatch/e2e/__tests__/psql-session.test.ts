import { expect, test } from "bun:test";
import { captureEnvironment } from "@legion/test-fixtures/environment";

import { resetSession, sql } from "../psql";

test("refuses when neither PLAYWRIGHT_DATABASE_URL nor DATABASE_URL names a database", async () => {
  resetSession();
  const restore = captureEnvironment(["DATABASE_URL", "PLAYWRIGHT_DATABASE_URL"]);
  delete process.env.DATABASE_URL;
  delete process.env.PLAYWRIGHT_DATABASE_URL;
  try {
    await expect(sql("SELECT 1")).rejects.toThrow(
      "PLAYWRIGHT_DATABASE_URL or DATABASE_URL must name the database for this e2e run"
    );
  } finally {
    restore();
  }
});
