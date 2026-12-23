import { optionThatEnds, readsAsAnOption, valuesTakenAt } from "./playwright-argv";

export type ListedRow = {
  expectedStatus: string;
  file: string;
  project: string;
  title: string;
};

export type Duplicate = {
  configuration: string;
  file: string;
  projects: string[];
  title: string;
};

export type ConfigurationUse = {
  baseURL?: string;
  browserName?: string;
  defaultBrowserType?: string;
  viewport?: { height: number; width: number } | null;
};

export type ProjectsConfig = {
  projects?: readonly { name?: string; use?: ConfigurationUse }[];
  use?: ConfigurationUse;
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

const defaultViewport = { height: 720, width: 1280 };

export const titleSeparator = " › ";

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

export function projectConfigurations(
  config: ProjectsConfig,
  processes: number
): Map<string, string> {
  const configurations = new Map<string, string>();
  for (const project of config.projects ?? []) {
    if (project.name === undefined) continue;
    const key = configurationKey({ ...config.use, ...project.use }, processes);
    if (key !== undefined) configurations.set(project.name, key);
  }
  return configurations;
}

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
  for (const child of suite.suites ?? []) {
    collectRows(child, child.title ? [...titles, child.title] : titles, rows);
  }
}

export function rowsOfListing(listing: Listing): ListedRow[] {
  const rows: ListedRow[] = [];
  for (const file of listing.suites ?? []) collectRows(file, [], rows);
  return rows;
}

export function duplicateRows<Row extends ListedRow>(
  rows: Iterable<Row>,
  keyOf: (row: Row) => string
): Duplicate[] {
  const seen = new Map<string, Duplicate>();
  for (const row of rows) {
    const configuration = keyOf(row);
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

export const stubProjectNames: readonly string[] = ["stub", "stub-phone", "stub-layout"];

export const askCardPicturesProject = "ask-card-pictures";
export const askCardPicturesVariable = "DISPATCH_E2E_ASK_CARD_PICTURES";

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

export const clockSpecNames: readonly string[] = [
  "agent-workspace-budget",
  "agent-workspace-timing",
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

export const clockSpecPattern = new RegExp(`(${clockSpecNames.join("|")})\\.e2e\\.ts$`);

export const viewAckTimingProjectNames: readonly string[] = ["chromium-view-ack-timing"];
export const viewAckTimingSpecNames: readonly string[] = ["issue-page-view-ack"];
export const viewAckTimingSpecPattern = new RegExp(
  `(${viewAckTimingSpecNames.join("|")})\\.e2e\\.ts$`
);
const viewAckTimingStemPattern = new RegExp(`(?:${viewAckTimingSpecNames.join("|")})(?=\\.|:|$)`);

export const busProjectNames: readonly string[] = ["chromium-bus"];

export const outOfDefaultProjectNames: readonly string[] = [
  ...clockProjectNames,
  ...viewAckTimingProjectNames,
  ...busProjectNames,
];

const busSpecNames: readonly string[] = ["answer-parties.bus"];

export const busSpecPattern = new RegExp(
  `(${busSpecNames.map((name) => name.replaceAll(".", "\\.")).join("|")})\\.e2e\\.ts$`
);

export const nestingLayoutSpecs =
  /(?:^|\/)(?:deep-layout|margin-ask-layout|shallow-layout)\.e2e\.ts$/;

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

export interface TimingFile {
  readonly file: string;
  readonly kind: "view-switch" | "wall-clock";
}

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
  const tokens = commandLineTokens(argv, command + 1);
  if (tokens.userInterface) return undefined;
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
