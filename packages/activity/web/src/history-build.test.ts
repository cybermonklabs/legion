import { expect, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { join, resolve } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { build } from "vite";
import packageJson from "../../package.json";
import { historyMode } from "../../vite.config";

// Each build writes a few megabytes; with less room in memory, the system temporary directory.
const directories = temporaryDirectories("activity-history-build", {
  root: memoryRoot({ need: 64 * 1024 * 1024 }),
});
const configFile = resolve(import.meta.dir, "../../vite.config.ts");
// Two whole browser builds of the package.
const buildRowGuardMs = 180_000;

/** Every file a build of the actual Vite config writes, as one text. */
async function builtText(mode: string): Promise<string> {
  const outDir = directories();
  await build({ configFile, mode, logLevel: "error", build: { outDir, emptyOutDir: true } });
  const files = await readdir(outDir, { recursive: true, withFileTypes: true });
  const texts = await Promise.all(
    files
      .filter((file) => file.isFile())
      .map((file) => Bun.file(join(file.parentPath, file.name)).text())
  );
  return texts.join("\n");
}

test(
  "the main build holds none of the issue history page, and the history build holds it alone",
  async () => {
    useRowGuard(buildRowGuardMs);
    expect(packageJson.scripts["build:history"]).toContain(`--mode ${historyMode}`);
    const main = await builtText("production");
    const history = await builtText(historyMode);
    // The page's read and its chart's style, which only the history page holds.
    for (const marker of ["/api/history", ".history-chart"]) {
      expect(main).not.toContain(marker);
      expect(history).toContain(marker);
    }
    // The Timeline's read: in the main build only.
    expect(main).toContain("/api/timeline");
    expect(history).not.toContain("/api/timeline");
  },
  buildRowGuardMs
);
