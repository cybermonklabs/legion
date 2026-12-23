import "./module-timing";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig, devices, type Project, type ReporterDescription } from "@playwright/test";
import { baseUrl } from "./api";
import { heldFromHostNetwork } from "./chromium-network";
import {
  askCardPicturesProject,
  askCardPicturesVariable,
  busSpecPattern,
  clockProjectNames,
  clockSpecPattern,
  multiprocessSpecs,
  nestingLayoutProjectName,
  nestingLayoutSpecs,
  projectsOnCommandLine,
  stubProjectNames,
  stubSpecs,
  tagged,
  timingFileWithoutProject,
  verifiedGithubSpecs,
  viewAckTimingSpecPattern,
} from "./configurations";
import { expectTimeout } from "./expect-timeout";
import { binaryB, harnessProcessCount } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import { measuring } from "./measure";
import { plainHttpHost, plainHttpOrigin } from "./plain-http-origin";
import { stubOrigin } from "./stub/origin";
import { stubSelection } from "./stub/selection";

// Plain-HTTP origin and proxy specs run only in the plain-HTTP project because their first
// assertion fails on loopback by design (e2e/README.md, "The Playwright configuration").
const plainHttpSpecs = /plain-http-(origin|proxy)\.e2e\.ts$/;
// Matches whole-word title tags so `iphone`, `webkit` and `firefox` run only rows tagged for them
// without matching longer tokens (e2e/README.md, "The Playwright configuration").
const phoneTagged = tagged("phone");
// Selects phone-only rows so desktop projects invert only this tag and never drop `@phone` rows
// from desktop coverage (e2e/README.md, "The Playwright configuration").
const phoneOnlyTagged = tagged("phone-only");
const phoneRowTagged = [phoneTagged, phoneOnlyTagged];
// Shared title pattern for `delivery-live.e2e.ts`'s WebKit-only phone row so `webkit-iphone`
// selects it and `chromium` inverts it together (e2e/README.md, "The Playwright configuration").
const webkitPhoneDeliveryRow = /on a phone the delivery page/;
const webkitTagged = tagged("webkit");
const firefoxTagged = tagged("firefox");
// Isolates the OIDC multiprocess sign-in spec because it runs only under `DISPATCH_E2E_SIGNIN=oidc`
// while other multiprocess specs use dev sign-in (e2e/README.md, "The Playwright configuration").
// The GitHub account, snippet and shared-cache specs (`verifiedGithubSpecs`) run there too and in
// no other project, since each needs a verified issuer and subject beside two processes.
const signInSpecs = /\/signin\.multiprocess\.e2e\.ts$/;
// The one spec that reads a pair of builds (e2e/two-builds.multiprocess.e2e.ts): it runs only in a
// run that names a build B of its own, `DISPATCH_E2E_WEB_DIST_B` or `DISPATCH_E2E_BINARY_B` (whose
// `web/` is then the dist B serves), the way the sign-in spec runs only under `oidc`. With neither,
// B serves A's dist, and the file has no pair to test. Each is read as e2e/harness-processes.ts's
// `webDistOf` reads it, so an empty value names no B there either.
const twoBuildsSpecs = /\/two-builds\.multiprocess\.e2e\.ts$/;
const namesBuildB = binaryB !== undefined || Boolean(process.env.DISPATCH_E2E_WEB_DIST_B);
// The two-process witness file (e2e/concurrent-witness.multiprocess.e2e.ts), whose rows outside
// witness mode take about 48 s each: it runs only in a run that names it,
// `DISPATCH_E2E_TWO_PROCESS_WITNESS=1`, or in witness mode, `DISPATCH_E2E_WITNESS=1`
// (e2e/witness/rows.ts reads the same value), so the other two-process runs do not wait on it
// (e2e/README.md, "The Playwright configuration").
const twoProcessWitnessSpecs = /\/concurrent-witness\.multiprocess\.e2e\.ts$/;
const namesTwoProcessWitness =
  process.env.DISPATCH_E2E_TWO_PROCESS_WITNESS === "1" || process.env.DISPATCH_E2E_WITNESS === "1";
