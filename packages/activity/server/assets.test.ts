import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { serveAssets } from "./assets";

// A busy shared disk must not set the time of a row that creates files. Each row gets its own
// folder in one folder of the file, which is removed once after the last row: a removal starts a
// process, and one for each row took most of this file's time on a loaded machine.
const rows = temporaryDirectory("activity-assets", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const directory = () => mkdtempSync(join(rows, "row-"));

test("serves the app and built asset but never substitutes HTML for a missing asset", async () => {
  const root = await directory();
  await Bun.write(join(root, "site/index.html"), "<!doctype html><title>Activity</title>");
  await Bun.write(join(root, "site/assets/entry-1.js"), "void 1;");
  await Bun.write(join(root, "private.txt"), "private data");
  const get = serveAssets(join(root, "site"));
  expect(await (await get("/timeline")).text()).toContain("<title>Activity</title>");
  expect(await (await get("/assets/entry-1.js")).text()).toBe("void 1;");
  expect((await get("/assets/missing.js")).status).toBe(404);
  expect((await get("/assets/%2e%2e%2f%2e%2e%2fprivate.txt")).status).toBe(404);
});
