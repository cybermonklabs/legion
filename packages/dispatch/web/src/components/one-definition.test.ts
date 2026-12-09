import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { flexRender as libraryFlexRender } from "@tanstack/react-table";

import { stripComments } from "../__tests__/strip-comments";
import { CONTROL } from "./control-names";
import { flexRender } from "./DataTable";

/**
 * One definition per control, and one owner for the page address (INFRA-3135).
 *
 * Every search box, panel, menu, column filter, selection bar, table and pager a Dispatch page
 * draws is a component of this directory, named once in `control-names.ts`; and the address
 * those pages read and write is `lib/page-address.ts`'s alone. Both rules hold only for as long
 * as the NEXT page follows them, and a page that writes a box, a `<table>` or a
 * `useSearchParams` of its own compiles, passes its own tests and looks right on the screen.
 * This is the test that refuses it. In every file under `features/` it refuses a search box of
 * the page's own (`type="search"`, `role="searchbox"`, or a raw input marked as a list filter),
 * a `<table>`, a panel opened through `AnchoredPanel` rather than through `PanelTrigger`,
 * `DisplayMenu` or `MultiSelect`, a `data-control` written by hand, a chip of the page's own (a
 * `<button>` drawn `rounded-full` with `aria-pressed`), a menu of radio or check items or a
 * radio group of the page's own (`menuitemradio`, `menuitemcheckbox`, `radiogroup`), and a value
 * import of the table library (`SHARED_MARKS`, `tableImportRefusals`). Every feature also builds
 * query parameters through `URLSearchParams` or `URL`, not by joining strings
 * (`HAND_JOINED_QUERY`); exact API request URLs are outside that rule. In the nine features
 * whose address that module owns (`ADDRESS_FEATURES`) it refuses every read and write of the
 * address that goes round it - the router's hooks, a hand-built query, a `navigate` or a
 * `<Link>` to a query of the page's own, the browser's own location and history - and the
 * router's own `<Navigate>` redirect (`ADDRESS_MARKS`).
 *
 * Its control and page-address scans carry no allow-list of files, deliberately: a mark they
 * find is a mark to take out, and a control a page genuinely lacks is a control to add here,
 * where every page gets it. They name one exception, one element: the chip mark leaves the
 * contents panel's Focus branch switch alone (`features/issue-page/IssueContents.tsx`), a switch
 * with a knob and not a chip, by the exact text that singles that element out
 * (`CHIP_EXCEPTIONS`). The query check names the exact API request URLs it leaves alone
 * (`API_QUERY_EXCEPTIONS`). Comments are stripped first (`__tests__/strip-comments.ts`, which
 * leaves a `/*` or a `//` inside a string, a template or a regular expression where it is) so this
 * file and the pages it scans can both describe the marks in prose without being refused for it.
 * Each mark is then matched against the whole file rather than a line at a time, because the
 * formatter breaks a long construct across lines: a long `<table` sits alone at the end of its
 * line, and a `navigate({` has its `search:` on a line below.
 */

const FEATURES_ROOT = join(import.meta.dir, "..", "features");

/** One element a mark leaves alone: its file, the exact text that singles it out, and why. */
interface MarkException {
  readonly file: string;
  readonly text: string;
  readonly reason: string;
}

/** One mark: what it matches, and what the failure says. */
interface Mark {
  /** What was found, and what to draw instead. */
  readonly what: string;
  /** Matched against the whole stripped file, so a `\s` in it spans the formatter's line breaks;
   *  each match is reported at the line it starts on. */
  readonly pattern: RegExp;
  /** The elements the mark leaves alone (`markScan`). */
  readonly exceptions?: readonly MarkException[];
}

// Stop at the end of the element's opening tag, but not at an arrow in a callback or a `>` in
// a quoted prop. The mark must not read an attribute on the next element as the element's.
const TAG_ATTRIBUTES = String.raw`(?:[^<>"'\x60]|=>|"[^"]*"|'[^']*'|\x60[^\x60]*\x60)*?`;
const NON_TEXT_TYPE = String.raw`\s+type\s*=\s*(?:\{\s*)?["'\x60](?:button|checkbox|color|file|hidden|image|radio|range|reset|submit)["'\x60]`;

// `rounded-full` as a class of the tag: inside a quoted string or a template literal, or where a
// template literal nested in another's `${…}` leaves it between two of the template literals
// `TAG_ATTRIBUTES` reads them as.
const PILL_CLASS = String.raw`(?:"[^"]*?(?<![\w-])rounded-full(?![\w-])[^"]*"|'[^']*?(?<![\w-])rounded-full(?![\w-])[^']*'|\x60[^\x60]*?(?<![\w-])rounded-full(?![\w-])[^\x60]*\x60|(?<![\w-])rounded-full(?![\w-]))`;

/** The elements the chip mark leaves alone, and why each is no chip. */
const CHIP_EXCEPTIONS = [
  {
    file: "features/issue-page/IssueContents.tsx",
    text: "aria-pressed={focusBranch}",
    reason: "The contents panel's Focus branch switch is a switch with a knob, not a chip.",
  },
] as const;

/** A chip a page builds for itself: a `<button>` whose opening tag, read as the list filter's
 *  `<input>`'s is (`TAG_ATTRIBUTES`), holds `rounded-full` and `aria-pressed`. */
const HAND_BUILT_CHIP: Mark = {
  what: "writes a chip of its own (a `<button>` with `rounded-full` and `aria-pressed`) — draw `components/Chip.tsx`",
  pattern: new RegExp(
    String.raw`<button(?=\s|/?>)(?=${TAG_ATTRIBUTES}\saria-pressed(?![\w-]))(?=${TAG_ATTRIBUTES}${PILL_CLASS})`
  ),
  exceptions: CHIP_EXCEPTIONS,
};

/** A menu of radio or check items, or a radio group, a page builds for itself: the name of one of
 *  those roles anywhere in its code - a `role` attribute, a selector, a role read - since a page
 *  names the role only to draw or find such a menu. The shared menu draws native radios, which
 *  carry no such role, so no page needs the name, and the mark has no exception. */
const HAND_BUILT_CHOICE_MENU: Mark = {
  what: "writes a menu of radio or check items, or a radio group, of its own (`menuitemradio`, `menuitemcheckbox`, `radiogroup`) — draw `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`",
  pattern: /(?<![\w-])(?:menuitemradio|menuitemcheckbox|radiogroup)(?![\w-])/,
};

