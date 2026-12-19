/** e2e/run-id-reporter.ts gives each test run a name of its own, and the run's end removes that
 *  name and what the update-refused group stored under it, from every project's output directory,
 *  and leaves another run's directory alone. A re-run of Playwright's UI or watch mode is such a
 *  run: the reporter is made again for it, and the name the run before it had must be gone. */
import { expect, test } from "bun:test";
import { existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { FullConfig } from "@playwright/test/reporter";

import RunIdReporter, { updateRefusedRunDirectory } from "../run-id-reporter";

const makeDirectory = temporaryDirectories("run-id-reporter-");

test("each run gets a name of its own, and its end removes the name and that run's directories only", () => {
  const root = makeDirectory();
  const outputDirs = [join(root, "a"), join(root, "b")];
  // Two projects share the first output directory, as projects that set none share the config's.
  const config = {
    projects: [outputDirs[0], outputDirs[1], outputDirs[0]].map((outputDir) => ({ outputDir })),
  } as unknown as FullConfig;
  const inherited = process.env.DISPATCH_E2E_RUN_ID;
  try {
    const first = new RunIdReporter();
    first.onBegin(config);
    const firstRun = process.env.DISPATCH_E2E_RUN_ID ?? "";
    expect(firstRun).toMatch(/^[0-9a-f-]{36}$/u);
    for (const outputDir of outputDirs) {
      mkdirSync(join(updateRefusedRunDirectory(outputDir, firstRun), "chromium-0"), {
        recursive: true,
      });
    }
    const otherRun = updateRefusedRunDirectory(outputDirs[0], "another-run");
    mkdirSync(otherRun, { recursive: true });

    first.onEnd();
    expect(process.env.DISPATCH_E2E_RUN_ID).toBeUndefined();
    for (const outputDir of outputDirs) {
      expect(existsSync(updateRefusedRunDirectory(outputDir, firstRun))).toBe(false);
    }
    expect(existsSync(otherRun)).toBe(true);

    const second = new RunIdReporter();
    second.onBegin(config);
    const secondRun = process.env.DISPATCH_E2E_RUN_ID ?? "";
    expect(secondRun).toMatch(/^[0-9a-f-]{36}$/u);
    expect(secondRun).not.toBe(firstRun);
    second.onEnd();
    expect(process.env.DISPATCH_E2E_RUN_ID).toBeUndefined();
  } finally {
    if (inherited === undefined) delete process.env.DISPATCH_E2E_RUN_ID;
    else process.env.DISPATCH_E2E_RUN_ID = inherited;
  }
});
