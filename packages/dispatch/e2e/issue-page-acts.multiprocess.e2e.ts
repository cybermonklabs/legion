/**
 * INFRA-6968's row A30 (check `c-acts`, Verification version 18): no view of the new issue page
 * draws its first screen, runs a longer task after the view row's first drawing, or answers Enter
 * or a view control's press, more slowly than the base's build does, read at 1440×900 with a mouse
 * and at 390×844 by touch with the processor slowed four times, on the views seed
 * (`issue-page-views-seed.ts`).
 *
 * **One Job, two builds.** Two Dispatch servers run on one database (two-process mode, `bun run
 * e2e:multiprocess`): process A serves this tree's web build, the head under test, and process B
 * serves the base's, the web dist `DISPATCH_E2E_WEB_DIST_B` names (a path from packages/envoy).
 * Both servers are built at the head, since the pull request changes no server code. A sample of a
 * build is a new browser context pinned to that build's process for every request
 * (`processPinCookie`, `e2e/harness-processes.ts`), set before the context's first navigation: `a`
 * for the head, `b` for the base. Each sample ends by reading the entry chunk the page loaded and
 * holding it to the one that process's `index.html` names (`entryChunkOf`), as
 * `cross-build.multiprocess.e2e.ts` does, so a pin that sent a sample to the other build is a
 * failure and not a comparison of one build with itself. Two builds served from one dist are an
 * A/A comparison, which passes every act.
 *
 * **What one sample takes.** In its context, at one size, each of the size's 18 acts once
 * (`takeActs`, `e2e/issue-page-views.ts`): each of five views' cold load to its first screen
 * (`firstScreen`) and the longest main-thread task after the view row's first drawing
 * (`longestTaskAfterRow`), Enter into the 12,000-word statement's editor in Spec and in
 * Conversation, and the press of each view control (`PRESSED_VIEWS`), each from the view before
 * it, in a chain that starts from a fresh load of Dashboard. That is 36 acts in all. A run of one
 * part of them (below) takes the acts of that part alone, and only the steps those acts need.
 *
 * **How many samples.** A round takes a sample of each build at each size that holds one of the
 * run's acts, the two builds in an order that alternates from round to round (`buildOrder`: base
 * then head, then head then base), so neither goes first every time, in one Chromium. At least 10
 * rounds are taken, and on, a round at a time, until every act with no timeout has a 95 % interval
 * within 5 % of the base's mean on either side, up to 40 (`mayStop`, `e2e/acts-interval.ts`). Cold
 * loads wait up to `ACTS_LOAD_BOUND_MS` (300 s); a sample that reaches a wait's bound is kept with
 * its round, set and build rather than dropped or throwing out the row.
 *
 * **Four parts, one Job each.** All 36 acts in one Job do not fit the 43,200 s that the cluster's
 * `build-jobs` policy allows the `build` class: 40 rounds and a second set take longer at the
 * paces measured. `VIEWS_ACTS_PART` splits a run (`e2e/acts-parts.ts`): `1440-loads` and
 * `390-loads`, the cold load and the longest task after the view row of each view at that size
 * (10 acts each), and `1440-keys` and `390-keys`, Enter in Spec and in Conversation and the press
 * of each view control at that size (8 acts each; the presses stay one chain, since a press is
 * read from the view before it). Each act is in exactly one part. The four Jobs start together,
 * each taking both builds round-robin for its own acts, so an act's comparison stays inside one
 * Job and one node. Set to a name that is no part's, the row fails and names the four; unset, the
 * run takes all 36 acts, as one Job. The rule above and below is the same for a part and for the
 * whole.
 *
 * **The interval and the verdict** (`e2e/acts-interval.ts`). An act's interval is the head's mean
 * change against the base's, from Welch's t-test on the two builds' means, as a share of the
 * base's mean. An act whose interval lies wholly above 0 % (its lower end above 0, with no margin)
 * is flagged. After the first set ends, each flagged act with no timeout is sampled again, alone,
 * taking only the steps that act needs, with a fresh set of samples of each build under the same
 * rule. An act fails only where that second interval also lies wholly above 0 %. An act whose
 * interval is still wider than 5 % at 40 samples, in either set, has no pass. An act with a
 * timed-out sample has no pass whatever its interval and goes to the architect in the failure.
 *
 * At the end the row prints one line, `VIEWS-ACTS-V18 <json>`: `baseCommit`, the commit the base's
 * build was made from (`VIEWS_ACTS_BASE_COMMIT`), `part`, the part the run took (its name, or
 * `all`), and `acts`: for each act of the run at each size, each build's sample count, mean and
 * samples, the interval and its half-width, whether the first set flagged it, and a flagged act's
 * second set the same way, plus any timeouts its samples hit. It passes where no act fails, every
 * act has a pass, and no sample timed out; its failure names each failed act, each act without a
 * pass, and each act with a timeout, with its timeouts and its interval and half-width. After each
 * round it prints `VIEWS-ACTS-V18-ROUND <json>`: the part, the set, the round, and for each act
 * this round's own reading of each build (its time in ms or `{ timedOut }`) and the change and
 * half-width so far, so a Job stopped at its deadline before a set ends leaves every sample it
 * took.
 *
 * **Where it runs.** Four Jobs (4 CPUs each) of the orchestrator's, one for each part, each make
 * the two builds; the row is no part of a run on one build. It skips, and a skip is no pass of
 * `c-acts`, unless `VIEWS_ACTS_BASE_COMMIT` names the base's commit, `DISPATCH_E2E_PROCESSES` is
 * `2` and the two processes serve two web dists (`webDistOf("a")` differs from `webDistOf("b")`),
 * each with an `index.html`. CI's two-process job serves two dists as well (`web/dist` and
 * `web/dist-b`, both built from this tree) but sets no commit, so the row skips there and writes
 * no seed.
 */

