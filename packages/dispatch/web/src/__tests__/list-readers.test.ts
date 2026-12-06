import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import * as ts from "typescript";

// R8 of dispatch://INFRA-7334: the Inbox's rows and the credential requests come to the page from
// their live views, and no event, write or timer reads either list's route again. So every
// production file that reads or writes them is a row below, with its role; only a fallback row
// reads a route the views replace; and nothing asks either read again: no `invalidateQueries`,
// `refetchQueries` or `prefetchQuery` of it, and no `refetchInterval` on it, in a fallback row
// either, whose route read is the read's own answer after a refusal
// (`api/live-list-projection.ts`). The count reads that replaced the Inbox for numbers
// (INFRA-8052: the asks waiting on the reader, one project's, and each session's) are rows too,
// and none of them keeps a timer: mounts and events alone read them.

/** What a file does with these lists. */
type Role =
  /** Holds a list's view, or reads the read its frames land in (`api/live-list-projection.ts`). */
  | "view"
  /** Writes the Inbox's read by hand - an optimistic move, a rollback - which the view's next frame
   *  carrying the row replaces. */
  | "patch"
  /** Defines a list's view and the route read its kind falls back on, once for each run of
   *  refusals, where a process of an older build refuses the view. */
  | "fallback"
  /** Reads or refreshes a count read, or the Inbox number that adds one up. */
  | "count";

interface Row {
  readonly role: Role;
  readonly what: string;
}

/** Every production file that reads or writes these lists, by its path from `web/src`. */
const LIST_READERS: Readonly<Record<string, Row>> = {
  "api/event-feed.ts": {
    role: "view",
    what: "the thread-seeding guard, which reads whether a frame is landing in the Inbox's read",
  },
  "api/event-refresh.ts": {
    role: "count",
    what: "the events that can move a count refresh the count reads' prefix",
  },
  "api/queries.ts": { role: "count", what: "the count reads' options" },
  "app.tsx": {
    role: "view",
    what: "the shell holds the credential requests' view on every signed-in page",
  },
  "features/agents/AgentsPage.tsx": { role: "count", what: "each session's counts" },
  "features/credentials/CredentialRequestsSection.tsx": {
    role: "view",
    what: "Dismiss holds until the frame that takes its row out of the read",
  },
  "features/credentials/pending.ts": {
    role: "fallback",
    what: "the credential requests' view, its read and its route read after a refusal",
  },
  "features/inbox/Inbox.tsx": {
    role: "view",
    what: "the Inbox page and drawer hold the Inbox's view and read its rows",
  },
  "features/inbox/inbox-query.ts": {
    role: "fallback",
    what: "the Inbox's view, its read and its route read after a refusal",
  },
  "features/inbox/outstanding-answers.ts": {
    role: "patch",
    what: "an answer or a decline takes its row out of the Inbox's read",
  },
  "features/inbox/useAskHandOn.ts": {
    role: "patch",
    what: "a hand-on names the new person on its row",
  },
  "features/inbox/useAskSnooze.tsx": {
    role: "patch",
    what: "a snooze writes its moment on its rows",
  },
  "features/inbox/useInboxCount.ts": {
    role: "count",
    what: "the Inbox number: the count read, the credential requests and the unread threads",
  },
  "features/issue/issue-field-looks.ts": {
    role: "patch",
    what: "a pick of an issue's field shows on the Inbox's rows of the issue",
  },
  "features/machines/MachinePage.tsx": { role: "count", what: "each pane's counts" },
  "features/project/ProjectPage.tsx": { role: "count", what: "the project's Blocked on you" },
  "features/settings/SettingsPage.tsx": {
    role: "view",
    what: "whether the deployment has a broker, from the credential requests' read",
  },
  "features/sidebar/Sidebar.tsx": { role: "count", what: "the rail's Inbox number" },
};

/** The first element of a key of the Inbox's read or of the credential requests' (`["inbox"]`,
 *  `["credential-pending"]`); the key may go on with values that are not strings. */
const READ_KEYS: Readonly<Record<string, true>> = { "credential-pending": true, inbox: true };
/** The second element of a list view's body key (`["live", "inbox"]`). */
const VIEW_KEYS: Readonly<Record<string, true>> = { credential_requests: true, inbox: true };
/** The functions that read these lists or hold their views. */
const LIST_NAMES: Readonly<Record<string, true>> = {
  credentialPendingQuery: true,
  inboxQuery: true,
  useCredentialRequests: true,
  useCredentialRequestsView: true,
  useInboxView: true,
};
/** The route reads the views replace: a call of one is a route read. */
const ROUTE_READS: Readonly<Record<string, true>> = { getCredentialPending: true, getInbox: true };
/** The count reads, their key's prefix, the Inbox number that adds one up and the hook that reads
 *  the counts by session. */
