import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { processRow, processRowMs, processRowWithSetup, type RowRunner } from "./process-row";

const rows = temporaryDirectories("activity-process-row", { root: bunModuleRoot() });
const imports = [
  `import { settled } from ${JSON.stringify(Bun.resolveSync("@legion/test-fixtures/wait", import.meta.dir))};`,
  `import { processRow, processRowWithSetup } from ${JSON.stringify(join(import.meta.dir, "process-row.ts"))};`,
  "const never = () => new Promise<never>(() => undefined);",
];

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

const childRowMs = 2_000;
const childHookMs = 1_500;
const options = `{ guardMs: ${childRowMs}, hookMs: ${childHookMs} }`;
const belowGuards = ["--timeout", "400"];

test(
  "a process row's waits give up at the guard of Bun's kill of the row, and its setup's at its hook's",
  async () => {
    useRowGuard(processRowMs);
    const outputs = await settled(
      "the four rows that wait for what never comes",
      Promise.all([
        runRow(
          `processRow("a row", () => settled("the row's fact", never()), { guardMs: ${childRowMs} });`,
          belowGuards
        ),
        runRow(
          `processRowWithSetup("a fixture row", async () => 1, () => settled("the fixture row's fact", never()), async () => undefined, ${options});`,
          belowGuards
        ),
        runRow(
          `processRowWithSetup("a stuck setup", never, async () => undefined, async () => undefined, ${options});`,
          belowGuards
        ),
        runRow(
          `processRowWithSetup("a default row", async () => 1, () => settled("the default row's fact", never()), async () => undefined, { hookMs: ${childHookMs}, useDefaultTimeout: true });`,
          ["--timeout", "3000"]
        ),
      ])
    );
    const [row, fixtureRow, setup, defaultRow] = outputs;
    expect(outputs.filter((output) => /timed out after|hook timed out/.test(output))).toEqual([]);
    expect(row).toMatch(gaveUp("the row's fact", childRowMs));
    expect(fixtureRow).toMatch(gaveUp("the fixture row's fact", childRowMs));
    expect(setup).toMatch(gaveUp("setup for a stuck setup", childHookMs));
    expect(defaultRow).toMatch(gaveUp("the default row's fact", 3_000));
  },
  processRowMs
);

function recordingRunner() {
  const handed: (string | number | undefined)[][] = [];
  const rows: (() => Promise<void>)[] = [];
  const hooks: (() => Promise<void>)[] = [];
  const runner: RowRunner = {
    test: (name, row, timeout) => {
      handed.push(["test", name, timeout]);
      rows.push(row);
    },
    describe: (_name, register) => register(),
    beforeEach: (hook, timeout) => {
      handed.push(["beforeEach", timeout]);
      hooks.push(hook);
    },
    afterEach: (hook, timeout) => {
      handed.push(["afterEach", timeout]);
      hooks.push(hook);
    },
    useRowGuard: (ms) => handed.push(["useRowGuard", ms]),
    restartRowGuard: (ms) => handed.push(["restartRowGuard", ms]),
    markRow: () => handed.push(["markRow"]),
  };
  async function run() {
    for (const row of rows.splice(0)) await row();
  }
  async function runFixture() {
    const [before, after] = hooks.splice(0);
    const [row] = rows.splice(0);
    if (!before || !after || !row) throw new Error("The fixture row registered no hooks or row.");
    await before();
    await row();
    await after();
  }
  return { handed, runner, run, runFixture };
}

// With no hookMs, the hooks hand Bun no guard, so they take the command's, and their waits end there.
test.each([
  ["the defaults", {}, processRowMs, undefined],
  ["a given guard", { guardMs: 1_234, hookMs: 567 }, 1_234, 567],
] as const)(
  "%s hand one row guard to Bun and to the row's waits, and one hook guard to Bun and to the hooks' waits",
  async (_case, given, rowMs, hookGuardMs) => {
    const hookGuard = hookGuardMs === undefined ? ["markRow"] : ["restartRowGuard", hookGuardMs];
    const { handed, runner, run, runFixture } = recordingRunner();
    processRow("a row", async () => undefined, { ...given, runner });
    await run();
    processRowWithSetup(
      "a fixture row",
      async () => 1,
      async () => undefined,
      async () => undefined,
      {
        ...given,
        runner,
      }
    );
    await runFixture();
    processRowWithSetup(
      "a default row",
      async () => 1,
      async () => undefined,
      async () => undefined,
      {
        ...given,
        runner,
        useDefaultTimeout: true,
      }
    );
    await runFixture();
    expect(handed).toEqual([
      ["test", "a row", rowMs],
      ["useRowGuard", rowMs],
      ["beforeEach", hookGuardMs],
      ["afterEach", hookGuardMs],
      ["test", "a fixture row", rowMs],
      hookGuard,
      ["restartRowGuard", rowMs],
      hookGuard,
      ["beforeEach", hookGuardMs],
      ["afterEach", hookGuardMs],
      ["test", "a default row", undefined],
      hookGuard,
      ["markRow"],
      hookGuard,
    ]);
  }
);
