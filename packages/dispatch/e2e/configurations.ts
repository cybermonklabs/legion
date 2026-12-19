/** The configuration each Playwright project runs its rows in, and the rows a `--list` run names,
 *  so a row that runs twice in one configuration can be found.
 *
 * A configuration is what a repeat is counted by: the engine, the viewport, the origin with its
 * secure context, and how many Dispatch server processes the run has. Two projects may share a
 * configuration without repeating anything - `chromium` and `chromium-alone` do (the projects of
 * those names in e2e/playwright.config.ts), and so do `firefox` and `firefox-download-navigation`
 * - because they run disjoint files. A repeat is the same `(configuration, file, title)` twice,
 * which `duplicateRows` below reports.
 *
 * Nothing here imports Playwright: the values come from a config object the caller passes and
 * from a listing's JSON, so every function is callable from a plain Bun test.
 */

import { optionThatEnds, readsAsAnOption, valuesTakenAt } from "./playwright-argv";

/** A row of `playwright test --list --reporter=json`: one test of one project. */
export type ListedRow = {
  /** What Playwright expects of the row, as the listing states it before anything runs:
   *  `skipped` for a row skipped where it is declared - `test.skip(title, fn)`, `test.fixme`,
   *  a `describe.skip`, or a describe-level `test.skip(true)` or `test.fixme()` - and `failed`
   *  for a row marked `test.fail()`. A row skipped inside its own body, or by a describe-level
   *  modifier whose condition is a function of a fixture, is `passed` here, because only the
   *  run can know. */
  expectedStatus: string;
  /** The spec file, as the listing names it: relative to the config's root directory. */
  file: string;
  /** The project that runs the row, by `name` in the config. */
  project: string;
  /** The row's title, its `describe` titles first, joined by the character Playwright joins a
   *  title path with. */
  title: string;
};

/** A `(configuration, file, title)` more than one project runs. */
export type Duplicate = {
  /** The configuration key the projects share. */
  configuration: string;
  file: string;
  /** Every project that runs the row, in listing order. */
  projects: string[];
  title: string;
};

/** The `use` values a configuration is read from.
 *
 * `defaultBrowserType` is the engine a `devices[...]` entry carries
 * (playwright-core/types/types.d.ts:18944). Playwright reads `browserName` from it when a project
 * sets no `browserName`, and defaults it to `chromium`
 * (playwright/lib/index.js:187-188), so this module resolves the engine the same way. Playwright's
 * public `TestOptions` does not name `defaultBrowserType`, which is why this type does rather than
 * reusing it. */
export type ConfigurationUse = {
  baseURL?: string;
  browserName?: string;
  defaultBrowserType?: string;
  viewport?: { height: number; width: number } | null;
};

/** As much of a Playwright config as a configuration is read from: the top-level `use` every
 *  project inherits, and the projects that override it key by key. */
export type ProjectsConfig = {
  projects?: readonly { name?: string; use?: ConfigurationUse }[];
  use?: ConfigurationUse;
};

/** The shape of `playwright test --list --reporter=json`'s output that this module reads. */
export type Listing = {
  config?: { projects?: readonly { name?: string }[] };
  suites?: readonly ListingSuite[];
};

type ListingSuite = {
  specs?: readonly ListingSpec[];
  suites?: readonly ListingSuite[];
  title?: string;
};

type ListingSpec = {
  file: string;
  tests?: readonly { expectedStatus?: string; projectName?: string }[];
  title: string;
};

/** Playwright's own viewport when neither the project nor the config sets one: "Defaults to an
 *  1280x720 viewport" (playwright-core/types/types.d.ts:26679). `viewport: null` is a different
 *  thing - no fixed viewport at all - and leaves a project with no configuration here. */
const defaultViewport = { height: 720, width: 1280 };

/** What joins a row's `describe` titles to its own, so two rows of one file whose own titles
 *  match but whose blocks differ stay two rows. Playwright's own reports read this way, and so do
 *  `playwright test --list` and the list reporter; e2e/shard-split.ts keys its table by it. */
export const titleSeparator = " › ";

/** Whether a page at `origin` is a secure context, which decides what the browser gives it:
 *  `navigator.locks` and `crypto.randomUUID` on a secure one, neither on a plain-HTTP name that is
 *  not loopback, which is what the `chromium-plain-http*` projects are for
 *  (e2e/plain-http-origin.ts:3-9). */
function secureContext(origin: URL): boolean {
  if (origin.protocol === "https:") return true;
  const host = origin.hostname;
  return (
    host === "localhost" ||
    host.endsWith(".localhost") ||
    host === "[::1]" ||
    /^127\.\d+\.\d+\.\d+$/.test(host)
  );
}

/** The configuration `use` puts a project's rows in, or `undefined` when it names no configuration
 *  this can read: no origin to open, an origin that is no URL, or `viewport: null`, which leaves
 *  the window whatever size the browser opens. A project the key cannot be read for is left out of
 *  `projectConfigurations` below, so the test that lists the projects names it. */
function configurationKey(use: ConfigurationUse, processes: number): string | undefined {
  const engine = use.browserName ?? use.defaultBrowserType ?? "chromium";
  const viewport = use.viewport === undefined ? defaultViewport : use.viewport;
  if (viewport === null || use.baseURL === undefined) return undefined;
  let origin: URL;
  try {
    origin = new URL(use.baseURL);
  } catch {
    return undefined;
  }
  const context = secureContext(origin) ? "secure" : "insecure";
  return `${engine} ${viewport.width}x${viewport.height} ${origin.origin} ${context} ${processes}-process`;
}

