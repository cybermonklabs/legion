import "./module-timing";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig, devices, type Project, type ReporterDescription } from "@playwright/test";
import { heldFromHostNetwork } from "./chromium-network";
import {
  busSpecPattern,
  clockProjectNames,
  clockSpecPattern,
  crossBuildSpec,
  multiprocessSpecs,
  nestingLayoutProjectName,
  nestingLayoutSpecs,
  sameBuildStoreTitle,
  stubProjectNames,
  stubProjects,
  stubSpecs,
  tagged,
  timingFileWithoutProject,
  verifiedGithubSpecs,
} from "./configurations";
import { expectTimeout } from "./expect-timeout";
import { baseUrlOf } from "./harness-ports";
import { binaryB, harnessProcessCount } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import { measuring } from "./measure";
import { plainHttpHost, plainHttpOrigin } from "./plain-http-origin";
import { stubListening, stubOrigin } from "./stub/origin";
import { stubSelection } from "./stub/selection";

const plainHttpSpecs = /\/plain-http-origin\.e2e\.ts$/;
const phoneTagged = tagged("phone");
const phoneOnlyTagged = tagged("phone-only");
const phoneRowTagged = [phoneTagged, phoneOnlyTagged];
// A stubbed row that only the WebKit and Firefox stub projects run, as a real-stack row skips
// itself outside its engine: `stub` and `stub-phone` invert it as `stub` inverts `@phone-only`,
// and the twin that greps the row records and replays it (e2e/README.md, "The Playwright
// configuration").
const engineOnlyTagged = tagged("engine-only");
const webkitTagged = tagged("webkit");
const firefoxTagged = tagged("firefox");
// The rows WebKit on an iPhone 13 runs, each by its title, because an extra tag in an OR array
// would widen the set: `webkit-iphone` over its files and `stub-webkit-iphone` over the stubbed
// layer's, one list so that a row moved between the two keeps its engine (e2e/README.md, "The
// Playwright configuration").
const webkitPhoneRows = [
  /on a phone the live view|a document-scrolling route|covers none of|a capped model name|the header shows the session's reported model|a tab holds one live socket for every live view/,
  /on a phone the Inbox lists its first row/,
  /on a phone an opened item's strip hides on scroll/,
  /on a phone with the keyboard up an opened item/,
  /on a phone the navigation is one tap away while the Inbox loads/,
  /on a phone a narrowed Inbox counts its filters on Inbox options/,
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
  /a ready choice pressed (?:as Safari presses it|the Safari way)/,
  /the Inbox count is the same badge in the phone top bar and the drawer/,
  /on a phone the issue page a recording answers draws in WebKit on an iPhone/,
];
const signInSpecs = /\/signin\.multiprocess\.e2e\.ts$/;
const twoBuildsSpecs = /\/two-builds\.multiprocess\.e2e\.ts$/;
const dashboardCrossBuildExclusion = new RegExp(
  `(?:^|[ /])${crossBuildSpec.replaceAll(".", "\\.")} (?!.*${sameBuildStoreTitle.source})`
);
const namesBuildB = binaryB !== undefined || Boolean(process.env.DISPATCH_E2E_WEB_DIST_B);
const twoProcessWitnessSpecs = /\/concurrent-witness\.multiprocess\.e2e\.ts$/;
const namesTwoProcessWitness = process.env.DISPATCH_E2E_TWO_PROCESS_WITNESS === "1";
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

const stub = stubSelection({
  argv: process.argv,
  env: process.env,
  processes: harnessProcessCount,
  projects: stubProjectNames,
});

const file = timingFileWithoutProject(process.argv);
if (file !== undefined) {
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

const testTimeout = 60_000;

const actionTimeout = 45_000;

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
      ...(process.env.DISPATCH_E2E_DASHBOARD_SHARD === "1" ? [dashboardCrossBuildExclusion] : []),
    ],
    use: { ...devices["Desktop Chrome"] },
    retries: 0,
  },
];

const readersPlaceRows =
  /a long message arriving above the reader|a reader who scrolls while a long body|Jump to latest keeps a newest long turn/;

const visualSpecs = /(?:visual|rewrite-instructions-pictures)\.e2e\.ts$/;

const parallelProjects = [
  {
    name: "chromium",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grepInvert: namesParityRun ? phoneOnlyTagged : [phoneOnlyTagged, parityReopenRow],
    use: { ...devices["Desktop Chrome"] },
  },
  {
    name: "iphone",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grep: phoneRowTagged,
    use: { ...devices["iPhone 13"], browserName: "chromium" as const },
  },
  {
    name: "webkit",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grep: webkitTagged,
    use: { ...devices["Desktop Safari"] },
  },
  {
    name: "webkit-iphone",
    testMatch: [
      /\/(?:agent-view|agent-view-settings|phone-conversation|live-socket|inbox-phone|inbox|inbox-reading-pane|ask-card-rewrite-instructions)\.e2e\.ts$/,
      /\/agent-attach-file\.e2e\.ts$/,
    ],
    grep: webkitPhoneRows,
    use: { ...devices["iPhone 13"] },
  },
  {
    name: "firefox",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      verifiedGithubSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
      nestingLayoutSpecs,
    ],
    grep: firefoxTagged,
    use: { ...devices["Desktop Firefox"] },
  },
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