// Two-process measurements and diagnostics that only their own commands run, each named by the
// variable that command sets, so that no other two-process run starts their rows only to skip
// them after the database reset (e2e/README.md, "The Playwright configuration"): the ask view
// moves, the forced opens, the open press, and the old client against the frozen base, with its
// paint probes and calibrations.
const askViewMovesSpecs = /\/inbox-ask-view-moves\.multiprocess\.e2e\.ts$/;
const namesAskViewMoves = Boolean(process.env.INBOX_ASK_MOVES);
const forcedOpenSpecs = /\/inbox-open-forced\.multiprocess\.e2e\.ts$/;
const namesForcedOpens = process.env.INBOX_OPEN_FORCED === "on";
const openPressSpecs = /\/inbox-open-press\.multiprocess\.e2e\.ts$/;
const namesOpenPress = Boolean(process.env.INBOX_OPEN_PRESS_OUT);
const oldClientSpecs = /\/inbox-thread-old-client\.multiprocess\.e2e\.ts$/;
const namesFrozenBase = binaryB !== undefined;
const paintProbeRows =
  /native-paint refresh probe|one-add candidate\/base probe|one-add identical-build probe/;
const namesPaintProbe = process.env.DISPATCH_E2E_THREAD_PAINT_PROBE === "1";
const paintCalibrationRows = /native-paint calibration/;
const namesPaintCalibration = process.env.DISPATCH_E2E_THREAD_PAINT_CALIBRATION === "1";
// The parity spec's sampled-reopen row, which a candidate run holds to the record its base run
// wrote: it runs only in a run of that procedure, the base's or a candidate's that names the base's
// results or commit, while the spec's other rows decide in every run (e2e/README.md, "The
// Playwright configuration").
const parityReopenRow = /R4: a reopen in one document keeps the composer's draft/;
const namesParityRun =
  process.env.DISPATCH_E2E_THREAD_PARITY_BUILD === "base" ||
  Boolean(process.env.DISPATCH_E2E_THREAD_PARITY_BASE_RESULTS) ||
  Boolean(process.env.DISPATCH_E2E_THREAD_PARITY_FROZEN_BASE);
if (harnessProcessCount === 2 && process.env.PLAYWRIGHT_BASE_URL) {
  throw new Error(
    "DISPATCH_E2E_PROCESSES=2 runs against two Dispatch servers of this run's own behind the " +
      "round-robin proxy, so it cannot run against PLAYWRIGHT_BASE_URL. Unset one of them."
  );
}

// Refuses any `DISPATCH_E2E_REUSE_SERVERS` value other than `"1"` at load time so `--list` fails
// too where `globalSetup` does not run (e2e/README.md, "The Playwright configuration").
function refuseUnknownReuseServers(): void {
  const requested = process.env.DISPATCH_E2E_REUSE_SERVERS;
  if (requested === undefined || requested === "" || requested === "1") return;
  throw new Error(
    `DISPATCH_E2E_REUSE_SERVERS must be "1" or unset, not ${JSON.stringify(requested)}. ` +
      "Leave it unset to have this run start its own stacks (e2e/global-setup.ts), or set it to " +
      "1 to run against a harness you started yourself."
  );
}

refuseUnknownReuseServers();

// Reads stub-layer mode once at load while harness ports remain unset until `globalSetup` runs,
// deciding `webServer` and stack startup (e2e/README.md, "The Playwright configuration").
const stub = stubSelection({
  argv: process.argv,
  env: process.env,
  processes: harnessProcessCount,
  projects: stubProjectNames,
});

// Fails at load when a timing file lacks its project, printing the explicit one-worker command
// for that non-default project, the one its kind names (e2e/README.md, "The Playwright
// configuration").
const timingFile = timingFileWithoutProject(process.argv);
if (timingFile !== undefined) {
  const { file, kind } = timingFile;
  if (kind === "view-switch") {
    throw new Error(
      `bun run e2e -- --project=chromium-view-ack-timing ${file} --workers=1\n` +
        "\nView-switch timings run only in chromium-view-ack-timing, a non-default project " +
        "outside CI and bun run e2e:clock. Select it explicitly with --project=<name>."
    );
  }
  throw new Error(
    `bun run e2e -- --project=chromium-alone ${file} --workers=1\n` +
      `\nThat is how ${file} is run, and this command named no project. The wall-clock ` +
      `projects - ${clockProjectNames.join(", ")} - are out of the default selection, because ` +
      "their rows are read from the wall clock and need the machine to themselves, so no run " +
      "that names no project holds a row of that file, whatever Playwright then does with the " +
      'rest of this command line - for example, answer "No tests found", or run the whole ' +
      "default selection, which is what a filter dropped after a `--` leaves. Write the " +
      "project as --project=<name> and never --project <name>: the option is variadic, so the " +
      "file after it would be read as a second project name. To run every wall-clock row in " +
      "all three engines, run `bun run e2e:clock`."
  );
}

