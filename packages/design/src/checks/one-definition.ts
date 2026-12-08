import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { CONTROL } from "../components/control-names";
import {
  DESIGN_SOURCE,
  type DesignApp,
  type Finding,
  type MarkException,
  minimumFinding,
  sourceFiles,
} from "./design-app";
import { stripComments } from "./strip-comments";
export function createDefinitionCheck(app: DesignApp) {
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

  /** A chip a page builds for itself: a `<button>` whose opening tag, read as the list filter's
   *  `<input>`'s is (`TAG_ATTRIBUTES`), holds `rounded-full` and `aria-pressed`. */
  const HAND_BUILT_CHIP: Mark = {
    what: "writes a chip of its own (a `<button>` with `rounded-full` and `aria-pressed`) — draw `components/Chip.tsx`",
    pattern: new RegExp(
      String.raw`<button(?=\s|/?>)(?=${TAG_ATTRIBUTES}\saria-pressed(?![\w-]))(?=${TAG_ATTRIBUTES}${PILL_CLASS})`
    ),
    exceptions: app.exemptions.chip ?? [],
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

  const HAND_JOINED_QUERY: Mark = {
    what: "writes a query parameter by hand — use `lib/page-address.ts`'s `copyAddress` and `addressPath`, or `URL`",
    // A query separator can start a string, follow a path literal, or follow a template
    // interpolation with or without a path suffix. The separator and the parameter name can
    // each be supplied by an interpolation.
    pattern:
      /(?:(?:["'`](?:(?:https?:\/\/|\/)[\w./~%:-]*)?|\}[\w./~%:-]*)[?&](?:[\w.-]+|\$\{[^}\n]+\})|\}\$\{[^}\n]+\}[\w.-]*)=/,
    exceptions: app.exemptions.apiQueries ?? [],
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

  /** The table library's module specifiers: its main package, any subpath of it, and the core
   *  package, each of which a page reaches as a value only through `components/DataTable.tsx`. */
  const TABLE_MODULE = /["'`]@tanstack\/(?:react-table(?:\/[^"'`]*)?|table-core)["'`]/g;

  /**
   * `components/DataTable.tsx` owns the shared TanStack table and re-exports `flexRender`.
   * A page can import the library's types. An augmentation may add ColumnMeta alone;
   * checkOneDefinition separately holds that augmentation to components/table-meta.ts.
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

  /** Each file's text with its comments stripped, by its path: read from disk and stripped once
   *  for this check, for every scan that reads it. */
  const stripped = new Map<string, string>();

  function codeOf(relativePath: string, file: string): string {
    let code = stripped.get(file);
    if (code === undefined) {
      code = stripComments(readFileSync(file, "utf8"), relativePath);
      stripped.set(file, code);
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
    const marks = (app.exemptions.addressFeatures ?? []).some((feature) =>
      relativePath.startsWith(`features/${feature}/`)
    )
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
  return {
    refusals,
    codeRefusals,
    handJoinedQueryRefusals,
    codeOf,
    HAND_BUILT_CHIP,
    HAND_BUILT_CHOICE_MENU,
    HAND_JOINED_QUERY,
    SHARED_MARKS,
    ADDRESS_MARKS,
  };
}
export function controlFiles(app: DesignApp): (readonly [string, string])[] {
  return (app.exemptions.controlRoots ?? app.sourceRoots).flatMap((root) =>
    sourceFiles([root], true).map(
      (file) =>
        [
          relative(app.sourceRoots.find((source) => file.startsWith(`${source}/`)) ?? root, file),
          file,
        ] as const
    )
  );
}
export function checkOneDefinition(app: DesignApp): Finding[] {
  const checker = createDefinitionCheck(app);
  const files = controlFiles(app);
  const findings: Finding[] = [
    ...minimumFinding(
      app.sourceRoots[0] ?? DESIGN_SOURCE,
      files.length,
      app.minimums.controls,
      "feature files"
    ),
  ];
  const names = Object.keys(CONTROL).map((key) => {
    const name = key[0].toUpperCase() + key.slice(1);
    return { key, name, defines: new RegExp(`\\b(?:function|const|let|class)\\s+${name}\\b`) };
  });
  console.log(
    `one definition: read ${files.length} app source files; checking ${names.length} shared controls`
  );
  const owner = join(DESIGN_SOURCE, "components/table-meta.ts");
  for (const { key, name } of names) {
    const file = join(DESIGN_SOURCE, "components", `${name}.tsx`);
    const source = stripComments(readFileSync(file, "utf8"), file);
    if (
      !new RegExp(`\\bexport\\s+function\\s+${name}\\b`).test(source) ||
      !new RegExp(`\\bCONTROL\\.${key}\\b`).test(source)
    )
      findings.push({
        file,
        message: `${name} must be exported once and set its own CONTROL.${key} mark`,
      });
  }
  for (const [name, file] of files) {
    const code = checker.codeOf(name, file);
    findings.push(
      ...[...checker.codeRefusals(name, code), ...checker.handJoinedQueryRefusals(name, code)].map(
        (message) => ({ file, message })
      )
    );
    for (const { name: symbol, defines } of names)
      if (defines.test(code)) findings.push({ file, message: `defines shared control ${symbol}` });
    if (file !== owner && /\bdeclare\s+module\s+["'`]@tanstack\//.test(code))
      findings.push({ file, message: `The one ColumnMeta augmentation belongs to ${owner}` });
  }
  return findings;
}