/** Every project of `config` by name, with the configuration its rows run in. `processes` is how
 *  many Dispatch server processes the run has (e2e/harness-processes.ts), which is also what
 *  chooses the project list (the config's `projects:`, e2e/playwright.config.ts). One listing is
 *  one run, so every key of it carries the same process count and that segment can never tell two
 *  of its rows apart. It is in the key because it is the only place the one-against-two-process
 *  distinction is written down, and a failure prints the key, so the reader sees which run's
 *  projects were compared.
 *
 * A project whose configuration cannot be read, and one with no `name` at all, is left out rather
 * than given a guessed key: the caller sees a project the map has none for. */
export function projectConfigurations(
  config: ProjectsConfig,
  processes: number
): Map<string, string> {
  const configurations = new Map<string, string>();
  for (const project of config.projects ?? []) {
    if (project.name === undefined) continue;
    // A project's `use` overrides the config's key by key, so the configuration is read from the
    // merge, not from either alone: `iphone` takes its viewport from the device it spreads and its
    // origin from the config's top-level `use` above it (e2e/playwright.config.ts).
    const key = configurationKey({ ...config.use, ...project.use }, processes);
    if (key !== undefined) configurations.set(project.name, key);
  }
  return configurations;
}

/** Every project the listing names, whether or not any row fell to it: Playwright reports its
 *  resolved config, so a project whose files are all filtered out is in here too. */
export function listedProjects(listing: Listing): string[] {
  const names = new Set<string>();
  for (const project of listing.config?.projects ?? []) names.add(project.name ?? "");
  return [...names].sort();
}

function collectRows(suite: ListingSuite, titles: readonly string[], rows: ListedRow[]): void {
  for (const spec of suite.specs ?? []) {
    const title = [...titles, spec.title].join(titleSeparator);
    for (const test of spec.tests ?? []) {
      if (test.projectName === undefined) {
        throw new Error(`a listed row of ${spec.file} names no project: ${title}`);
      }
      rows.push({
        expectedStatus: test.expectedStatus ?? "passed",
        file: spec.file,
        project: test.projectName,
        title,
      });
    }
  }
  // A `describe` with no title is no part of a row's title, as in Playwright's own title path
  // (`Suite.titlePath`, playwright/lib/common/index.js:2617-2622 at 1.64.1).
  for (const child of suite.suites ?? []) {
    collectRows(child, child.title ? [...titles, child.title] : titles, rows);
  }
}

/** Every row the listing names, one per project a spec runs in. A top-level suite is a file and
 *  its title is that file's path, so a row's title starts at the titled `describe` blocks below
 *  it. */
export function rowsOfListing(listing: Listing): ListedRow[] {
  const rows: ListedRow[] = [];
  for (const file of listing.suites ?? []) collectRows(file, [], rows);
  return rows;
}

/** Each `(configuration, file, title)` that more than one of `rows` holds: the rows that run twice
 *  in one configuration. `keyOf` answers the configuration a row runs in, which keeps this
 *  function free of any knowledge of projects and of Playwright. */
export function duplicateRows<Row extends ListedRow>(
  rows: Iterable<Row>,
  keyOf: (row: Row) => string
): Duplicate[] {
  const seen = new Map<string, Duplicate>();
  for (const row of rows) {
    const configuration = keyOf(row);
    // JSON is the separator-free way to key three strings: no title, file or configuration can
    // run into the next one.
    const id = JSON.stringify([configuration, row.file, row.title]);
    const found = seen.get(id);
    if (found === undefined) {
      seen.set(id, { configuration, file: row.file, projects: [row.project], title: row.title });
      continue;
    }
    found.projects.push(row.project);
  }
  return [...seen.values()].filter((duplicate) => duplicate.projects.length > 1);
}

/** A project of the stubbed layer: the engine it launches, the Playwright device it emulates
 *  (`devices[device]` in e2e/playwright.config.ts), and the real-stack projects whose rows it
 *  takes when a row moves to the stubbed layer, which are the projects of that engine and device.
 *  `e2e/tools/row-diff.ts` refuses a move to a stub project that does not take the row's project,
 *  so a moved row keeps its engine and its viewport. */
export interface StubProject {
  readonly device: "Desktop Chrome" | "Desktop Firefox" | "Desktop Safari" | "iPhone 13";
  readonly engine: "chromium" | "firefox" | "webkit";
  readonly takes: readonly string[];
}

/** The projects of the stubbed layer, which run a real browser against a recording of the API
 *  (`e2e/stub/`). They are named here rather than in the config so that the config, a bun test
 *  and a tool all read one table: a project added to the layer and missed in the budget test
 *  would leave that test measuring a lane the shard job does not run. `stub-webkit`,
 *  `stub-webkit-iphone` and `stub-firefox` are the twins of `webkit`, `webkit-iphone` and
 *  `firefox`; like the Chromium projects, each records and replays its own rows. */
export const stubProjects: Readonly<Record<string, StubProject>> = {
  stub: { device: "Desktop Chrome", engine: "chromium", takes: ["chromium"] },
  "stub-phone": { device: "iPhone 13", engine: "chromium", takes: ["iphone"] },
  "stub-layout": { device: "Desktop Chrome", engine: "chromium", takes: ["chromium"] },
  "stub-webkit": { device: "Desktop Safari", engine: "webkit", takes: ["webkit"] },
  "stub-webkit-iphone": { device: "iPhone 13", engine: "webkit", takes: ["webkit-iphone"] },
  "stub-firefox": {
    device: "Desktop Firefox",
    engine: "firefox",
    takes: ["firefox", "firefox-download-navigation"],
  },
};

