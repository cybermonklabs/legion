import { afterAll, afterEach, beforeAll, beforeEach } from "bun:test";
import { appendFileSync, readFileSync } from "node:fs";
import { relative } from "node:path";

const progress = process.env.DISPATCH_UNIT_REPEAT_PROGRESS;

if (process.env.DISPATCH_UNIT_REPEAT_NAMES_ONLY === "1") {
  beforeEach(() => {
    throw new Error("unit-repeat: a run for the rows' names alone, so no row's body runs");
  });
} else if (progress !== undefined && progress !== "") {
  const load = crypto.randomUUID();
  const write = (event: "run" | "start" | "end" | "done") =>
    appendFileSync(progress, `${JSON.stringify({ event, load, at: Date.now() })}\n`);
  appendFileSync(
    progress,
    `${JSON.stringify({
      event: "load",
      load,
      at: Date.now(),
      file: relative(process.cwd(), Bun.main),
      pid: process.pid,
      atOnce: /\.concurrent\b/.test(readFileSync(Bun.main, "utf8")),
    })}\n`
  );
  beforeAll(() => write("run"));
  beforeEach(() => write("start"));
  afterEach(() => write("end"));
  afterAll(() => write("done"));
}
