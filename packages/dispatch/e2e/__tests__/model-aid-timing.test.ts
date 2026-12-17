import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

// `e2e/acceptance/model-aid-timing.sh` over the saved answers of `model-aid-timing.fixture/`, which
// it reads in place of the network under FIXTURE. Each figure below is worked out by hand from the
// fixture's own presses and runs: `ready` holds an after window of 10 shown Rewrites (12 presses)
// and 5 shown Defines, and a before window of 3 shown Rewrites (4 presses) and 2 shown Defines;
// `failed-fastest` is `ready` with five failed Rewrites faster than any shown one; `no-after` holds
// the before window alone, and `no-before` the after window alone; `read-fails` holds an error
// answer of the RUM read and no log lines.

const script = fileURLToPath(new URL("../acceptance/model-aid-timing.sh", import.meta.url));
const fixtures = fileURLToPath(new URL("../acceptance/model-aid-timing.fixture", import.meta.url));

const WEB = { after: "/assets/index-AFTER111.js", before: "/assets/index-BEFORE00.js" };
const SERVER = { after: "a".repeat(40), before: "b".repeat(40) };

/** The script in `mode` over the fixture `name`, before window `before`, and the aid AID where
 *  given: its exit status and the lines it printed. It prints nothing on stderr. */
async function timing(
  mode: "server" | "visible",
  name: string,
  { aid, before }: { aid?: string; before?: string } = {}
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
      RUM_ENV: "prod",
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
        `rewrite before ${SERVER.before}: failed 1, rewritten 3; failed share 25%; first_text_ms p50 62100 p90 63800 (the largest: 3 values); whole_ms p50 62100 p90 63800 (the largest: 3 values); refined_ms none`,
        `rewrite after ${SERVER.after}: failed 1, not_applied 1, rewritten 10; failed share 16.7%; first_text_ms p50 3300 p90 6600; whole_ms p50 3300 p90 6600; refined_ms p50 34000 p90 52000 (the largest: 4 values)`,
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
      `rewrite after ${SERVER.after}: failed 6, not_applied 1, rewritten 10; failed share 41.2%; first_text_ms p50 3300 p90 6600; whole_ms p50 3300 p90 6600; refined_ms p50 34000 p90 52000 (the largest: 4 values)`
    );
  },
  rowLimit("short", "short")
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
        `UNKNOWN: the run records of rewrite: no saved lines ${fixtures}/read-fails/log-rewrite.txt`,
      ],
    });
  },
  rowLimit("short", "short")
);
