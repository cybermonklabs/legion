import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { processRow } from "./process-row";
import * as self from "./self-command";
import { probeServiceEntry, startService } from "./service.fixture";

// A busy shared disk must not set the time of a row that writes SQLite files.
const temp = temporaryDirectories("activity-self-command", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
// The compiled executable is about the size of the Bun binary, too large for memory. It and the
// service's entry are in one folder of the file, removed once after the last row: each removal
// starts a process.
const diskRoot = temporaryDirectory("activity-self-command-disk", { root: bunModuleRoot() });
const onDisk = () => mkdtempSync(join(diskRoot, "row-"));

test("a compiled entry runs itself with the arguments only; a script entry passes its path", () => {
  expect(self.selfCommand("/$bunfs/root/activity-server", "--read", "model")).toEqual([
    process.execPath,
    "--read",
    "model",
  ]);
  expect(self.selfCommand("/srv/activity/server/index.ts", "--refresh")).toEqual([
    process.execPath,
    "/srv/activity/server/index.ts",
    "--refresh",
  ]);
});

processRow(
  "a compiled executable that starts itself through selfCommand gives the child its own mode",
  async () => {
    const directory = onDisk();
    const entry = join(directory, "entry.ts");
    // The child prints the arguments after its own path; the parent starts one child only.
    await Bun.write(
      entry,
      `import { selfCommand } from ${JSON.stringify(join(import.meta.dir, "self-command.ts"))};
if (process.env.ACTIVITY_SELF_COMMAND_CHILD) {
  console.log(JSON.stringify(process.argv.slice(2)));
  process.exit(0);
}
const child = Bun.spawn({
  cmd: selfCommand(import.meta.path, "--refresh", "x"),
  env: { ...process.env, ACTIVITY_SELF_COMMAND_CHILD: "1" },
  stdout: "pipe",
});
process.stdout.write(await new Response(child.stdout).text());
`
    );
    const executable = join(directory, "entry");
    const build = Bun.spawnSync({
      cmd: [process.execPath, "build", entry, "--compile", "--outfile", executable],
      stdout: "pipe",
      stderr: "pipe",
    });
    expect([build.exitCode, build.stderr.toString()]).toEqual([0, ""]);
    const run = Bun.spawn({ cmd: [executable], stdout: "pipe", stderr: "inherit" });
    const printed = await new Response(run.stdout).text();
    expect(await run.exited).toBe(0);
    expect(JSON.parse(printed)).toEqual(["--refresh", "x"]);
  }
);

processRow(
  "the service starts its writer, read workers and surface children through selfCommand",
  async () => {
    const command = spyOn(self, "selfCommand");
    // Its processes load no Activity surface module, which took most of each one's start.
    const service = await startService(await temp(), await probeServiceEntry(onDisk()));
    try {
      // The answer comes after the child's start, which no request deadline counts.
      expect((await service.get("/api/probe/start", "question=where")).status).toBe(200);
      await until(
        "the surface child's answer",
        async () => (await (await service.get("/api/probe/answers")).json()).length > 0
      );
      const modes = () => command.mock.calls.map(([, ...args]) => args.join(" "));
      await until("the writer to start", () => modes().includes("--refresh"));
      expect(new Set(modes())).toEqual(
        new Set(["--read model", "--read store", "--refresh", "--surface probe"])
      );
    } finally {
      command.mockRestore();
      await service.stop();
    }
  }
);
