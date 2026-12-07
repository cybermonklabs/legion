import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { settled } from "@legion/test-fixtures/wait";

interface PackageManifest {
  readonly exports: Record<string, { readonly bun: string }>;
  readonly scripts: { readonly build: string };
}

const manifest = JSON.parse(
  readFileSync(new URL("../../package.json", import.meta.url), "utf-8")
) as PackageManifest;
// The build script writes the generated contracts first (`bun run --cwd ../.. contracts && `), then
// runs `bun build` over the entries.
const buildEntries = manifest.scripts.build
  .match(/(?:^|&& )bun build (.+) --outdir /)?.[1]
  .split(" ")
  .filter((entry) => entry.endsWith(".ts"));

// The row resolves and imports every build entry, and bun's unwritten 5,000 ms per-test default is
// a limit on that work rather than on a hang. Measured in a 2-CPU pod: 0.34 s idle; under 16 busy
// loops (8 x nproc), 8.46 s at most in a whole-suite run and 6.35 s with this file alone, which
// passes that default; the command's one guard covers it. An import that never resolves fails the
// wait for it by name.
test("exposes and resolves every package build entry", async () => {
  expect(buildEntries).toBeDefined();
  for (const entry of buildEntries ?? []) {
    const exportPath = `./${entry.slice("src/".length, -".ts".length)}`;
    expect(manifest.exports[exportPath]?.bun).toBe(`./${entry}`);
    // The runtime-selected specifier exercises each package export's actual resolver path.
    await settled(
      `the import of ${exportPath}`,
      import(`@legion/envoy-client/${exportPath.slice(2)}`)
    );
  }
});