export const stubProjectNames: readonly string[] = Object.keys(stubProjects);

export const chromiumStubProjectNames: readonly string[] = stubProjectNames.filter(
  (name) => stubProjects[name]?.engine === "chromium"
);

/** The project that takes the ask card's 25 pictures (`ask-card-pictures.e2e.ts`,
 *  check e9277b51), and the variable the config writes for every worker where the command
 *  line names it. Like `visual.e2e.ts`'s rows, the spec's one row is in every listing and runs
 *  only where it is asked for: a run that does not name the project finds the variable unset and
 *  the row skips itself, so no lane pays for 25 pictures and the seeding they read.
 *  `bun run e2e -- --project=ask-card-pictures` runs it. */
export const askCardPicturesProject = "ask-card-pictures";
export const askCardPicturesVariable = "DISPATCH_E2E_ASK_CARD_PICTURES";

// Specs of the stubbed layer, each named `*.stub.e2e.ts`: a real browser against a recording of
// the API, with no Go server, no Postgres, no fakes, no sign-in and no reset (e2e/stub/). Only
// the stub projects in e2e/playwright.config.ts run them: the config's top-level `testIgnore`
// holds the pattern, and so does every other project that sets its own `testIgnore`, since
// that overrides the top-level setting. A moved row lives in such a file rather than carrying an
// annotation, because a real-stack spec takes its `test` from e2e/test.ts, which resets the
// database before every row and signs the default context in: a stubbed row left among them would
// pay that fixture for nothing (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
export const stubSpecs = /\.stub\.e2e\.ts$/;

// Specs of two Dispatch processes behind the round-robin proxy (e2e/round-robin-proxy.ts), each
// named `*.multiprocess.e2e.ts`. The default run ignores them, since they need both processes and
// the proxy's own routes; two-process mode (DISPATCH_E2E_PROCESSES=2, `bun run e2e:multiprocess`)
// runs them alone, in Chromium, since every other spec runs against one server already.
export const multiprocessSpecs = /\.multiprocess\.e2e\.ts$/;

/** The specs of the verified OIDC two-process profile beside `e2e/signin.multiprocess.e2e.ts`,
 *  each by the part of its file name that is its own: the GitHub line snippets' access and
 *  display rows, the account-link rows and the shared-cache rows. Each needs a verified issuer
 *  and subject, two Dispatch processes behind the round-robin proxy and the fake GitHub's OAuth,
 *  so it runs only under `DISPATCH_E2E_SIGNIN=oidc` with `DISPATCH_E2E_PROCESSES=2`
 *  (e2e/harness-signin.ts), and every other project ignores it: the one-process projects, which
 *  would otherwise see the snippet spec, and the dev-sign-in two-process project, which would see
 *  the other two. A row then runs in one profile, never in two. */
export const verifiedGithubSpecNames: readonly string[] = [
  "github-line-snippets",
  "github-account-link.multiprocess",
  "github-snippet-cache.multiprocess",
];

export const verifiedGithubSpecs = new RegExp(
  `/(${verifiedGithubSpecNames.map((name) => name.replaceAll(".", "\\.")).join("|")})\\.e2e\\.ts$`
);

/** The projects the pull-request lane runs, which is what
 *  `.github/workflows/dispatch-browser.yaml`'s shard job names for `lane: pull-request`. The
 *  lane is these five, all of them Chromium, and the `@pr` tag; every other project, and every row
 *  without the tag, runs on the full lane at the merge queue and on the nightly. */
export const pullRequestLaneProjects: readonly string[] = [
  "chromium",
  "iphone",
  ...chromiumStubProjectNames,
];

/** A title tag as this suite selects one: `@phone`, `@webkit`, `@firefox`, `@pr`. The pattern is
 *  anchored so a tag matches only as a whole whitespace-separated token, never inside a longer
 *  one such as `@phones`, `x@phone` or `@pr-only`. */
export function tagged(tag: string): RegExp {
  return new RegExp(`(^|\\s)@${tag}(\\s|$)`);
}

/** The projects `--project` names on `argv`, read as Playwright reads them, lower-cased.
 *
 *  Playwright's `--project <project-name...>` is variadic, so one flag takes every value up to
 *  the next option: `--project stub chromium` names two. A reader that took one value per flag
 *  would see `stub` alone there and answer that the run is the stubbed layer by itself, which
 *  leaves the `chromium` rows beside it with no stack at all: `globalSetup` starts none for a
 *  run of the stubbed layer alone (`e2e/global-setup.ts`). Playwright matches a project name
 *  without regard to case, so the names come back lower-cased and a caller compares them
 *  against its own lower-case list.
 *
 *  A value holding `*` is a pattern Playwright expands against the config's own projects, which
 *  this cannot see, so it comes back as it was written and a caller reads it as "projects I
 *  cannot name": the conservative answer in both directions is that such a run may hold any
 *  project, so it is given the server and its stacks alike.
 *
 *  An empty list is a run that names no project, which is every DEFAULT project of its mode:
 *  the three wall-clock projects below carry `default: false` and are outside it. Every
 *  `--project` of the whole line is read, and the values of every OTHER option are skipped over
 *  (`e2e/playwright-argv.ts`), because a token that reads like a flag of this run may be some
 *  option's value: `--output --project=stub` hands Playwright `--project=stub` as the output
 *  directory and names no project at all, and a reader that took it for one answered "the
 *  stubbed layer alone" for a run holding real-stack rows, which then met no stack. A bare `--`
 *  ends the options, so no token after it is a project, whatever it is spelled like:
 *  `e2e/playwright-argv.ts`'s own measurements show a command
 *  line that holds one (`-- --ui --list` ran its rows, the `--ui` naming no mode). A cluster of
 *  short options is read as the token it ends in (`optionThatEnds`), so `-x-project=stub` names
 *  `stub`, and `-x-` ends the options as `--` does. */
