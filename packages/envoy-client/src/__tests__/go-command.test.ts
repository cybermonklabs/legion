import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { goOutput, goOutputSync } from "@legion/test-fixtures/go-command";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("go-command");

// A stand-in `go`, first on PATH, that runs `script`.
function standInGo(script: string) {
  const cwd = makeDirectory();
  const bin = join(cwd, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "go"), `#!/bin/sh\n${script}\n`, { mode: 0o755 });
  return { cwd, env: { ...process.env, PATH: `${bin}:${process.env.PATH}` } };
}

async function expectGoOutputEnding(script: string, ending: string) {
  const command = standInGo(script);
  await expect(goOutput(["version"], command)).rejects.toThrow(
    `go version in ${command.cwd} ${ending}:\n`
  );
}

function expectGoOutputSyncEnding(script: string, ending: string) {
  const command = standInGo(script);
  expect(() => goOutputSync(["version"], { ...command, quiet: true })).toThrow(
    `go version in ${command.cwd} ${ending}:\n`
  );
}

// Bun 1.4.4 reports a real-time signal by its number, and node:child_process reports one as exit 0.
describe.if(process.platform === "linux")("a real-time signal", () => {
  const numbered = [
    ["kill -36 $$", "was killed by signal 36"],
    ["kill -64 $$", "was killed by signal 64"],
  ] as const;

  test.each(numbered)(
    "goOutput fails a go that `%s` ends, saying how it ended",
    (script, ending) => expectGoOutputEnding(script, ending),
    20_000
  );

  test.each(numbered)(
    "goOutputSync fails a go that `%s` ends, saying how it ended",
    (script, ending) => expectGoOutputSyncEnding(script, ending),
    20_000
  );
});

const named = [
  ["kill -TERM $$", "was killed by signal SIGTERM"],
  ["exit 143", "exited 143"],
  ["exit 3", "exited 3"],
] as const;

test.each(named)(
  "goOutput fails a go that `%s` ends, saying how it ended",
  (script, ending) => expectGoOutputEnding(script, ending),
  20_000
);

test.each(named)(
  "goOutputSync fails a go that `%s` ends, saying how it ended",
  (script, ending) => expectGoOutputSyncEnding(script, ending),
  20_000
);

test(
  "goOutput and goOutputSync return what a go that exits 0 printed",
  async () => {
    const command = standInGo("echo printed");
    expect(await goOutput(["version"], command)).toBe("printed\n");
    expect(goOutputSync(["version"], { ...command, quiet: true })).toBe("printed\n");
  },
  20_000
);

test(
  "goOutput without an environment of its own finds go on PATH as the process has it then",
  async () => {
    const command = standInGo("echo the stand-in");
    const restore = captureEnvironment(["PATH"]);
    try {
      process.env.PATH = command.env.PATH;
      expect(await goOutput(["version"], { cwd: command.cwd })).toBe("the stand-in\n");
    } finally {
      restore();
    }
  },
  20_000
);