// The ask card's pictures run only where the command line names their project
// (`askCardPicturesProject`, e2e/configurations.ts). This evaluation is the runner's, which reads
// the command line; a worker re-evaluates this file with Playwright's own argv, so the answer
// travels to the workers in the variable, which a worker's evaluation never clears.
if (projectsOnCommandLine(process.argv).includes(askCardPicturesProject)) {
  process.env[askCardPicturesVariable] = "1";
}

// Measured 60 s per-test budget sized above the 29.9 s passing tail on four-worker CI runners so
// healthy rows finish and hangs still fail fast (e2e/README.md, "The Playwright configuration").
const testTimeout = 60_000;

// Sets a 45 s per-action deadline below `testTimeout` because Playwright's 0 default lets a hung
// action run until cleanup hides the real line (e2e/README.md, "The Playwright configuration").
const actionTimeout = 45_000;

// Two-process Chromium project with `retries: 0` because the multiprocess CI job writes no blob
// report and would hide flaky retries (e2e/README.md, "The Playwright configuration").
const multiprocessProjects = [
  {
    name: "chromium",
    testMatch: harnessSignIn === "oidc" ? [signInSpecs, verifiedGithubSpecs] : multiprocessSpecs,
    testIgnore:
      harnessSignIn === "oidc"
        ? undefined
        : [
            signInSpecs,
            verifiedGithubSpecs,
            ...(namesBuildB ? [] : [twoBuildsSpecs]),
            ...(namesTwoProcessWitness ? [] : [twoProcessWitnessSpecs]),
            ...(namesAskViewMoves ? [] : [askViewMovesSpecs]),
            ...(namesForcedOpens ? [] : [forcedOpenSpecs]),
            ...(namesOpenPress ? [] : [openPressSpecs]),
            ...(namesFrozenBase ? [] : [oldClientSpecs]),
          ],
    grepInvert: [
      ...(namesPaintProbe ? [] : [paintProbeRows]),
      ...(namesPaintCalibration ? [] : [paintCalibrationRows]),
    ],
    use: { ...devices["Desktop Chrome"] },
    retries: 0,
  },
];

// Three `heavy-bodies.e2e.ts` anchor rows that `firefox-alone` inverts because that layout
// check targets Chromium and WebKit only (e2e/README.md, "The Playwright configuration").
const readersPlaceRows =
  /a long message arriving above the reader|a reader who scrolls while a long body|Jump to latest keeps a newest long turn/;

// Matches `visual.e2e.ts` so non-visual projects ignore it and avoid duplicate configurations
// that `row-configurations.test.ts` refuses (e2e/README.md, "The Playwright configuration").
const visualSpecs = /visual\.e2e\.ts$/;

// The one spec of the ask card's pictures (`ask-card-pictures.e2e.ts`), which runs in the
// `ask-card-pictures` project at the end of this list and in no project above it, for the reason
// `visualSpecs` gives above.
const picturesSpecs = /ask-card-pictures\.e2e\.ts$/;

// The one spec of the stubbed layer's layout rows (`layout-rule.stub.e2e.ts`), which `stub`
// ignores so that `stub-layout` runs it alone (e2e/README.md, "The Playwright configuration").
const layoutRuleSpecs = /\/layout-rule\.stub\.e2e\.ts$/;