import { existsSync } from "node:fs";
import { join } from "node:path";
import { type Browser, expect, test } from "@playwright/test";

import {
  type ActReading,
  type ActResult,
  type Build,
  buildOrder,
  compare,
  flagged,
  isTimeout,
  MAX_SAMPLES,
  mayStop,
  narrow,
  problems,
  report,
  reportJson,
  type SetOutcome,
  type TimeoutRecord,
} from "./acts-interval";
import { actsOfRun } from "./acts-parts";
import { baseUrl } from "./api";
import {
  type DispatchProcess,
  entryChunkOf,
  harnessProcessCount,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import {
  ACTS_SIZES,
  actKeys,
  recordActs,
  sizeName,
  takeActs,
  type ViewSize,
  withSlowedProcessor,
  withViews,
} from "./issue-page-views";
import { expectSeedRead, type ViewsSeed, viewsSeedOnce } from "./issue-page-views-seed";

// A row of this file takes no trace. It runs for hours, and every call it makes to the page would
// be an entry of one trace that nobody reads: a failure names its act, its build, its size and
// its round, and the line the row prints holds every sample.
test.use({ trace: "off" });

/** The process each build is served by. */
const PROCESS_OF: Record<Build, DispatchProcess> = { base: "b", head: "a" };

/** The commit the Job built into the base's web dist (`web/dist-b`, `DISPATCH_E2E_WEB_DIST_B`),
 *  which the row prints, so a log names the base it measured against. CI's two-process job sets
 *  none. */
const baseCommit = (process.env.VIEWS_ACTS_BASE_COMMIT ?? "").trim();

/** What the row's second process lacks, or undefined where both builds are there. */
function missingBuild(): string | undefined {
  if (baseCommit === "") {
    return "VIEWS_ACTS_BASE_COMMIT is unset: the Job of check c-acts names the commit it built into the base's web dist, and CI's two-process job serves two builds of this tree's source";
  }
  if (harnessProcessCount !== 2) {
    return "DISPATCH_E2E_PROCESSES is not 2, so one Dispatch server runs and there is one build";
  }
  const head = webDistOf("a");
  const base = webDistOf("b");
  if (head === base) {
    return `both Dispatch processes serve one web dist, ${head}: name the base's build in DISPATCH_E2E_WEB_DIST_B`;
  }
  for (const dist of [head, base]) {
    if (!existsSync(join(dist, "index.html"))) return `the web dist ${dist} holds no index.html`;
  }
  return undefined;
}

let written: ViewsSeed | undefined;

test.beforeAll(async () => {
  // The whole seed of the design's part 2 through the API, waited on until each check stands as
  // seeded, as `issue-page-views.e2e.ts` writes it; a worker that finds it whole reads it in
  // seconds. A run that has not both builds skips the row and writes none.
  test.setTimeout(1_200_000);
  // A name of `VIEWS_ACTS_PART` that is no part's fails here, before the seed is written.
  actsOfRun(process.env.VIEWS_ACTS_PART);
  if (missingBuild() !== undefined) return;
  written = await viewsSeedOnce();
});

/**
 * One sample of the acts `wanted` (keys from `actKeys`) at `size`, in a new context pinned to
 * `build`'s process, with the processor slowed four times. The pin is set before the context's
 * first navigation, so the page, its API, its event stream and its websockets all come from the
 * one process.
 */
async function sampleOf(
  browser: Browser,
  seed: ViewsSeed,
  size: ViewSize,
  build: Build,
  wanted: readonly string[]
): Promise<Map<string, ActReading>> {
  const served = PROCESS_OF[build];
  let readings = new Map<string, ActReading>();
  await withViews(browser, seed, size, async (page, context) => {
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: served }]);
    await recordActs(page);
    await withSlowedProcessor(page, async () => {
      readings = await takeActs(page, seed, size, wanted);
    });
    // The entry chunk the page loaded is the one that process's own `index.html` names. Nothing
    // else in a sample can tell the base's page from the head's.
    const loaded = await page
      .locator('head > script[type="module"][src^="/assets/"]')
      .getAttribute("src");
    expect(
      loaded,
      `the ${build}'s sample was served by process ${served}'s page: ${webDistOf(served)}`
    ).toBe(entryChunkOf(webDistOf(served)));
  });
  const unread = wanted.filter((key) => !readings.has(key));
  if (unread.length > 0) {
    throw new Error(`a sample of the ${build}'s build read no reading for: ${unread.join("; ")}`);
  }
  return readings;
}

