import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { stripComments } from "../__tests__/strip-comments";
import { CONTROL } from "./control-names";

const FEATURES_ROOT = join(import.meta.dir, "..", "features");

interface MarkException {
  readonly file: string;
  readonly text: string;
  readonly reason: string;
}

interface Mark {
  readonly what: string;
  readonly pattern: RegExp;
  readonly exceptions?: readonly MarkException[];
}

const TAG_ATTRIBUTES = String.raw`(?:[^<>"'\x60]|=>|"[^"]*"|'[^']*'|\x60[^\x60]*\x60)*?`;
const NON_TEXT_TYPE = String.raw`\s+type\s*=\s*(?:\{\s*)?["'\x60](?:button|checkbox|color|file|hidden|image|radio|range|reset|submit)["'\x60]`;

const PILL_CLASS = String.raw`(?:"[^"]*?(?<![\w-])rounded-full(?![\w-])[^"]*"|'[^']*?(?<![\w-])rounded-full(?![\w-])[^']*'|\x60[^\x60]*?(?<![\w-])rounded-full(?![\w-])[^\x60]*\x60|(?<![\w-])rounded-full(?![\w-]))`;

const CHIP_EXCEPTIONS = [
  {
    file: "features/issue-page/IssueContents.tsx",
    text: "aria-pressed={focusBranch}",
    reason: "The contents panel's Focus branch switch is a switch with a knob, not a chip.",
  },
] as const;

const HAND_BUILT_CHIP: Mark = {
  what: "writes a chip of its own (a `<button>` with `rounded-full` and `aria-pressed`) — draw `components/Chip.tsx`",
  pattern: new RegExp(
    String.raw`<button(?=\s|/?>)(?=${TAG_ATTRIBUTES}\saria-pressed(?![\w-]))(?=${TAG_ATTRIBUTES}${PILL_CLASS})`
  ),
  exceptions: CHIP_EXCEPTIONS,
};

const HAND_BUILT_CHOICE_MENU: Mark = {
  what: "writes a menu of radio or check items, or a radio group, of its own (`menuitemradio`, `menuitemcheckbox`, `radiogroup`) — draw `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`",
  pattern: /(?<![\w-])(?:menuitemradio|menuitemcheckbox|radiogroup)(?![\w-])/,
};

