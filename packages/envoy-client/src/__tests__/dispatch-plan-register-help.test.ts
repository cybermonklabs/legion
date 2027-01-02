import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { PLAN_ARCHIVE_RULE } from "../dispatch-architect-command-list";

const ROOT = join(import.meta.dir, "..", "..", "..", "..");
const GUIDE = join(ROOT, "docs", "site", "src", "content", "docs", "legion", "troubleshooting.md");

const makeDirectory = temporaryDirectories("dispatch-plan-register-help");

test("the built dispatch command's plan register --help prints the whole archive rule", () => {
  const dist = makeDirectory();
  const build = Bun.spawnSync([
    "bash",
    join(import.meta.dir, "..", "..", "scripts", "build-dispatch-cli.sh"),
    dist,
  ]);
  expect(build.exitCode, build.stderr.toString()).toBe(0);
  const help = Bun.spawnSync(
    [process.execPath, join(dist, "dispatch.js"), "plan", "register", "--help"],
    { env: { ...bunCacheOff, PATH: process.env["PATH"] ?? "", HOME: makeDirectory() } }
  );

  expect(help.exitCode, help.stderr.toString()).toBe(0);
  expect(help.stdout.toString()).toContain(PLAN_ARCHIVE_RULE);
});

test("the guide's paragraph on cancellations points to dispatch plan register --help", () => {
  const paragraphs = readFileSync(GUIDE, "utf8")
    .split("\n\n")
    .filter((paragraph) => paragraph.includes("`cancellations`"));

  expect(paragraphs).toHaveLength(1);
  expect(paragraphs[0]).toContain("`dispatch plan register --help`");
});
