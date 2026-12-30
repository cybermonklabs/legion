import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { processRowMs } from "./process-row";

const rows = temporaryDirectories("activity-process-row", { root: bunModuleRoot() });
const imports = [
  `import { settled } from ${JSON.stringify(Bun.resolveSync("@legion/test-fixtures/wait", import.meta.dir))};`,
  `import { processRow, processRowWithSetup } from ${JSON.stringify(join(import.meta.dir, "process-row.ts"))};`,
  "const never = () => new Promise<never>(() => undefined);",
];

/** Runs `source` as the one row of its own `bun test` from the package, and returns its output. */
async function runRow(source: string, timeout: string[] = []) {
  const file = join(await rows(), "row.test.ts");
  await Bun.write(file, [...imports, source].join("\n"));
  const child = Bun.spawn({
    cmd: [process.execPath, "test", ...timeout, file],
    cwd: join(import.meta.dir, ".."),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return out + err;
}

const gaveUp = (fact: string, guardMs: number) =>
  new RegExp(
    `settled gave up waiting for ${fact}, \\d+ ms before the row's guard of ${guardMs} ms`
  );

const rowGuardMs = 2 * processRowMs + 10_000;

test(
  "a process row's waits give up at the guard of Bun's kill of the row, and its setup's at its hook's",
  async () => {
    useRowGuard(rowGuardMs);
    const outputs = await settled(
      "the four rows that wait for what never comes",
      Promise.all([
        runRow('processRow("a row", () => settled("the row\'s fact", never()));'),
        runRow(
          'processRowWithSetup("a fixture row", async () => 1, () => settled("the fixture row\'s fact", never()), async () => undefined);'
        ),
        runRow(
          'processRowWithSetup("a stuck setup", never, async () => undefined, async () => undefined);'
        ),
        runRow(
          'processRowWithSetup("a default row", async () => 1, () => settled("the default row\'s fact", never()), async () => undefined, { useDefaultTimeout: true });',
          ["--timeout", "3000"]
        ),
      ])
    );
    const [row, fixtureRow, setup, defaultRow] = outputs;
    expect(outputs.filter((output) => /timed out after/.test(output))).toEqual([]);
    expect(row).toMatch(gaveUp("the row's fact", processRowMs));
    expect(fixtureRow).toMatch(gaveUp("the fixture row's fact", processRowMs));
    expect(setup).toMatch(gaveUp("setup for a stuck setup", 5_000));
    expect(defaultRow).toMatch(gaveUp("the default row's fact", 3_000));
  },
  rowGuardMs
);