const SHARED_MARKS: readonly Mark[] = [
  {
    what: 'writes a search box of its own (`type="search"`) — draw `components/SearchBox.tsx`',
    pattern: /type\s*[:=]\s*(?:\{\s*)?["'`]search["'`]|role=(?:\{\s*)?["'`]searchbox["'`]/,
  },
  {
    what: "writes a list filter of its own — draw `components/SearchBox.tsx` or `components/MultiSelect.tsx`",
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

const API_QUERY_EXCEPTIONS = [
  {
    file: "features/artifacts/version-address.ts",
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
  pattern:
    /(?:(?:["'`](?:(?:https?:\/\/|\/)[\w./~%:-]*)?|\}[\w./~%:-]*)[?&](?:[\w.-]+|\$\{[^}\n]+\})|\}\$\{[^}\n]+\}[\w.-]*)=/,
  exceptions: API_QUERY_EXCEPTIONS,
};

function matchingLines(code: string, pattern: RegExp): number[] {
  return Array.from(
    code.matchAll(new RegExp(pattern.source, `${pattern.flags}g`)),
    ({ index }) => code.slice(0, index).split("\n").length
  );
}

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

const ADDRESS_FEATURES = [
  "agents",
  "architecture",
  "artifacts",
  "delivery",
  "inbox",
  "priorities",
  "project",
  "search",
];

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
    pattern: /navigate\(\s*(?:["'`][^"'`]*\?|\{(?:[^{}]|\{[^{}]*\})*?(?<=[{,]\s*)search\s*[:,}])/,
  },
  {
    what: "builds a link's query by hand (a `<Link>` to a query) — `lib/page-address.ts`'s `copyAddress` and `addressPath`",
    pattern: /<(?:Link|NavLink)\b[^>]*\bto=(?:["'`]\?|\{\s*`\?|\{\{\s*search\b)/,
  },
  {
    what: "redirects with the router's own `<Navigate>` — `lib/page-address.ts`'s `AddressRedirect`",
    pattern:
      /<Navigate\b|\bNavigate\s+as\s+\w|<[A-Za-z_$][\w$]*\.Navigate\b|\bcreateElement\(\s*Navigate\b/,
  },
  {
    what: "reads or writes the address through the browser's own location (`window.location`) — `lib/page-address.ts`'s `usePageAddress` to read it, `useAddressUpdate` or `useAddressNavigate` to write it",
    pattern:
      /(?:\b(?:window|document|globalThis)|(?<![\w$.])(?:self|top|parent))(?:\??\.(?:self|top|parent))?(?:\??\.location\b|\[["']location["']\])|\bdocument\.URL\b/,
  },
  {
    what: "reads the browser's own location through the bare global (`location.search`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's",
    pattern: /(?<![\w$.])location(?:\??\.[A-Za-z_$]|!\.[A-Za-z_$]|\[["'])/,
  },
  {
    what: "takes the browser's own location whole (`const { search } = location`) — `lib/page-address.ts`'s `usePageAddress`, under a name of its own, since a bare `location` is the browser's",
    pattern: /(?<![=!<>])=\s*location\s*(?![\w$.?(![])/,
  },
  {
    what: "writes the address through the browser's own history (`history.pushState` / `history.replaceState`), behind the router's back — `lib/page-address.ts`'s `useAddressUpdate` or `useAddressNavigate`",
    pattern:
      /\bhistory(?:\??\.(?:pushState|replaceState)\b|\[["'](?:pushState|replaceState)["']\])/,
  },
];

const TABLE_MODULE = /["'`]@tanstack\/(?:react-table(?:\/[^"'`]*)?|table-core)["'`]/g;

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

function braced(text: string, open: number): string {
  let depth = 0;
  for (let index = open; index < text.length; index++) {
    if (text[index] === "{") depth++;
    else if (text[index] === "}" && --depth === 0) return text.slice(open, index + 1);
  }
  return text.slice(open);
}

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

const featureCode = new Map<string, string>();

function codeOf(relativePath: string, file: string): string {
  let code = featureCode.get(relativePath);
  if (code === undefined) {
    code = stripComments(readFileSync(file, "utf8"), relativePath);
    featureCode.set(relativePath, code);
  }
  return code;
}

function refusals(relativePath: string, source: string): string[] {
  return codeRefusals(relativePath, stripComments(source, relativePath));
}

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

    const refused = FEATURE_FILES.flatMap(([relativePath, file]) =>
      handJoinedQueryRefusals(relativePath, codeOf(relativePath, file))
    );
    expect(refused).toEqual([]);
  });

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
    expect(refusals("features/project/Gone.tsx", '<AddressRedirect to="/x" />')).toEqual([]);
    expect(refusals("features/refs/Gone.tsx", source)).toEqual([]);
  });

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
    expect(refusals(focusBranch.file, "export const Contents = () => null;")).toEqual([stale]);
    expect(
      refusals(
        focusBranch.file,
        `<button ${focusBranch.text} className="rounded-md" type="button" />`
      )
    ).toEqual([stale]);
    const second = [
      `<button ${focusBranch.text} className="rounded-full" type="button" />`,
      '<button aria-pressed={on} className="rounded-full" type="button" />',
    ].join("\n");
    expect(refusals(focusBranch.file, second)).toEqual([
      `${focusBranch.file}:2 ${HAND_BUILT_CHIP.what}`,
    ]);
  });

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
    expect(
      refusals("features/project/open-bugs.ts", "navigate({ pathname, state: search });")
    ).toEqual([]);
    expect(
      refusals("features/project/open-bugs.ts", "navigate({ pathname: p, hash: x.search });")
    ).toEqual([]);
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
