/** The config e2e/__tests__/shard-split.test.ts runs one leg of two at a time through
 *  e2e/shard-reporter.ts, as the shard job runs a leg, to read the two row lists the reporter
 *  writes beside what Playwright itself lists and runs: the six rows of
 *  `writer-rows-free.fixture.ts` and `writer-rows-serial.fixture.ts`, in one fully parallel
 *  project. The rows take no fixture, so a run starts no browser and no stack, and its output
 *  directory is where the test says (`WRITER_ROWS_OUTPUT`), so a run leaves nothing in the tree. */
import { fileURLToPath } from "node:url";
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: fileURLToPath(new URL(".", import.meta.url)),
  testMatch: /writer-rows-(free|serial)\.fixture\.ts$/,
  outputDir: process.env.WRITER_ROWS_OUTPUT,
  workers: 1,
  retries: 0,
  projects: [{ fullyParallel: true, name: "writer" }],
});
