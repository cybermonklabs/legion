import { mkdirSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { timeLeft } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";
import { stopProcess } from "../envoy-stack";
import { runBundle } from "./reader";
import { loadCaptureFile, replay } from "./recordings";

const { values } = parseArgs({
  options: {
    capture: { type: "string" },
    bundle: { type: "string" },
    out: { type: "string" },
  },
});
if (!values.capture || !values.bundle || !values.out) {
  throw new Error(
    "Use replay.ts --capture <capture.json> --bundle <retained-dispatch.js> --out <dir>"
  );
}
timeLeft();
const capture = loadCaptureFile(resolve(values.capture));
const out = resolve(values.out);
mkdirSync(out, { recursive: true });
if (readdirSync(out).length !== 0) throw new Error(`Replay output ${out} must be empty`);
const work = mkdtempSync(join(tmpdir(), "kind-at-cut-replay-"));
const owned = new Set<Subprocess>();
const commands = Object.fromEntries(
  Object.entries(capture.runs).map(([name, run]) => [name, run.argv])
);
const recordings = new Map(Object.keys(commands).map((name) => [name, replay(capture, name)]));
let stopping: Promise<void> | undefined;
const stop = (): Promise<void> =>
  (stopping ??= (async () => {
    try {
      for (const child of owned) await stopProcess(child, "SIGINT");
    } finally {
      rmSync(work, { recursive: true, force: true });
    }
  })());
const onSignal = (signal: "SIGINT" | "SIGTERM") => {
  void stop().then(
    () => process.exit(signal === "SIGINT" ? 130 : 143),
    (error) => {
      console.error(error);
      process.exit(1);
    }
  );
};
const interrupted = () => onSignal("SIGINT");
const terminated = () => onSignal("SIGTERM");
process.once("SIGINT", interrupted);
process.once("SIGTERM", terminated);
try {
  const result = await runBundle(
    resolve(values.bundle),
    commands,
    work,
    fixtureSecret("dsp"),
    async (source, method, route) => {
      const recording = recordings.get(source);
      if (recording === undefined) throw new Error(`No recorded command ${source}`);
      return recording.exchange(method, route);
    },
    owned
  );
  writeFileSync(
    join(out, "replay.json"),
    `${JSON.stringify(
      {
        server_commit: capture.server.commit,
        captured_base_reader: capture.base_reader,
        ...result,
      },
      null,
      2
    )}\n`
  );
  if (result.failures.length !== 0) throw new Error(result.failures.join("\n"));
  console.log(`Replayed ${capture.server.commit}: ${join(out, "replay.json")}`);
} finally {
  await stop();
  process.off("SIGINT", interrupted);
  process.off("SIGTERM", terminated);
}
