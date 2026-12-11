import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  checkOneDefinition,
  controlFiles,
  createDefinitionCheck,
  type Mark,
  markScan,
} from "@legion/design/checks/one-definition";
import { stripComments } from "@legion/design/checks/strip-comments";
import { CONTROL } from "@legion/design/components/control-names";
import { designApp } from "../../scripts/design-app";
import { DISPATCH_CONTROL } from "./dispatch-controls";

const FEATURE_FILES = controlFiles(designApp);
const CHIP_EXCEPTIONS = designApp.exemptions.chip;
if (CHIP_EXCEPTIONS === undefined) {
  throw new Error("Dispatch DesignApp invariant: chip exceptions are not configured.");
}
const check = createDefinitionCheck(designApp);
const { codeOf, HAND_BUILT_CHIP, SHARED_MARKS } = check;

/** The queries joined by hand that are requests to an API rather than addresses of the app, each
 *  excepted as its one expression. */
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

function handJoinedQueryRefusals(relativePath: string, code: string): string[] {
  const { lines, stale } = markScan(relativePath, code, HAND_JOINED_QUERY);
  return [...stale, ...lines.map((line) => `${relativePath}:${line} ${HAND_JOINED_QUERY.what}`)];
}

/** The features whose pages read and write the address through `lib/page-address.ts` alone. */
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

/** The marks only those eight carry: a direct read or write of the page address, by the names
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

/** The marks a file earns beyond the package's shared ones: the address marks for a page of one
 *  of `ADDRESS_FEATURES`, none elsewhere. */
function addressMarksOf(relativePath: string): readonly Mark[] {
  return ADDRESS_FEATURES.some((feature) => relativePath.startsWith(`features/${feature}/`))
    ? ADDRESS_MARKS
    : [];
}

/** The package's `codeRefusals`, with the address marks scanned beside the shared ones. */
function codeRefusals(relativePath: string, code: string): string[] {
  return check.codeRefusals(relativePath, code, addressMarksOf(relativePath));
}

/** The package's `refusals` of a file as it stands on disk, with the address marks too. */
function refusals(relativePath: string, source: string): string[] {
  return check.refusals(relativePath, source, addressMarksOf(relativePath));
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

  test.each(FEATURE_FILES)("%s draws the shared controls", (relativePath, file) => {
    expect(codeRefusals(relativePath, codeOf(relativePath, file))).toEqual([]);
  });

  test("the one `declare module` of the table library is the project List's, which adds `ColumnMeta`", () => {
    const declaring = [
      ...FEATURE_FILES,
      [
        "packages/design/src/components/table-meta.ts",
        Bun.resolveSync("@legion/design/components/table-meta", import.meta.dir),
      ] as const,
    ]
      .filter(([relativePath, file]) =>
        /\bdeclare\s+module\s+["'`]@tanstack\//.test(codeOf(relativePath, file))
      )
      .map(([relativePath]) => relativePath);
    expect(declaring).toEqual(["packages/design/src/components/table-meta.ts"]);
  });
});

describe("the shared controls are defined once, under components/", () => {
  /** Each shared control, by its component's name and the key of `CONTROL` that holds the
   *  `data-control` value it sets: the key in PascalCase is the component's name and its file's. */
  const SHARED_CONTROLS = Object.keys(CONTROL).map(
    (key) => [`${key.charAt(0).toUpperCase()}${key.slice(1)}`, key] as const
  );

  test.each(SHARED_CONTROLS)(
    "%s is exported from components/ and sets its own `data-control`, and no page defines one",
    (name, key) => {
      const source = stripComments(
        readFileSync(Bun.resolveSync(`@legion/design/components/${name}`, import.meta.dir), "utf8"),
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
  test.each(
    Object.keys(DISPATCH_CONTROL).map(
      (key) => [`${key.charAt(0).toUpperCase()}${key.slice(1)}`, key] as const
    )
  )(
    "%s is exported from components/ and sets its own `data-control`, and no page defines one",
    (name, key) => {
      const source = stripComments(
        readFileSync(new URL(`./${name}.tsx`, import.meta.url), "utf8"),
        `components/${name}.tsx`
      );
      expect(source).toMatch(new RegExp(`\\bexport\\s+function\\s+${name}\\b`));
      expect(source).toMatch(new RegExp(`\\bDISPATCH_CONTROL\\.${key}\\b`));
      const defines = new RegExp(`\\b(?:function|const|let|class)\\s+${name}\\b`);
      const definedIn = FEATURE_FILES.filter(([relativePath, file]) =>
        defines.test(codeOf(relativePath, file))
      ).map(([relativePath]) => relativePath);
      expect(definedIn).toEqual([]);
    }
  );
});
test("Dispatch passes the portable one-definition check", () => {
  expect(checkOneDefinition(designApp)).toEqual([]);
});