// Groups projects that scale across all `--workers` without conflicting with single-worker
// timing, bus or visual projects (e2e/README.md, "The Playwright configuration").
const parallelProjects = [
  // Desktop Chromium runs every general spec and skips phone-only, WebKit-only, bus, clock,
  // visual, multiprocess, stub and nesting-layout rows (e2e/README.md, "The Playwright
  // configuration").
  {
    name: "chromium",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      viewAckTimingSpecPattern,
      busSpecPattern,
      visualSpecs,
      picturesSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grepInvert: [
      phoneOnlyTagged,
      webkitPhoneDeliveryRow,
      ...(namesParityRun ? [] : [parityReopenRow]),
    ],
    use: { ...devices["Desktop Chrome"] },
  },
  {
    name: "iphone",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      viewAckTimingSpecPattern,
      busSpecPattern,
      visualSpecs,
      picturesSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grep: phoneRowTagged,
    use: { ...devices["iPhone 13"], browserName: "chromium" as const },
  },
  // Desktop WebKit runs only `@webkit` rows for WebKit-specific behaviours and ignores special
  // spec groups so clock rows stay in `-alone` (e2e/README.md, "The Playwright configuration").
  {
    name: "webkit",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      viewAckTimingSpecPattern,
      busSpecPattern,
      visualSpecs,
      picturesSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grep: webkitTagged,
    use: { ...devices["Desktop Safari"] },
  },
  // WebKit iPhone 13 picks its iOS Safari phone rows by file and title `grep` because an
  // extra tag in an OR array would widen the set (e2e/README.md, "The Playwright configuration").
  {
    name: "webkit-iphone",
    testMatch: [
      /\/(?:agent-view|agent-view-settings|phone-conversation|delivery-live|live-socket|decision-card-first-line|ask-header-at-width|inbox-phone|inbox|inbox-reading-pane)\.e2e\.ts$/,
      /\/agent-attach-file\.e2e\.ts$/,
    ],
    grep: [
      /on a phone the live view|a document-scrolling route|covers none of|a capped model name|the header shows the session's reported model|a tab holds one live socket for every live view|on a phone the decision card|the empty Request changes reason box/,
      webkitPhoneDeliveryRow,
      /on a phone the Inbox lists its first row/,
      /on a phone an opened item's card body starts/,
      /on a phone with the keyboard up an opened item/,
      /on a phone the navigation is one tap away while the Inbox loads/,
      /on a phone a narrowed Inbox shows its filter chips/,
      /on a phone emptying a search the address brought/,
      /on a phone an opened item's strip comes first in the focus order/,
      /on a phone f opens the search and h opens More/,
      /on a phone a question withdrawn while the reader answers it/,
      /on a phone the search bar's key over an open More/,
      /on a phone Escape in Request changes opened from More/,
      /on a phone the approval chip and Request changes, pressed in More/,
      /a refused snooze wraps beside its own control and never widens the page:/,
      /on a phone the reading view answers a decision block/,
      /on a phone Skip to the answer slides the strip away/,
      /Attach file adds a saved file to the live draft before Send delivers its reference @phone$/,
    ],
    use: { ...devices["iPhone 13"] },
  },
  // Desktop Firefox runs only `@firefox` rows for Firefox behaviours and shares `chromium`'s
  // `testIgnore` so special specs stay out (e2e/README.md, "The Playwright configuration").
  {
    name: "firefox",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      viewAckTimingSpecPattern,
      busSpecPattern,
      visualSpecs,
      picturesSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grep: firefoxTagged,
    use: { ...devices["Desktop Firefox"] },
  },
  // Runs `shell.e2e.ts`'s single Firefox download-navigation row by file and title `grep` so an
  // OR tag cannot widen the project (e2e/README.md, "The Playwright configuration").
  {
    name: "firefox-download-navigation",
    testMatch: /shell\.e2e\.ts$/,
    grep: /a chunk that fails after a Download link was followed reloads the page/,
    use: { ...devices["Desktop Firefox"] },
  },
  {
    name: "chromium-plain-http",
    testMatch: plainHttpSpecs,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: plainHttpOrigin,
      launchOptions: { args: [`--host-resolver-rules=MAP ${plainHttpHost} 127.0.0.1`] },
    },
  },
  // Runs `keyed-writes.e2e.ts` sign-out rows on plain HTTP where `navigator.locks` is absent
  // to test the renewed-lease fallback (e2e/README.md, "The Playwright configuration").
  {
    name: "chromium-plain-http-sign-out",
    testMatch: /keyed-writes\.e2e\.ts$/,
    grep: /a sign-out/,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: plainHttpOrigin,
      launchOptions: { args: [`--host-resolver-rules=MAP ${plainHttpHost} 127.0.0.1`] },
    },
  },
] satisfies Project[];

