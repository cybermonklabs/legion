import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "./bun-child-environment";
import { ROW_MARGIN_MS, spawnWithin } from "./row-clock";
import { temporaryDirectories } from "./temporary-directories";

const makeDirectory = temporaryDirectories("test-fixtures-row-clock");

// The process runs past its own bound, so the row fails naming the part, not at bun's limit.
test("a process past its own bound is killed, and the row fails naming its part", () => {
  expect(() => spawnWithin({ part: "a sleep of 30 s", boundMs: 1_000 }, ["sleep", "30"])).toThrow(
    "a sleep of 30 s did not end within its bound of 1000 ms"
  );
});

test("a process that ends within its bound answers as Bun.spawnSync does", () => {
  const result = spawnWithin({ part: "echo", boundMs: 10_000 }, ["echo", "here"]);
  expect({ code: result.exitCode, out: result.stdout.toString() }).toEqual({
    code: 0,
    out: "here\n",
  });
});

// This file states no limit, so a part with no bound of its own runs on no clock at all.
test("a part with no bound of its own, in a file that states no limit, runs to its end", () => {
  const result = spawnWithin({ part: "true", boundMs: Number.POSITIVE_INFINITY }, ["true"]);
  expect(result.exitCode).toBe(0);
});

/**
 * The limit the child file below states for each of its rows: its first row waits half of it in
 * the process, and each process the file starts would run past it.
 */
const CHILD_LIMIT_MS = 8_000;
/** The bound of the process the child's beforeAll starts, which needs 2 s of it. */
const HOOK_BOUND_MS = 6_000;
/**
 * The child's bound: its two rows' limits, its beforeAll's bound and bun's own 5 s to start. It is
 * under the package command's guard of 30,000 ms (package.json), which the row below runs on, so a
 * child that stalls fails at this bound first.
 */
const CHILD_BOUND_MS = 2 * CHILD_LIMIT_MS + HOOK_BOUND_MS + ROW_MARGIN_MS;

/**
 * The row clock read on a `bun test` of its own, whose file states its limit through fileLimit.
 * A row's process is killed at what its row's limit leaves, before bun's own timer, and the row
 * fails naming it and that limit. A describe's beforeAll that runs after a row that spent most of
 * its limit runs on no row's clock: its process gets its own bound, HOOK_BOUND_MS, where the row
 * before it left it less than nothing.
 */
test("a row's process is killed at what its row's limit leaves, and a hook between rows keeps its own bound", () => {
  const work = makeDirectory("run");
  writeFileSync(
    join(work, "clock.test.ts"),
    `import { beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { fileLimit, spawnWithin } from ${JSON.stringify(join(import.meta.dir, "row-clock"))};

setDefaultTimeout(fileLimit(${CHILD_LIMIT_MS}));

test("a row that spends half its limit in this process", () => {
  Bun.sleepSync(${CHILD_LIMIT_MS / 2});
});

describe("a describe whose beforeAll starts a process", () => {
  beforeAll(() => {
    spawnWithin({ part: "a sleep of 2 s", boundMs: ${HOOK_BOUND_MS} }, ["sleep", "2"]);
  });
  test("reads that it ran", () => {
    expect(1).toBe(1);
  });
});

test("a row whose process would outlast it", () => {
  spawnWithin({ part: "a sleep of 30 s", boundMs: 60_000 }, ["sleep", "30"]);
});
`
  );
  const child = spawnWithin(
    { part: "the child bun test", boundMs: CHILD_BOUND_MS },
    [process.execPath, "test", "./clock.test.ts"],
    { cwd: work }
  );
  const output = `${child.stdout.toString()}${child.stderr.toString()}`;

  expect(output).toMatch(
    new RegExp(
      `a sleep of 30 s did not end within the \\d+ ms its row's limit of ${CHILD_LIMIT_MS} ms left it: the limit counts less than the parts the row waits for`
    )
  );
  expect(output).not.toContain("timed out");
  expect(output).not.toContain("a sleep of 2 s");
  expect(output).toMatch(/^ 2 pass$/m);
  expect(output).toMatch(/^ 1 fail$/m);
  expect(child.exitCode).not.toBe(0);
});