/**
 * A set of samples of the acts `wanted`, round-robin between the builds, until `mayStop` says it
 * may: one round takes a sample of each build at each size that holds a wanted act, in the order
 * `buildOrder` gives it, and a sample takes only the steps its size's wanted acts need. `label`
 * names the set in a failure and in the round's progress line, and `part` names the part of the
 * acts the run takes (`acts-parts.ts`), which both carry too. A sample's timeout is kept on its act
 * with the round, set and build rather than thrown, and `VIEWS-ACTS-V18-ROUND` carries each act's
 * own reading for that round.
 */
async function sampleSet(
  browser: Browser,
  seed: ViewsSeed,
  wanted: readonly string[],
  label: string,
  part: string
): Promise<Map<string, SetOutcome>> {
  const samples = new Map(
    wanted.map((key) => [
      key,
      { base: [] as number[], head: [] as number[], timeouts: [] as TimeoutRecord[] },
    ])
  );
  for (let round = 0; round < MAX_SAMPLES; round += 1) {
    const started = Date.now();
    const roundReadings = new Map<string, Partial<Record<Build, ActReading>>>(
      wanted.map((key) => [key, {}])
    );
    let roundTimeouts = 0;
    for (const size of ACTS_SIZES) {
      const wantedHere = actKeys(size).filter((key) => wanted.includes(key));
      if (wantedHere.length === 0) continue;
      for (const build of buildOrder(round)) {
        let readings: Map<string, ActReading>;
        try {
          readings = await sampleOf(browser, seed, size, build, wantedHere);
        } catch (error) {
          throw new Error(
            `A30, part ${part}, ${label}, round ${round + 1}, a sample of the ${build}'s build at ${sizeName(size)}: ${error instanceof Error ? error.message : String(error)}`,
            { cause: error }
          );
        }
        for (const [key, reading] of readings) {
          const current = roundReadings.get(key);
          if (current !== undefined) current[build] = reading;
          const entry = samples.get(key);
          if (entry === undefined) continue;
          if (isTimeout(reading)) {
            roundTimeouts += 1;
            entry.timeouts.push({
              build,
              round: round + 1,
              set: label,
              words: reading.timedOut,
            });
          } else {
            entry[build].push(reading);
          }
        }
      }
    }
    const wider =
      round === 0
        ? "n/a"
        : [...samples.values()].filter(
            (one) =>
              one.timeouts.length === 0 &&
              one.head.length >= 2 &&
              one.base.length >= 2 &&
              !narrow(compare(one.head, one.base))
          ).length;
    console.log(
      `A30 part ${part}, ${label}, round ${round + 1} of at most ${MAX_SAMPLES}: ${Math.round((Date.now() - started) / 1000)} s, acts wider than 5 %: ${wider}, timed out: ${roundTimeouts}`
    );
    // The round's own samples, and each act's change and half-width so far, on one line: a Job
    // stopped at its deadline before the set ends still leaves every sample it took in its log,
    // and a reader sees how far each act is from the rule while the set runs. It changes no
    // sample and no decision: the rule below reads the same samples whether or not this prints.
    console.log(
      `VIEWS-ACTS-V18-ROUND ${reportJson({
        acts: Object.fromEntries(
          [...samples].map(([key, one]) => {
            const current = roundReadings.get(key);
            const interval =
              one.head.length >= 2 && one.base.length >= 2
                ? compare(one.head, one.base).interval
                : undefined;
            return [
              key,
              {
                base: current?.base,
                change: interval?.change,
                halfWidth: interval?.halfWidth,
                head: current?.head,
              },
            ];
          })
        ),
        part,
        round: round + 1,
        set: label,
      })}`
    );
    if (mayStop([...samples.values()])) break;
  }
  return new Map(
    [...samples].map(([key, one]) => [
      key,
      {
        comparison:
          one.head.length >= 2 && one.base.length >= 2 ? compare(one.head, one.base) : undefined,
        timeouts: one.timeouts,
      },
    ])
  );
}

