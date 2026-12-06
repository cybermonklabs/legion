/**
 * INFRA-6968's row A30 (check `c-acts`, Verification version 20): no view of the new issue page
 * draws its first screen, runs a longer task after the view row's first drawing, or answers Enter
 * or a view control's press, more slowly than the base's build does, read at 1440×900 with a mouse
 * and at 390×844 by touch with the processor slowed four times, on the views seed
 * (`issue-page-views-seed.ts`).
 *
 * **One Job, two builds, one process.** Two Dispatch servers run on one database (two-process
 * mode, `bun run e2e:multiprocess`), both built at the head, since the pull request changes no
 * server code, and process A serves every request of every sample, of either build: the page, its
 * assets, its API, its event stream and its live socket, so both builds meet one server's state
 * and contention. A serves two web roots from its one dist (`webDistOf("a")`, this tree's
 * `web/dist`): the Job merges the base's build into it before the harness starts, copying every
 * file of the base's `assets/` (`DISPATCH_E2E_WEB_DIST_B`, a path from packages/envoy) that A's
 * lacks, and the base's `index.html` to `index-b.html` (`baseDocumentFile`) beside A's own. Vite
 * hashes every file under `assets/`, so the two builds' chunks merge without a clash. A sample of
 * a build is a new browser context pinned to process A (`processPinCookie`,
 * `e2e/harness-processes.ts`): both builds' documents come from A's `servePage`, both builds'
 * chunks from its `serveAsset`, and the cookies are set before the context's first navigation
 * (`sampleOf`, through `servingCookies`: the one place that decides how a build is served).
 * Process B still runs, serving the base's own dist (`web/dist-b`) and no sample: while it does,
 * the base's build stays live in Dispatch's `server_processes`, so the server neither closes the
 * base's live sockets once only one build has been live for an hour nor lists one live build in
 * its update banner, which a run of hours would meet. Before the first round the row checks that
 * A's dist holds the merge whole (`unmergedBase`) and fails naming what is missing: a Job that did
 * not merge serves the base from no root.
 *
 * **Each way in alternates every round** (Verification version 22). Whatever tells the two
 * builds' ways in apart, the document's path and its cookie, alternates between the builds every
 * round, as the order of their samples does (`servingOf`, `e2e/acts-interval.ts`). Before the
 * first round the row reads both builds' pages (`readPages`): the head's from A's `index.html` as
 * the Job left it, and the base's from B's (`web/dist-b`). At the start of each round it arranges
 * A's dist for that round (`arrangeDist`): in an even round `index.html` holds the head's page and
 * `index-b.html` the base's, and in an odd round the other way round, each file written
 * atomically and only where its bytes must change. A's `servePage` reads a page from disk on each
 * request, so the next navigation reads the file as the round left it. A sample of the build that
 * the round serves from `index-b.html` carries the document cookie (`pageDocumentCookie`), which
 * makes the round-robin proxy ask A for `index-b.html` in place of the page a navigation names;
 * the other build's carries none, and A serves it `index.html` for the route. After the last
 * round, and when the row fails, it puts the head's page back in `index.html` and the base's in
 * `index-b.html`. Each sample ends by reading the entry chunk the page loaded and holding it to
 * the one its build's page names (`entryChunkOf`, read before the first round), as
 * `cross-build.multiprocess.e2e.ts` does, whichever file served it, so a navigation that was not
 * served the build's document is a failure and not a comparison of one build with itself.
 *
 * **The kind of run.** The Job names the commit of each build: `VIEWS_ACTS_BASE_COMMIT`, the
 * base's, and `VIEWS_ACTS_HEAD_COMMIT`, the one built into the head's dist (`web/dist`): the
 * head's in mode `ab`, the base's in mode `aa`, the control's in mode `ctl`. Each must be 40
 * hexadecimal characters, or the row fails at once, naming the variable. The run is an A/A run
 * where the two are the same commit, and an A/B run where they differ; the commits give the kind
 * and no flag does (`runOf`, `e2e/acts-interval.ts`).
 *
 * **What one sample takes.** In its context, at one size, each of the size's 18 acts once
 * (`takeActs`, `e2e/issue-page-views.ts`): each of five views' cold load to its first screen
 * (`firstScreen`) and the longest main-thread task after the view row's first drawing
 * (`longestTaskAfterRow`), Enter into the 12,000-word statement's editor in Spec and in
 * Conversation, and the press of each view control (`PRESSED_VIEWS`), each from the view before
 * it, in a chain that starts from a fresh load of Dashboard. That is 36 acts in all. A run of one
 * part of them (below) takes the acts of that part alone, and only the steps those acts need. The
 * longest task reads 0 where the page ran no long task after the view row, and the browser reports
 * a long task only from 50 ms (the Long Tasks API), so the row keeps each longest-task sample, of
 * either build, as at least 50 ms (`longestTaskSample`, `LONG_TASK_FLOOR_MS`, Verification version
 * 23), where it keeps a round (`sampleSet`); it floors no other act's sample.
 *
 * **The same rows at 390×844** (Verification version 25). Below 1024 px `main` folds every row of
 * Conversation's outline below the first level (`NARROW_LEVELS = 1`), where this part draws every
 * level, as root R6 asks. So at 390×844, before each act that starts in Conversation (Enter in it,
 * and the press of Spec, which the chain then makes from a fresh load of plain Conversation in
 * place of its step from Conversation), each sample loads plain `/conversation`, and a sample of
 * `main`'s build presses `z` twice, which opens every level of its outline (the cycle key's last
 * state, `EVERYTHING`). A build is `main`'s where its commit is the base's
 * (`VIEWS_ACTS_BASE_COMMIT`): the base's in every run, and both builds' in an A/A run. A sample of
 * this part's build, the head under test or the control, presses nothing more. The presses are
 * not timed. Before the act, the row holds `main`'s outline to no folded branch and no branch cut
 * to one line, with the long statement's row in the document, and each sample records the
 * outline's rows before the act (`everyLevelActs`, `takeActs`), so the run shows that both builds
 * drew the same rows. At 1440×900 nothing of this is done.
 *
 * **The page settles before each press** (Verification version 26). Before every act's press
 * (Enter, and each press of the chain), at both sizes and on both builds, after the load and after
 * any presses of `z`, the sample waits until the page has settled (`settleBeforeAct`): its reads
 * have gone quiet, the outline has drawn every row, its rows have stopped changing and no long
 * task has run for the last 1 s. So no work left from the load or from `z` is timed into the act on
 * one side. That wait counts inside the step's 300 s (`ACTS_LOAD_BOUND_MS`, from the start of the
 * act's load or of the press's step), and one that reaches it is a timeout of the act. A cold load
 * is timed from the load itself, so nothing comes before it.
 *
 * **How many rounds.** A round takes a sample of each build at each size that holds one of the
 * run's acts, the two builds in an order that alternates from round to round (`buildOrder`: base
 * then head, then head then base), so neither goes first every time, in one Chromium. At least
 * `MIN_ROUNDS` (10) rounds are taken, and on, a round at a time, until every act with no timeout
 * has a 95 % interval at most 5 % on either side, up to `MAX_ROUNDS` (100) (`mayStop`,
 * `e2e/acts-interval.ts`). The stopping rule is fixed before the run: no run samples past it. Cold
 * loads wait up to `ACTS_LOAD_BOUND_MS` (300 s); a sample that reaches a wait's bound is kept with
 * its round, set and build rather than dropped or throwing out the row.
 *
 * **Four parts, one Job each.** All 36 acts in one Job do not fit the 43,200 s that the cluster's
 * `build-jobs` policy allows the `build` class: the rounds and a second set take longer at the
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
 * **The interval and the verdict** (`e2e/acts-interval.ts`). The head's change against the base is
 * read as a paired measure: in each round, `ln(head / base)` of that round's two samples, and over
 * the rounds the mean of those logs and its 95 % t-interval with one degree of freedom fewer than
 * the pairs, both turned into percent by `exp(x) - 1`. A round is a pair only where both builds
 * read a time in it, and the interval takes the pairs. An act whose interval lies wholly above
 * 0 % (its lower end above 0, with no margin) is flagged, and in an A/A run an act whose interval
 * lies wholly below 0 % is flagged too. After the first set ends, each flagged act with no
 * timeout is sampled again, alone, taking only the steps that act needs, with a fresh set of
 * rounds under the same rule. An act fails only where its second interval lies wholly on the same
 * side of 0 % as its first: above 0 % in an A/B run, a faster head being no failure, and either
 * side in an A/A run. An act whose interval is still wider than 5 % on either side at 100 rounds,
 * in either set, has no pass. An act with a timed-out sample has no pass whatever its interval
 * and goes to the architect in the failure.
 *
 * At the end the row prints one line, `VIEWS-ACTS-V20 <json>`: `baseCommit` and `headCommit`, the
 * commits of the two builds, `kind`, `A/B` or `A/A`, `longestTaskFloorMs`, the least a
 * longest-task sample reads (50), `part`, the part the run took (its name, or `all`), and `acts`:
 * for each act of the run at each size, its first set's rounds, pairs, change, low, high and
 * half-width and every round's two readings as the row compared them (a longest task's at least
 * 50 ms), whether the first set flagged it and on which side, a flagged act's second set the same
 * way, and any timeouts its samples hit; and for each act of `everyLevelActs` (390×844's Enter in
 * Conversation and press of Spec), `rowsBefore`, each set's rows of the outline before the act,
 * round by round as `{ base, head }`, a build's count absent where its step timed out before it.
 * It passes where no act fails, every act has a pass, and no sample timed out; its failure names
 * each failed act, each act without a pass, and each act with a timeout, with its timeouts and its
 * interval and half-width. After each round it prints `VIEWS-ACTS-V20-ROUND <json>`: the part, the
 * set, the round, `indexHtml`, the build whose page `index.html` served that round (the other's was
 * `index-b.html`'s), `longestTaskFloorMs`, and for each act this round's own reading of each build
 * as the row compares it (its time in ms or `{ timedOut }`), the change, low, high and half-width
 * so far, and for each act of `everyLevelActs` this round's `rowsBefore` as `{ base, head }`, so a
 * Job stopped at its deadline before a set ends leaves every sample it took.
 *
 * **Where it runs.** Four Jobs (4 CPUs each) of the orchestrator's, one for each part, each make
 * the two builds; the row is no part of a run on one build. It skips, and a skip is no pass of
 * `c-acts`, unless the two commit variables name the builds' commits, `DISPATCH_E2E_PROCESSES` is
 * `2` and the two processes' web dists differ (`webDistOf("a")` from `webDistOf("b")`), each with
 * an `index.html`; and it fails, before it writes the seed, where A's dist lacks the Job's merge of
 * the base's build. CI's two-process job serves two dists as well (`web/dist` and `web/dist-b`,
 * both built from this tree) but sets neither commit variable, so the row skips there and writes
 * no seed. Where only one variable is set, or one is no commit, the row fails instead of skipping.
 *
 * @stack real one Dispatch process on the real server serves both builds' pages, the seed is
 * written through the API and read back before a round, and each act is timed on what the server
 * answers
 */