const nestingLayoutProject = {
  name: nestingLayoutProjectName,
  testMatch: nestingLayoutSpecs,
  use: { ...devices["Desktop Chrome"] },
  retries: 0,
} satisfies Project;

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

const visualProjects = [
  {
    name: "visual",
    testMatch: visualSpecs,
    grepInvert: phoneRowTagged,
    snapshotPathTemplate: "{testDir}/__screenshots__/{projectName}/{arg}{ext}",
    use: {
      ...devices["Desktop Chrome"],
      launchOptions: VISUAL_CAPTURE,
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

/** A stub project's `use`: the device and engine `stubProjects` gives it (e2e/configurations.ts),
 *  at the stub origin, or at the harness's while the run records. */
function stubUse(name: string) {
  const project = stubProjects[name];
  if (project === undefined) throw new Error(`e2e/configurations.ts's stubProjects has no ${name}`);
  return {
    ...devices[project.device],
    browserName: project.engine,
    baseURL: stub.recording ? baseUrlOf() : stubOrigin(),
  };
}

const stubLayerProjects = [
  {
    name: "stub",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grepInvert: [phoneOnlyTagged, engineOnlyTagged],
    use: stubUse("stub"),
  },
  {
    name: "stub-phone",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grep: phoneRowTagged,
    grepInvert: engineOnlyTagged,
    use: stubUse("stub-phone"),
  },
  // The twins of `webkit`, `webkit-iphone` and `firefox`, each with its real-stack twin's `grep`,
  // so a row that moves to the stubbed layer keeps every engine it ran in (e2e/README.md, "The
  // Playwright configuration").
  {
    name: "stub-webkit",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grep: webkitTagged,
    use: stubUse("stub-webkit"),
  },
  {
    name: "stub-webkit-iphone",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grep: webkitPhoneRows,
    use: stubUse("stub-webkit-iphone"),
  },
  {
    name: "stub-firefox",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grep: firefoxTagged,
    use: stubUse("stub-firefox"),
  },
] satisfies Project[];

function shardWeightsFile(): string | undefined {
  if (harnessProcessCount !== 2) return undefined;
  if (harnessSignIn === "oidc") {
    const lane = process.env.DISPATCH_E2E_GITHUB_EVENTS === "1" ? "events" : "ui";
    return `verified-github-${lane}-shard-weights.json`;
  }
  if (process.env.DISPATCH_E2E_DASHBOARD_SHARD === "1") return "multiprocess-shard-weights.json";
  return undefined;
}

export default defineConfig({
  build: { external: ["**/packages/contracts/dist/**"] },
  captureGitInfo: { commit: false, diff: false },
  metadata: process.env.DISPATCH_E2E_LEG_ROWS_DIR ? { ci: {} } : undefined,
  testDir: ".",
  testMatch: /\.e2e\.ts$/,
  testIgnore: harnessProcessCount === 1 ? [multiprocessSpecs, stubSpecs] : [stubSpecs],
  outputDir: "test-results",
  fullyParallel: true,
  workers: 1,
  retries: 0,
  reporter: [
    ["list"],
    [fileURLToPath(new URL("./failure-reporter.ts", import.meta.url))],
    [
      fileURLToPath(new URL("./shard-reporter.ts", import.meta.url)),
      { listsEveryCase: harnessSignIn === "oidc", weightsFile: shardWeightsFile() },
    ],
    ...(measuring
      ? [[fileURLToPath(new URL("./measure-reporter.ts", import.meta.url))] as const]
      : []),
    ...(process.env.TEST_UNDECLARED_OUTPUTS_DIR
      ? [
          [
            "json",
            { outputFile: join(process.env.TEST_UNDECLARED_OUTPUTS_DIR, "playwright-report.json") },
          ] as const,
        ]
      : []),
    ...(process.env.PLAYWRIGHT_BLOB_OUTPUT_NAME ? [["blob"] as const] : []),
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
    baseURL: baseUrlOf(),
    headless: true,
    trace: {
      mode: "retain-on-first-failure",
      screenshots: false,
      snapshots: false,
      sources: true,
    },
    screenshot: "only-on-failure",
  },
  globalSetup: fileURLToPath(new URL("./global-setup.ts", import.meta.url)),
  globalTeardown: fileURLToPath(new URL("./global-teardown.ts", import.meta.url)),
  webServer:
    !stub.holdsStubRow || stub.recording
      ? undefined
      : {
          command: "bun e2e/stub/static-server.ts",
          cwd: fileURLToPath(new URL("..", import.meta.url)),
          stdout: "pipe",
          timeout: 60_000,
          wait: { stdout: stubListening },
        },
  projects: heldFromHostNetwork(
    harnessProcessCount === 2
      ? multiprocessProjects
      : [
          ...parallelProjects,
          nestingLayoutProject,
          ...aloneProjects,
          ...busProjects,
          ...visualProjects,
          ...(stub.declared ? stubLayerProjects : []),
        ]
  ),
});
