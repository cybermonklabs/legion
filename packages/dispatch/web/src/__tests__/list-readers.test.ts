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
//
// The agents roster comes to the page from its `agents` views too (`features/refs/agent-registry.ts`):
// a scoped view for each chunk of the sessions and roles a page draws, and the view of every
// session while a reader of every session is open. So every production file that reads the
// roster is a row of its own table, with the form it holds the roster in, which the registry hook
// it calls decides: a reader that draws a seen time, an activity time, a count of open asks or a
// tmux place names `seen` (R2), and every other reader holds a view without it. Only the
// registry reads the roster's routes, once for each run of refusals; nothing asks a roster read
// again; and neither poll constant is named any more.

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

/** How a reader holds the roster: a scoped view of the sessions and roles it draws, or the view of
 *  every session while it is open, each with `seen` - the four maps a full row of
 *  `GET /api/v1/agents` adds to a state row - for a reader that draws a seen time, an activity
 *  time, a count of open asks or a tmux place. */
type RosterForm = "scoped" | "scoped seen" | "all" | "all seen";

/** What a file does with the roster: the forms it holds it in, or a role of its own. */
type RosterRow =
  | { readonly forms: readonly RosterForm[]; readonly what: string }
  | {
      /** `fallback`: defines the views, the reads their frames land in and the route each reads
       *  once for each run of refusals. `conversations`: names the full list's key only as the
       *  prefix of each session's conversation, and never refreshes the roster. */
      readonly role: "fallback" | "conversations";
      readonly what: string;
    };

/** Every production file that reads the roster, by its path from `web/src`: the readers of
 *  dispatch://INFRA-8052's `web-states` task, each in the form its code holds the roster in. */
