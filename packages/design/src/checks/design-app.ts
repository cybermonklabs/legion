import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";
import type { FunctionBranches } from "./class-strings";

export interface Finding {
  readonly file: string;
  readonly message: string;
}

export interface MarkException {
  readonly file: string;
  readonly text: string;
  readonly reason: string;
}

export type HeaderPlace = "issue" | "urgency" | "kind" | "who" | "time" | "status" | "actions";

export type HeaderCardState =
  | "idle"
  | "pending"
  | "done"
  | "failed"
  | "rewriting"
  | "rewritten"
  | "rewrite-failed";

export interface HeaderCardEntry {
  readonly component: string;
  readonly file: string;
  readonly composition: "card" | "row";
  readonly places: readonly HeaderPlace[];
  readonly states: readonly HeaderCardState[];
}

export interface TooltipCallerEntry {
  readonly component: string;
  readonly file: string;
  readonly cases: readonly {
    readonly id: string;
    readonly route: string;
    readonly context: "page" | "shell" | "suppressed";
  }[];
}

/** Paths are absolute and resolved by the application declaring this object. */
export interface DesignApp {
  readonly sourceRoots: readonly string[];
  /** Assertion-only trees: the copy search permits swatch literals here, not other copies. */
  readonly testRoots?: readonly string[];
  readonly stylesheet: string;
  readonly assetRoots: readonly string[];
  readonly classModules: readonly string[];
  readonly builtDir: string;
  readonly functionBranches: readonly FunctionBranches[];
  readonly headerCards: readonly HeaderCardEntry[];
  /** Scenario identifiers are data; the application owns their browser drivers and seeds. */
  readonly tooltipCallers?: readonly TooltipCallerEntry[];
  readonly exemptions: {
    readonly rawColorDirectories?: readonly string[];
    readonly literalFiles?: readonly string[];
    readonly tokenExcludeRoots?: readonly string[];
    readonly textIdentifiers?: readonly string[];
    readonly pairs?: readonly string[];
    readonly controlRoots?: readonly string[];
    readonly swatchModules?: readonly string[];
    readonly structural?: readonly {
      readonly file: string;
      readonly original: string;
      readonly reason: string;
    }[];
  };
  readonly minimums: {
    readonly rawColors?: number;
    readonly themeTokens?: number;
    readonly contrast?: number;
    readonly components?: number;
    readonly backgrounds?: number;
    readonly texts?: number;
    readonly registeredPairs?: number;
    readonly controls?: number;
    readonly classes?: number;
  };
  readonly local: readonly ({ readonly file: string; readonly reason: string } & (
    | { readonly symbol: string; readonly selector?: never }
    | { readonly selector: string; readonly symbol?: never }
  ))[];
}

export const DESIGN_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
export const DESIGN_SOURCE = join(DESIGN_ROOT, "src");
export const SHARED_CLASS_MODULES = [
  join(DESIGN_SOURCE, "theme/shell-classes.ts"),
  join(DESIGN_SOURCE, "theme/classes.ts"),
] as const;

/** Walks only real entries, never dependency or build trees, and tolerates optional asset roots. */
export function filesUnder(root: string, optional = false): string[] {
  if (!existsSync(root)) {
    if (optional) return [];
    throw new Error(`Unknown scan root: ${root}`);
  }
  const files: string[] = [];
  const visit = (dir: string): void => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (entry.name === "node_modules" || entry.name === "dist") continue;
      const path = join(dir, entry.name);
      if (entry.isDirectory()) visit(path);
      else if (entry.isFile()) files.push(path);
    }
  };
  visit(root);
  return files.sort();
}

export function sourceFiles(roots: readonly string[], includeTestHelpers = false): string[] {
  return [...new Set([...new Set(roots)].flatMap((root) => filesUnder(root)))].filter(
    (file) =>
      /\.[cm]?tsx?$/.test(file) &&
      !/\.test\.[cm]?tsx?$/.test(file) &&
      (includeTestHelpers || !file.split("/").includes("__tests__"))
  );
}

export function appSourceFiles(app: DesignApp, includeTestHelpers = false): string[] {
  return sourceFiles([...app.sourceRoots, DESIGN_SOURCE], includeTestHelpers);
}

export function classModulePaths(app: DesignApp): string[] {
  return [...new Set([...SHARED_CLASS_MODULES, ...app.classModules])];
}

export async function classModules(
  app: DesignApp
): Promise<readonly { file: string; values: Readonly<Record<string, unknown>> }[]> {
  // An app selects its own class modules at runtime; the package cannot import them statically.
  return Promise.all(
    classModulePaths(app).map(async (file) => ({ file, values: await import(file) }))
  );
}

export function branchesOf(app: DesignApp): FunctionBranches {
  return Object.assign({}, ...app.functionBranches);
}

export function relativeSource(app: DesignApp, file: string): string {
  const root = [...app.sourceRoots, DESIGN_SOURCE].find((root) => file.startsWith(`${root}/`));
  return root === undefined ? file : relative(root, file);
}

/** Mandatory shared files prove nothing about whether the configured app was scanned. */
export function inputFileCount(app: DesignApp, files: readonly string[]): number {
  const roots = app.sourceRoots.map((root) => `${root}/`);
  let count = 0;
  for (const file of files) {
    for (const root of roots) {
      if (file.startsWith(root)) {
        count++;
        break;
      }
    }
  }
  return count;
}

export function minimumFinding(
  file: string,
  count: number,
  minimum: number | undefined,
  what: string
): Finding[] {
  return minimum !== undefined && count <= minimum
    ? [{ file, message: `Expected more than ${minimum} ${what}; read ${count}.` }]
    : [];
}

export function readSource(file: string): string {
  return readFileSync(file, "utf8");
}

/** The app a check's command runs against: the `designApp` export of the module its one
 *  `--app <design-app module>` option names, refused with `command`'s usage line where it names
 *  none. */
export async function designAppFromArgs(command: string): Promise<DesignApp> {
  const { values } = parseArgs({ options: { app: { type: "string" } }, strict: true });
  if (values.app === undefined) throw new Error(`usage: ${command} --app <design-app module>`);
  // The command loads the app module selected by its caller, not a fixed application.
  const { designApp }: { designApp: DesignApp } = await import(
    pathToFileURL(resolve(values.app)).href
  );
  return designApp;
}
