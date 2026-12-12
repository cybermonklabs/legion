import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

test("before and Bun compile offline and use the owned service", async () => {
  const { TEST_TMPDIR, BUN_SERVICE_TOOL_SENTINEL } = process.env;
  if (!TEST_TMPDIR || !BUN_SERVICE_TOOL_SENTINEL) {
    throw new Error("the service test environment is missing");
  }
  const before = JSON.parse(readFileSync(join(TEST_TMPDIR, "service-tools-before.json"), "utf8"));
  expect(before.stageArgument).toBe(`before:${BUN_SERVICE_TOOL_SENTINEL}`);
  const child = Bun.spawn(
    [
      process.execPath,
      join(import.meta.dir, "service-tools-fixture.ts"),
      `command:${BUN_SERVICE_TOOL_SENTINEL}`,
    ],
    { stdin: "ignore", stdout: "pipe", stderr: "pipe" }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ code, stderr, stdout }).toEqual({ code: 0, stderr: "", stdout: "" });
  const command = JSON.parse(readFileSync(join(TEST_TMPDIR, "service-tools-command.json"), "utf8"));
  expect(command).toEqual({ ...before, stageArgument: `command:${BUN_SERVICE_TOOL_SENTINEL}` });
  writeFileSync(
    join(import.meta.dir, "service-tools-receipts.json"),
    JSON.stringify({ before, command })
  );
});
