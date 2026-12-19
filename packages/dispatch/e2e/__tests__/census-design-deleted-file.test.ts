import { expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, type Tree } from "./committed-tree";

// The design group reads the tracked files that exist in the working tree: a tracked file deleted
// there and not yet staged (a jj working copy keeps a deleted file in git's index until `jj new`;
// a plain `rm` does the same) is not read, so `bun run census:ui` and `bun run lint` pass on a
// change that only deletes a file.

const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-design-deleted");
const themePath = fileURLToPath(new URL("../../../design/src/theme.css", import.meta.url));
const tailwindPath = Bun.resolveSync(
  "tailwindcss/index.css",
  fileURLToPath(new URL("../..", import.meta.url))
);
const WEB = "packages/dispatch/web/src";

const tree: Tree = {
  [`${WEB}/styles.css`]: `@import ${JSON.stringify(tailwindPath)};\n@import ${JSON.stringify(themePath)};\n`,
  "packages/design/src/theme.css": readFileSync(themePath, "utf8"),
  [`${WEB}/features/kept/Kept.tsx`]: 'export const Kept = () => <div className="p-4" />;\n',
  [`${WEB}/features/gone/Gone.tsx`]: 'export const Gone = () => <div className="p-4" />;\n',
};

test(
  "a tracked file deleted in the working tree is not read, and the census passes",
  async () => {
    const repo = committed(scratch, tree);
    rmSync(join(repo, `${WEB}/features/gone/Gone.tsx`));
    const { code, stdout } = await runBounded({
      argv: [process.execPath, script, "--group", "design"],
      bound: "toolRun",
      cwd: join(repo, "packages/dispatch"),
      from: import.meta.url,
    });
    expect(stdout).not.toContain("UNKNOWN");
    expect(code).toBe(0);
  },
  rowLimit("toolRun")
);

test(
  "control: with every tracked file present, the census passes",
  async () => {
    const repo = committed(scratch, tree);
    const { code, stdout } = await runBounded({
      argv: [process.execPath, script, "--group", "design"],
      bound: "toolRun",
      cwd: join(repo, "packages/dispatch"),
      from: import.meta.url,
    });
    expect(stdout).toContain("files read: 3");
    expect(code).toBe(0);
  },
  rowLimit("toolRun")
);