/** The larger row leaves room for a process that runs longer than CHILD_LIMIT_MS. */
const LARGER_ROW_LIMIT_MS = 20_000;
const EARLIER_ROW_WORK_MS = 2_000;
const PROCESS_SPAN_MS = CHILD_LIMIT_MS + 1_000;
/** Each process form gets one larger row and one ordinary row, plus time to start Bun. */
const LARGER_CHILD_BOUND_MS = 2 * (LARGER_ROW_LIMIT_MS + CHILD_LIMIT_MS) + ROW_MARGIN_MS;
/** Must exceed LARGER_CHILD_BOUND_MS so a stalled child fails at its own bound. */
const LARGER_ROW_GUARD_MS = 80_000;

test(
  "a larger row limit governs sync and async processes, counts earlier work, and restores the file clock",
  () => {
    const work = makeDirectory("larger-row");
    writeFileSync(
      join(work, "larger-clock.test.ts"),
      `import { expect, setDefaultTimeout, test } from "bun:test";
import { deadlineFor } from ${JSON.stringify(join(import.meta.dir, "deadline"))};
import { fileLimit, onRowClock, spawnWithin, spawnWithinAsync } from ${JSON.stringify(join(import.meta.dir, "row-clock"))};

setDefaultTimeout(fileLimit(${CHILD_LIMIT_MS}));
const wait = { part: "the row's process", boundMs: 60_000 };

for (const [kind, spawn] of [["sync", spawnWithin], ["async", spawnWithinAsync]] as const) {
  test(\`\${kind}: a larger clock counts from the row's start\`, async () => {
    Bun.sleepSync(${EARLIER_ROW_WORK_MS});
    const completed = await onRowClock(${LARGER_ROW_LIMIT_MS}, async () => {
      await Promise.resolve();
      expect(deadlineFor(performance.now(), "the larger row").source).toContain(
        "the row's guard of ${LARGER_ROW_LIMIT_MS} ms (useRowGuard)"
      );
      return await spawn(wait, ["sleep", "${PROCESS_SPAN_MS / 1000}"]);
    });
    expect(completed.exitCode).toBe(0);
    expect(() => spawnWithin(wait, ["sleep", "30"])).toThrow(
      "its row's limit of ${CHILD_LIMIT_MS} ms"
    );

    let failure: unknown;
    try {
      await onRowClock(${LARGER_ROW_LIMIT_MS}, async () => {
        await Promise.resolve();
        await spawn(wait, ["sleep", "30"]);
      });
    } catch (error) {
      failure = error;
    }
    expect(failure).toBeInstanceOf(Error);
    const message = String(failure);
    expect(message).toContain("its row's limit of ${LARGER_ROW_LIMIT_MS} ms");
    const left = message.match(/did not end within the (\\d+) ms/);
    expect(left).not.toBeNull();
    expect(Number(left?.[1])).toBeLessThanOrEqual(
      ${LARGER_ROW_LIMIT_MS - EARLIER_ROW_WORK_MS - PROCESS_SPAN_MS - ROW_MARGIN_MS}
    );
    expect(() => spawnWithin(wait, ["sleep", "30"])).toThrow(
      "its row's limit of ${CHILD_LIMIT_MS} ms"
    );
  }, ${LARGER_ROW_LIMIT_MS});

  test(\`\${kind}: the next row keeps the file limit\`, async () => {
    expect(deadlineFor(performance.now(), "the next row").source).toContain(
      "the row's guard of ${CHILD_LIMIT_MS} ms (bun test --timeout)"
    );
    await expect(
      Promise.resolve().then(() => spawn(wait, ["sleep", "30"]))
    ).rejects.toThrow("its row's limit of ${CHILD_LIMIT_MS} ms");
  });
}
`
    );
    const child = spawnWithin(
      { part: "the child bun test with larger row limits", boundMs: LARGER_CHILD_BOUND_MS },
      [
        process.execPath,
        "test",
        "--timeout",
        String(CHILD_LIMIT_MS),
        "--preload",
        join(import.meta.dir, "row-deadline.ts"),
        "./larger-clock.test.ts",
      ],
      { cwd: work }
    );
    const output = `${child.stdout.toString()}${child.stderr.toString()}`;
    expect(child.exitCode, output).toBe(0);
    expect(output).not.toContain("timed out");
    expect(output).toMatch(/^ 4 pass$/m);
    expect(output).toMatch(/^ 0 fail$/m);
  },
  LARGER_ROW_GUARD_MS
);