export function projectsOnCommandLine(argv: readonly string[]): string[] {
  const named: string[] = [];
  for (let index = 0; index < argv.length; index += 1) {
    const word = optionThatEnds(argv[index] ?? "");
    if (word === "--") break;
    if (word?.startsWith("--project=")) {
      named.push(word.slice("--project=".length).toLowerCase());
      continue;
    }
    const values = valuesTakenAt(argv, index);
    if (word === "--project") {
      for (let value = 1; value <= values; value += 1) {
        named.push((argv[index + value] ?? "").toLowerCase());
      }
    }
    index += values;
  }
  return named;
}

/** The projects whose rows are read from the wall clock: that a card's draw holds the main thread
 *  for less than a second, measured through `e2e/main-thread-hold.ts`, what the agent surfaces
 *  cost in time, measured by `agent-workspace-timing.e2e.ts` and `agent-workspace-budget.e2e.ts`,
 *  what another reader's typing costs a reader who holds a selection, measured by
 *  `selection-in-view-cost.e2e.ts`, what publishing its block and mark placements costs,
 *  profiled by `block-places.e2e.ts`, how long the Inbox's Dismissed view takes to draw its
 *  first row, measured by `inbox-dismissed-timing.e2e.ts`, and how long the deep corpus
 *  documents take to load, draw and take typing, measured by `deep-documents.e2e.ts`. They run
 *  one row at a time so that a reading measures the page's own work. They are named here for
 *  the reason `stubProjectNames` above gives: the config selects its projects with this list, a
 *  bun test holds each of them to the fields that keep them out of the default selection and at
 *  one row at a time, and the three modules that account for the whole suite list these projects
 *  beside the default ones, since a listing that names no project holds no row of theirs once
 *  they are out of the default selection. A fourth wall-clock project added to the config and
 *  missed here is a project no accounting sees. The order is the config's own. */
export const clockProjectNames: readonly string[] = [
  "chromium-alone",
  "firefox-alone",
  "webkit-alone",
];

/** A wall-clock file is spelled once here and read twice: by the pattern below, which the
 *  projects use to select files, and by `timingFileWithoutProject`, which finds a command that
 *  names one of these files without a project, for the configuration to refuse. */
export const clockSpecNames: readonly string[] = [
  "agent-workspace-budget",
  "agent-workspace-timing",
  "background-read-budget",
  "block-places",
  "conversation-large",
  "deep-documents",
  "heavy-bodies",
  "inbox-dismissed-timing",
  "nested-directive",
  "priority-page-lab",
  "selection-in-view-cost",
  "textarea-list-newline-timing",
];

/** The files the wall-clock projects select, which is `chromium-alone`'s `testMatch` in
 *  `e2e/playwright.config.ts` and the `testIgnore` of the four parallel projects that would
 *  otherwise see them - `chromium`, `iphone`, `webkit` and `firefox`: built from
 *  `clockSpecNames` rather than written a second time, so the two cannot drift apart. The
 *  `.e2e.ts` suffix is part of it, since `heavy-bodies.ts` and `heavy-bodies-page.ts` are
 *  modules those specs import and no project may select them as test files. */
export const clockSpecPattern = new RegExp(`(${clockSpecNames.join("|")})\\.e2e\\.ts$`);

/** View-switch measurements run on demand, never in the CI wall-clock lane. */
export const viewAckTimingProjectNames: readonly string[] = ["chromium-view-ack-timing"];
export const viewAckTimingSpecNames: readonly string[] = ["issue-page-view-ack"];
export const viewAckTimingSpecPattern = new RegExp(
  `(${viewAckTimingSpecNames.join("|")})\\.e2e\\.ts$`
);
const viewAckTimingStemPattern = new RegExp(`(?:${viewAckTimingSpecNames.join("|")})(?=\\.|:|$)`);

/** The projects whose stack runs a bus: a JetStream server of its own (`natsd`, started by
 *  e2e/harness-bus.ts), which the stack's Dispatch server publishes its events through and its
 *  fake listener reads (`GET /__fixture/bus-frames`, e2e/fake-envoy.ts). Their rows are the ones
 *  whose claim is a delivery the outbox makes - an answer reaching each agent its text names, and
 *  a later reply in the ask's thread reaching the agent that replied there - and the outbox runs
 *  only with a bus (`OutboxPublishes`, packages/envoy/cmd/dispatch).
 *  A bus changes the server for every row of a run: a mention's send waits for the events before
 *  it, and `GET /api/v1/messages/_test/queued` answers 404. So these rows are projects of their
 *  own, out of the default selection, and `e2e/global-setup.ts` refuses a run that selects one of
 *  them beside a project of any other kind (`busRunOf` below).
 *
 *  A list of their own rather than entries of `clockProjectNames` above: their rows read no
 *  clock, and the readers of that list hold it to the wall-clock files and to `bun run
 *  e2e:clock`. The accountings that read the projects out of the default selection - the
 *  duplicate-row and ownership guard (`e2e/__tests__/row-configurations.test.ts`), the
 *  browser-row scan (`e2e/__tests__/no-browser-rows.test.ts`) and the row map
 *  (`e2e/tools/row-map.ts`) - name these three lists (`clockProjectNames`,
 *  `viewAckTimingProjectNames`, `busProjectNames`) in one listing (`outOfDefaultProjectNames`). */
