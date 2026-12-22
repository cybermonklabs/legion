import { createHash } from "node:crypto";
import { readdir, readFile, stat, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { paintWitnessGreenPrefix, verifyPaintWitnessPNG } from "./inbox-thread-parity-compare";

async function pngPaths(path: string): Promise<string[]> {
  if (!(await stat(path)).isDirectory()) return [path];
  const files: string[] = [];
  for (const entry of await readdir(path, { withFileTypes: true })) {
    const child = join(path, entry.name);
    if (entry.isDirectory()) files.push(...(await pngPaths(child)));
    else if (entry.isFile() && entry.name.endsWith(".png")) files.push(child);
  }
  return files;
}

if (import.meta.main) {
  try {
    const [option, output, ...inputs] = process.argv.slice(2);
    if (option !== "--out" || output === undefined || inputs.length === 0)
      throw new Error(
        "usage: bun e2e/acceptance/inbox-thread-native-paint-check.ts --out <report.json> <PNG|directory>..."
      );
    const files = new Set(
      (await Promise.all(inputs.map((path) => pngPaths(resolve(path))))).flat()
    );
    if (files.size === 0) throw new Error("no PNG inputs");
    const records: {
      path: string;
      sha256: string;
      width: number | null;
      height: number | null;
      green: boolean | null;
      error: string | null;
    }[] = [];
    for (const path of [...files].sort()) {
      const png = await readFile(path);
      const record = {
        path,
        sha256: createHash("sha256").update(png).digest("hex"),
        width: null as number | null,
        height: null as number | null,
        green: null as boolean | null,
        error: null as string | null,
      };
      try {
        const fast = await paintWitnessGreenPrefix(png);
        const image = verifyPaintWitnessPNG(png, fast);
        record.width = image.width;
        record.height = image.height;
        record.green = fast;
      } catch (error) {
        record.error = String(error);
      }
      records.push(record);
    }
    const summary = {
      files: records.length,
      distinctImages: new Set(records.map((record) => record.sha256)).size,
      matched: records.filter((record) => record.error === null).length,
      green: records.filter((record) => record.green === true).length,
      notGreen: records.filter((record) => record.green === false).length,
      failed: records.filter((record) => record.error !== null).length,
    };
    await writeFile(output, JSON.stringify({ schema: 1, inputs, summary, records }, null, 2));
    console.log(
      `${summary.failed === 0 ? "PASS" : "FAIL"}: native PNG witness equivalence, ${summary.files} files, ${summary.distinctImages} distinct images, ${summary.matched} matched, ${summary.green} green, ${summary.notGreen} not green, ${summary.failed} unavailable`
    );
    process.exitCode = summary.failed === 0 ? 0 : 1;
  } catch (error) {
    console.error(`ERROR: ${String(error)}`);
    process.exitCode = 1;
  }
}
