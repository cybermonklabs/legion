import { optionThatEnds, readsAsAnOption, valuesTakenAt } from "./playwright-argv";

export type ListedRow = {
  expectedStatus: string;
  file: string;
  project: string;
  title: string;
};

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

export const titleSeparator = " › ";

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
  for (const child of suite.suites ?? []) {
    collectRows(child, child.title ? [...titles, child.title] : titles, rows);
  }
}

export function rowsOfListing(listing: Listing): ListedRow[] {
  const rows: ListedRow[] = [];
  for (const file of listing.suites ?? []) collectRows(file, [], rows);
  return rows;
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
 *  (`e2e/stub/`). The config, harness and row tools use this same table. The WebKit and Firefox
 *  projects each record and replay their own rows. */
export const stubProjects: Readonly<Record<string, StubProject>> = {
  stub: { device: "Desktop Chrome", engine: "chromium", takes: ["chromium"] },
  "stub-phone": { device: "iPhone 13", engine: "chromium", takes: ["iphone"] },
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

export const stubSpecs = /\.stub\.e2e\.ts$/;

export const multiprocessSpecs = /\.multiprocess\.e2e\.ts$/;

export const verifiedGithubSpecNames: readonly string[] = [
  "github-line-snippets",
  "github-account-link.multiprocess",
  "github-snippet-cache.multiprocess",
  "github-bodies.multiprocess",
];

export const verifiedGithubSpecs = new RegExp(
  `/(${verifiedGithubSpecNames.map((name) => name.replaceAll(".", "\\.")).join("|")})\\.e2e\\.ts$`
);

export function tagged(tag: string): RegExp {
  return new RegExp(`(^|\\s)@${tag}(\\s|$)`);
}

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

export const clockProjectNames: readonly string[] = [
  "chromium-alone",
  "firefox-alone",
  "webkit-alone",
];

const clockSpecNames: readonly string[] = [
  "agent-workspace-budget",
  "agent-workspace-timing",
  "conversation-large",
  "deep-documents",
  "heavy-bodies",
  "model-aid-latency",
  "nested-directive",
  "textarea-list-newline-timing",
];

export const clockSpecPattern = new RegExp(`(${clockSpecNames.join("|")})\\.e2e\\.ts$`);

export const busProjectNames: readonly string[] = ["chromium-bus"];

export const outOfDefaultProjectNames: readonly string[] = [
  ...clockProjectNames,
  ...busProjectNames,
];

const busSpecNames: readonly string[] = ["answer-parties.bus"];

export const busSpecPattern = new RegExp(
  `(${busSpecNames.map((name) => name.replaceAll(".", "\\.")).join("|")})\\.e2e\\.ts$`
);

export const nestingLayoutSpecs = /(?:^|\/)(?:deep-layout|shallow-layout)\.e2e\.ts$/;

export const nestingLayoutProjectName = "chromium-layout";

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

export function timingFileWithoutProject(argv: readonly string[]): string | undefined {
  const command = argv.indexOf("test");
  if (command === -1) return undefined;
  const namesProject = projectsOnCommandLine(argv).length > 0;
  const tokens = commandLineTokens(argv, command + 1);
  if (tokens.userInterface) return undefined;
  const timingFileIn = (words: readonly string[]): string | undefined => {
    for (const word of words) {
      if (!namesProject && clockSpecNames.some((name) => word.includes(name))) {
        return word;
      }
    }
    return undefined;
  };
  const named = timingFileIn(tokens.beforeSeparator);
  if (named !== undefined || tokens.afterSeparator.length === 0) return named;
  return timingFileIn(keptFilters(argv, tokens));
}

interface CommandLineTokens {
  readonly beforeSeparator: readonly string[];
  readonly afterSeparator: readonly string[];
  readonly userInterface: boolean;
}

function commandLineTokens(argv: readonly string[], from: number): CommandLineTokens {
  const beforeSeparator: string[] = [];
  let afterSeparator: readonly string[] = [];
  let userInterface = false;
  for (let index = from; index < argv.length; index += 1) {
    const word = optionThatEnds(argv[index] ?? "");
    if (word === "--") {
      afterSeparator = argv.slice(index + 1);
      break;
    }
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

export interface FileSelection {
  readonly userInterface: boolean;
  readonly keeps: (path: string) => boolean;
}

export function filesOnCommandLine(argv: readonly string[]): FileSelection | undefined {
  if (argv[2] !== "test") return undefined;
  const tokens = commandLineTokens(argv, 3);
  const filters = keptFilters(argv, tokens).map(fileFilter);
  return {
    keeps: (path) => filters.length === 0 || filters.some((filter) => filter(path)),
    userInterface: tokens.userInterface,
  };
}

function keptFilters(
  argv: readonly string[],
  { afterSeparator, beforeSeparator }: CommandLineTokens
): readonly string[] {
  const positionals = [...beforeSeparator, ...afterSeparator];
  const dash = argv.indexOf("--");
  const afterDash = dash === -1 ? 0 : argv.length - 1 - dash;
  return positionals.slice(0, positionals.length - afterDash);
}

function fileFilter(filter: string): (path: string) => boolean {
  const file = /^(.*?):(\d+):?(\d+)?$/.exec(filter)?.[1] ?? filter;
  const literal = /^\/(.*)\/([gi]*)$/.exec(file);
  try {
    const pattern = literal ? new RegExp(literal[1], literal[2]) : new RegExp(file, "gi");
    return (path) => {
      pattern.lastIndex = 0;
      return pattern.test(path);
    };
  } catch {
    return () => true;
  }
}