export const busProjectNames: readonly string[] = ["chromium-bus"];

/** Every project out of the default selection that the suite's accountings list beside the
 *  default ones: the wall-clock, view-switch timing and bus projects, in that order. */
export const outOfDefaultProjectNames: readonly string[] = [
  ...clockProjectNames,
  ...viewAckTimingProjectNames,
  ...busProjectNames,
];

/** The specs the bus projects run, each by the part of its file name that is its own. Every row
 *  of these files reads what the fake listener took off the bus, and a bus project selects whole
 *  files, so the file a row is written in is what decides that it runs with a bus. */
const busSpecNames: readonly string[] = ["answer-parties.bus"];

/** The files no project but a bus project may run: the `testIgnore` of `chromium`, `iphone`,
 *  `webkit` and `firefox`, which would otherwise see them, and the `testMatch` of `chromium-bus`,
 *  both this one value built from `busSpecNames`, so the files the one drops are the files the
 *  other takes. Each name's dots are escaped, so `answer-parties.bus` matches that file alone. A
 *  row of such a file on a stack with no bus reads the fake listener's 409 and fails, so a default
 *  project that took one would fail it rather than skip it. */
export const busSpecPattern = new RegExp(
  `(${busSpecNames.map((name) => name.replaceAll(".", "\\.")).join("|")})\\.e2e\\.ts$`
);

/** The complete nesting-layout specs, which `chromium-layout` alone runs, in the full lane's
 *  layout target: the `testMatch` of that project in `e2e/playwright.config.ts` and the `testIgnore`
 *  of `chromium`, `iphone`, `webkit` and `firefox`, so the files the one takes are the files the
 *  others drop. The tests that check that ownership read a listed row's file with this one value.
 *  The pattern matches a whole file name, after a `/` or at the start of the path. */
export const nestingLayoutSpecs =
  /(?:^|\/)(?:deep-layout|margin-ask-layout|shallow-layout)\.e2e\.ts$/;

/** The one project of `nestingLayoutSpecs`: the name `e2e/playwright.config.ts` gives it, the
 *  project the layout target runs, and one of the projects `e2e/harness-real-broker.ts` knows
 *  select no row of its spec. */
export const nestingLayoutProjectName = "chromium-layout";

/** Whether a run of `projects` - the names of Playwright's `config.filteredProjects`, the
 *  projects the run selected - is a bus run: true when every one of them is a bus project
 *  (`busProjectNames`), false when none is. A run that selects both kinds is refused, naming
 *  both: the bus is the stack's, and the stack is every row's, so the other rows would run
 *  against a server the outbox publishes for, which is not the server they are written for. */
export function busRunOf(projects: readonly string[]): boolean {
  const bus = projects.filter((name) => busProjectNames.includes(name));
  if (bus.length === 0) return false;
  const others = projects.filter((name) => !busProjectNames.includes(name));
  if (others.length > 0) {
    throw new Error(
      `This run selects the bus project ${bus.join(", ")} beside ${others.join(", ")}, which ` +
        "run without a bus. A bus project's stack runs a JetStream server its Dispatch server " +
        "publishes every event through, and that changes the server for every row of the run: a " +
        "mention's send waits for the events before it, and GET /api/v1/messages/_test/queued " +
        "answers 404. Run the bus projects in a run of their own (`bun run e2e:bus` in " +
        "packages/dispatch), and the others without them."
    );
  }
  return true;
}

/** A timing spec file a Playwright command names as a filter without the project that runs it
 *  (`timingFileWithoutProject`): `file` is the filter as the command wrote it, and `kind` says
 *  which file it names, and so which project runs it. `"wall-clock"` is a wall-clock file
 *  (`clockSpecNames`) in a command that names no project, run by `chromium-alone` among the
 *  wall-clock projects. `"view-switch"` is the view-switch timing file (`viewAckTimingSpecNames`)
 *  in a command that names no project or wildcard pattern matching `chromium-view-ack-timing`,
 *  the one project that runs it. */
export interface TimingFile {
  readonly file: string;
  readonly kind: "view-switch" | "wall-clock";
}

