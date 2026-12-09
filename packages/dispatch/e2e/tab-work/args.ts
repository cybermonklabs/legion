/**
 * The command line of `bun run measure:tab-work`: `--shape`, `--pages`, `--classes`, `--check`,
 * `--out` and `--web`, each with its default. A flag it does not know, a shape, page, class or
 * group no list names, a flag with no value and a positional argument are a usage error, which
 * the runner prints with the usage and exits 2 on.
 *
 * `--check` chooses the groups that decide the exit; every measured count is printed whatever it
 * holds. The load, the `/ws/doc` and the `/ws/live` sockets are measured on every run. The class
 * windows run when `requests`, `lists` or `live` is checked; the hidden step when `hidden` is; the
 * sign-in step when `sign-in` is; and the quiet step when `polls` is checked or the windows run,
 * since the windows are placed by the timer reads the quiet step shows (`e2e/tab-work/window.ts`).
 */

import { parseArgs } from "node:util";

import { DISPATCH_EVENT_TYPES, type EventType, isEventType } from "@legion/contracts";

import { isShapeName, type ShapeName, shapeNames } from "../shape-names";
import { isTabWorkGroup, TAB_WORK_GROUPS, type TabWorkGroup } from "./bounds";
import { isTabWorkPage, TAB_WORK_PAGE_NAMES, type TabWorkPage } from "./pages";

/** The exit of a usage error, which is UNKNOWN: the run measured nothing. */
export const USAGE_EXIT = 2;

export const TAB_WORK_USAGE =
  `usage: bun run measure:tab-work -- [--shape <${shapeNames.join("|")}>] ` +
  `[--pages <${TAB_WORK_PAGE_NAMES.join(",")}>] [--classes <event type,...>] ` +
  `[--check <${TAB_WORK_GROUPS.join(",")}>] [--out <dir>] [--web <built web/dist directory>]`;

/** The measure's options, each list in its list's own order whatever order the flag named them. */
export interface TabWorkOptions {
  readonly shape: ShapeName;
  readonly pages: readonly TabWorkPage[];
  readonly classes: readonly EventType[];
  readonly check: readonly TabWorkGroup[];
  /** The run directory; null for one the runner makes under `$TMPDIR`. */
  readonly out: string | null;
  /** A built web app the server serves instead of this checkout's (`DISPATCH_E2E_SERVER_WEB_DIST`),
   *  which spares the build; null to build this checkout's. */
  readonly web: string | null;
}

/** The command line read, or why it is a usage error. */
export type ParsedTabWorkArgs =
  | { readonly parsed: true; readonly options: TabWorkOptions }
  | { readonly parsed: false; readonly why: string };

/** The members of `all` that `given` names, in `all`'s order, or why one is none of them. */
function chosen<T extends string>(
  flag: string,
  given: string | undefined,
  all: readonly T[],
  is: (name: string) => name is T
): readonly T[] | string {
  if (given === undefined) return all;
  const names = given.split(",");
  const unknown = names.find((name) => !is(name));
  if (unknown !== undefined)
    return `--${flag} names ${JSON.stringify(unknown)}, which is none of ${all.join(", ")}`;
  return all.filter((name) => names.includes(name));
}

/** Reads `argv` (the arguments after the command). */
export function parseTabWorkArgs(argv: readonly string[]): ParsedTabWorkArgs {
  let values: Readonly<Record<string, string | undefined>>;
  try {
    values = parseArgs({
      args: [...argv],
      options: {
        check: { type: "string" },
        classes: { type: "string" },
        out: { type: "string" },
        pages: { type: "string" },
        shape: { type: "string" },
        web: { type: "string" },
      },
      strict: true,
    }).values;
  } catch (error) {
    return { parsed: false, why: error instanceof Error ? error.message : String(error) };
  }
  for (const [flag, value] of Object.entries(values)) {
    if (value === "") return { parsed: false, why: `--${flag} takes a value` };
  }
  const shape = values.shape ?? "ci";
  if (!isShapeName(shape)) {
    return {
      parsed: false,
      why: `--shape names ${JSON.stringify(shape)}, which is none of ${shapeNames.join(", ")}`,
    };
  }
  const pages = chosen("pages", values.pages, TAB_WORK_PAGE_NAMES, isTabWorkPage);
  if (typeof pages === "string") return { parsed: false, why: pages };
  const classes = chosen("classes", values.classes, DISPATCH_EVENT_TYPES, isEventType);
  if (typeof classes === "string") return { parsed: false, why: classes };
  const check = chosen("check", values.check, TAB_WORK_GROUPS, isTabWorkGroup);
  if (typeof check === "string") return { parsed: false, why: check };
  return {
    options: { check, classes, out: values.out ?? null, pages, shape, web: values.web ?? null },
    parsed: true,
  };
}

/** The steps a run with `check` takes, beside the load and the sockets, which every run takes. */
export function stepsOf(check: readonly TabWorkGroup[]): {
  readonly windows: boolean;
  readonly hidden: boolean;
  readonly quiet: boolean;
  readonly signIn: boolean;
} {
  const windows = check.some(
    (group) => group === "requests" || group === "lists" || group === "live"
  );
  return {
    hidden: check.includes("hidden"),
    quiet: windows || check.includes("polls"),
    signIn: check.includes("sign-in"),
    windows,
  };
}
