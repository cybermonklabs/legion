import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

// `e2e/acceptance/model-aid-timing.sh` over the saved answers of `model-aid-timing.fixture/`, which
// it reads in place of the network under FIXTURE. Each figure below is worked out by hand from the
// fixture's own presses and runs: `ready` holds an after window of 10 shown Rewrites (12 presses)
// and 5 shown Defines, and a before window of 3 shown Rewrites (4 presses) and 2 shown Defines;
// `failed-fastest` is `ready` with five failed Rewrites faster than any shown one; `no-after` holds
// the before window alone, and `no-before` the after window alone; `read-fails` holds an error
// answer of the RUM read and no log entries; `no-build` holds two Rewrite actions that name no
// build; `nothing-read` holds a whole RUM answer with no action and no log entry, as a project or
// an environment that holds no Dispatch answers; `queued` holds `ready`'s after window of runs,
// each record carrying its queue time, as the build that writes it does. The run records are Cloud
// Logging entries in each form a build writes them: `ready`'s a mixed set of the text and the JSON
// form, with a near miss of each (a record whose message goes on past the record's),
// `failed-fastest`'s the JSON form, and the rest the text form, so the same figures hold whichever
// form a record takes.

const script = fileURLToPath(new URL("../acceptance/model-aid-timing.sh", import.meta.url));
const fixtures = fileURLToPath(new URL("../acceptance/model-aid-timing.fixture", import.meta.url));

const WEB = { after: "/assets/index-AFTER111.js", before: "/assets/index-BEFORE00.js" };
const SERVER = { after: "a".repeat(40), before: "b".repeat(40) };

/** The script in `mode` over the fixture `name`, before window `before`, RUM environment `rumEnv`
 *  (prod unless given), and the aid AID where given: its exit status and the lines it printed. It
 *  prints nothing on stderr. */
