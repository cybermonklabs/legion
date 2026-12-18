import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowLimit, runBounded } from "./bounded-subprocess";

// Biome's React rules (its React domain: the rules of hooks, keys and props) hold web/src only
// because the root biome.json turns the domain on for web/src by name. Biome turns the domain on
// by itself only where it reads a React version in the package's manifest, and
// packages/dispatch/package.json names React from the workspace catalog (`"react": "catalog:"`),
// in which Biome 2.5.15 reads no version: from #7053 until the domain was named, no React rule ran
// on any file, and every suppression written for one was reported unused. The row plants hooks
// and components that break the rules in each override region of biome.json, in a tree that holds
// the root's biome.json and this package's manifest, and runs Biome there.

const dispatch = fileURLToPath(new URL("../../", import.meta.url));
/** The configuration the package's Biome reads: the repository root's. */
const BIOME_CONFIG = fileURLToPath(new URL("../../../../biome.json", import.meta.url));
const scratch = temporaryDirectories("react-lint-rules");

/** A hook that leaves out a dependency its effect reads: the effect is on line 5. */
const HOOK = `import { useEffect, useState } from "react";

export function useProbe(items: readonly string[]): number {
  const [count, setCount] = useState(0);
  useEffect(() => {
    setCount(items.length);
  }, []);
  return count;
}
`;

/** A component whose effect leaves out a dependency (line 5) and whose list is keyed by its
 *  index (line 11). */
const COMPONENT = `import { useEffect, useState } from "react";

export function Probe({ items }: { items: readonly string[] }) {
  const [count, setCount] = useState(0);
  useEffect(() => {
    setCount(items.length);
  }, []);
  return (
    <ul data-count={count}>
      {items.map((item, index) => (
        <li key={index}>{item}</li>
      ))}
    </ul>
  );
}
`;

const MISSING_DEPENDENCY = "lint/correctness/useExhaustiveDependencies:5";
const INDEX_KEY = "lint/suspicious/noArrayIndexKey:11";

/** A file in each distinct override region of biome.json under web/src, a test file among them,
 *  with what Biome must report in it. */
const PLANTED: Record<string, { text: string; found: string[] }> = {
  "features/doc/editor.ts": { found: [MISSING_DEPENDENCY], text: HOOK },
  "features/doc/logic/probe.ts": { found: [MISSING_DEPENDENCY], text: HOOK },
  "features/doc/ui/Probe.tsx": { found: [MISSING_DEPENDENCY, INDEX_KEY], text: COMPONENT },
  "features/doc/Probe.test.tsx": { found: [MISSING_DEPENDENCY, INDEX_KEY], text: COMPONENT },
  "features/doc/Probe.tsx": { found: [MISSING_DEPENDENCY, INDEX_KEY], text: COMPONENT },
  "features/refs/AgentName.tsx": { found: [MISSING_DEPENDENCY, INDEX_KEY], text: COMPONENT },
};

test(
  "Biome reports a missing hook dependency and an index key in each override region under web/src",
  async () => {
    const root = scratch();
    copyFileSync(BIOME_CONFIG, join(root, "biome.json"));
    // Biome's VCS settings read the root's ignore file; a tree without one stops the run.
    writeFileSync(join(root, ".gitignore"), "node_modules\n");
    const tree = join(root, "packages/dispatch");
    mkdirSync(tree, { recursive: true });
    copyFileSync(join(dispatch, "package.json"), join(tree, "package.json"));
    symlinkSync(join(dispatch, "node_modules"), join(tree, "node_modules"));
    for (const [path, { text }] of Object.entries(PLANTED)) {
      const file = join(tree, "web/src", path);
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, text);
    }
    const { stderr, stdout } = await runBounded({
      argv: [
        join(tree, "node_modules/.bin/biome"),
        "lint",
        "--reporter=github",
        "--max-diagnostics=none",
        "web/src",
      ],
      bound: "short",
      cwd: tree,
      from: import.meta.url,
    });
    const found = new Map<string, string[]>();
    const prefix = `${join(tree, "web/src")}/`;
    for (const match of `${stdout}${stderr}`.matchAll(
      /^::error title=(lint\/(?:correctness\/useExhaustiveDependencies|suspicious\/noArrayIndexKey)),file=([^,]+),line=(\d+)/gm
    )) {
      const path = (match[2] ?? "").replace(prefix, "");
      found.set(path, [...(found.get(path) ?? []), `${match[1]}:${match[3]}`].sort());
    }
    for (const [path, planted] of Object.entries(PLANTED)) {
      expect({ path, found: found.get(path) }).toEqual({ path, found: planted.found });
    }
  },
  rowLimit("short")
);