/** The timing spec file a Playwright command names without its required project, with its kind
 *  (`TimingFile`): a wall-clock file where the command names no project, or the view-switch
 *  timing file where it names no project or wildcard pattern matching `chromium-view-ack-timing`.
 *  It answers `undefined` otherwise. The configuration
 *  throws on an answer, with the message its kind picks: both kinds of project are out of the
 *  default selection, so such a command cannot run the file it names. Playwright may answer "No
 *  tests found", or run the default selection after dropping a filter behind `--` (the post-dash
 *  drop below). Neither answer names the command that runs the requested file.
 *
 *  Reading begins after the `test` command word, and a command line with no such word answers
 *  `undefined`. A worker re-evaluates this configuration with Playwright's own argv rather than
 *  the command line (`stubOnlyVariable`'s comment in `e2e/stub/selection.ts`), and `bun test` and
 *  the tools that import this module carry an argv of their own, so none of them can meet the
 *  refusal. The scan ends at the first `--` no option took as its value; a `--` an option DID
 *  take is that option's value, and Playwright reads what follows it as ordinary tokens, so the
 *  scan does too. The `--` a cluster of short options such as `-x-` ends in ends the scan as
 *  well, but it is no `--` token, which is what the post-dash drop below counts from, so this
 *  reader reads each filter after it that Playwright keeps.
 *
 *  How far each option's value reaches is not asked here: `valuesTakenAt`
 *  (`e2e/playwright-argv.ts`) answers how many tokens the option at an index takes, and that
 *  module is this tree's one reader of Playwright's option table and holds the measurements for
 *  every class. The scan steps over what it says an option takes, so a dash token an option did
 *  not take is read as the option or flag it is. Every other token that reads as an option
 *  (`readsAsAnOption`: two or more characters beginning with `-`, a negative number aside) is a
 *  flag or a spelling that carries its own value, and is passed over.
 *  What is left is a positional filter, which Playwright matches as a regular expression against
 *  absolute file paths; this reader answers such a filter only where its text holds a wall-clock
 *  file's whole name, which is the rule the refusal is written for, or the view-switch timing
 *  file's stem followed by `.`, `:` or the word's end (`viewAckTimingStemPattern`), so
 *  `issue-page-view-ack`, its file and that file with a line are answered and a longer name that
 *  begins with the stem is not. A PARTIAL name is left alone:
 *  measured at this head, `bunx playwright test --config e2e/playwright.config.ts --list nested`
 *  is not refused here and exits 1 with Playwright's own "No tests found. Make sure that
 *  arguments are regular expressions matching test files." above "Total: 0 tests in 0 files".
 *  That filter does select a wall-clock file - `nested-directive.e2e.ts` - and this reader says
 *  nothing about it.
 *
 *  A user-interface command line answers `undefined`: any `--ui` token and any spelling
 *  beginning `--ui-`, read INSIDE the scan below (`commandLineTokens`) and before the
 *  `valuesTakenAt` step, so that a `--ui` an option swallowed is no carve-out and a `--ui` behind
 *  the `--` is none either. The answer is read only once the scan has ended, so a `--ui` written
 *  after a timing file yields all the same.
 *
 *  Playwright has two listing paths and they read `default: false` differently. A plain command
 *  line leaves the flag unset - `runAllTestsWithConfig` calls
 *  `filterProjects(config.projects, options.projectFilter)`
 *  (`playwright/lib/runner/index.js:7131`), and that function (`:2134`) answers
 *  `projects.filter((project) => includeNonDefault || project.default)` at `:2136` - while the
 *  user interface's own `listFiles` (`:6937`) and `listTests` (`:6971`, under the comment
 *  "Non-default projects are listed so that they can be selected by name.") each set
 *  `includeNonDefaultProjects: true`. So in user-interface mode `chromium-alone` IS listed and
 *  its rows ARE selectable by a file filter: the refusal's premise - that no run naming no
 *  project holds a row of the file - is false there, and the command it prints drops the `--ui`
 *  the reader asked for.
 *
 *  Measured at this head from `packages/dispatch`, each line driven as `timeout 45 bunx
 *  playwright test --config e2e/playwright.config.ts --list <rest>`.
 *
 *  Not refused: `--ui e2e/heavy-bodies.e2e.ts` and `e2e/heavy-bodies.e2e.ts --ui` each reach
 *  the user interface's own path and exit 1 on `ProtocolError: Protocol error
 *  (Browser.getVersion): Internal server error, session closed.`, this container having no X
 *  server, and so do `e2e/claim.e2e.ts --grep -- --ui` and `e2e/heavy-bodies.e2e.ts --grep --
 *  --ui`, where `--grep` takes the `--` as its value and the `--ui` after it is the mode the
 *  held file yields to. `--ui-port=0 e2e/heavy-bodies.e2e.ts` and `--ui-port 0
 *  e2e/heavy-bodies.e2e.ts` each print a listener of their own - `Listening on
 *  http://localhost:45340` and `Listening on http://localhost:29092`, the ports those runs
 *  chose - and hold it open until the 45-second `timeout` killed them, exit 124.
 *
 *  Refused, each exiting 1 with the command this file throws above its stack: `--grep --ui
 *  e2e/heavy-bodies.e2e.ts`, where `--ui` is `--grep`'s value and no mode;
 *  `e2e/heavy-bodies.e2e.ts -- --ui`, where it is behind the `--` and reaches Playwright as
 *  nothing at all; and `--grep -- e2e/heavy-bodies.e2e.ts`, where the `--` is `--grep`'s value,
 *  so the scan steps over it and goes on to the file.
 *
 *  That last line is refused although Playwright would not run the file it names. Playwright
 *  keeps `args.slice(0, args.length - postDashCount)` of its positional filters, where
 *  `postDashCount` counts the tokens after the FIRST `--` of its argv, whether or not an option
 *  took that `--` as its value (`const dashDashIndex = process.argv.indexOf("--")`,
 *  `playwright/lib/program.js:51-53`). With one token after the `--` and one filter, as here,
 *  that keeps no filter. So `--list --output -- e2e/claim.e2e.ts` lists the whole default
 *  selection, where `--list --output /tmp/o e2e/claim.e2e.ts` lists one test -
 *  the filter is dropped although `--output` swallowed the `--`, which `--list --output --
 *  --not-a-flag` shows it did, that line exiting 1 with `error: unknown option '--not-a-flag'`
 *  rather than the `error: option '--output <dir>' argument missing` of `--list --output`. What
 *  the run does without its filter depends on the option that took the `--`: `--list --grep --
 *  'e2e/heavy.bodies.e2e.ts'`, written as a regex this reader does not answer for, reached the
 *  runner with no filter and a grep of `--` and exited 1 with `Error: No tests found` above
 *  `Total: 0 tests in 0 files`, and `--list --output -- 'e2e/heavy.bodies.e2e.ts'` lists the
 *  whole default selection. Neither run reaches the wall-clock file the person
 *  named, so the refusal, and the command it prints, is the useful answer to both.
 *
 *  A reader that took any `--ui` of the whole argv for the mode would answer `undefined` for
 *  the first two of those three, and what the person then gets is the answer this refusal
 *  exists to replace: driven with the same two selections written as a regex this reader does
 *  not answer for, `--list --grep --ui 'e2e/heavy.bodies.e2e.ts'` and `--list
 *  'e2e/heavy.bodies.e2e.ts' -- --ui` each exit 1 with `Error: No tests found.` above `Make
 *  sure that arguments are regular expressions matching test files.`
 *
 *  The carve-out gives up no measurement: a wall-clock row started from the user interface still
 *  meets `refuseASharedRun` (`e2e/main-thread-hold.ts`), which fails a measuring row whenever
 *  the run is wider than one worker, so such a run still reports the page's own work or no
 *  reading at all.
 *
 *  The project question is `projectsOnCommandLine`'s. The scan steps over the values of that
 *  option, then checks whether a positional timing file lacks the project it requires. For the
 *  view-switch file, at least one project name or `*` pattern must match its non-default
 *  project; regex characters other than `*` are literal, as in Playwright's project selection.
 *  The rule the reader follows is Playwright's own parser's: it answers the token that parser
 *  reads as a positional filter, and nothing else - with one exception, the post-dash drop
 *  above, where such a token reaches the runner as no filter and the reader refuses a command
 *  Playwright would run, because the file it names is not what that run would run. A reader
 *  that read more than that refuses commands that DO run the files they name - `--grep
 *  heavy-bodies`, `--reporter list e2e/claim.e2e.ts`, `--shuffle e2e/heavy-bodies.e2e.ts`,
 *  whose path is a seed - which is the failure mode that matters here. */
