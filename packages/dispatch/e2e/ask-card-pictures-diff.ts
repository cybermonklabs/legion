import { spawnSync } from "node:child_process";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, normalize } from "node:path";

const pixelmatch = "pixelmatch@5.3.0";

export interface PictureComparison {
  readonly name: string;
  readonly width: number;
  readonly height: number;
  readonly changed: number;
  readonly share: number;
  readonly demoWidth: number;
  readonly demoHeight: number;
  readonly sizeMismatch: boolean;
}

function sizeOf(file: string): { width: number; height: number } {
  const header = readFileSync(file).subarray(16, 24);
  return { height: header.readUInt32BE(4), width: header.readUInt32BE(0) };
}

export function comparePicture(
  name: string,
  built: string,
  demo: string,
  diff: string
): PictureComparison {
  const { width, height } = sizeOf(built);
  const demoSize = sizeOf(demo);
  const sizes = { demoHeight: demoSize.height, demoWidth: demoSize.width };
  if (demoSize.width !== width || demoSize.height !== height) {
    return {
      ...sizes,
      changed: width * height,
      height,
      name,
      share: 1,
      sizeMismatch: true,
      width,
    };
  }
  const run = spawnSync("bunx", [pixelmatch, built, demo, diff, "0.1"], { encoding: "utf8" });
  if (run.status !== 0 && run.status !== 66) {
    throw new Error(
      `${pixelmatch} could not compare ${name} (exit ${run.status}): ${run.stderr}${run.stdout}`
    );
  }
  const changed = Number(/different pixels: (\d+)/.exec(run.stdout)?.[1]);
  if (!Number.isFinite(changed)) {
    throw new Error(
      `${pixelmatch} gave no count of the pixels of ${name} that differ: ${run.stdout}`
    );
  }
  return {
    ...sizes,
    changed,
    height,
    name,
    share: changed / (width * height),
    sizeMismatch: false,
    width,
  };
}

export function comparePictures(
  names: readonly string[],
  builtDir: string,
  demoDir: string,
  outDir: string
): PictureComparison[] {
  const out = normalize(outDir);
  mkdirSync(out, { recursive: true });
  const comparisons = names.map((name) => {
    const built = join(out, `${name}.png`);
    if (join(builtDir, `${name}.png`) !== built) copyFileSync(join(builtDir, `${name}.png`), built);
    const demo = join(out, `${name}.demo.png`);
    copyFileSync(join(demoDir, `${name}.png`), demo);
    return comparePicture(name, built, demo, join(out, `${name}.diff.png`));
  });
  writeFileSync(join(out, "report.json"), `${JSON.stringify(comparisons, null, 2)}\n`);
  writeFileSync(
    join(out, "report.md"),
    [
      "| Picture | Changed pixels | Share | Note |",
      "| --- | ---: | ---: | --- |",
      ...comparisons.map(
        (one) =>
          `| ${one.name} | ${one.changed} | ${(one.share * 100).toFixed(2)}% | ${
            one.sizeMismatch
              ? `size ${one.width}x${one.height}, the demo's ${one.demoWidth}x${one.demoHeight}: not compared`
              : ""
          } |`
      ),
      "",
    ].join("\n")
  );
  return comparisons;
}
