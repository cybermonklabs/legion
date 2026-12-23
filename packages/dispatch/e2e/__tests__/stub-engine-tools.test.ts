import { expect, test } from "bun:test";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

import { type Har, statusesByRoute } from "../stub/recording";
import { committedRecordings, recordingsUnder } from "../stub/recordings";

const compare = new URL("../tools/compare-recordings.ts", import.meta.url).pathname;
const runner = new URL("../stub-browser-run.sh", import.meta.url).pathname;

function withScratch(run: (root: string) => void) {
  const root = mkdtempSync(join(tmpdir(), "stub-engine-tools-"));
  try {
    run(root);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

test("the nightly comparison names unrecorded engines and still fails on Chromium drift", () => {
  withScratch((fresh) => {
    const files = recordingsUnder(committedRecordings).filter((name) =>
      /^(stub|stub-phone|stub-layout)\//.test(name)
    );
    expect(files.length).toBeGreaterThan(0);
    for (const name of files) {
      mkdirSync(dirname(join(fresh, name)), { recursive: true });
      symlinkSync(join(committedRecordings, name), join(fresh, name));
    }
    const command = [process.execPath, compare, fresh];
    const matching = Bun.spawnSync(command);
    expect(matching.exitCode, matching.stderr.toString()).toBe(0);
    for (const project of ["stub-firefox", "stub-webkit", "stub-webkit-iphone"]) {
      expect(matching.stdout.toString().split("\n")).toContain(`not re-recorded: ${project}`);
    }

    const changed = files.find((name) => name.startsWith("stub/"));
    if (changed === undefined) throw new Error("no stub recording to use as the drift control");
    const path = join(fresh, changed);
    const har = JSON.parse(readFileSync(path, "utf8")) as Har;
    expect(statusesByRoute(har).size).toBeGreaterThan(0);
    for (const entry of har.log.entries) entry.response.status = 599;
    unlinkSync(path);
    writeFileSync(path, JSON.stringify(har));
    const drift = Bun.spawnSync(command);
    expect(drift.exitCode, drift.stderr.toString()).toBe(1);
    expect(drift.stderr.toString()).toContain(changed);
    expect(drift.stderr.toString()).toContain("599");
  });
});

test("the stub runner keeps the row count and exit status of a failed browser run", () => {
  withScratch((root) => {
    writeFileSync(
      join(root, "bunx"),
      "#!/bin/sh\necho 'Running 2 tests using 1 worker'\nexit 17\n",
      {
        mode: 0o755,
      }
    );
    const run = Bun.spawnSync(["bash", runner, "web-dist", "stub-webkit", "spec.e2e.ts"], {
      env: {
        ...process.env,
        PATH: `${root}:${process.env.PATH}`,
        TEST_SRCDIR: root,
        TEST_UNDECLARED_OUTPUTS_DIR: root,
      },
    });
    expect(run.exitCode, run.stderr.toString()).toBe(17);
    expect(readFileSync(join(root, "rows/alone-stub-webkit.txt"), "utf8")).toBe("2\n");
  });
});