import {
  existsSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { type Browser, expect, test } from "@playwright/test";

import {
  type ActResult,
  type Build,
  buildOrder,
  COMMIT_VARIABLES,
  carriesDocumentCookie,
  compare,
  FIRST_SET,
  flaggedSide,
  hasTimeout,
  isTimeout,
  LONG_TASK_FLOOR_MS,
  longestTaskSample,
  MAX_ROUNDS,
  mayStop,
  narrow,
  problems,
  type Round,
  type RunCommits,
  report,
  reportJson,
  runOf,
  SECOND_SET,
  type Serving,
  type SetName,
  servingOf,
} from "./acts-interval";
import { actsOfRun } from "./acts-parts";
import { baseUrl } from "./api";
import {
  baseDocumentFile,
  type DispatchProcess,
  entryChunkOf,
  harnessProcessCount,
  pageDocumentCookie,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import {
  ACT_NAMES,
  ACTS_SIZES,
  actKey,
  actKeys,
  everyLevelActs,
  recordActs,
  sizeName,
  type TakenActs,
  takeActs,
  VIEWS,
  type ViewSize,
  withSlowedProcessor,
  withViews,
} from "./issue-page-views";
import { expectSeedRead, type ViewsSeed, viewsSeedOnce } from "./issue-page-views-seed";
import { sql } from "./psql";

// A row of this file takes no trace. It runs for hours, and every call it makes to the page would
// be an entry of one trace that nobody reads: a failure names its act, its build, its size and
// its round, and the line the row prints holds every sample.
test.use({ trace: "off" });

/** The process that serves every sample, of either build. */
const SERVED_BY: DispatchProcess = "a";

/** The keys of the longest-task acts at every size: the acts whose samples the row keeps as at
 *  least `LONG_TASK_FLOOR_MS` (`longestTaskSample`), and the only ones it floors. */
const LONGEST_TASK_ACTS: ReadonlySet<string> = new Set(
  ACTS_SIZES.flatMap((size) => VIEWS.map((view) => actKey(ACT_NAMES.longestTask(view), size)))
);

/** The keys of the acts at every size before which both builds draw every level of the outline
 *  (`everyLevelActs`, Verification version 25): the acts whose rows of the outline before the act
 *  the row records, for each build in each round. */
const EVERY_LEVEL_ACTS: ReadonlySet<string> = new Set(ACTS_SIZES.flatMap(everyLevelActs));

/** The process whose web dist holds each build's own `index.html` as the Job left it: A's the
 *  head's, B's the base's. B serves no sample, but its dist is where the base's build comes from,
 *  and its running keeps the base's build live. A's `index.html` holds the head's page only in the
 *  rounds that serve the head from it (`arrangeDist`), so each build's page is read before the
 *  first round (`readPages`). */
const DIST_PROCESS: Record<Build, DispatchProcess> = { base: "b", head: "a" };

/** The file of A's dist that holds the page of the build that plays each part in a round's
 *  serving (`Serving`): `index.html`, which A serves a navigation that carries no document cookie,
 *  and `baseDocumentFile` (`index-b.html`), which the proxy asks A for where it carries one. */
const SERVING_FILES: Record<keyof Serving, string> = {
  document: baseDocumentFile,
  index: "index.html",
};

/** The file of A's dist that round `round` serves `build`'s page from. */
function servedFrom(build: Build, round: number): string {
  return SERVING_FILES[carriesDocumentCookie(build, round) ? "document" : "index"];
}

/** The cookies a sample of `build` carries in round `round` from before its first navigation:
 *  every request of the context goes to `SERVED_BY`, and the navigations of the build that the
 *  round serves from `baseDocumentFile` are asked of it as that file (`carriesDocumentCookie`),
 *  while the other build's are asked of it as they are, which it serves from `index.html`. The one
 *  place that decides how a build is served. */
function servingCookies(build: Build, round: number) {
  return [
    { name: processPinCookie, url: baseUrl, value: SERVED_BY },
    ...(carriesDocumentCookie(build, round)
      ? [{ name: pageDocumentCookie, url: baseUrl, value: baseDocumentFile }]
      : []),
  ];
}

/** Each build's page, read before the first round, and the entry chunk it names. */
interface BuildPages {
  readonly bytes: Readonly<Record<Build, Buffer>>;
  readonly entry: Readonly<Record<Build, string>>;
}

/** Each build's page as the Job left it: the head's from A's `index.html`, and the base's from
 *  B's, which `unmergedBase` holds A's `baseDocumentFile` to. Read before the first round, since
 *  from then on A's two files hold each build's page by turns. */
function readPages(): BuildPages {
  const dist = { base: webDistOf(DIST_PROCESS.base), head: webDistOf(DIST_PROCESS.head) };
  return {
    bytes: {
      base: readFileSync(join(dist.base, "index.html")),
      head: readFileSync(join(dist.head, "index.html")),
    },
    entry: { base: entryChunkOf(dist.base), head: entryChunkOf(dist.head) },
  };
}

/** Arranges A's dist as round `round` serves the builds (`servingOf`): each of its two files holds
 *  the page of the build it serves in that round. A file is written only where its bytes must
 *  change, through a temporary file in the same directory renamed over it, so a request that
 *  reads it meanwhile reads the whole of one page or of the other. Round 0's arrangement is the one
 *  the Job left, so arranging for round 0 puts A's dist back as it was. */
function arrangeDist(pages: BuildPages, round: number): void {
  const dist = webDistOf(SERVED_BY);
  const serving = servingOf(round);
  for (const part of ["index", "document"] as const) {
    const name = SERVING_FILES[part];
    const page = pages.bytes[serving[part]];
    const file = join(dist, name);
    if (readFileSync(file).equals(page)) continue;
    const temporary = join(dist, `.${name}.${process.pid}.tmp`);
    writeFileSync(temporary, page);
    renameSync(temporary, file);
  }
}

/** What the row's builds lack, or undefined where both are there. A run that names one commit and
 *  not the other, or a commit that is not 40 hexadecimal characters, fails here (`runOf`), naming
 *  the variable; a run that names neither, as CI's two-process job does, lacks the Job's builds. */
function missingBuild(): string | undefined {
  const variables = Object.values(COMMIT_VARIABLES);
  if (variables.every((name) => (process.env[name] ?? "").trim() === "")) {
    return `neither ${variables.join(" nor ")} is set: the Job of check c-acts names the commit of each of its two builds, and CI's two-process job serves two builds of this tree's source`;
  }
  runOf(process.env);
  if (harnessProcessCount !== 2) {
    return "DISPATCH_E2E_PROCESSES is not 2, so Dispatch B does not run, and with it the base's build is live in no process";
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

/** What the Job's merge of the base's build into A's dist lacks, or no entry where it is whole:
 *  `baseDocumentFile` holding the bytes of the base's `index.html`, and each file of the base's
 *  `assets/`. A30 serves the base from A's dist, so a missing file is a base that no root serves. */
function unmergedBase(): string[] {
  const head = webDistOf("a");
  const base = webDistOf("b");
  const lacking: string[] = [];
  const document = join(head, baseDocumentFile);
  if (!existsSync(document)) {
    lacking.push(`${document}, a copy of ${join(base, "index.html")}`);
  } else if (!readFileSync(document).equals(readFileSync(join(base, "index.html")))) {
    lacking.push(`${document}, whose bytes are not ${join(base, "index.html")}'s`);
  }
  for (const name of readdirSync(join(base, "assets"), { recursive: true })) {
    const file = join("assets", String(name));
    if (statSync(join(base, file)).isFile() && !existsSync(join(head, file))) {
      lacking.push(join(head, file));
    }
  }
  return lacking;
}

let written: ViewsSeed | undefined;

/** The quiet time after a person's last edit of a document before the server's edit-notice duty
 *  sends the document's sessions an `artifact.human_edited` notice (`defaultEditNoticeQuiet`,
 *  `packages/envoy/internal/dispatch/docs/edit_notices.go`): a notice's due time is that edit's
 *  time and this (`openEditNotice`). */
const EDIT_NOTICE_QUIET_MS = 30_000;

/** How long after the seed's last edit by a person the first round waits at most for the seed's
 *  edit notices (Verification version 27). */
const SEED_EDIT_NOTICES_BOUND_MS = 45_000;

/**
 * Waits until the server has sent the seed's edit notices, or until 45 s after the seed's last
 * edit by a person, whichever comes first (Verification version 27), and returns what it found.
 * The seed's edits of Verification and of Spec as a person (`editArtifact`, `POST
 * /api/v1/artifacts/{id}/edits`, each written in the API's own transaction, so before
 * `viewsSeedOnce` returns) leave a row of `document_edit_notices` each with a due time; the duty
 * claims the row and appends the notice's event in one transaction (`sendEditNotice`), and logs
 * "sent edit notices". So a row with a due time is a notice still to send, and none left means
 * every notice was sent. The event makes an open page read the issue again, which on `main` builds
 * the whole tree once more (600 ms and more, with the processor slowed four times), so a notice
 * sent during round 1 would land in a sample of one build. A row with no due time names no person
 * and is never sent, so it is not waited on.
 */
async function seedEditNoticesSent(): Promise<string> {
  const read = async () => {
    const [due, leftMs] = (
      await sql(
        `select count(*) filter (where due_at is not null), coalesce(round(extract(epoch from (max(due_at) - interval '${EDIT_NOTICE_QUIET_MS} milliseconds' + interval '${SEED_EDIT_NOTICES_BOUND_MS} milliseconds' - clock_timestamp())) * 1000), 0) from public.document_edit_notices`
      )
    )
      .split("|")
      .map(Number);
    if (due === undefined || leftMs === undefined || Number.isNaN(due) || Number.isNaN(leftMs)) {
      throw new Error("the read of document_edit_notices gave no count and no time");
    }
    return { due, leftMs };
  };
  const started = Date.now();
  for (let at = await read(); ; at = await read()) {
    const waited = Date.now() - started;
    if (at.due === 0)
      return `the server had sent every edit notice of the seed, after ${waited} ms`;
    if (at.leftMs <= 0) {
      return `${SEED_EDIT_NOTICES_BOUND_MS} ms after the seed's last edit by a person passed with ${at.due} edit notices still to send, after ${waited} ms`;
    }
    // The duty sends a notice only once its due time has come, so the row reads the table again
    // every half second until then, never past the bound of Verification version 27.
    await sleep(Math.min(500, at.leftMs));
  }
}

test.beforeAll(async () => {
  // The whole seed of the design's part 2 through the API, waited on until each check stands as
  // seeded, as `issue-page-views.e2e.ts` writes it; a worker that finds it whole reads it in
  // seconds. A run that has not both builds skips the row and writes none.
  test.setTimeout(1_200_000);
  // A name of `VIEWS_ACTS_PART` that is no part's fails here, before the seed is written.
  actsOfRun(process.env.VIEWS_ACTS_PART);
  if (missingBuild() !== undefined) return;
  const lacking = unmergedBase();
  if (lacking.length > 0) {
    throw new Error(
      `A30 serves both builds from process A's web dist, ${webDistOf("a")}, and the Job's merge of the base's build into it is not whole: it lacks ${lacking.slice(0, 10).join("; ")}${lacking.length > 10 ? `; and ${lacking.length - 10} more` : ""}`
    );
  }
  written = await viewsSeedOnce();
  // Verification version 27: the first round starts only once the seed's edit notices are sent.
  console.log(`A30 seed edit notices: ${await seedEditNoticesSent()}`);
});

/**
 * One sample of the acts `wanted` (keys from `actKeys`) at `size`, in a new context served as
 * `servingCookies` says for `build` in round `round`, with the processor slowed four times. The
 * cookies are set before the context's first navigation, so the page, its API, its event stream
 * and its websockets all come from process A, and the page from the file of A's dist that holds
 * the build's page in that round (`arrangeDist`), whose entry chunk `pages` holds. `mainBuild`
 * says whether the build is `main`'s, whose outline the sample unfolds before an act that starts
 * in Conversation at 390×844 (`takeActs`, Verification version 25).
 */
async function sampleOf(
  browser: Browser,
  seed: ViewsSeed,
  size: ViewSize,
  build: Build,
  round: number,
  pages: BuildPages,
  wanted: readonly string[],
  mainBuild: boolean
): Promise<TakenActs> {
  let taken: TakenActs = { readings: new Map(), rowsBefore: new Map() };
  await withViews(browser, seed, size, async (page, context) => {
    await context.addCookies(servingCookies(build, round));
    await recordActs(page);
    await withSlowedProcessor(page, async () => {
      taken = await takeActs(page, seed, size, wanted, { mainBuild });
    });
    // The entry chunk the page loaded is the one that the build's own page names, whichever file
    // served it this round. Nothing else in a sample can tell the base's page from the head's.
    const loaded = await page
      .locator('head > script[type="module"][src^="/assets/"]')
      .getAttribute("src");
    expect(
      loaded,
      `the ${build}'s sample, served from ${servedFrom(build, round)}, was served the ${build}'s page`
    ).toBe(pages.entry[build]);
  });
  const unread = wanted.filter((key) => !taken.readings.has(key));
  if (unread.length > 0) {
    throw new Error(`a sample of the ${build}'s build read no reading for: ${unread.join("; ")}`);
  }
  return taken;
}

/** One round's rows of the outline before an act of `EVERY_LEVEL_ACTS`, by build: none for a
 *  build whose sample did not reach the act (its step timed out). */
type RowsBefore = Partial<Record<Build, number>>;

/** A set's samples: each act's rounds, and each round's rows of the outline before each act of
 *  `EVERY_LEVEL_ACTS`, in the order of its rounds. */
interface SetSamples {
  readonly rounds: Map<string, Round[]>;
  readonly rowsBefore: Map<string, RowsBefore[]>;
}

/**
 * A set of rounds of the acts `wanted`, round-robin between the builds, until `mayStop` says it
 * may: one round arranges A's dist for itself (`arrangeDist`), then takes a sample of each build at
 * each size that holds a wanted act, in the order `buildOrder` gives it, and a sample takes only
 * the steps its size's wanted acts need. `label` names the set in a failure and in the round's
 * progress line, and `part` names the part of the acts the run takes (`acts-parts.ts`), which both
 * carry too. Each act keeps every round as the two builds' readings, so a sample's timeout stays on
 * its round, and each act of `EVERY_LEVEL_ACTS` keeps every round's two counts of the outline's
 * rows before it. `VIEWS-ACTS-V20-ROUND` carries each act's own readings for that round, its rows
 * before the act where it has them (`rowsBefore`), and the build `index.html` served in it.
 * `commits` says which build is `main`'s in the run (`mainBuild` of `sampleOf`).
 */
async function sampleSet(
  browser: Browser,
  seed: ViewsSeed,
  pages: BuildPages,
  wanted: readonly string[],
  label: SetName,
  part: string,
  commits: RunCommits
): Promise<SetSamples> {
  const samples = new Map<string, Round[]>(wanted.map((key) => [key, []]));
  const rowsBefore = new Map<string, RowsBefore[]>(
    wanted.filter((key) => EVERY_LEVEL_ACTS.has(key)).map((key) => [key, []])
  );
  for (let round = 0; round < MAX_ROUNDS; round += 1) {
    const started = Date.now();
    let roundTimeouts = 0;
    arrangeDist(pages, round);
    for (const size of ACTS_SIZES) {
      const wantedHere = actKeys(size).filter((key) => wanted.includes(key));
      if (wantedHere.length === 0) continue;
      const readings: Partial<Record<Build, TakenActs>> = {};
      for (const build of buildOrder(round)) {
        try {
          // A build is `main`'s where its commit is the base's: the base's in every run, and the
          // head's too in an A/A run. The head under test and the control are commits of this
          // part, which draws every level, so their samples press no `z` (Verification version 25).
          readings[build] = await sampleOf(
            browser,
            seed,
            size,
            build,
            round,
            pages,
            wantedHere,
            commits[build] === commits.base
          );
        } catch (error) {
          throw new Error(
            `A30, part ${part}, ${label}, round ${round + 1}, a sample of the ${build}'s build at ${sizeName(size)}, served from ${servedFrom(build, round)}: ${error instanceof Error ? error.message : String(error)}`,
            { cause: error }
          );
        }
      }
      for (const key of wantedHere) {
        const base = readings.base?.readings.get(key);
        const head = readings.head?.readings.get(key);
        if (base === undefined || head === undefined) {
          throw new Error(
            `A30, part ${part}, ${label}, round ${round + 1}: the two builds' samples at ${sizeName(size)} do not both read ${key}`
          );
        }
        if (isTimeout(base)) roundTimeouts += 1;
        if (isTimeout(head)) roundTimeouts += 1;
        // The one place a sample is floored: a longest task reads at least 50 ms on both builds,
        // and every other act as it was read.
        samples
          .get(key)
          ?.push(
            LONGEST_TASK_ACTS.has(key)
              ? { base: longestTaskSample(base), head: longestTaskSample(head) }
              : { base, head }
          );
        rowsBefore.get(key)?.push({
          base: readings.base?.rowsBefore.get(key),
          head: readings.head?.rowsBefore.get(key),
        });
      }
    }
    const wider =
      round === 0
        ? "n/a"
        : [...samples.values()].filter(
            (rounds) => !rounds.some(hasTimeout) && !narrow(compare(rounds))
          ).length;
    console.log(
      `A30 part ${part}, ${label}, round ${round + 1} of at most ${MAX_ROUNDS}: ${Math.round((Date.now() - started) / 1000)} s, acts wider than 5 %: ${wider}, timed out: ${roundTimeouts}`
    );
    // The round's own readings, and each act's paired change, interval and half-width so far, on
    // one line: a Job stopped at its deadline before the set ends still leaves every sample it
    // took in its log, and a reader sees how far each act is from the rule while the set runs. It
    // changes no sample and no decision: the rule below reads the same rounds whether or not this
    // prints.
    console.log(
      `VIEWS-ACTS-V20-ROUND ${reportJson({
        acts: Object.fromEntries(
          [...samples].map(([key, rounds]) => {
            const interval = compare(rounds)?.interval;
            const current = rounds.at(-1);
            return [
              key,
              {
                base: current?.base,
                change: interval?.change,
                halfWidth: interval?.halfWidth,
                head: current?.head,
                high: interval?.high,
                low: interval?.low,
                rowsBefore: rowsBefore.get(key)?.at(-1),
              },
            ];
          })
        ),
        indexHtml: servingOf(round).index,
        longestTaskFloorMs: LONG_TASK_FLOOR_MS,
        part,
        round: round + 1,
        set: label,
      })}`
    );
    if (mayStop([...samples.values()])) break;
  }
  return { rounds: samples, rowsBefore };
}

// SLOW(>=2s): the views seed, then rounds of two builds at two sizes, each a new context taking
// the run's acts at its size (18 of them in a run of all the acts) with the processor slowed four
// times, from at least 10 rounds to at most 100, and the flagged acts again.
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
  const commits = runOf(process.env);

  // Each build's page as the Job left it, before the first round arranges A's dist for itself; the
  // dist is put back as the Job left it after the last round, and when the row fails.
  const pages = readPages();
  let first: SetSamples;
  let second: SetSamples;
  try {
    first = await sampleSet(browser, seed, pages, run.acts, FIRST_SET, run.part, commits);
    const flaggedActs = [...first.rounds]
      .filter(
        ([, rounds]) =>
          !rounds.some(hasTimeout) && flaggedSide(compare(rounds), commits.kind) !== undefined
      )
      .map(([act]) => act);
    second =
      flaggedActs.length === 0
        ? { rounds: new Map(), rowsBefore: new Map() }
        : await sampleSet(browser, seed, pages, flaggedActs, SECOND_SET, run.part, commits);
  } finally {
    arrangeDist(pages, 0);
  }

  const results = new Map<string, ActResult>(
    [...first.rounds].map(([act, rounds]) => {
      const again = second.rounds.get(act);
      return [act, { first: rounds, ...(again === undefined ? {} : { second: again }) }];
    })
  );
  console.log(
    `VIEWS-ACTS-V20 ${reportJson({
      acts: Object.fromEntries(
        [...results].map(([act, result]) => [
          act,
          EVERY_LEVEL_ACTS.has(act)
            ? {
                ...report(result, commits.kind),
                rowsBefore: {
                  first: first.rowsBefore.get(act),
                  second: second.rowsBefore.get(act),
                },
              }
            : report(result, commits.kind),
        ])
      ),
      baseCommit: commits.base,
      headCommit: commits.head,
      kind: commits.kind,
      longestTaskFloorMs: LONG_TASK_FLOOR_MS,
      part: run.part,
    })}`
  );
  const { failed, timedOut, withoutPass } = problems(results, commits.kind);
  expect(
    [
      ...failed.map((line) => `failed: ${line}`),
      ...withoutPass.map((line) => `no pass: ${line}`),
      ...timedOut.map((line) => `timed out: ${line}`),
    ],
    "acts the head is measurably slower at than the base (failed: the interval of its paired change lies wholly above 0 % in each of two sets; in an A/A run, wholly on one side of 0 % in each), acts whose interval is still wider than 5 % on either side at 100 rounds (no pass), and acts with a sample that reached a wait's bound (timed out), with the processor slowed four times"
  ).toEqual([]);
});