/** The limit the child below states: a process on that clock gets 200 ms past ROW_MARGIN_MS. */
const SHORT_FILE_LIMIT_MS = ROW_MARGIN_MS + 200;
/** Bun's guard for the child's earlier row, whose callback waits for the later row's release. */
const TIMED_OUT_ROW_MS = 100;
/** The later row's process: longer than the short file limit leaves, far inside the larger row. */
const LATER_PROCESS_MS = 1_000;
/** The child's bound: its two rows' guards and bun's own 5 s to start. */
const TIMED_OUT_CHILD_BOUND_MS = TIMED_OUT_ROW_MS + LARGER_ROW_LIMIT_MS + ROW_MARGIN_MS;
const TIMED_OUT_ROW = "an earlier row that bun times out on purpose";
const LATER_ROW = "a later row whose process runs on its own larger clock";

/**
 * Bun moves on from a row it timed out without waiting for that row's onRowClock callback, which
 * then ends inside a later row. Each callback owns its clock through its own async chain.
 * The child's earlier row times out while its callback waits for a release; the later row sets
 * its larger clock, releases that callback, waits for it to end, and runs a process longer than
 * the earlier row's file clock could leave it. The later callback must keep its own clock.
 * The child gets only PATH and HOME of this process's environment, as host-tools.test.ts's gated
 * child does, so Bun prints each row's own pass or fail line.
 */
test("a timed-out row's callback that ends in a later row leaves that row's larger clock in place", () => {
  const work = makeDirectory("timed-out-row");
  writeFileSync(
    join(work, "timed-out-clock.test.ts"),
    `import { expect, setDefaultTimeout, test } from "bun:test";
import { fileLimit, onRowClock, spawnWithin } from ${JSON.stringify(join(import.meta.dir, "row-clock"))};
import { settled } from ${JSON.stringify(join(import.meta.dir, "wait"))};

setDefaultTimeout(fileLimit(${SHORT_FILE_LIMIT_MS}));
const release = Promise.withResolvers<void>();
let abandoned: Promise<void> = Promise.resolve();

test(${JSON.stringify(TIMED_OUT_ROW)}, async () => {
  abandoned = onRowClock(${LARGER_ROW_LIMIT_MS}, () => release.promise);
  await abandoned;
}, ${TIMED_OUT_ROW_MS});

test(${JSON.stringify(LATER_ROW)}, async () => {
  await onRowClock(${LARGER_ROW_LIMIT_MS}, async () => {
    release.resolve();
    await settled("the timed-out row's callback to end", abandoned);
    const ran = spawnWithin({ part: "the later row's process", boundMs: 60_000 }, [
      "sleep",
      "${LATER_PROCESS_MS / 1000}",
    ]);
    expect(ran.exitCode).toBe(0);
  });
}, ${LARGER_ROW_LIMIT_MS});
`
  );
  const child = spawnWithin(
    { part: "the child bun test with a timed-out row", boundMs: TIMED_OUT_CHILD_BOUND_MS },
    [
      process.execPath,
      "test",
      "--timeout",
      String(SHORT_FILE_LIMIT_MS),
      "--preload",
      join(import.meta.dir, "row-deadline.ts"),
      "./timed-out-clock.test.ts",
    ],
    { cwd: work, env: { PATH: process.env["PATH"] ?? "", HOME: process.env["HOME"] ?? "" } }
  );
  const output = `${child.stdout.toString()}${child.stderr.toString()}`;
  const failLines = output.matchAll(/^\(fail\) (.+?)(?: \[[^\]]*\])?$/gm);
  const failed = [...failLines].map((line) => line[1] ?? "");
  expect(failed[0], output).toBe(TIMED_OUT_ROW);
  expect(output).toContain(`this test timed out after ${TIMED_OUT_ROW_MS}ms`);
  expect(output).toContain(`(pass) ${LATER_ROW}`);
  expect(output).toMatch(/^ 1 pass$/m);
  expect(output).toMatch(/^ 1 fail$/m);
  expect(child.exitCode).not.toBe(0);
});

/** Without fileLimit, A's clock leaves at most 300 ms for a process. */
const NO_FILE_LIMIT_MS = ROW_MARGIN_MS + 300;
const INDEPENDENT_PROCESS_BOUND_MS = 2_000;
/** C's process: 100 ms past the most A's clock leaves, so C fails if it inherits A's clock. */
const INDEPENDENT_PROCESS_MS = NO_FILE_LIMIT_MS - ROW_MARGIN_MS + 100;
/**
 * The child command's guard, which C runs on: its two processes' own bounds, one after the other,
 * and ROW_MARGIN_MS.
 */