async function timing(
  mode: "server" | "visible",
  name: string,
  { aid, before, rumEnv = "prod" }: { aid?: string; before?: string; rumEnv?: string } = {}
): Promise<{ code: number; lines: string[] }> {
  const builds = mode === "visible" ? WEB : SERVER;
  const { code, stderr, stdout } = await runBounded({
    argv: ["bash", script, mode],
    bound: "short",
    env: {
      AFTER_BUILD: builds.after,
      ...(aid === undefined ? {} : { AID: aid }),
      BEFORE_BUILD: before ?? builds.before,
      FIXTURE: `${fixtures}/${name}`,
      LOGGING_PROJECT: "example-project",
      PATH: process.env.PATH,
      RUM_ENV: rumEnv,
    },
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return { code, lines: stdout.trimEnd().split("\n") };
}

const READY_VISIBLE_REWRITE = [
  `rewrite before ${WEB.before}: failed 1, shown 3; failed share 25%; first_word_ms p50 62500 p90 64000 (the largest: 3 values); whole_ms p50 62500 p90 64000 (the largest: 3 values)`,
  `rewrite after ${WEB.after}: abandoned 1, failed 1, shown 10; failed share 8.3%; first_word_ms p50 3600 p90 6900; whole_ms p50 3600 p90 6900`,
  "rewrite: the after window is ready: 10 shown of the 10 it needs",
];

test(
  "MT1: each figure of a ready window is the one worked out by hand, a staging press of the same build read in no window",
  async () => {
    expect(await timing("visible", "ready")).toEqual({
      code: 0,
      lines: [
        `define before ${WEB.before}: shown 2; failed share 0%; first_word_ms p50 7000 p90 8000 (the largest: 2 values); whole_ms p50 7000 p90 8000 (the largest: 2 values)`,
        `define after ${WEB.after}: shown 5; failed share 0%; first_word_ms p50 6900 p90 9800 (the largest: 5 values); whole_ms p50 6900 p90 9800 (the largest: 5 values)`,
        "define: the after window is ready: 5 shown of the 5 it needs",
        ...READY_VISIBLE_REWRITE,
      ],
    });
    expect(await timing("server", "ready", { aid: "rewrite" })).toEqual({
      code: 0,
      lines: [
        `rewrite before ${SERVER.before}: failed 1, rewritten 3; failed share 25%; first_text_ms p50 62100 p90 63800 (the largest: 3 values); whole_ms p50 62100 p90 63800 (the largest: 3 values); refined_ms none; queued: not recorded`,
        `rewrite after ${SERVER.after}: failed 1, not_applied 1, rewritten 10; failed share 16.7%; first_text_ms p50 3300 p90 6600; whole_ms p50 3300 p90 6600; refined_ms p50 34000 p90 52000 (the largest: 4 values); queued: not recorded`,
        "rewrite: the after window is ready: 10 shown of the 10 it needs",
      ],
    });
  },
  rowLimit("short", "short")
);

test(
  "MT2: failed presses and runs faster than every shown one leave each time unchanged and only raise the failed count",
  async () => {
    const visible = await timing("visible", "failed-fastest", { aid: "rewrite" });
    expect(visible.code).toBe(0);
    expect(visible.lines[1]).toBe(
      `rewrite after ${WEB.after}: abandoned 1, failed 6, shown 10; failed share 35.3%; first_word_ms p50 3600 p90 6900; whole_ms p50 3600 p90 6900`
    );
    const server = await timing("server", "failed-fastest", { aid: "rewrite" });
    expect(server.code).toBe(0);
    expect(server.lines[1]).toBe(
      `rewrite after ${SERVER.after}: failed 6, not_applied 1, rewritten 10; failed share 41.2%; first_text_ms p50 3300 p90 6600; whole_ms p50 3300 p90 6600; refined_ms p50 34000 p90 52000 (the largest: 4 values); queued: not recorded`
    );
  },
  rowLimit("short", "short")
);

test(
  "MT2b: a build whose records carry the queue time prints its p50 and p90 over every run and how many waited",
  async () => {
    expect(await timing("server", "queued", { aid: "rewrite", before: "none" })).toEqual({
      code: 0,
      lines: [
        "rewrite before: none (BEFORE_BUILD is none: no build before the after window records this measure)",
        `rewrite after ${SERVER.after}: failed 1, not_applied 1, rewritten 10; failed share 16.7%; first_text_ms p50 3300 p90 6600; whole_ms p50 3300 p90 6600; refined_ms p50 34000 p90 52000 (the largest: 4 values); queued_ms p50 0 p90 1200, waited in 2 of 12 runs`,
        "rewrite: the after window is ready: 10 shown of the 10 it needs",
      ],
    });
  },
  rowLimit("short")
);

test(
  "MT3: a window with no record after the split is not ready and exits 3",
  async () => {
    const { code, lines } = await timing("visible", "no-after", { aid: "rewrite" });
    expect(code).toBe(3);
    expect(lines.slice(1)).toEqual([
      `rewrite after ${WEB.after}: no record; failed share none; first_word_ms none; whole_ms none`,
      "rewrite: the after window is not ready: 0 shown of the 10 it needs; read again in a day",
    ]);
  },
  rowLimit("short")
);

test(
  "MT4: with no before window it prints before: none and exits 0 on a ready after window",
  async () => {
    expect(await timing("visible", "no-before", { aid: "rewrite", before: "none" })).toEqual({
      code: 0,
      lines: [
        "rewrite before: none (BEFORE_BUILD is none: no build before the after window records this measure)",
        ...READY_VISIBLE_REWRITE.slice(1),
      ],
    });
  },
  rowLimit("short")
);

test(
  "MT5: a read that fails exits 2 and prints UNKNOWN, never a window of nothing",
  async () => {
    expect(await timing("visible", "read-fails", { aid: "rewrite" })).toEqual({
      code: 2,
      lines: ["UNKNOWN: the RUM actions of rewrite: the answer is not one whole page of events"],
    });
    expect(await timing("server", "read-fails", { aid: "rewrite" })).toEqual({
      code: 2,
      lines: [
        `UNKNOWN: the run records of rewrite: no saved entries ${fixtures}/read-fails/log-rewrite.json`,
      ],
    });
  },
  rowLimit("short", "short")
);

test(
  "MT7: a before window BEFORE_BUILD names that holds no record exits 2 and prints UNKNOWN, never ready",
  async () => {
    const typo = { server: "c".repeat(40), visible: "/assets/index-TYPO.js" };
    expect(await timing("visible", "ready", { aid: "rewrite", before: typo.visible })).toEqual({
      code: 2,
      lines: [
        `rewrite before ${typo.visible}: no record; failed share none; first_word_ms none; whole_ms none`,
        `UNKNOWN: the before window of rewrite holds no record of ${typo.visible} among the 16 read; check BEFORE_BUILD`,
      ],
    });
    expect(await timing("server", "ready", { aid: "rewrite", before: typo.server })).toEqual({
      code: 2,
      lines: [
        `rewrite before ${typo.server}: no record; failed share none; first_text_ms none; whole_ms none; refined_ms none; queued: not recorded`,
        `UNKNOWN: the before window of rewrite holds no record of ${typo.server} among the 16 read; check BEFORE_BUILD`,
      ],
    });
  },
  rowLimit("short", "short")
);

test(
  "MT8: RUM actions none of which is in RUM_ENV exit 2 and print UNKNOWN, never a window still to fill",
  async () => {
    expect(await timing("visible", "ready", { aid: "rewrite", rumEnv: "dev" })).toEqual({
      code: 2,
      lines: [
        "UNKNOWN: the RUM actions of rewrite: none of the 17 read is tagged env:dev; check RUM_ENV",
      ],
    });
  },
  rowLimit("short")
);

test(
  "MT9: records none of which names its build exit 2 and print UNKNOWN, never a window still to fill",
  async () => {
    expect(await timing("visible", "no-build", { aid: "rewrite", before: "none" })).toEqual({
      code: 2,
      lines: [
        "UNKNOWN: the records of rewrite: none of the 2 read names its build; check where the build is read",
      ],
    });
  },
  rowLimit("short")
);

test(
  "MT10: a read that finds no record at all exits 2 and prints UNKNOWN, never a window still to fill",
  async () => {
    expect(await timing("visible", "nothing-read", { aid: "rewrite", before: "none" })).toEqual({
      code: 2,
      lines: [
        "UNKNOWN: the RUM actions of rewrite: none was read in the last 30 days; check RUM_ENV and DAYS",
      ],
    });
    expect(await timing("server", "nothing-read", { aid: "rewrite", before: "none" })).toEqual({
      code: 2,
      lines: [
        "UNKNOWN: the run records of rewrite: none was read in the last 30 days; check LOGGING_PROJECT and DAYS",
      ],
    });
  },
  rowLimit("short", "short")
);