const COUNT_NAMES: Readonly<Record<string, true>> = {
  asksWaitingCountQuery: true,
  myAsksKey: true,
  projectAsksWaitingCountQuery: true,
  sessionAskCountsQuery: true,
  useInboxCount: true,
  useSessionAskCounts: true,
};
/** The calls that ask a cached read again. */
const REFRESHES: Readonly<Record<string, true>> = {
  invalidateQueries: true,
  prefetchQuery: true,
  refetchQueries: true,
};

/** The web app's source: `web/src`. */
const SOURCE_ROOT = join(import.meta.dir, "..");

/** Every production file under `directory`: no test, nothing under `__tests__`, and no fixture
 *  module (`*-fixture.ts`, `*-fixtures.tsx`), which only the suite imports. */
function productionFiles(directory: string): string[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) return entry.name === "__tests__" ? [] : productionFiles(path);
    return /\.tsx?$/u.test(entry.name) &&
      !/\.test\.tsx?$/u.test(entry.name) &&
      !/-fixtures?\.tsx?$/u.test(entry.name)
      ? [path]
      : [];
  });
}

const FILES: readonly ts.SourceFile[] = productionFiles(SOURCE_ROOT).map((path) =>
  ts.createSourceFile(
    relative(SOURCE_ROOT, path),
    readFileSync(path, "utf8"),
    ts.ScriptTarget.Latest,
    true,
    path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  )
);

/** The string an element of a key literal holds, or undefined for one that is not a string. */
function stringOf(node: ts.Expression | undefined): string | undefined {
  return node !== undefined && ts.isStringLiteralLike(node) ? node.text : undefined;
}

/** Whether `node` is a key of the Inbox's read or the credential requests', or of a view's body. */
function isListKey(node: ts.Node): boolean {
  if (!ts.isArrayLiteralExpression(node)) return false;
  const [head, ...rest] = node.elements;
  const first = stringOf(head);
  if (first !== undefined && Object.hasOwn(READ_KEYS, first)) {
    return rest.every((element) => stringOf(element) === undefined);
  }
  return first === "live" && rest.length === 1 && Object.hasOwn(VIEW_KEYS, stringOf(rest[0]) ?? "");
}

/** Whether `node` is the name a call reads a route by (`api.getInbox()`). */
function isRouteRead(node: ts.Node): boolean {
  if (!ts.isIdentifier(node) || !Object.hasOwn(ROUTE_READS, node.text)) return false;
  const callee = ts.isPropertyAccessExpression(node.parent) ? node.parent : node;
  return ts.isCallExpression(callee.parent) && callee.parent.expression === callee;
}

/** What `node`, or anything in it, names, given the aliases its file reads. */
function names(
  node: ts.Node,
  aliases: { readonly list: ReadonlySet<string>; readonly count: ReadonlySet<string> }
): { list: boolean; count: boolean } {
  const found = { list: false, count: false };
  const visit = (at: ts.Node): void => {
    if (isListKey(at) || isRouteRead(at)) found.list = true;
    if (ts.isIdentifier(at)) {
      if (Object.hasOwn(LIST_NAMES, at.text) || aliases.list.has(at.text)) found.list = true;
      if (Object.hasOwn(COUNT_NAMES, at.text) || aliases.count.has(at.text)) found.count = true;
    }
    if (!(found.list && found.count)) ts.forEachChild(at, visit);
  };
  visit(node);
  return found;
}

/** The names one file reads these lists through, by kind. */
interface Aliases {
  readonly list: Set<string>;
  readonly count: Set<string>;
}

const KINDS = ["list", "count"] as const;

/** The names `file` reads these lists through (`aliases`): each name it imports that a file
 *  exports as one (`exported`), then each `const` or `let` of its own whose value names one of
 *  these reads or such a name, in the order the file declares them; and of those, the ones it
 *  exports (`exports`). */
