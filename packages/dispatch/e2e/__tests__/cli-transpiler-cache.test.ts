import { expect, test } from "bun:test";
import { existsSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  cliTranspilerCacheEnv,
  cliTranspilerCacheVariable,
  openCliTranspilerCache,
} from "../cli-transpiler-cache";
import { rowLimit, runBounded } from "./bounded-subprocess";

const directories = temporaryDirectories("cli-transpiler-cache");
const moduleDirectories = temporaryDirectories("cli-transpiler-cache", { root: bunModuleRoot() });

const sourceBytes = 65_536;

function commandSource(word: "alpha" | "bravo"): string {
  const program =
    `console.log(JSON.stringify({ word: ${JSON.stringify(word)}, ` +
    `home: process.env.HOME, state: process.env.DISPATCH_STATE_DIR }));\n`;
  return `${program}//${"x".repeat(sourceBytes - program.length - 3)}\n`;
}

function piles(cache: string): string[] {
  const entries = readdirSync(cache, { encoding: "utf-8", recursive: true });
  return entries.filter((entry) => entry.endsWith(".pile"));
}

function start(command: string, home: string, label: string, runEnv: NodeJS.ProcessEnv) {
  return runBounded({
    argv: [process.execPath, command],
    bound: "short",
    cwd: home,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      DISPATCH_STATE_DIR: home,
      DISPATCH_E2E_CASE: label,
      ...cliTranspilerCacheEnv(runEnv),
    },
    from: import.meta.url,
  });
}

test(
  "a second start of the command under another HOME runs its edited source through the run's one transpiler cache, and the run's cleanup removes the cache and its variable",
  async () => {
    const command = join(moduleDirectories("command"), "dispatch.ts");
    const firstHome = directories("first-home");
    const secondHome = directories("second-home");
    const runEnv: NodeJS.ProcessEnv = {};
    const close = openCliTranspilerCache(runEnv);
    const cache = runEnv[cliTranspilerCacheVariable] ?? "";
    try {
      expect(cliTranspilerCacheEnv(runEnv)).toEqual({ BUN_RUNTIME_TRANSPILER_CACHE_PATH: cache });
      expect(piles(cache)).toEqual([]);

      const alpha = commandSource("alpha");
      const bravo = commandSource("bravo");
      expect([alpha.length, bravo.length]).toEqual([sourceBytes, sourceBytes]);

      writeFileSync(command, alpha);
      const first = await start(command, firstHome, "first", runEnv);
      expect({ code: first.code, stderr: first.stderr }, first.named).toEqual({
        code: 0,
        stderr: "",
      });
      expect(JSON.parse(first.stdout)).toEqual({
        word: "alpha",
        home: firstHome,
        state: firstHome,
      });
      const written = piles(cache);
      expect(written.length).toBeGreaterThan(0);

      writeFileSync(command, bravo);
      const second = await start(command, secondHome, "edited", runEnv);
      expect({ code: second.code, stderr: second.stderr }, second.named).toEqual({
        code: 0,
        stderr: "",
      });
      expect(JSON.parse(second.stdout)).toEqual({
        word: "bravo",
        home: secondHome,
        state: secondHome,
      });
      expect(piles(cache).filter((entry) => !written.includes(entry))).not.toEqual([]);

      expect(readdirSync(firstHome)).toEqual([]);
      expect(readdirSync(secondHome)).toEqual([]);
    } finally {
      close();
    }

    expect(existsSync(cache)).toBe(false);
    expect(runEnv[cliTranspilerCacheVariable]).toBeUndefined();
    expect(cliTranspilerCacheEnv(runEnv)).toEqual({});
  },
  rowLimit("short", "short")
);
