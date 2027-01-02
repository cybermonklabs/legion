import {
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";

/** The repository root, which holds biome.json, .gitignore and the install. */
export const repositoryRoot = fileURLToPath(new URL("../../../../", import.meta.url));

/** The path of `file` from the repository root, as the package's lint target names it. */
export function repositoryPath(file: URL): string {
  return relative(repositoryRoot, fileURLToPath(file));
}

/**
 * Run `bun x --no-install @biomejs/biome <args>` in a new directory that holds the repository's biome.json and
 * .gitignore, a link to its install and `files` (repository paths and their text), as the package's lint target
 * runs Biome in a directory that holds only its inputs. Returns the exit code, the output, and the text of each file
 * after the run. The command names the installed package and installs nothing: `bun x biome` can run an unrelated
 * npm package named `biome`, which checks nothing and exits 0.
 */
export function runBiome(args: readonly string[], files: ReadonlyMap<string, string>) {
  const scratch = mkdtempSync(join(tmpdir(), "activity-biome-"));
  try {
    for (const name of ["biome.json", ".gitignore"])
      copyFileSync(join(repositoryRoot, name), join(scratch, name));
    symlinkSync(join(repositoryRoot, "node_modules"), join(scratch, "node_modules"));
    for (const [path, text] of files) {
      mkdirSync(dirname(join(scratch, path)), { recursive: true });
      writeFileSync(join(scratch, path), text);
    }
    const run = Bun.spawnSync([process.execPath, "x", "--no-install", "@biomejs/biome", ...args], {
      cwd: scratch,
      stdout: "pipe",
      stderr: "pipe",
    });
    return {
      exitCode: run.exitCode,
      output: `${run.stdout.toString()}${run.stderr.toString()}`,
      files: new Map(
        [...files.keys()].map((path) => [path, readFileSync(join(scratch, path), "utf8")])
      ),
    };
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

/**
 * The text that a recorder writes for each value at its file: its JSON in the repository's Biome format, so that
 * the package's lint target accepts the file. One Biome process formats them all.
 */
export function recordingTexts(recordings: readonly (readonly [URL, unknown])[]): string[] {
  const files = new Map(
    recordings.map(([file, value]) => [repositoryPath(file), `${JSON.stringify(value, null, 2)}\n`])
  );
  if (files.size !== recordings.length) throw new Error("Each recording needs a file of its own.");
  const formatted = runBiome(["format", "--write", ...files.keys()], files);
  if (formatted.exitCode !== 0)
    throw new Error(`Biome could not format the recordings: ${formatted.output}`);
  return [...formatted.files.values()];
}

/** The text that a recorder writes for `value` at `file`, as recordingTexts gives it. */
export function recordingText(file: URL, value: unknown): string {
  const [text] = recordingTexts([[file, value]]);
  if (text === undefined) throw new Error(`Biome gave no text for ${repositoryPath(file)}.`);
  return text;
}

/** Write `value` at `file` as recordingText gives it. */
export async function writeRecording(file: URL, value: unknown): Promise<void> {
  await Bun.write(file, recordingText(file, value));
}