export function timingFileWithoutProject(argv: readonly string[]): TimingFile | undefined {
  const command = argv.indexOf("test");
  if (command === -1) return undefined;
  const projects = projectsOnCommandLine(argv);
  const namesProject = projects.length > 0;
  const namesViewAckProject = projects.some((pattern) => {
    const matcher = new RegExp(
      `^${pattern
        .split("*")
        .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
        .join(".*")}$`
    );
    return viewAckTimingProjectNames.some((name) => matcher.test(name));
  });
  // The scan reads the whole line before this answers, so a `--ui` written after a timing file
  // the line names still wins. A lone `-` is a positional to the scan, and holds no name.
  const tokens = commandLineTokens(argv, command + 1);
  if (tokens.userInterface) return undefined;
  // The first of `words` that names a timing file without the project that runs it.
  const timingFileIn = (words: readonly string[]): TimingFile | undefined => {
    for (const word of words) {
      if (!namesProject && clockSpecNames.some((name) => word.includes(name))) {
        return { file: word, kind: "wall-clock" };
      }
      if (!namesViewAckProject && viewAckTimingStemPattern.test(word)) {
        return { file: word, kind: "view-switch" };
      }
    }
    return undefined;
  };
  const named = timingFileIn(tokens.beforeSeparator);
  if (named !== undefined || tokens.afterSeparator.length === 0) return named;
  // Keep the refusal for every filter before the separator, even one the post-dash drop takes.
  // Filters after the separator matter too where a cluster such as `-x-` ends in `--` without
  // adding a `--` token for Playwright's drop to count from.
  return timingFileIn(keptFilters(argv, tokens));
}

/** What `commandLineTokens` reads of a `playwright test` command line. */
interface CommandLineTokens {
  readonly beforeSeparator: readonly string[];
  readonly afterSeparator: readonly string[];
  readonly userInterface: boolean;
}

/** The tokens of a `playwright test` command line from `argv[from]` on, as Playwright's parser
 *  reads them (`filesOnCommandLine` below says where): the positional filters before the first
 *  `--` that no option took, every token after that `--`, and whether the scan met a
 *  user-interface spelling. A cluster of short options is read as the token it ends in
 *  (`optionThatEnds`), so `-x-` is that `--`, `-x-ui` a user-interface spelling and `-x3` the
 *  filter `-3`. An option's values, as many as `valuesTakenAt` counts, are stepped over, and
 *  every other token that reads as an option (`readsAsAnOption`) is a flag or a self-contained
 *  `--name=value` or `-g<value>`. A negative number reads as none, so it is a filter. */
function commandLineTokens(argv: readonly string[], from: number): CommandLineTokens {
  const beforeSeparator: string[] = [];
  let afterSeparator: readonly string[] = [];
  let userInterface = false;
  for (let index = from; index < argv.length; index += 1) {
    const word = optionThatEnds(argv[index] ?? "");
    // The separator, read INSIDE the scan for the reason `projectsOnCommandLine` reads it there:
    // a `--` the loop reaches is one no option took, because the `valuesTakenAt` step below has
    // already stepped over every option's value. A `--` found flat over the whole argv is not
    // that one: `--grep -- <file>` hands Playwright the `--` as `--grep`'s value and goes on
    // parsing what follows, so a scan that stopped at that `--` would read neither the file
    // after it nor a `--ui` written past it. Commander reads every token after it as a
    // positional, after the `--` that a cluster such as `-x-` ends in as well.
    if (word === "--") {
      afterSeparator = argv.slice(index + 1);
      break;
    }
    // The user-interface carve-out of `timingFileWithoutProject`, read here rather than over the
    // whole argv: a token an option swallowed is that option's value and no mode, and the scan
    // has already stopped at the `--` above. It is read before the `valuesTakenAt` step because
    // `--ui-host` and `--ui-port` take a value of their own and are user-interface spellings all
    // the same.
    if (word === "--ui" || word?.startsWith("--ui-")) userInterface = true;
    const values = valuesTakenAt(argv, index);
    if (values > 0) {
      index += values;
      continue;
    }
    if (word !== undefined && !readsAsAnOption(word)) beforeSeparator.push(word);
  }
  return { afterSeparator, beforeSeparator, userInterface };
}