function aliasesOf(
  file: ts.SourceFile,
  exported: Aliases
): { readonly aliases: Aliases; readonly exports: Aliases } {
  const aliases: Aliases = { list: new Set(), count: new Set() };
  const exports: Aliases = { list: new Set(), count: new Set() };
  const visit = (node: ts.Node): void => {
    if (ts.isImportSpecifier(node)) {
      const name = (node.propertyName ?? node.name).text;
      for (const kind of KINDS) if (exported[kind].has(name)) aliases[kind].add(node.name.text);
    }
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
      const named = names(node.initializer, aliases);
      const isExported = (ts.getCombinedModifierFlags(node) & ts.ModifierFlags.Export) !== 0;
      for (const kind of KINDS) {
        if (!named[kind]) continue;
        aliases[kind].add(node.name.text);
        if (isExported) exports[kind].add(node.name.text);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return { aliases, exports };
}

/** Every name a file exports as one these lists are read through, worked out until no file adds
 *  one: an export may be made of a name another file exports. */
const EXPORTED: Aliases = (() => {
  const exported: Aliases = { list: new Set(), count: new Set() };
  for (let grew = true; grew; ) {
    grew = false;
    for (const file of FILES) {
      const { exports } = aliasesOf(file, exported);
      for (const kind of KINDS) {
        for (const name of exports[kind]) {
          if (exported[kind].has(name)) continue;
          exported[kind].add(name);
          grew = true;
        }
      }
    }
  }
  return exported;
})();

/** What one file does with these lists. */
interface Reach {
  readonly list: boolean;
  readonly count: boolean;
  /** Each route read, by its line. */
  readonly routeReads: readonly string[];
  /** Each refresh of the Inbox's read or the credential requests', and each `refetchInterval` on
   *  either, by its line. */
  readonly listRefreshes: readonly string[];
  /** Each `refetchInterval` on a count read, by its line. */
  readonly countTimers: readonly string[];
}

function reachOf(file: ts.SourceFile): Reach {
  const { aliases } = aliasesOf(file, EXPORTED);
  const whole = names(file, aliases);
  const line = (node: ts.Node) =>
    `${file.fileName}:${file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1}`;
  const routeReads: string[] = [];
  const listRefreshes: string[] = [];
  const countTimers: string[] = [];
  const visit = (node: ts.Node): void => {
    if (isRouteRead(node)) routeReads.push(`${line(node)} ${node.getText(file)}`);
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      Object.hasOwn(REFRESHES, node.expression.name.text) &&
      node.arguments.some((argument) => names(argument, aliases).list)
    ) {
      listRefreshes.push(`${line(node)} ${node.expression.name.text}`);
    }
    if (
      (ts.isPropertyAssignment(node) ||
        ts.isShorthandPropertyAssignment(node) ||
        ts.isMethodDeclaration(node)) &&
      node.name.getText(file) === "refetchInterval" &&
      ts.isObjectLiteralExpression(node.parent)
    ) {
      const named = names(node.parent, aliases);
      if (named.list) listRefreshes.push(`${line(node)} refetchInterval`);
      if (named.count) countTimers.push(`${line(node)} refetchInterval`);
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return { ...whole, countTimers, listRefreshes, routeReads };
}

const REACH: ReadonlyMap<string, Reach> = new Map(
  FILES.map((file) => [file.fileName, reachOf(file)])
);

/** The files that read or write these lists, by their path from `web/src`. */
const READERS = [...REACH].filter(([, reach]) => reach.list || reach.count).map(([path]) => path);

test("every file that reads or writes the Inbox's rows, the credential requests or a count read is a row, and every row is one", () => {
  expect({
    unlisted: READERS.filter((path) => !Object.hasOwn(LIST_READERS, path)),
    stale: Object.keys(LIST_READERS).filter((path) => !READERS.includes(path)),
  }).toEqual({ unlisted: [], stale: [] });
});

test("only a fallback row reads the route a view replaces, and each fallback row reads one", () => {
  const reads = [...REACH].flatMap(([path, reach]) =>
    LIST_READERS[path]?.role === "fallback" ? [] : reach.routeReads
  );
  const silent = Object.entries(LIST_READERS)
    .filter(([path, row]) => row.role === "fallback" && REACH.get(path)?.routeReads.length === 0)
    .map(([path]) => path);
  expect({ reads, silent }).toEqual({ reads: [], silent: [] });
});

test("no event, write or timer asks the Inbox's read or the credential requests again", () => {
  expect([...REACH.values()].flatMap((reach) => reach.listRefreshes)).toEqual([]);
});

test("no count read keeps a timer", () => {
  expect([...REACH.values()].flatMap((reach) => reach.countTimers)).toEqual([]);
});