/** The marks no page under `features/` may carry, whatever it is. */
const SHARED_MARKS: readonly Mark[] = [
  {
    what: 'writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`',
    pattern: /type\s*[:=]\s*(?:\{\s*)?["'`]search["'`]|role=(?:\{\s*)?["'`]searchbox["'`]/,
  },
  {
    what: "writes a list filter of its own — draw `components/SearchBox.tsx` or `components/MultiSelect.tsx`",
    // Treat aria-controls on a text-taking input as a filter mark even if another component
    // renders the list. A checkbox or another non-text input can control something else.
    pattern: new RegExp(
      String.raw`<input(?=\s|/?>)(?:${TAG_ATTRIBUTES}\s+(?:role\s*=\s*(?:\{\s*)?["'\x60]combobox["'\x60]|aria-autocomplete\s*=)|(?!${TAG_ATTRIBUTES}${NON_TEXT_TYPE})${TAG_ATTRIBUTES}\s+aria-controls\s*=)`
    ),
  },
  HAND_BUILT_CHIP,
  HAND_BUILT_CHOICE_MENU,
  {
    what: "writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`",
    pattern:
      /<table(?![\w-])|\bcreateElement\(\s*["'`]table["'`]|role=(?:\{\s*)?["'`](?:table|grid)["'`]/,
  },
  {
    what: "writes a `data-control` attribute by hand — a page draws the control, which carries its own name from `components/control-names.ts`",
    pattern: /data-control|\bdataset(?:\.control\b|\[["']control["']\])/,
  },
  {
    what: "imports `components/AnchoredPanel` — open a panel through `components/PanelTrigger.tsx`, `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`",
    pattern: /components\/AnchoredPanel(?:\.js)?["']/,
  },
];

/** The exact request URL expressions the mark sees that do not build app addresses. */
const API_QUERY_EXCEPTIONS = [
  {
    file: "features/artifacts/ArtifactHeader.tsx",
    text: `\`\${url}?download=true\``,
    reason: "The artifact version download requests the Dispatch API, not a page.",
  },
  {
    file: "features/issue/GitHubLink.tsx",
    text: `api.githubRest(\`\${path}\${separator}per_page=\${pageSize}&page=\${page}\`)`,
    reason: "The pagination parameters belong to a GitHub API request, not a page.",
  },
  {
    file: "features/issue/GitHubLink.tsx",
    text: `\`\${repositoryPath}/actions/runs?head_sha=\${headSHA}\``,
    reason: "The workflow runs path is a GitHub API request URL, not a page.",
  },
] as const;

const HAND_JOINED_QUERY: Mark = {
  what: "writes a query parameter by hand — use `lib/page-address.ts`'s `copyAddress` and `addressPath`, or `URL`",
  // A query separator can start a string, follow a path literal, or follow a template
  // interpolation with or without a path suffix. The separator and the parameter name can
  // each be supplied by an interpolation.
  pattern:
    /(?:(?:["'`](?:(?:https?:\/\/|\/)[\w./~%:-]*)?|\}[\w./~%:-]*)[?&](?:[\w.-]+|\$\{[^}\n]+\})|\}\$\{[^}\n]+\}[\w.-]*)=/,
  exceptions: API_QUERY_EXCEPTIONS,
};

/** The line, counted from 1, where each match starts in the stripped source. */
function matchingLines(code: string, pattern: RegExp): number[] {
  return Array.from(
    code.matchAll(new RegExp(pattern.source, `${pattern.flags}g`)),
    ({ index }) => code.slice(0, index).split("\n").length
  );
}

/** The lines `mark` matches in `code` of `relativePath`, each of the mark's exceptions in that
 *  file blanked out first, every character but a line break a space, so the matches that remain
 *  keep their lines; and a refusal of each exception whose text is gone, or whose element the
 *  mark no longer finds, with its reason. */
function markScan(
  relativePath: string,
  code: string,
  mark: Mark
): { readonly lines: readonly number[]; readonly stale: readonly string[] } {
  const stale: string[] = [];
  let lines = matchingLines(code, mark.pattern);
  for (const { file, text, reason } of mark.exceptions ?? []) {
    if (file !== relativePath) continue;
    const blanked = code.replace(text, text.replace(/[^\n]/g, " "));
    const remaining = matchingLines(blanked, mark.pattern);
    if (remaining.length === lines.length) {
      stale.push(`${file} no longer needs the exception for ${text}. ${reason}`);
      continue;
    }
    code = blanked;
    lines = remaining;
  }
  return { lines, stale };
}

function handJoinedQueryRefusals(relativePath: string, code: string): string[] {
  const { lines, stale } = markScan(relativePath, code, HAND_JOINED_QUERY);
  return [...stale, ...lines.map((line) => `${relativePath}:${line} ${HAND_JOINED_QUERY.what}`)];
}

/** The feature directories whose whole address is `lib/page-address.ts`'s: the pages this change
 *  moved onto it. A feature outside this list still owns its own route reading. */
const ADDRESS_FEATURES = [
  "agents",
  "architecture",
  "artifacts",
  "delivery",
  "inbox",
  "issues-list",
  "priorities",
  "project",
  "search",
];

/** The marks only those nine carry: a direct read or write of the page address, by the names
 *  the pages used before one module owned it, and the hooks and the redirect the router offers. */
const ADDRESS_MARKS: readonly Mark[] = [
  {
    what: "reads the address directly (`useSearchParams`) — read it through `lib/page-address.ts`",
    pattern: /\buseSearchParams\b/,
  },
  {
    what: "reads the address directly (`useCappedSearchParam`) — `lib/page-address.ts`'s `useCappedAddressParam`",
    pattern: /\buseCappedSearchParam\b/,
  },
  {
    what: "reads the address directly (`useRepeatableSearchParams`) — `lib/page-address.ts`'s `useRepeatableAddressParams`",
    pattern: /\buseRepeatableSearchParams\b/,
  },
  {
    what: "writes the address directly (`useSearchParamsUpdate`) — `lib/page-address.ts`'s `useAddressUpdate`",
    pattern: /\buseSearchParamsUpdate\b/,
  },
  {
    what: "reads the router's location (`useLocation`) — `lib/page-address.ts`'s `usePageAddress` hands back the `pathname` and `search` a route parser takes, and `useNavigationState` what a navigation carried",
    pattern: /\buseLocation\b/,
  },
  {
    what: "builds the address directly (`new URLSearchParams`) — `lib/page-address.ts`'s `copyAddress`",
    pattern: /new (?:window\.|globalThis\.)?URLSearchParams\b/,
  },
  {
    what: "navigates with a query of its own — `lib/page-address.ts`'s `useAddressNavigate`",
    // A path holding `?`, or an object naming `search` among its own keys: the lookbehind takes
    // `search` only where a key can stand, so `state: search` and `hash: x.search` are values
    // and not a query. A key of an object nested in it is not the query either, and a
    // template's `${…}` inside it is skipped whole.
    pattern: /navigate\(\s*(?:["'`][^"'`]*\?|\{(?:[^{}]|\{[^{}]*\})*?(?<=[{,]\s*)search\s*[:,}])/,
  },
  {
    what: "builds a link's query by hand (a `<Link>` to a query) — `lib/page-address.ts`'s `copyAddress` and `addressPath`",
    // A `<Link>` or `<NavLink>` whose `to` is a query string, a template query, or an object
    // naming `search`: the router's own link carrying an address the page joined for itself.
    pattern: /<(?:Link|NavLink)\b[^>]*\bto=(?:["'`]\?|\{\s*`\?|\{\{\s*search\b)/,
  },
  {
    what: "redirects with the router's own `<Navigate>` — `lib/page-address.ts`'s `AddressRedirect`",
    pattern:
      /<Navigate\b|\bNavigate\s+as\s+\w|<[A-Za-z_$][\w$]*\.Navigate\b|\bcreateElement\(\s*Navigate\b/,
  },
  {
    what: "reads or writes the address through the browser's own location (`window.location`) — `lib/page-address.ts`'s `usePageAddress` to read it, `useAddressUpdate` or `useAddressNavigate` to write it",
    // `self`, `top` and `parent` name this window as `window` does; each is matched only as a
    // name of its own, so an object's own `parent.location` is not one.
    pattern:
      /(?:\b(?:window|document|globalThis)|(?<![\w$.])(?:self|top|parent))(?:\??\.(?:self|top|parent))?(?:\??\.location\b|\[["']location["']\])|\bdocument\.URL\b/,
  },
  {
    what: "reads the browser's own location through the bare global (`location.search`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's",
    pattern: /(?<![\w$.])location(?:\??\.[A-Za-z_$]|!\.[A-Za-z_$]|\[["'])/,
  },
  {
    what: "takes the browser's own location whole (`const { search } = location`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's",
    // The global bound to a name or destructured, which reads the address just as `location.x`
    // does: the `=` is an assignment or a default, never a comparison (`==`, `===`, `!==`), and
    // `location` is taken whole, not through a member (`location!.x`, `location["x"]`), which the
    // bare-global mark above answers.
    pattern: /(?<![=!<>])=\s*location\s*(?![\w$.?(![])/,
  },
  {
    what: "writes the address through the browser's own history (`history.pushState` / `history.replaceState`), behind the router's back — `lib/page-address.ts`'s `useAddressUpdate` or `useAddressNavigate`",
    pattern:
      /\bhistory(?:\??\.(?:pushState|replaceState)\b|\[["'](?:pushState|replaceState)["']\])/,
  },
];

/** The table library's module specifiers: its main package, any subpath of it, and the core
 *  package, each of which a page reaches as a value only through `components/DataTable.tsx`. */
const TABLE_MODULE = /["'`]@tanstack\/(?:react-table(?:\/[^"'`]*)?|table-core)["'`]/g;

/**
 * `components/DataTable.tsx` is the web app's one TanStack table, and it re-exports `flexRender`
 * so a page that draws its own rows never reaches the library as a value. A page may still name
 * the library's types - a `ColumnDef`, a `Row`, a `SortingState` - and the project List augments
 * its column `meta` through `declare module`, which has to sit beside the columns it describes:
 * that `declare module` is allowed when it adds the `ColumnMeta` interface and nothing else.
 *
 * A statement is read whole, from where it starts to the specifier it ends at. It starts at its
 * own `import`, `export` or `declare`, or after the `;` that ends the statement before it,
 * whichever comes later. So a multi-line `import type { … } from "@tanstack/react-table"` is
 * read as the one `import type` it is rather than as the bare `}` on the line the specifier sits
 * on, and an `export { … } from "@tanstack/react-table"` after it is read as the re-export it is
 * rather than as the tail of that `import type`. A re-export of the library's types,
 * `export type { … }`, names types as an `import type` does.
 */
function tableImportRefusals(relativePath: string, source: string): string[] {
  const refused: string[] = [];
  TABLE_MODULE.lastIndex = 0;
  for (let match = TABLE_MODULE.exec(source); match !== null; match = TABLE_MODULE.exec(source)) {
    const specifier = match[0];
    const at = match.index;
    const before = source.slice(0, at);
    const keyword = /\b(?:import|export|declare)\b/g;
    let start = before.lastIndexOf(";") + 1;
    for (let found = keyword.exec(before); found !== null; found = keyword.exec(before)) {
      start = Math.max(start, found.index);
    }
    const statement = source.slice(start, at + specifier.length).trimStart();
    const module = specifier.slice(1, -1);
    const declared = new RegExp(
      `^declare\\s+module\\s+["'\`]${module.replace(/[.*+?^${}()|[\]\\/-]/g, "\\$&")}["'\`]$`
    );
    const statementStart = at + specifier.length - statement.length;
    const line = source.slice(0, statementStart).split("\n").length;
    if (declared.test(statement)) {
      if (!addsColumnMetaAlone(source.slice(at + specifier.length))) {
        refused.push(
          `${relativePath}:${line} declares \`${module}\` with more than the one \`ColumnMeta\` it may add — the one table is \`components/DataTable.tsx\`, which re-exports \`flexRender\``
        );
      }
    } else if (!/^(?:import|export)\s+type\b/.test(statement)) {
      refused.push(
        `${relativePath}:${line} imports \`${module}\` as a value — the one table is \`components/DataTable.tsx\`, which re-exports \`flexRender\``
      );
    }
  }
  TABLE_MODULE.lastIndex = 0;
  return refused;
}

/** The text from `open` (an index of `{`) to the `}` that closes it, both included; the rest of
 *  `text` where it never closes. The text is stripped of comments already. */
function braced(text: string, open: number): string {
  let depth = 0;
  for (let index = open; index < text.length; index++) {
    if (text[index] === "{") depth++;
    else if (text[index] === "}" && --depth === 0) return text.slice(open, index + 1);
  }
  return text.slice(open);
}

/** Whether the body of a `declare module` block, read from just after its specifier, holds the
 *  one `interface ColumnMeta<…> { … }` and nothing else. */
function addsColumnMetaAlone(afterSpecifier: string): boolean {
  const open = afterSpecifier.indexOf("{");
  if (open === -1 || afterSpecifier.slice(0, open).trim() !== "") return false;
  const body = braced(afterSpecifier, open).slice(1, -1);
  const meta = /^\s*interface\s+ColumnMeta\s*<[^{}]*>\s*/.exec(body);
  if (meta === null) return false;
  const rest = body.slice(meta[0].length);
  if (!rest.startsWith("{")) return false;
  return rest.slice(braced(rest, 0).length).trim() === "";
}

function collectFeatureFiles(dir: string): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const entryPath = join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...collectFeatureFiles(entryPath));
      continue;
    }
    const isSource = entry.name.endsWith(".ts") || entry.name.endsWith(".tsx");
    const isUnitTest = entry.name.endsWith(".test.ts") || entry.name.endsWith(".test.tsx");
    if (isSource && !isUnitTest) {
      files.push(entryPath);
    }
  }
  return files;
}

const FEATURE_FILES = collectFeatureFiles(FEATURES_ROOT).map(
  (file) => [join("features", file.slice(FEATURES_ROOT.length + 1)), file] as const
);

/** Each feature file's text with its comments stripped, by its path under `web/src`: read from
 *  disk and stripped once, for every scan below that reads it. */
const featureCode = new Map<string, string>();

function codeOf(relativePath: string, file: string): string {
  let code = featureCode.get(relativePath);
  if (code === undefined) {
    code = stripComments(readFileSync(file, "utf8"), relativePath);
    featureCode.set(relativePath, code);
  }
  return code;
}

/** Every refusal one file earns, each naming the file, the line and what was found there.
 *  `source` is the file as it stands on disk; its comments are stripped here. */
function refusals(relativePath: string, source: string): string[] {
  return codeRefusals(relativePath, stripComments(source, relativePath));
}

/** `refusals` of a file's text whose comments are stripped already. */
function codeRefusals(relativePath: string, code: string): string[] {
  const marks = ADDRESS_FEATURES.some((feature) => relativePath.startsWith(`features/${feature}/`))
    ? [...SHARED_MARKS, ...ADDRESS_MARKS]
    : SHARED_MARKS;
  const scans = marks.map((mark) => ({ mark, ...markScan(relativePath, code, mark) }));
  const found = scans
    .flatMap(({ lines, mark: { what } }) => lines.map((line) => ({ line, what })))
    .sort((left, right) => left.line - right.line)
    .map(({ line, what }) => `${relativePath}:${line} ${what}`);
  return [
    ...scans.flatMap(({ stale }) => stale),
    ...found,
    ...tableImportRefusals(relativePath, code),
  ];
}

describe("no page builds a control or an address of its own", () => {
  test("scans every source file under features/", () => {
    // A guard on the walk itself: a collection that collapsed to nothing would let every check
    // below pass while covering no page at all.
    expect(FEATURE_FILES.length).toBeGreaterThan(200);
  });

  test("a query parameter written by hand into an address of the app is refused in every directory under features/", () => {
    const probePath = "features/refs/probe-query.ts";
    for (const source of [
      `\`\${artifact}?v=\${route.version}\``,
      `\`\${buildIssuePath({\n  kind: "artifact",\n})}&ask=\${id}\``,
      `\`\${path}&ask=\${id}\``,
      `\`\${path}?\${kind}=\${id}\``,
      `\`\${search.length > 1 ? \`\${search}&\` : "?"}\${PARAMETER}=\${NEW_PAGE}\``,
      `\`?component=\${id}\``,
      `\`/issues/\${key}/artifacts/spec?v=2\``,
      '"/issues/CORE-1/spec?comment=one"',
      'path +\n  "&comment=" + id',
      'const search = "?comment=" + id;',
      "const suffix = '&ask=' + id;",
      'to={{ pathname: p, search: "?ask=" + id }}',
      `to={\`/files/\${name}.md?v=2\`}`,
    ]) {
      expect(handJoinedQueryRefusals(probePath, source), source).toHaveLength(1);
    }
    for (const source of [
      "addressPath(artifact, new URLSearchParams({ v: String(route.version) }))",
      'const query = copyAddress();\nquery.set("ask", id);\naddressPath(path, query);',
      'const url = new URL(path, origin);\nurl.searchParams.set("ask", id);',
      `// Do not write \`\${path}&ask=\${id}\`.`,
    ]) {
      expect(handJoinedQueryRefusals(probePath, stripComments(source, probePath))).toEqual([]);
    }

    // Every file of `FEATURE_FILES`, fixtures the file walk treats as source included: no feature
    // is exempt from this rule.
    const refused = FEATURE_FILES.flatMap(([relativePath, file]) =>
      handJoinedQueryRefusals(relativePath, codeOf(relativePath, file))
    );
    expect(refused).toEqual([]);
  });

  // Each exception names a file the walk scans, so a stale one there is refused.
  test("every mark's exceptions name files the walk scans", () => {
    const walked = new Set(FEATURE_FILES.map(([relativePath]) => relativePath));
    const missing = [HAND_JOINED_QUERY, ...SHARED_MARKS, ...ADDRESS_MARKS]
      .flatMap((mark) => mark.exceptions ?? [])
      .filter((exception) => !walked.has(exception.file));
    expect(missing).toEqual([]);
  });

  test("a page of the eight that redirects with `<Navigate>` is sent to `AddressRedirect`", () => {
    const source = [
      'import { Navigate } from "react-router-dom";',
      "",
      'export const Gone = () => <Navigate replace to="/x" />;',
    ].join("\n");
    expect(refusals("features/project/Gone.tsx", source)).toEqual([
      "features/project/Gone.tsx:3 redirects with the router's own `<Navigate>` — `lib/page-address.ts`'s `AddressRedirect`",
    ]);
    // The redirect the eight draw instead, and a feature outside them, are both left alone.
    expect(refusals("features/project/Gone.tsx", '<AddressRedirect to="/x" />')).toEqual([]);
    expect(refusals("features/refs/Gone.tsx", source)).toEqual([]);
  });

  // Each form below is one the formatter or an ordinary page writes, and the guard has to read
  // through it: a construct broken across lines, a second spelling of a mark, the browser's
  // bare `location`, a re-export after an `import type`, and a `/*` inside a string.

  test.each(["", '\n    type="text"', "\n    type={'url'}"])(
    "a list filter using aria-controls is refused, with type prop %p",
    (type) => {
      const source = `export const Probe = () => <>
  <input
    onChange={(event) => filter(event.currentTarget.value)}
    aria-controls={listId}${type}
  />
  <div id={listId} role="listbox" />
</>;`;
      expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([
        "features/issue-page/Probe.tsx:2 writes a list filter of its own — draw `components/SearchBox.tsx` or `components/MultiSelect.tsx`",
      ]);
    }
  );

  test.each(['role={"combobox"}', 'aria-autocomplete="list"'])(
    "a raw input with %s is refused even without aria-controls",
    (attribute) => {
      expect(refusals("features/issue-page/Probe.tsx", `<input ${attribute} />`)).toEqual([
        "features/issue-page/Probe.tsx:1 writes a list filter of its own — draw `components/SearchBox.tsx` or `components/MultiSelect.tsx`",
      ]);
    }
  );

  test("plain text fields, non-text inputs, and shared controls are left alone", () => {
    const source = `export const Probe = () => <>
  <input aria-label="Title" />
  <input aria-controls="more" type="checkbox" />
  <SearchBox combobox={{ controls: listId, expanded: true }} />
  <div id={listId} role="listbox" />
</>;`;
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  // A chip a page builds for itself, its tag read as the list filter's is: `rounded-full` sits in
  // a class string, which may be a template literal holding another, and the tag ends at its
  // first `>`, so an arrow in a prop before the class is read past.
  test.each([
    ["a quoted string", 'className="inline-flex rounded-full border px-2"'],
    ["a template literal", `className={\`inline-flex rounded-full border \${tone}\`}`],
    [
      "a template literal nested in another",
      `className={\`inline-flex border \${on ? \`rounded-full \${tone}\` : ""}\`}`,
    ],
    [
      "a template literal after one nested in it",
      `className={\`\${on ? \`px-2\` : \`px-3\`} rounded-full border\`}`,
    ],
  ])(
    "a `<button>` with `aria-pressed` and `rounded-full` in %s is refused",
    (_where, className) => {
      const source = [
        "export const Probe = ({ on, tone }: { on: boolean; tone: string }) => (",
        "  <button",
        "    aria-pressed={on}",
        "    onClick={() => toggle(!on)}",
        `    ${className}`,
        '    type="button"',
        "  >",
        "    Mine",
        "  </button>",
        ");",
      ].join("\n");
      expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([
        `features/issue-page/Probe.tsx:2 ${HAND_BUILT_CHIP.what}`,
      ]);
    }
  );

  test("a pill with no `aria-pressed`, a toggle with no `rounded-full`, and a toggle holding a round knob are left alone", () => {
    const source = [
      "export const Probe = ({ on }: { on: boolean }) => (",
      "  <>",
      '    <button className="inline-flex rounded-full border" onClick={close} type="button">',
      "      Close",
      "    </button>",
      '    <button aria-pressed={on} className="rounded-md border px-2" onClick={toggle} type="button">',
      '      <span className="size-3 rounded-full" />',
      "      Mine",
      "    </button>",
      "  </>",
      ");",
    ].join("\n");
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  test("an `aria-pressed` on the next element is not read as the pill's", () => {
    const source = [
      "export const Probe = ({ on }: { on: boolean }) => (",
      "  <>",
      '    <button className="rounded-full border" onClick={() => close()} type="button">',
      "      Close",
      "    </button>",
      "    <span aria-pressed={on} />",
      "  </>",
      ");",
    ].join("\n");
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  test("the chip mark excepts the Focus branch switch alone, and refuses the exception once stale", () => {
    const [focusBranch] = CHIP_EXCEPTIONS;
    const stale = `${focusBranch.file} no longer needs the exception for ${focusBranch.text}. ${focusBranch.reason}`;
    // The switch gone, or drawn as no pill, leaves the exception nothing to except.
    expect(refusals(focusBranch.file, "export const Contents = () => null;")).toEqual([stale]);
    expect(
      refusals(
        focusBranch.file,
        `<button ${focusBranch.text} className="rounded-md" type="button" />`
      )
    ).toEqual([stale]);
    // The exception is the switch's element, not its file: a second pill toggle there is refused.
    const second = [
      `<button ${focusBranch.text} className="rounded-full" type="button" />`,
      '<button aria-pressed={on} className="rounded-full" type="button" />',
    ].join("\n");
    expect(refusals(focusBranch.file, second)).toEqual([
      `${focusBranch.file}:2 ${HAND_BUILT_CHIP.what}`,
    ]);
  });

  // A menu of radio or check items, or a radio group, a page builds for itself, named wherever
  // the page names the role: its items' `role`, a role written as an expression, the selector
  // that finds the checked item, and a role read off an element.
  test.each([
    ["a menu's radio items", '<button aria-checked={on} role="menuitemradio" type="button" />'],
    ["a menu's check items", '<button aria-checked={on} role={"menuitemcheckbox"} />'],
    ["a radio group", '<div aria-label="Views" role="radiogroup" />'],
    [
      "a selector of the checked item",
      `menu.querySelector('[role="menuitemradio"][aria-checked="true"]')?.focus();`,
    ],
    ["a role read", 'const group = element.getAttribute("role") === "radiogroup";'],
  ])("%s is refused", (_what, line) => {
    const source = ["export const Probe = ({ on }: { on: boolean }) => (", `  ${line}`, ");"].join(
      "\n"
    );
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([
      `features/issue-page/Probe.tsx:2 ${HAND_BUILT_CHOICE_MENU.what}`,
    ]);
  });

  test("a menu of plain items and the shared menu's radios are left alone", () => {
    const source = [
      "export const Probe = () => (",
      "  <>",
      '    <div role="menu">',
      '      <button role="menuitem" type="button">Add</button>',
      "    </div>",
      '    <DisplayMenu label="View" onOpenChange={setOpen} open={open} sections={sections} />',
      "  </>",
      ");",
    ].join("\n");
    expect(refusals("features/issue-page/Probe.tsx", source)).toEqual([]);
  });

  test("a `<table` the formatter leaves alone at the end of its line is refused", () => {
    const source = [
      "export const Probe = () => (",
      "  <table",
      '    aria-label="A table whose attributes are long enough to go one to a line"',
      '    className="w-full"',
      "  >",
      "    <tbody />",
      "  </table>",
      ");",
    ].join("\n");
    expect(refusals("features/inbox/Probe.tsx", source)).toEqual([
      "features/inbox/Probe.tsx:2 writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`",
    ]);
  });

  test("a `navigate({` whose `search` is on a later line is refused", () => {
    const source = [
      "export function useOpenBugs(navigate: (to: { pathname: string; search: string }) => void) {",
      "  return () =>",
      "    navigate({",
      '      pathname: "/projects/CORE/issues",',
      '      search: "?label=bug",',
      "    });",
      "}",
    ].join("\n");
    expect(refusals("features/project/open-bugs.ts", source)).toEqual([
      "features/project/open-bugs.ts:3 navigates with a query of its own — `lib/page-address.ts`'s `useAddressNavigate`",
    ]);
    // The key written short is the same query, and a nested object's `search` or a `/search`
    // path is not one.
    expect(refusals("features/project/open-bugs.ts", "navigate({ pathname, search });")).toEqual([
      "features/project/open-bugs.ts:1 navigates with a query of its own — `lib/page-address.ts`'s `useAddressNavigate`",
    ]);
    expect(
      refusals(
        "features/project/open-bugs.ts",
        `navigate({ pathname: \`/search/\${key}\`, state: { search: "x" } });`
      )
    ).toEqual([]);
  });

  test("a `navigate({` whose `search` is a value rather than a key is left alone", () => {
    // `state: search` carries the page's own text into the next page's router state, and
    // `hash: x.search` is a fragment read off an object: neither names a query of its own.
    expect(
      refusals("features/project/open-bugs.ts", "navigate({ pathname, state: search });")
    ).toEqual([]);
    expect(
      refusals("features/project/open-bugs.ts", "navigate({ pathname: p, hash: x.search });")
    ).toEqual([]);
    // The key itself is still refused, however the formatter spaced it.
    expect(
      refusals("features/project/open-bugs.ts", "navigate({\n  pathname,\n  search: query,\n});")
    ).toEqual([
      "features/project/open-bugs.ts:1 navigates with a query of its own — `lib/page-address.ts`'s `useAddressNavigate`",
    ]);
  });

  test("a page of the eight that reads `self`, `top` or `parent` `.location` is refused", () => {
    const what =
      "reads or writes the address through the browser's own location (`window.location`) — `lib/page-address.ts`'s `usePageAddress` to read it, `useAddressUpdate` or `useAddressNavigate` to write it";
    for (const name of ["self", "top", "parent"]) {
      expect(
        refusals("features/inbox/probe-query.ts", `export const q = ${name}.location.search;`)
      ).toEqual([`features/inbox/probe-query.ts:1 ${what}`]);
    }
    // A `parent` of something else is that object's own field, not this window.
    expect(
      refusals("features/inbox/probe-query.ts", "export const q = node.parent.location;")
    ).toEqual([]);
  });

  test("a page of the eight that takes the bare global `location` whole is refused", () => {
    const what =
      "takes the browser's own location whole (`const { search } = location`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's";
    expect(
      refusals("features/inbox/probe-query.ts", "const { search } = location;\nexport { search };")
    ).toEqual([`features/inbox/probe-query.ts:1 ${what}`]);
    expect(refusals("features/inbox/probe-query.ts", "export const here = location;")).toEqual([
      `features/inbox/probe-query.ts:1 ${what}`,
    ]);
    // A read through the global is the other mark's, reported once; the page address under a
    // name of its own, a comparison against the global and a feature outside the eight are
    // left alone.
    expect(refusals("features/inbox/probe-query.ts", "export const q = location.search;")).toEqual([
      "features/inbox/probe-query.ts:1 reads the browser's own location through the bare global (`location.search`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's",
    ]);
    expect(
      refusals("features/inbox/probe-query.ts", "const { search } = usePageAddress();")
    ).toEqual([]);
    expect(refusals("features/refs/probe-query.ts", "export const here = location;")).toEqual([]);
  });

  test('a search box spelled `type={"search"}` is refused', () => {
    const source = 'export const Probe = () => <input aria-label="Search" type={"search"} />;';
    expect(refusals("features/inbox/Probe.tsx", source)).toEqual([
      'features/inbox/Probe.tsx:1 writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`',
    ]);
  });

  test("a page of the eight that reads the bare global `location.search` is refused", () => {
    const source = [
      "export function probeQuery(): string {",
      "  return location.search;",
      "}",
    ].join("\n");
    expect(refusals("features/inbox/probe-query.ts", source)).toEqual([
      "features/inbox/probe-query.ts:2 reads the browser's own location through the bare global (`location.search`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's",
    ]);
    // The page address under a name of its own, and a feature outside the eight, are left alone.
    const named = ["const address = usePageAddress();", "export const search = address.search;"];
    expect(refusals("features/inbox/probe-query.ts", named.join("\n"))).toEqual([]);
    expect(refusals("features/refs/probe-query.ts", source)).toEqual([]);
  });

  test("a value re-export of the table library after an `import type` is refused", () => {
    const source = [
      'import type { ColumnDef } from "@tanstack/react-table";',
      'export { useReactTable } from "@tanstack/react-table";',
    ].join("\n");
    expect(refusals("features/inbox/probe-table.ts", source)).toEqual([
      "features/inbox/probe-table.ts:2 imports `@tanstack/react-table` as a value — the one table is `components/DataTable.tsx`, which re-exports `flexRender`",
    ]);
    // A re-export of the library's types names types, as the `import type` does.
    const types = [
      'import type { ColumnDef } from "@tanstack/react-table";',
      'export type { Row } from "@tanstack/react-table";',
    ].join("\n");
    expect(refusals("features/inbox/probe-table.ts", types)).toEqual([]);
  });

  test('a box and a `<table` after `accept="image/*"` and before a doc comment are refused', () => {
    const source = [
      "export const Upload = () => (",
      "  <form>",
      '    <input accept="image/*" type="file" />',
      '    <input aria-label="Search" type="search" />',
      "    <table>",
      "      <tbody />",
      "    </table>",
      "  </form>",
      ");",
      "",
      "/** A later doc comment, whose close is where the old strip's comment ended. */",
      "export const after = 1;",
    ].join("\n");
    expect(refusals("features/inbox/Upload.tsx", source)).toEqual([
      'features/inbox/Upload.tsx:4 writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`',
      "features/inbox/Upload.tsx:5 writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`",
    ]);
  });

  // INFRA-3135's review round 1, follow-up F4 (class 11): each spelling the guard missed, beside
  // a spelling it already caught, refused now. No live file under `features/` carries any of these.
  test("the `<Navigate>` mark catches an aliased import, a member use and `createElement`", () => {
    const what =
      "redirects with the router's own `<Navigate>` — `lib/page-address.ts`'s `AddressRedirect`";
    for (const source of [
      'import { Navigate as Go } from "react-router-dom";',
      'export const Gone = () => <Router.Navigate replace to="/x" />;',
      'export const Gone = () => createElement(Navigate, { to: "/x" });',
    ]) {
      expect(refusals("features/inbox/Gone.tsx", source)).toEqual([
        `features/inbox/Gone.tsx:1 ${what}`,
      ]);
    }
  });

  test("the link-query mark catches a query string, a template query and a `search` object, on Link and NavLink", () => {
    const what =
      "builds a link's query by hand (a `<Link>` to a query) — `lib/page-address.ts`'s `copyAddress` and `addressPath`";
    for (const source of [
      'export const L = () => <Link to="?label=bug">Bugs</Link>;',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: this string is source the guard must refuse, not a template
      "export const L = () => <Link to={`?${query}`}>Bugs</Link>;",
      "export const L = () => <Link to={{ search: query }}>Bugs</Link>;",
      'export const L = () => <NavLink to="?label=bug">Bugs</NavLink>;',
    ]) {
      expect(refusals("features/inbox/Links.tsx", source)).toEqual([
        `features/inbox/Links.tsx:1 ${what}`,
      ]);
    }
    // A plain path, and a link outside the eight, are left alone.
    expect(refusals("features/inbox/Links.tsx", '<Link to="/issues/CORE-1">Open</Link>')).toEqual(
      []
    );
    expect(refusals("features/refs/Links.tsx", "<Link to={{ search: query }} />")).toEqual([]);
  });

  test("an Architecture page that reads `useSearchParams` or links to a query of its own is refused", () => {
    const source = [
      "export function Links() {",
      "  const [params] = useSearchParams();",
      "  return <Link to={{ search: query }} />;",
      "}",
    ].join("\n");
    expect(refusals("features/architecture/Links.tsx", source)).toEqual([
      "features/architecture/Links.tsx:2 reads the address directly (`useSearchParams`) — read it through `lib/page-address.ts`",
      "features/architecture/Links.tsx:3 builds a link's query by hand (a `<Link>` to a query) — `lib/page-address.ts`'s `copyAddress` and `addressPath`",
    ]);
  });

  test("the `new URLSearchParams` mark catches the window and globalThis globals", () => {
    const what =
      "builds the address directly (`new URLSearchParams`) — `lib/page-address.ts`'s `copyAddress`";
    for (const global of ["window", "globalThis"]) {
      expect(
        refusals("features/inbox/probe.ts", `export const p = new ${global}.URLSearchParams(x);`)
      ).toEqual([`features/inbox/probe.ts:1 ${what}`]);
    }
  });

  test("the `window.location` mark catches optional chaining, nested window names, the bracket form and `document.URL`", () => {
    const what =
      "reads or writes the address through the browser's own location (`window.location`) — `lib/page-address.ts`'s `usePageAddress` to read it, `useAddressUpdate` or `useAddressNavigate` to write it";
    for (const source of [
      "export const q = window?.location.search;",
      "export const q = window.top.location.search;",
      "export const q = window.parent.location.search;",
      "export const q = window.self.location.search;",
      'export const q = window["location"].search;',
      "export const q = document.URL;",
    ]) {
      expect(refusals("features/inbox/probe.ts", source)).toEqual([
        `features/inbox/probe.ts:1 ${what}`,
      ]);
    }
  });

  test("the bare `location` mark catches the non-null assertion and the bracket form", () => {
    const what =
      "reads the browser's own location through the bare global (`location.search`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's";
    for (const source of [
      "export const q = location!.search;",
      'export const q = location["search"];',
    ]) {
      expect(refusals("features/inbox/probe.ts", source)).toEqual([
        `features/inbox/probe.ts:1 ${what}`,
      ]);
    }
  });

  test("the history mark catches optional chaining and the bracket form", () => {
    const what =
      "writes the address through the browser's own history (`history.pushState` / `history.replaceState`), behind the router's back — `lib/page-address.ts`'s `useAddressUpdate` or `useAddressNavigate`";
    for (const source of [
      'history?.pushState(null, "", url);',
      'history["replaceState"](null, "", url);',
    ]) {
      expect(refusals("features/inbox/probe.ts", source)).toEqual([
        `features/inbox/probe.ts:1 ${what}`,
      ]);
    }
  });

  test('the search-box mark catches a spaced attribute, an object `type`, and `role="searchbox"`', () => {
    const what =
      'writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`';
    for (const source of [
      'export const B = () => <input type = "search" />;',
      'export const o = { type: "search" };',
      'export const B = () => <div role="searchbox" />;',
    ]) {
      expect(refusals("features/inbox/Box.tsx", source)).toEqual([
        `features/inbox/Box.tsx:1 ${what}`,
      ]);
    }
  });

  test('the table mark catches `createElement("table")` and a div table\'s role', () => {
    const what =
      "writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`";
    for (const source of [
      'export const T = () => createElement("table");',
      'export const T = () => <div role="table" />;',
      'export const T = () => <div role="grid" />;',
    ]) {
      expect(refusals("features/inbox/T.tsx", source)).toEqual([`features/inbox/T.tsx:1 ${what}`]);
    }
  });

  test("the `data-control` mark catches `dataset.control` and the bracket form", () => {
    const what =
      "writes a `data-control` attribute by hand — a page draws the control, which carries its own name from `components/control-names.ts`";
    for (const source of [
      "export const c = node.dataset.control;",
      'export const c = node.dataset["control"];',
    ]) {
      expect(refusals("features/inbox/probe.ts", source)).toEqual([
        `features/inbox/probe.ts:1 ${what}`,
      ]);
    }
    // A longer dataset key is not this one.
    expect(
      refusals("features/inbox/probe.ts", "export const r = node.dataset.controlRow;")
    ).toEqual([]);
  });

  test("the AnchoredPanel mark catches a `.js` specifier", () => {
    const what =
      "imports `components/AnchoredPanel` — open a panel through `components/PanelTrigger.tsx`, `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`";
    expect(
      refusals(
        "features/inbox/P.tsx",
        'import { AnchoredPanel } from "../../components/AnchoredPanel.js";'
      )
    ).toEqual([`features/inbox/P.tsx:1 ${what}`]);
  });

  test("a value import of the table core, or a subpath of the table library, is refused", () => {
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        'import { createTable } from "@tanstack/table-core";'
      )
    ).toEqual([
      "features/inbox/probe-table.ts:1 imports `@tanstack/table-core` as a value — the one table is `components/DataTable.tsx`, which re-exports `flexRender`",
    ]);
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        'import { useReactTable } from "@tanstack/react-table/build";'
      )
    ).toEqual([
      "features/inbox/probe-table.ts:1 imports `@tanstack/react-table/build` as a value — the one table is `components/DataTable.tsx`, which re-exports `flexRender`",
    ]);
    // A type-only import of the core is a page naming its types, left alone.
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        'import type { Table } from "@tanstack/table-core";'
      )
    ).toEqual([]);
  });

  test.each(FEATURE_FILES)("%s draws the shared controls", (relativePath, file) => {
    expect(codeRefusals(relativePath, codeOf(relativePath, file))).toEqual([]);
  });

  test("a `declare module` of the table library that adds anything but `ColumnMeta` is refused", () => {
    const declaring = (body: string) =>
      [
        'import type { RowData } from "@tanstack/react-table";',
        "",
        `declare module "@tanstack/react-table" {${body}}`,
      ].join("\n");
    const refusal =
      "features/inbox/probe-table.ts:3 declares `@tanstack/react-table` with more than the one `ColumnMeta` it may add — the one table is `components/DataTable.tsx`, which re-exports `flexRender`";
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        declaring("\n  interface TableMeta<TData extends RowData> {\n    rows: TData[];\n  }\n")
      )
    ).toEqual([refusal]);
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        declaring(
          "\n  interface ColumnMeta<TData extends RowData, TValue> {\n    show?: (value: TValue) => string;\n  }\n  export function useReactTable(): TData;\n"
        )
      )
    ).toEqual([refusal]);
    // The one augmentation a page may write: `ColumnMeta` alone, its body holding braces of its
    // own, as the project List's columns write it.
    expect(
      refusals(
        "features/inbox/probe-table.ts",
        declaring(
          "\n  interface ColumnMeta<TData extends RowData, TValue> {\n    show?: (value: string) => string;\n    order?: { first: TData; then: TValue };\n  }\n"
        )
      )
    ).toEqual([]);
  });

  test("the one `declare module` of the table library is the project List's, which adds `ColumnMeta`", () => {
    const declaring = FEATURE_FILES.filter(([relativePath, file]) =>
      /\bdeclare\s+module\s+["'`]@tanstack\//.test(codeOf(relativePath, file))
    ).map(([relativePath]) => relativePath);
    expect(declaring).toEqual(["features/project/issues-table-columns.tsx"]);
  });
});

describe("the shared controls are defined once, under components/", () => {
  test("Force start has one definition shared by both issue pages and the Issues list's rows", () => {
    const defines = /\b(?:function|const|let|class)\s+ForceStartControl\b/;
    const definedIn = FEATURE_FILES.filter(([relativePath, file]) =>
      defines.test(codeOf(relativePath, file))
    ).map(([relativePath]) => relativePath);
    expect(definedIn).toEqual(["features/issue/ForceStartControl.tsx"]);
    for (const host of [
      "features/issue/IssueHeader.tsx",
      "features/issue-page/IssueMargin.tsx",
      "features/project/issues-table-rows.tsx",
    ]) {
      const file = FEATURE_FILES.find(([relativePath]) => relativePath === host);
      expect(file).toBeDefined();
      if (file === undefined) throw new Error(`missing issue action host ${host}`);
      expect(codeOf(...file)).toMatch(/<ForceStartControl\b/);
    }
  });

  test("the one table re-exports the library's own `flexRender`, which a page draws its cells with", () => {
    expect(flexRender).toBe(libraryFlexRender);
  });

  /** Each shared control, by its component's name and the key of `CONTROL` that holds the
   *  `data-control` value it sets: the key in PascalCase is the component's name and its file's. */
  const SHARED_CONTROLS = Object.keys(CONTROL).map(
    (key) => [`${key.charAt(0).toUpperCase()}${key.slice(1)}`, key] as const
  );

  test.each(SHARED_CONTROLS)(
    "%s is exported from components/ and sets its own `data-control`, and no page defines one",
    (name, key) => {
      const source = stripComments(
        readFileSync(join(import.meta.dir, `${name}.tsx`), "utf8"),
        `components/${name}.tsx`
      );
      expect(source).toMatch(new RegExp(`\\bexport\\s+function\\s+${name}\\b`));
      expect(source).toMatch(new RegExp(`\\bCONTROL\\.${key}\\b`));
      const defines = new RegExp(`\\b(?:function|const|let|class)\\s+${name}\\b`);
      const definedIn = FEATURE_FILES.filter(([relativePath, file]) =>
        defines.test(codeOf(relativePath, file))
      ).map(([relativePath]) => relativePath);
      expect(definedIn).toEqual([]);
    }
  );
});