// SLOW(>=2s): the views seed, then rounds of two builds at two sizes, each a new context taking
// the run's acts at its size (18 of them in a run of all the acts) with the processor slowed four
// times, from at least 10 rounds to at most 40, and the flagged acts again.
test("A30 each view's first screen at a cold load, its longest task after the view row, Enter into the 12,000-word statement's editor and each view control's press are no slower than at the base, sampled round-robin from both builds @views", async ({
  browser,
}) => {
  // The part is read first, so a name that is no part's fails the row, naming the four, and is
  // not hidden behind a skip, which is no pass.
  const run = actsOfRun(process.env.VIEWS_ACTS_PART);
  const missing = missingBuild();
  test.skip(
    missing !== undefined,
    `${missing}: A30 compares the head's build with the base's, both served in one Job of check c-acts, and a skip is no pass`
  );
  test.setTimeout(43_200_000);
  const seed = expectSeedRead(written);

  const first = await sampleSet(browser, seed, run.acts, "first set", run.part);
  const flaggedActs = [...first]
    .filter(
      ([, outcome]) =>
        outcome.timeouts.length === 0 &&
        outcome.comparison !== undefined &&
        flagged(outcome.comparison)
    )
    .map(([act]) => act);
  const second =
    flaggedActs.length === 0
      ? new Map<string, SetOutcome>()
      : await sampleSet(browser, seed, flaggedActs, "second set", run.part);

  const results = new Map<string, ActResult>(
    [...first].map(([act, outcome]) => {
      const again = second.get(act);
      const timeouts = [...outcome.timeouts, ...(again?.timeouts ?? [])];
      return [
        act,
        {
          ...(outcome.comparison === undefined ? {} : { first: outcome.comparison }),
          ...(again?.comparison === undefined ? {} : { second: again.comparison }),
          timeouts,
        },
      ];
    })
  );
  console.log(
    `VIEWS-ACTS-V18 ${reportJson({
      acts: Object.fromEntries([...results].map(([act, result]) => [act, report(result)])),
      baseCommit,
      part: run.part,
    })}`
  );
  const { failed, timedOut, withoutPass } = problems(results);
  expect(
    [
      ...failed.map((line) => `failed: ${line}`),
      ...withoutPass.map((line) => `no pass: ${line}`),
      ...timedOut.map((line) => `timed out: ${line}`),
    ],
    "acts the head is measurably slower at than the base (failed: the interval of its mean change lies wholly above 0 % in each of two sets), acts whose interval is still wider than 5 % of the base's mean at 40 samples (no pass), and acts with a sample that reached a wait's bound (timed out), with the processor slowed four times"
  ).toEqual([]);
});
