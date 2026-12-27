import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "../../packages/test-fixtures/src/temporary-directories";
import { settled } from "../../packages/test-fixtures/src/wait";

const FIXTURES = join(import.meta.dir, "../../packages/test-fixtures/src");
const ALARM = join(import.meta.dir, "row-alarm.ts");
const ROW_DEADLINE = join(FIXTURES, "row-deadline.ts");
const TITLES = "./titles.ts";
const RUNNING = "still running 1 s after the target's end: ";
const NONE_RUNNING =
  "no row's body was running 1 s after the target's end: a hook or the clean-up still runs";
const STARTED_LATE = "this row started after the end of the target's budget";
const TERM_AFTER_END_MS = 3_000;

const TITLES_PRELOAD = `import { test } from "bun:test";
const running = (globalThis[Symbol.for("legion.runningRowTitles")] ??= new Set());
globalThis.row = (title, body, register = test) =>
  register(title, async () => {
    const entry = { title };
    running.add(entry);
    try {
      await body();
    } finally {
      running.delete(entry);
    }
  });
globalThis.hang = () => new Promise(() => undefined);
globalThis.pastTheEnd = (ms) => Number(process.env.LEGION_DEADLINE_END) * 1_000 + ms - Date.now();
`;
const HUNG = `row("a hung row", hang);\n`;
const LATER = `row("a later row", () => console.log("the later row ran"));\n`;

const root = temporaryDirectory("bun-row-alarm");
let runs = 0;

const secondsFromNow = (seconds: number) => Math.floor(Date.now() / 1_000) + seconds;

interface Options {
  readonly flags?: readonly string[];
  readonly preloads?: readonly string[];
}