const NO_FILE_LIMIT_COMMAND_GUARD_MS = 2 * INDEPENDENT_PROCESS_BOUND_MS + ROW_MARGIN_MS;
/**
 * The child's bound: the larger row's guard and bun's own 5 s to start. It keeps this fixture
 * below its parent's guard rather than summing every row's guard, so a child whose rows all break
 * is killed at it and its parent fails naming the child.
 */
const NO_FILE_LIMIT_CHILD_BOUND_MS = LARGER_ROW_LIMIT_MS + ROW_MARGIN_MS;
const NO_FILE_LIMIT_CASES = ["released in B", "pending past B"] as const;

/**
 * No file clock can hide a leaked callback clock here. In one A/B/C sequence, B releases and
 * awaits the timed-out A before B ends; in the other, A stays pending after B ends.
 * C's async process must keep its own bound in both cases. C then releases and awaits A for
 * cleanup, and its sync process must also keep its own bound after that completed scope.
 */
test("independent rows inherit no pending or completed callback clock without fileLimit", () => {
  const work = makeDirectory("no-file-limit");
  writeFileSync(
    join(work, "no-file-limit-clock.test.ts"),
    `import { expect, test } from "bun:test";
import { onRowClock, spawnWithin, spawnWithinAsync } from ${JSON.stringify(join(import.meta.dir, "row-clock"))};

for (const phase of ${JSON.stringify(NO_FILE_LIMIT_CASES)}) {
  const name = \`no fileLimit (\${phase})\`;
  const release = Promise.withResolvers<void>();
  let abandoned: Promise<void> = Promise.resolve();

  test(\`\${name}: A times out on purpose\`, async () => {
    abandoned = onRowClock(${NO_FILE_LIMIT_MS}, () => release.promise);
    await abandoned;
  }, ${TIMED_OUT_ROW_MS});

  test(\`\${name}: B completes its callback\`, async () => {
    await onRowClock(${LARGER_ROW_LIMIT_MS}, async () => {
      if (phase === ${JSON.stringify(NO_FILE_LIMIT_CASES[0])}) {
        release.resolve();
        await abandoned;
      }
    });
  }, ${LARGER_ROW_LIMIT_MS});

  test(\`\${name}: C keeps its independent process bounds\`, async () => {
    const wait = { part: \`\${name}: C's independent process\`, boundMs: ${INDEPENDENT_PROCESS_BOUND_MS} };
    try {
      const ran = await spawnWithinAsync(wait, ["sleep", "${INDEPENDENT_PROCESS_MS / 1000}"]);
      expect(ran.exitCode).toBe(0);
    } finally {
      release.resolve();
      await abandoned;
    }
    const ran = spawnWithin(wait, ["sleep", "${INDEPENDENT_PROCESS_MS / 1000}"]);
    expect(ran.exitCode).toBe(0);
  });
}
`
  );
  const child = spawnWithin(
    { part: "the child bun test without fileLimit", boundMs: NO_FILE_LIMIT_CHILD_BOUND_MS },
    [
      process.execPath,
      "test",
      "--timeout",
      String(NO_FILE_LIMIT_COMMAND_GUARD_MS),
      "./no-file-limit-clock.test.ts",
    ],
    {
      cwd: work,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: process.env["HOME"] ?? "",
        ...bunCacheOff,
      },
    }
  );
  const output = `${child.stdout.toString()}${child.stderr.toString()}`;
  const failLines = output.matchAll(/^\(fail\) (.+?)(?: \[[^\]]*\])?$/gm);
  const failed = [...failLines].map((line) => line[1] ?? "");
  expect(failed, output).toEqual(
    NO_FILE_LIMIT_CASES.map((phase) => `no fileLimit (${phase}): A times out on purpose`)
  );
  const timeouts = [...output.matchAll(/this test timed out after (\d+)ms/g)];
  expect(
    timeouts.map((match) => match[1]),
    output
  ).toEqual([String(TIMED_OUT_ROW_MS), String(TIMED_OUT_ROW_MS)]);
  for (const phase of NO_FILE_LIMIT_CASES) {
    expect(output).toContain(`(pass) no fileLimit (${phase}): B completes its callback`);
    expect(output).toContain(
      `(pass) no fileLimit (${phase}): C keeps its independent process bounds`
    );
  }
  expect(output).toMatch(/^ 4 pass$/m);
  expect(output).toMatch(/^ 2 fail$/m);
  expect(child.exitCode).not.toBe(0);
});
