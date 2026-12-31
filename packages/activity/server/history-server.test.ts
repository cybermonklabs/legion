import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { historyWebDirectory } from "./history-server";

const directories = temporaryDirectories("activity-history-server", {
  root: memoryRoot({ need: 1024 * 1024 }),
});

test("the history server serves the history build unless ACTIVITY_WEB_DIST names another page", () => {
  expect(historyWebDirectory({})).toBe(resolve(import.meta.dir, "../web/dist-history"));
  expect(historyWebDirectory({ ACTIVITY_WEB_DIST: "/srv/history-page" })).toBe("/srv/history-page");
});

test("without a built page the history server stops and names the command that builds it", async () => {
  const empty = directories();
  const child = Bun.spawn([process.execPath, resolve(import.meta.dir, "history-server.ts")], {
    env: { ...process.env, ACTIVITY_WEB_DIST: empty, ACTIVITY_PORT: "0" },
    stdout: "ignore",
    stderr: "pipe",
  });
  const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  expect(code).not.toBe(0);
  expect(stderr).toContain(`${empty} holds no built page: run \`bun run build:history\``);
});