// The complete nesting-layout specs in a project of their own, in the default selection so the
// duplicate-row and no-browser listings still read them; the regular shards name their projects
// and omit it (e2e/README.md, "The Playwright configuration").
const nestingLayoutProject = {
  name: nestingLayoutProjectName,
  testMatch: nestingLayoutSpecs,
  use: { ...devices["Desktop Chrome"] },
  retries: 0,
} satisfies Project;

/** Wall-clock projects with `default: false`, `workers: 1` and `retries: 0` so timing rows run
 * alone without retrying past regressions (e2e/README.md, "The Playwright configuration"). */
const aloneProjects = [
  {
    name: "chromium-alone",
    default: false,
    testMatch: clockSpecPattern,
    use: { ...devices["Desktop Chrome"] },
    workers: 1,
    retries: 0,
  },
  {
    name: "firefox-alone",
    default: false,
    testMatch: /heavy-bodies\.e2e\.ts$/,
    grepInvert: readersPlaceRows,
    use: { ...devices["Desktop Firefox"] },
    workers: 1,
    retries: 0,
  },
  {
    name: "webkit-alone",
    default: false,
    testMatch: /heavy-bodies\.e2e\.ts$/,
    use: { ...devices["Desktop Safari"] },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/** Non-default view-switch timing project, outside CI and `bun run e2e:clock`, one row at a
 * time with no retry (e2e/README.md, "The Playwright configuration"). */
const viewAckTimingProjects = [
  {
    name: "chromium-view-ack-timing",
    default: false,
    testMatch: viewAckTimingSpecPattern,
    // Trace snapshots serialize the DOM on the page's main thread around actions and expects.
    use: { ...devices["Desktop Chrome"], trace: "off" },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/** Non-default NATS outbox project with `workers: 1` and `retries: 0` so each row reads its own
 * bus frames and lost deliveries fail red (e2e/README.md, "The Playwright configuration"). */
const busProjects = [
  {
    name: "chromium-bus",
    default: false,
    testMatch: busSpecPattern,
    use: { ...devices["Desktop Chrome"] },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/** Disables Chromium partial raster on visual projects so tile redraws produce one deterministic
 * baseline rendering (e2e/README.md, "The Playwright configuration"). */
const visualRuntime = process.env.DISPATCH_E2E_VISUAL_RUNTIME;
const VISUAL_CAPTURE = {
  args: ["--disable-partial-raster"],
  ...(visualRuntime === undefined
    ? {}
    : {
        env: {
          ...process.env,
          FONTCONFIG_FILE: "fonts.conf",
          FONTCONFIG_PATH: "/etc/fonts",
          FONTCONFIG_SYSROOT: visualRuntime,
          LC_ALL: "C.UTF-8",
          LD_LIBRARY_PATH: `${visualRuntime}/usr/lib/x86_64-linux-gnu`,
        },
      }),
};

/** Both visual projects are unconditional, with `workers: 1` and `retries: 0`, so duplicate
 * checks see them and flaky shots fail (e2e/README.md, "The Playwright configuration"). */
const visualProjects = [
  {
    name: "visual",
    testMatch: visualSpecs,
    grepInvert: phoneRowTagged,
    // Stores committed baselines under `e2e/__screenshots__/<project>` without `{platform}`
    // because all shots come from one Linux image (e2e/README.md, "The Playwright configuration").
    snapshotPathTemplate: "{testDir}/__screenshots__/{projectName}/{arg}{ext}",
    use: {
      ...devices["Desktop Chrome"],
      launchOptions: VISUAL_CAPTURE,
      // UTC: the zone the pinned image's Chromium drew every baseline in, named so that the day
      // the page heads its events with is the day `e2e/visual-seed.ts` keeps the corpus on
      // (e2e/visual-day.ts). Every context a row makes takes it, as it takes the viewport.
      timezoneId: "UTC",
      viewport: { height: 800, width: 1280 },
    },
    workers: 1,
    retries: 0,
  },
  {
    name: "visual-phone",
    testMatch: visualSpecs,
    grep: phoneRowTagged,
    snapshotPathTemplate: "{testDir}/__screenshots__/{projectName}/{arg}{ext}",
    use: {
      ...devices["iPhone 13"],
      browserName: "chromium" as const,
      launchOptions: VISUAL_CAPTURE,
      timezoneId: "UTC",
    },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/**
 * The ask card's 25 pictures (check e9277b51): one row, which seeds the demo's
 * fixtures into the real stack and takes each picture the design names at the demo's own sizes,
 * 1440x900 here and 390x844 for the two phone pictures, and lays each beside the demo's.
 *
 * The row runs only where the command names this project (`askCardPicturesVariable` above), so a
 * run that does not reaches it and skips it, as `visual`'s rows skip outside their container.
 * `workers: 1` and `retries: 0` for the reasons `visualProjects` gives: a picture is a rendering,
 * and one that differs and then matches is a page that is not settled.
 */
const picturesProjects = [
  {
    name: askCardPicturesProject,
    testMatch: picturesSpecs,
    use: { ...devices["Desktop Chrome"], viewport: { height: 900, width: 1440 } },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/** Unconditional recorded-API projects, each naming its own `testIgnore` without `stubSpecs`, and
 * `retries: 0`, so duplicate checks see them and recording bugs fail red (e2e/README.md, "The
 * Playwright configuration"). */
const stubProjects = [
  {
    name: "stub",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [layoutRuleSpecs],
    grepInvert: phoneOnlyTagged,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: stub.recording ? baseUrl : stubOrigin(),
    },
  },
  // Phone counterpart to `stub` that greps `@phone` and `@phone-only` while `stub` inverts only
  // `@phone-only` to keep desktop coverage (e2e/README.md, "The Playwright configuration").
  {
    name: "stub-phone",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grep: phoneRowTagged,
    use: {
      ...devices["iPhone 13"],
      browserName: "chromium" as const,
      baseURL: stub.recording ? baseUrl : stubOrigin(),
    },
  },
  // `stub`'s settings over the layout rows alone, one row at a time, because four layout rows at
  // once on a leg's four workers read past the time a reading is given (e2e/README.md, "The
  // Playwright configuration").
  {
    name: "stub-layout",
    retries: 0,
    testMatch: layoutRuleSpecs,
    testIgnore: [],
    grepInvert: phoneOnlyTagged,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: stub.recording ? baseUrl : stubOrigin(),
    },
    workers: 1,
  },
] satisfies Project[];

export default defineConfig({
  // Playwright fills CI metadata separately from Git capture; a reused shard report must not
  // claim the commit or run that populated the cache.
  captureGitInfo: { commit: false, diff: false },
  metadata: process.env.DISPATCH_E2E_LEG_ROWS_DIR ? { ci: {} } : undefined,
  testDir: ".",
  testMatch: /\.e2e\.ts$/,
  // Default ignore list for projects without their own `testIgnore` so stubbed specs run only in
  // the stub projects, whose own `testIgnore` leaves `stubSpecs` out (e2e/README.md, "The
  // Playwright configuration").
  testIgnore: harnessProcessCount === 1 ? [multiprocessSpecs, stubSpecs] : [stubSpecs],
  outputDir: "test-results",
  // Runs rows across stacks in parallel because every row resets its own database and fake
  // listeners unless it marks itself serial (e2e/README.md, "The Playwright configuration").
  fullyParallel: true,
  // Defaults to one worker so local runs do not start half a workstation's cores of full Postgres
  // and server stacks before the first row (e2e/README.md, "The Playwright configuration").
  workers: 1,
  // Uses one retry on CI for flake-rate reporting and zero locally so failures stay visible, with
  // stricter projects overriding to `0` (e2e/README.md, "The Playwright configuration").
  retries: process.env.CI ? 1 : 0,
  // Attaches failure, shard-weight and optional timing reporters so teardown keeps failed logs
  // and local `--shard` matches CI legs (e2e/README.md, "The Playwright configuration").
  reporter: [
    ["list"],
    [fileURLToPath(new URL("./failure-reporter.ts", import.meta.url))],
    [fileURLToPath(new URL("./shard-reporter.ts", import.meta.url))],
    ...(measuring
      ? [[fileURLToPath(new URL("./measure-reporter.ts", import.meta.url))] as const]
      : []),
    // tools/bazelci/cmd/bazel-cache/playwright.go reads this name and place as a browser target's
    // native report (test.outputs/playwright-report.json). Bazel sets the variable only for a
    // test action. A command-line --reporter replaces this list and writes no such report
    // (e2e/README.md, reporter:). A target that runs Playwright more than once in one action
    // keeps the last run's report.
    ...(process.env.TEST_UNDECLARED_OUTPUTS_DIR
      ? [
          [
            "json",
            { outputFile: join(process.env.TEST_UNDECLARED_OUTPUTS_DIR, "playwright-report.json") },
          ] as const,
        ]
      : []),
    // e2e/sealed-browser-run.sh sets PLAYWRIGHT_BLOB_OUTPUT_NAME (and _DIR) for an alone target, whose
    // blob report the browser row reader reads (e2e/tools/dispatch-browser-target-rows.ts). A run with
    // a --reporter of its own names `blob` there instead (e2e/README.md, reporter:).
    ...(process.env.PLAYWRIGHT_BLOB_OUTPUT_NAME ? [["blob"] as const] : []),
    // The daily flaky-test reading (tools/bazelci/results) reads each case of a browser target from
    // the JUnit report Bazel names test.xml ($XML_OUTPUT_FILE, set only for a test action): a case
    // is its file and its title with its project, and each failed try before its last is a
    // flakyFailure, flakyError, rerunFailure or rerunError of it.
    ...(process.env.XML_OUTPUT_FILE
      ? [
          [
            "junit",
            {
              outputFile: process.env.XML_OUTPUT_FILE,
              includeProjectInTestName: true,
              includeRetries: true,
            },
          ] as const,
        ]
      : []),
  ] satisfies ReporterDescription[],
  timeout: testTimeout,
  expect: { timeout: expectTimeout },
  use: {
    ...devices["Desktop Chrome"],
    actionTimeout,
    baseURL: baseUrl,
    headless: true,
    // Retains the first failed attempt's trace, without the screencast or DOM snapshots that every
    // row would pay to record, so flaky CI rows keep failure evidence instead of a passing retry's
    // trace (e2e/README.md, "The Playwright configuration").
    trace: {
      mode: "retain-on-first-failure",
      screenshots: false,
      snapshots: false,
      sources: true,
    },
    // Keeps a picture of each page open when a failed row's context closes, the view of the page
    // the trace leaves out (e2e/README.md, "The Playwright configuration").
    screenshot: "only-on-failure",
  },
  // Declares setup and teardown hooks on every run so the hooks themselves decide when to start
  // or skip stacks (e2e/README.md, "The Playwright configuration").
  globalSetup: fileURLToPath(new URL("./global-setup.ts", import.meta.url)),
  globalTeardown: fileURLToPath(new URL("./global-teardown.ts", import.meta.url)),
  // Starts the stubbed SPA static server only for stub replay runs with `reuseExistingServer: false`
  // to refuse another checkout's server (e2e/README.md, "The Playwright configuration").
  webServer:
    !stub.holdsStubRow || stub.recording
      ? undefined
      : {
          command: "bun e2e/stub/static-server.ts",
          // Sets `webServer` cwd to the package root because Playwright runs it in the config dir
          // while package commands use the root (e2e/README.md, "The Playwright configuration").
          cwd: fileURLToPath(new URL("..", import.meta.url)),
          reuseExistingServer: false,
          stdout: "pipe",
          timeout: 60_000,
          url: `${stubOrigin()}/index.html`,
        },
  // Omits stub projects on deployed runs via `stub.declared` so projects and `webServer` stay
  // aligned and deployed runs test the target (e2e/README.md, "The Playwright configuration").
  // Every Chromium project preloads e2e/chromium-netlink.c, so no change of the host's network
  // fails a page's request (`heldFromHostNetwork`, e2e/chromium-network.ts).
  projects: heldFromHostNetwork(
    harnessProcessCount === 2
      ? multiprocessProjects
      : [
          ...parallelProjects,
          nestingLayoutProject,
          ...aloneProjects,
          ...viewAckTimingProjects,
          ...busProjects,
          // Declares both visual projects on every run so `row-configurations.test.ts` checks
          // them for duplicate keys (e2e/README.md, "The Playwright configuration").
          ...visualProjects,
          ...picturesProjects,
          ...(stub.declared ? stubProjects : []),
        ]
  ),
});
