import { expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { recordingTexts, repositoryPath, runBiome } from "./recording-file";

// Each recording that a recorder writes through recording-file.ts.
const recordings = [
  "./testdata/recorded-sql.json",
  "./testdata/query-reads.json",
  "./testdata/experiment-sql.json",
  "../surfaces/experiment/testdata/experiment-changes-sql.json",
  "../surfaces/change-effect/testdata/recorded-sql.json",
  "../surfaces/overview/deploys-recorded-sql.json",
  "../surfaces/overview/recorded-sql.json",
  "../surfaces/pulls/recorded-sql.json",
  "../surfaces/timeline/skills-replacement.recording.json",
].map((path) => new URL(path, import.meta.url));

// Each row's work is one Biome run, as the lint target's is, so each row has a guard of its own: at least twice
// the slowest reading of a row (9.0 s at a load of 112 on 16 CPUs).
const guardMs = 30_000;

let written: Map<string, string> | undefined;

/** What the recorders write for the values of the committed recordings, by repository path. */
async function rewritten() {
  if (written === undefined) {
    const values = await Promise.all(recordings.map((file) => Bun.file(file).json()));
    const texts = recordingTexts(recordings.map((file, index) => [file, values[index]] as const));
    written = new Map(recordings.map((file, index) => [repositoryPath(file), texts[index] ?? ""]));
  }
  return written;
}

test(
  "the recorders write each committed recording again as its committed bytes",
  async () => {
    useRowGuard(guardMs);
    const texts = await rewritten();
    const committed = await Promise.all(recordings.map((file) => Bun.file(file).text()));
    expect([...texts.values()]).toEqual(committed);
  },
  guardMs
);

test(
  "the lint target's command accepts each recording as a recorder writes it, and refuses one written without Biome",
  async () => {
    useRowGuard(guardMs);
    const texts = await rewritten();
    const deploys = recordings.find((file) => file.pathname.endsWith("/deploys-recorded-sql.json"));
    if (deploys === undefined) throw new Error("The deploys recording is not in the list.");
    // The same value as JSON.stringify writes it, at a path of its own beside the recordings.
    const plain = repositoryPath(deploys).replace(/\.json$/, "-plain.json");
    const files = new Map([
      ...texts,
      [plain, `${JSON.stringify(await Bun.file(deploys).json(), null, 2)}\n`],
    ]);
    const lint = runBiome(
      [
        "check",
        "--error-on-warnings",
        "--diagnostic-level=warn",
        "--max-diagnostics=none",
        "packages/activity",
      ],
      files
    );
    expect(lint.output).toContain(`Checked ${files.size} files`);
    const flagged = new Set(
      [...lint.output.matchAll(/^(packages\/\S+) (?:format|lint)/gm)].map((found) => found[1])
    );
    expect(flagged).toEqual(new Set([plain]));
    expect(lint.exitCode).not.toBe(0);
  },
  guardMs
);