async function run(
  end: number | string | undefined,
  files: readonly string[],
  { flags = [], preloads = [ALARM, TITLES] }: Options = {}
) {
  runs += 1;
  const directory = join(root, String(runs));
  mkdirSync(directory);
  writeFileSync(join(directory, TITLES), TITLES_PRELOAD);
  const paths = files.map((rows, index) => {
    const path = `./${index}.test.ts`;
    writeFileSync(
      join(directory, path),
      `import { afterAll, afterEach, beforeAll, beforeEach, jest, test } from "bun:test";\n${rows}`
    );
    return path;
  });
  const child = Bun.spawn(
    [
      process.execPath,
      "test",
      "--timeout=15000",
      ...flags,
      ...preloads.map((path) => `--preload=${path}`),
      ...paths,
    ],
    {
      cwd: directory,
      env: { ...process.env, LEGION_DEADLINE_END: end === undefined ? undefined : String(end) },
      stdout: "pipe",
      stderr: "pipe",
      ...(typeof end === "number"
        ? { timeout: Math.max(5_000, end * 1_000 + TERM_AFTER_END_MS - Date.now()) }
        : {}),
    }
  );
  try {
    const [exitCode, stdout, stderr] = await settled(
      "the child bun test",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { exitCode, output: stdout + stderr };
  } finally {
    child.kill("SIGKILL");
  }
}

test.concurrent.each([
  ["real", "before", "", [ALARM, TITLES]],
  ["fake", "after", "jest.useFakeTimers({ now: 0 });", [TITLES, ALARM]],
])(
  "on the %s clock, loaded %s the writer of the titles, the alarm names a hung row and no later row runs",
  async (_clock, _order, start, preloads) => {
    const rows = `row("a hung row", () => { ${start} return hang(); });\n${LATER}`;
    const { output } = await run(secondsFromNow(3), [rows], { preloads });
    expect(output).toContain(`${RUNNING}a hung row\n`);
    expect(output).toContain("(fail) a hung row");
    expect(output).toContain("(fail) a later row");
    expect(output).not.toContain("the later row ran");
  }
);

test.concurrent.each([
  ["real", ""],
  ["fake", "jest.useFakeTimers({ now: 0 });"],
])("a row that starts after the end on the %s clock is refused", async (_clock, start) => {
  const { output } = await run(secondsFromNow(-1), [`${start}\n${LATER}`]);
  expect(output).toContain(STARTED_LATE);
  expect(output).toContain("(fail) a later row");
  expect(output).not.toContain("the later row ran");
});

test.concurrent("the alarm names each body that runs, and none that has ended", async () => {
  const { output } = await run(secondsFromNow(3), [
    `row("a first row", hang, test.concurrent);
row("a row that ends", () => {}, test.concurrent);
row("a second row", hang, test.concurrent);`,
  ]);
  expect(output).toContain(`${RUNNING}a first row, a second row\n`);
});

test.concurrent.each(["beforeAll", "beforeEach", "afterEach", "afterAll"])(
  "while a hung %s keeps the run going, the alarm says that no body runs, then ends the run",
  async (hook) => {
    const { exitCode, output } = await run(secondsFromNow(3), [
      `${hook}(hang);\nrow("a row", () => {});`,
    ]);
    expect(output).toContain(NONE_RUNNING);
    expect(output).not.toContain(RUNNING);
    expect(exitCode).toBe(1);
  }
);

test.concurrent("a run that ends within a second of the end says nothing", async () => {
  const { exitCode, output } = await run(secondsFromNow(3), [
    `row("a row", () => Bun.sleep(pastTheEnd(500)));`,
  ]);
  expect(output).not.toContain("the target's end");
  expect(exitCode).toBe(0);
});

test.concurrent("under --parallel a file that is done says nothing while another names its hung row", async () => {
  const { output } = await run(secondsFromNow(3), [`row("a row", () => {});`, HUNG], {
    flags: ["--parallel=2"],
  });
  expect(output).toContain(`${RUNNING}a hung row\n`);
  expect(output).toContain("(fail) a hung row");
  expect(output).not.toContain(NONE_RUNNING);
});

test.concurrent("under --parallel the words of a worker that stays stuck are out before the TERM", async () => {
  const { output } = await run(
    secondsFromNow(3),
    [`afterEach(hang);\n${HUNG}`, `beforeAll(hang);\nrow("a row", () => {});`],
    { flags: ["--parallel=2"] }
  );
  expect(output).toContain(`${RUNNING}a hung row\n`);
  expect(output).toContain(NONE_RUNNING);
});

test.concurrent("a file that loads after the alarm's moment has its rows refused by name and says nothing else", async () => {
  const { output } = await run(secondsFromNow(3), [HUNG, LATER], { flags: ["--isolate"] });
  expect(output).toContain(`${RUNNING}a hung row\n`);
  expect(output).toContain("(fail) a later row");
  expect(output).not.toContain(NONE_RUNNING);
});

test.concurrent.each([undefined, ""])("with LEGION_DEADLINE_END %p every row runs", async (end) => {
  expect(await run(end, [LATER])).toMatchObject({
    exitCode: 0,
    output: expect.stringContaining("the later row ran"),
  });
});

test.concurrent("a LEGION_DEADLINE_END that is no whole epoch seconds fails the run", async () => {
  const { exitCode, output } = await run("soon", [LATER]);
  expect(exitCode).not.toBe(0);
  expect(output).toContain('LEGION_DEADLINE_END is "soon"');
});

test.concurrent.each([
  ["before", [ALARM, ROW_DEADLINE, TITLES]],
  ["after", [ROW_DEADLINE, ALARM, TITLES]],
])(
  "loaded %s row-deadline, a wait open at the end still fails in its own words",
  async (_order, preloads) => {
    const { output } = await run(
      secondsFromNow(3),
      [
        `import { until } from ${JSON.stringify(join(FIXTURES, "wait.ts"))};
row("a waiting row", () => until("a fact that never holds", () => false));
${LATER}`,
      ],
      { preloads }
    );
    expect(output).toContain("until gave up waiting for a fact that never holds, at the end of");
    expect(output).not.toContain("1 s after the target's end");
    expect(output).toContain("(fail) a later row");
    expect(output).not.toContain("the later row ran");
  }
);