/** What `filesOnCommandLine` answers of a `playwright test` command line. */
export interface FileSelection {
  /** A user-interface session: the UI lists every project and every file of the config, so a
   *  person can run any of them, whatever the line names. */
  readonly userInterface: boolean;
  /** Whether the line's positional filters keep the spec file at the absolute path `path`. A
   *  line that keeps no filter keeps every file. */
  readonly keeps: (path: string) => boolean;
}

/** The spec files a `playwright test` command line keeps, read as Playwright's runner reads its
 *  positional filters, or `undefined` for an argv that is no such command line.
 *  `e2e/harness-real-broker.ts` asks it whether a run can reach `e2e/broker-approval.e2e.ts`, and
 *  writes the answer into the environment that every later process of the run inherits.
 *
 *  A `playwright test` command line is one whose word after the executable and the script is
 *  `test`: Playwright's parser reads its command there (`[node, playwright/cli.js, "test", ...]`).
 *  `timingFileWithoutProject` above takes the word wherever it stands, since its answer only
 *  refuses the config this process loads. This answer outlives the process, so a `test` token at
 *  any other place of another program's argv does not count as a run's selection. A Playwright
 *  worker (`[node, .../workerProcessEntry.js]`) and each listener the harness starts carry no
 *  such word.
 *
 *  The tokens after the word are read as Playwright's parser, commander, reads them
 *  (`parseOptions`, playwright-core/lib/utilsBundle.js:55070 at playwright 1.64.1), as
 *  `commandLineTokens` says: a cluster of short options is the token it ends in, an option takes
 *  the values `valuesTakenAt` (`e2e/playwright-argv.ts`) says it takes, and any other token that
 *  reads as an option is a flag or a self-contained `--name=value` or `-g<value>`.
 *  Every other token is a positional filter, a negative number such as `-3` included, and every
 *  token after a `--` that no option took is one too. Playwright then keeps
 *  `args.slice(0, args.length - postDashCount)` of those filters, where `postDashCount` counts
 *  the tokens after the FIRST `--` token of its argv, whether or not an option took that `--` as
 *  its value (playwright/lib/program.js:51-53). The `--` a cluster such as `-x-` ends in is no
 *  such token. This reader keeps the same slice, a negative end included (`keptFilters`);
 *  `timingFileWithoutProject` says what that drop does to `--output -- <file>` and to `--grep --
 *  <file>`.
 *
 *  Each kept filter is read as `createFiltersFromArguments` reads it
 *  (playwright/lib/common/index.js:2100-2104). A `:line` or `:line:column` suffix is dropped
 *  (`parseLocationArg`, :301). The rest is a regular expression: `/source/flags` with flags of
 *  `g` and `i` alone, or else the text itself under `gi` (`forceRegExp`, :353). Playwright tests
 *  it against each file's absolute path. Playwright's own `new RegExp` throws on a filter that is
 *  no valid expression when its load task reads the files (playwright/lib/runner/index.js:6674),
 *  and that run ends there; this reader keeps every file for such a filter rather than throw
 *  while a module of the harness loads.
 *
 *  A `--ui` or `--ui-*` token the scan reaches is a user-interface session, read in the one scan
 *  `timingFileWithoutProject` reads too (`commandLineTokens`): a `--ui` that an option took as its
 *  value, or one after the `--`, is none. Nothing here reads `--project`, `--grep`, `--test-list`,
 *  `--last-failed` or `--only-changed`. Each of them only narrows the files the filters keep, so a
 *  file this keeps may still run no row. */
export function filesOnCommandLine(argv: readonly string[]): FileSelection | undefined {
  if (argv[2] !== "test") return undefined;
  const tokens = commandLineTokens(argv, 3);
  const filters = keptFilters(argv, tokens).map(fileFilter);
  return {
    keeps: (path) => filters.length === 0 || filters.some((filter) => filter(path)),
    userInterface: tokens.userInterface,
  };
}

/** The positional filters Playwright keeps of the tokens `commandLineTokens` read from `argv`, as
 *  `filesOnCommandLine` says: all of them but as many as `argv` holds after its first `--`
 *  token. */
function keptFilters(
  argv: readonly string[],
  { afterSeparator, beforeSeparator }: CommandLineTokens
): readonly string[] {
  const positionals = [...beforeSeparator, ...afterSeparator];
  const dash = argv.indexOf("--");
  const afterDash = dash === -1 ? 0 : argv.length - 1 - dash;
  return positionals.slice(0, positionals.length - afterDash);
}

/** One positional filter of a `playwright test` command line, as a test of a file's absolute
 *  path, read as `filesOnCommandLine` says Playwright reads it. */
function fileFilter(filter: string): (path: string) => boolean {
  const file = /^(.*?):(\d+):?(\d+)?$/.exec(filter)?.[1] ?? filter;
  const literal = /^\/(.*)\/([gi]*)$/.exec(file);
  try {
    const pattern = literal ? new RegExp(literal[1], literal[2]) : new RegExp(file, "gi");
    return (path) => {
      // The `g` flag makes `test` start where its last match ended, so each test starts at 0, as
      // Playwright's own matcher does.
      pattern.lastIndex = 0;
      return pattern.test(path);
    };
  } catch {
    return () => true;
  }
}
