import { expect } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { processRow } from "./process-row";

const rows = temporaryDirectories("activity-process-row", { root: bunModuleRoot() });
const imports = [
  `import { settled } from ${JSON.stringify(Bun.resolveSync("@legion/test-fixtures/wait", import.meta.dir))};`,
  `import { processRowWithSetup } from ${JSON.stringify(join(import.meta.dir, "process-row.ts"))};`,
  "const never = () => new Promise<never>(() => undefined);",
];

// Each child runs one row file under this command guard (`bun test --timeout`).
const commandGuardMs = 3_000;

async function runRow(source: string) {
  const file = join(await rows(), "row.test.ts");
  await Bun.write(file, [...imports, source].join("\n"));
  const child = Bun.spawn({
    cmd: [process.execPath, "test", "--timeout", String(commandGuardMs), file],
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

// A fixture's setup hook and a row that keeps the command's guard hand Bun no guard of their own,
// so both take the command's, and their waits end there. This row starts two Bun processes, so it
// is a process row.
processRow(
  "a fixture's setup and a row that keeps the command's guard give up before that guard, each with its own message",
  async () => {
    const outputs = await settled(
      "the two rows that wait for what never comes",
      Promise.all([
        runRow(
          `processRowWithSetup("a stuck setup", never, async () => undefined, async () => undefined);`
        ),
        runRow(
          `processRowWithSetup("a default row", async () => 1, () => settled("the default row's fact", never()), async () => undefined, { useDefaultTimeout: true });`
        ),
      ])
    );
    const [setup, defaultRow] = outputs;
    expect(outputs.filter((output) => /timed out after|hook timed out/.test(output))).toEqual([]);
    expect(setup).toMatch(gaveUp("setup for a stuck setup", commandGuardMs));
    expect(defaultRow).toMatch(gaveUp("the default row's fact", commandGuardMs));
  }
);