const ROSTER_READERS: Readonly<Record<string, RosterRow>> = {
  "api/event-refresh.ts": {
    role: "conversations",
    what: 'a withdrawn message refreshes the conversations under ["agents", <session>, "messages"], never the full list (`when`)',
  },
  "app.tsx": {
    forms: ["scoped"],
    what: "the shell holds each chunk's view while a states reader is mounted, and starts the set again at each route change",
  },
  "features/agent-view/AgentConversationPage.tsx": {
    forms: ["scoped seen"],
    what: "the session's own row and its seen time, for the header and the unresponsive note",
  },
  "features/agents/AgentRecipientList.tsx": {
    forms: ["all"],
    what: "the compose dialog's recipients, by title",
  },
  "features/agents/AgentsPage.tsx": {
    forms: ["all seen"],
    what: "every session with its seen time, its last activity and its open asks",
  },
  "features/agents/BroadcastPage.tsx": {
    forms: ["all"],
    what: "the broadcast's recipients and the modes each advertises",
  },
  "features/conversation/ConversationTab.tsx": {
    forms: ["scoped"],
    what: "the delivery targets' states and modes",
  },
  "features/conversation/MentionComposer.tsx": {
    forms: ["scoped"],
    what: "the parties the draft names; useRefPicker holds the seen view for its picker rows",
  },
  "features/credentials/CredentialRequestsSection.tsx": {
    forms: ["scoped"],
    what: "each requesting session's title and machine",
  },
  "features/inbox/ComposeDialog.tsx": {
    forms: ["all seen"],
    what: "the recipients with their seen times",
  },
  "features/inbox/Inbox.tsx": { forms: ["scoped"], what: "the agent filter chip's session" },
  "features/inbox/ThreadBody.tsx": { forms: ["scoped"], what: "a thread's agent and its state" },
  "features/issue-page/threads/MessageBox.tsx": {
    forms: ["scoped"],
    what: "a message's target, from what the page already holds",
  },
  "features/issue-page/threads/NewThread.tsx": {
    forms: ["all seen"],
    what: "the new thread's party options with their seen times",
  },
  "features/issue/ClaimChip.tsx": {
    forms: ["scoped"],
    what: "the claim holder's state, and an unresponsive holder's seen time from its state row",
  },
  "features/machines/MachinePage.tsx": {
    forms: ["all seen"],
    what: "a machine's panes by tmux place and the oldest seen time",
  },
  "features/machines/MachinesPage.tsx": {
    forms: ["all seen"],
    what: "each machine's pane count and oldest seen time",
  },
  "features/project/issue-filters.ts": {
    forms: ["scoped"],
    what: "the claim holders the Unclaimed filter judges",
  },
  "features/project/issues-table-data.ts": {
    forms: ["scoped"],
    what: "the issues table's claim holders",
  },
  "features/refs/AgentName.tsx": {
    forms: ["scoped"],
    what: "AgentName and useAgentText: the title of each session a page names, ThreadItem's among them",
  },
  "features/refs/SessionName.tsx": {
    forms: ["scoped"],
    what: "a session's name and state, and an unresponsive session's seen time from its state row",
  },
  "features/refs/agent-registry.ts": {
    role: "fallback",
    what: "the agents views, the reads their frames land in, and each one's route read after a refusal",
  },
  "features/refs/reference-target.ts": {
    forms: ["scoped"],
    what: "an agent or role reference's target",
  },
  "features/refs/useRefPicker.ts": {
    forms: ["all seen"],
    what: "the picker's party rows with their seen times while it is open",
  },
  "features/search/SendToAgentOffer.tsx": {
    forms: ["scoped"],
    what: "the offered session's state",
  },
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
/** The registry's readers - its hooks and the shell's holder of the chunks' views - by the form
 *  each holds the roster in. */
const ROSTER_FORMS: Readonly<Record<string, RosterForm>> = {
  AgentRegistryViews: "scoped",
  useAgentRegistry: "scoped",
  useAgentRows: "all seen",
  useAgentSeen: "scoped seen",
  useAgentStateRows: "all",
  useAgentStates: "scoped",
  useAgentTitles: "scoped",
};
/** The roster's routes, which the views replace: a call of one is a route read. */
const ROSTER_ROUTE_READS: Readonly<Record<string, true>> = {
  listAgentStates: true,
  listAgents: true,
};
/** The two polls the views replace, which no production file names any more (R8). */
const POLL_NAMES: readonly string[] = [
  "AGENT_REGISTRY_POLL_MS",
  "CREDENTIAL_POLL_INTERVAL_MS",
  "__dispatchAgentRegistryPollMs",
  "agentRegistryPollMs",
];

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

/** Whether `node` is a key of a roster read or of a roster view's body: the full list's
 *  (`["agents"]`, alone), a states read's (`["agent-states", …]`) or a view's body
 *  (`["live", "agents", …]`). Only a key counts - a query's `queryKey`, or the argument of a call -
 *  so an array that names the word for another reason (a page's address parameters) does not. */
function isRosterKey(node: ts.Node): boolean {
  if (!ts.isArrayLiteralExpression(node)) return false;
  const { parent } = node;
  const keyed =
    ts.isCallExpression(parent) ||
    (ts.isPropertyAssignment(parent) &&
      ts.isIdentifier(parent.name) &&
      parent.name.text === "queryKey");
  if (!keyed) return false;
  const [head, ...rest] = node.elements;
  const first = stringOf(head);
  if (first === "agents") return rest.length === 0;
  return first === "agent-states" || (first === "live" && stringOf(rest[0]) === "agents");
}

/** Whether `node` is the name a call reads one of the routes `reads` names by
 *  (`api.getInbox()`). */
function isCalled(node: ts.Node, reads: Readonly<Record<string, true>>): boolean {
  if (!ts.isIdentifier(node) || !Object.hasOwn(reads, node.text)) return false;
  const callee = ts.isPropertyAccessExpression(node.parent) ? node.parent : node;
  return ts.isCallExpression(callee.parent) && callee.parent.expression === callee;
}

/** What a node names, by kind. */
interface Named {
  list: boolean;
  count: boolean;
  roster: boolean;
}

/** What `node`, or anything in it, names, given the aliases its file reads. */
function names(
  node: ts.Node,
  aliases: { readonly [K in (typeof KINDS)[number]]: ReadonlySet<string> }
): Named {
  const found: Named = { list: false, count: false, roster: false };
  const visit = (at: ts.Node): void => {
    if (isListKey(at) || isCalled(at, ROUTE_READS)) found.list = true;
    if (isRosterKey(at) || isCalled(at, ROSTER_ROUTE_READS)) found.roster = true;
    if (ts.isIdentifier(at)) {
      if (Object.hasOwn(LIST_NAMES, at.text) || aliases.list.has(at.text)) found.list = true;
      if (Object.hasOwn(COUNT_NAMES, at.text) || aliases.count.has(at.text)) found.count = true;
      if (Object.hasOwn(ROSTER_FORMS, at.text) || aliases.roster.has(at.text)) found.roster = true;
    }
    if (!(found.list && found.count && found.roster)) ts.forEachChild(at, visit);
  };
  visit(node);
  return found;
}

/** The names one file reads these lists through, by kind. */
interface Aliases {
  readonly list: Set<string>;
  readonly count: Set<string>;
  readonly roster: Set<string>;
}

const KINDS = ["list", "count", "roster"] as const;

/** The names `file` reads these lists through (`aliases`): each name it imports that a file
 *  exports as one (`exported`), then each `const` or `let` of its own whose value names one of
 *  these reads or such a name, in the order the file declares them; and of those, the ones it
 *  exports (`exports`). */
function aliasesOf(
  file: ts.SourceFile,
  exported: Aliases
): { readonly aliases: Aliases; readonly exports: Aliases } {
  const aliases: Aliases = { list: new Set(), count: new Set(), roster: new Set() };
  const exports: Aliases = { list: new Set(), count: new Set(), roster: new Set() };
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
  const exported: Aliases = { list: new Set(), count: new Set(), roster: new Set() };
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
interface Reach extends Named {
  /** Each route read, by its line. */
  readonly routeReads: readonly string[];
  /** Each refresh of the Inbox's read or the credential requests', and each `refetchInterval` on
   *  either, by its line. */
  readonly listRefreshes: readonly string[];
  /** Each `refetchInterval` on a count read, by its line. */
  readonly countTimers: readonly string[];
  /** Each read of a roster route, by its line. */
  readonly rosterReads: readonly string[];
  /** Each refresh of a roster read - `invalidateQueries`, `refetchQueries` or `prefetchQuery` of
   *  it, a `refetchInterval` on it, or a `refetch` a registry hook hands back - by its line. */
  readonly rosterRefreshes: readonly string[];
  /** The forms of the registry readers it calls or draws (`ROSTER_FORMS`). */
  readonly forms: ReadonlySet<RosterForm>;
  /** Each poll name it names (`POLL_NAMES`), by its line. */
  readonly polls: readonly string[];
}

function reachOf(file: ts.SourceFile): Reach {
  const { aliases } = aliasesOf(file, EXPORTED);
  const whole = names(file, aliases);
  const line = (node: ts.Node) =>
    `${file.fileName}:${file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1}`;
  const routeReads: string[] = [];
  const listRefreshes: string[] = [];
  const countTimers: string[] = [];
  const rosterReads: string[] = [];
  const rosterRefreshes: string[] = [];
  const forms = new Set<RosterForm>();
  const polls: string[] = [];
  /** The form of the registry reader `name` names, where it names one. */
  const formOf = (name: ts.Node) => {
    if (ts.isIdentifier(name) && Object.hasOwn(ROSTER_FORMS, name.text)) {
      forms.add(ROSTER_FORMS[name.text] as RosterForm);
    }
  };
  const visit = (node: ts.Node): void => {
    if (isCalled(node, ROUTE_READS)) routeReads.push(`${line(node)} ${node.getText(file)}`);
    if (isCalled(node, ROSTER_ROUTE_READS)) rosterReads.push(`${line(node)} ${node.getText(file)}`);
    if ((ts.isIdentifier(node) || ts.isStringLiteralLike(node)) && POLL_NAMES.includes(node.text)) {
      polls.push(`${line(node)} ${node.text}`);
    }
    if (ts.isCallExpression(node)) formOf(node.expression);
    if (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) formOf(node.tagName);
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      Object.hasOwn(REFRESHES, node.expression.name.text)
    ) {
      const named = node.arguments.map((argument) => names(argument, aliases));
      if (named.some(({ list }) => list)) {
        listRefreshes.push(`${line(node)} ${node.expression.name.text}`);
      }
      if (named.some(({ roster }) => roster)) {
        rosterRefreshes.push(`${line(node)} ${node.expression.name.text}`);
      }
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
      if (named.roster) rosterRefreshes.push(`${line(node)} refetchInterval`);
    }
    // A registry hook's `refetch`: `live.refetch()`, or `refetch` taken out of what it hands back.
    if (
      ts.isPropertyAccessExpression(node) &&
      node.name.text === "refetch" &&
      names(node.expression, aliases).roster
    ) {
      rosterRefreshes.push(`${line(node)} refetch`);
    }
    if (
      ts.isBindingElement(node) &&
      (node.propertyName ?? node.name).getText(file) === "refetch" &&
      ts.isObjectBindingPattern(node.parent) &&
      ts.isVariableDeclaration(node.parent.parent) &&
      node.parent.parent.initializer !== undefined &&
      names(node.parent.parent.initializer, aliases).roster
    ) {
      rosterRefreshes.push(`${line(node)} refetch`);
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return {
    ...whole,
    countTimers,
    forms,
    listRefreshes,
    polls,
    rosterReads,
    rosterRefreshes,
    routeReads,
  };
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

/** The files that read the roster, by their path from `web/src`. */
const ROSTER_FILES = [...REACH].filter(([, reach]) => reach.roster).map(([path]) => path);

test("every file that reads the agents roster is a row of the roster's table, and every row is one", () => {
  expect({
    unlisted: ROSTER_FILES.filter((path) => !Object.hasOwn(ROSTER_READERS, path)),
    stale: Object.keys(ROSTER_READERS).filter((path) => !ROSTER_FILES.includes(path)),
  }).toEqual({ unlisted: [], stale: [] });
});

test("each roster reader holds the roster in the form its row names, `seen` only where it draws a seen value", () => {
  const forms = (path: string) => [...(REACH.get(path)?.forms ?? [])].sort();
  const held = Object.fromEntries(
    Object.entries(ROSTER_READERS).flatMap(([path, row]) =>
      "forms" in row ? [[path, forms(path)]] : []
    )
  );
  const named = Object.fromEntries(
    Object.entries(ROSTER_READERS).flatMap(([path, row]) =>
      "forms" in row ? [[path, [...row.forms].sort()]] : []
    )
  );
  expect(held).toEqual(named);
});

test("only the registry reads the roster's routes, and nothing asks a roster read again", () => {
  const reads = [...REACH].flatMap(([path, reach]) => {
    const row = ROSTER_READERS[path];
    return row !== undefined && "role" in row && row.role === "fallback" ? [] : reach.rosterReads;
  });
  const fallbacks = Object.entries(ROSTER_READERS)
    .filter(([, row]) => "role" in row && row.role === "fallback")
    .map(([path]) => [path, (REACH.get(path)?.rosterReads ?? []).length > 0]);
  expect({
    reads,
    fallbacks,
    refreshes: [...REACH.values()].flatMap((reach) => reach.rosterRefreshes),
  }).toEqual({
    reads: [],
    fallbacks: [["features/refs/agent-registry.ts", true]],
    refreshes: [],
  });
});

test("no production file names the registry's poll or the credential requests' poll", () => {
  expect([...REACH.values()].flatMap((reach) => reach.polls)).toEqual([]);
});
