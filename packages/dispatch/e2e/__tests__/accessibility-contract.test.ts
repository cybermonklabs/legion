import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";

import { rowsOfListing } from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing } from "./playwright-listing";

const document = readFileSync(new URL("../../docs/accessibility.md", import.meta.url), "utf8");
const webSource = fileURLToPath(new URL("../../web/src", import.meta.url));

// List the four areas' paths apart from the document so each list checks the other.
const areas = {
  Shell: [
    "app.tsx",
    "features/shell",
    "features/writes/PendingWritesIndicator.tsx",
    "features/inbox/DraftsNotKept.tsx",
  ],
  Inbox: [
    "features/inbox",
    "features/conversation/PendingSendTurn.tsx",
    "components/SelectionBar.tsx",
  ],
  "Ask card": [
    "features/ask-body",
    "components/QueryError.tsx",
    "components/LoadingSkeleton.tsx",
    "components/CopyButton.tsx",
    "components/MultiSelect.tsx",
    "components/PeoplePicker.tsx",
    "features/writes/LateStatus.tsx",
  ],
  "Spec tab": [
    "features/issue/SpecToolbar.tsx",
    "features/doc",
    "features/writes/LandedWithoutAnswer.tsx",
    "features/refs/RefPickerList.tsx",
    "features/artifacts/ArtifactUpload.tsx",
    "features/margin",
    "features/conversation/MentionComposer.tsx",
    "features/conversation/ComposerSendState.tsx",
    "features/conversation/ComposerLateStatus.tsx",
    "features/conversation/KeptDraftOffers.tsx",
    "features/decision-card/DecisionCard.tsx",
  ],
};

const primitives: Readonly<Record<string, string>> = {
  QueryError: "components/QueryError.tsx",
  LoadingSkeleton: "components/LoadingSkeleton.tsx",
  CopyButton: "components/CopyButton.tsx",
  MultiSelect: "components/MultiSelect.tsx",
  PeoplePicker: "components/PeoplePicker.tsx",
  LateStatus: "features/writes/LateStatus.tsx",
  DrawnBar: "components/SelectionBar.tsx",
  SelectionBar: "components/SelectionBar.tsx",
  RowWriteNote: "features/inbox/Inbox.tsx",
  RefPickerList: "features/refs/RefPickerList.tsx",
  DraftUploadStatus: "features/artifacts/ArtifactUpload.tsx",
  ArtifactUploadRow: "features/artifacts/ArtifactUpload.tsx",
};

// These hosts are in the areas, but the calls they forward to are outside the inventory.
const primitiveHosts = { CopyRefButton: true, MentionField: true } as const;

const required = [
  "focus-inbox",
  "focus-ask-card",
  "focus-spec-tab",
  "focus-after-answer",
  "focus-after-dismiss",
  "focus-after-snooze",
  "focus-after-approval",
  "off-answer",
  "off-approval",
  "off-comment",
  "off-document-edit",
  "off-message",
  "off-hand-on",
  "off-snooze",
  "off-dismiss",
];

const sampleValues = {
  time: "09:45",
  n: 2,
  band: "Waiting on agents",
  key: "INFRA-1",
  reason: "Forbidden",
  what: "your answer",
  made: "saved",
  count: 2,
  label: "INFRA-1 set to done",
  others: 2,
  going: "Snoozing",
  noun: "message",
  into: "your message",
} as const;

const contractLines = document.split(/\r?\n/).flatMap((text, index) => {
  if (!text.startsWith("- [")) return [];
  return [
    { text, line: index + 1, parsed: /^- \[((?:sr|focus|off)-[a-z0-9-]+)\] (\S.*)$/.exec(text) },
  ];
});
const ids = new Set(contractLines.flatMap(({ parsed }) => (parsed === null ? [] : [parsed[1]])));
const noIds = "UNKNOWN: docs/accessibility.md has no contract ids";

function filesInArea(area: string): string[] {
  const sections = document.split(new RegExp(`^## ${area}\\r?$`, "m"));
  expect(sections, `Expected one ${area} section`).toHaveLength(2);
  const inventory = sections[1].split(/^## /m)[0].match(/^Files: .*$/gm) ?? [];
  const [fileList] = inventory;
  if (fileList === undefined || inventory.length !== 1) {
    throw new Error(`${area} needs one Files: line`);
  }
  expect(fileList, `${area}: list each path in backticks`).toMatch(
    /^Files: `[^`]+`(?:, `[^`]+`)*\.$/
  );
  return [...fileList.matchAll(/`([^`]+)`/g)].map((match) => match[1]);
}

function areaSources(): string[] {
  const tsx = new Bun.Glob("**/*.tsx");
  const paths = new Set<string>();
  for (const scope of Object.values(areas).flat()) {
    if (scope.endsWith(".tsx")) paths.add(scope);
    else
      for (const file of tsx.scanSync({ cwd: join(webSource, scope) }))
        paths.add(`${scope}/${file}`);
  }
  return [...paths].filter((file) => !/(?:\.test\.|\.stories\.|-fixture\.)/.test(file)).sort();
}

type OpeningTag = ts.JsxOpeningElement | ts.JsxSelfClosingElement;

function attribute(tag: OpeningTag, name: string): ts.JsxAttribute | undefined {
  return tag.attributes.properties.find(
    (prop): prop is ts.JsxAttribute => ts.isJsxAttribute(prop) && prop.name.getText() === name
  );
}

function isLiveRole(value: ts.Expression | ts.JsxAttributeValue | undefined): boolean {
  if (value === undefined) return false;
  if (ts.isStringLiteralLike(value)) return value.text === "status" || value.text === "alert";
  if (
    ts.isJsxExpression(value) ||
    ts.isParenthesizedExpression(value) ||
    ts.isAsExpression(value)
  ) {
    return isLiveRole(value.expression);
  }
  if (ts.isConditionalExpression(value))
    return isLiveRole(value.whenTrue) || isLiveRole(value.whenFalse);
  if (ts.isBinaryExpression(value)) {
    switch (value.operatorToken.kind) {
      case ts.SyntaxKind.AmpersandAmpersandToken:
      case ts.SyntaxKind.CommaToken:
        return isLiveRole(value.right);
      case ts.SyntaxKind.BarBarToken:
      case ts.SyntaxKind.QuestionQuestionToken:
        return isLiveRole(value.left) || isLiveRole(value.right);
    }
  }
  return false;
}

function isPrimitiveRegion(file: string, tag: OpeningTag): boolean {
  for (let node: ts.Node | undefined = tag.parent; node !== undefined; node = node.parent) {
    if (ts.isFunctionDeclaration(node)) return primitives[node.name?.text ?? ""] === file;
  }
  return false;
}

function regionsIn(file: string) {
  const source = ts.createSourceFile(
    file,
    readFileSync(join(webSource, file), "utf8"),
    ts.ScriptTarget.Latest,
    true
  );
  const sites: { where: string; prop: "sr" | "data-sr"; id?: string; forwards: boolean }[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node;
      const name = tag.tagName.getText(source);
      const role = attribute(tag, "role")?.initializer;
      const live = attribute(tag, "aria-live");
      const liveRole = isLiveRole(role);
      const region = name === "output" || live !== undefined || liveRole;
      function add(prop: "sr" | "data-sr", description: string): void {
        const value = attribute(tag, prop)?.initializer;
        const forwards =
          value !== undefined &&
          ts.isJsxExpression(value) &&
          value.expression !== undefined &&
          ts.isIdentifier(value.expression) &&
          value.expression.text === "sr" &&
          isPrimitiveRegion(file, tag);
        const { line } = source.getLineAndCharacterOfPosition(tag.getStart(source));
        sites.push({
          where: `${file}:${line + 1} ${description}`,
          prop,
          id: value !== undefined && ts.isStringLiteral(value) ? value.text : undefined,
          forwards,
        });
      }
      if (region)
        add(
          "data-sr",
          [`<${name}>`, liveRole ? `role=${role?.getText(source)}` : "", live?.getText(source)]
            .filter(Boolean)
            .join(" ")
        );
      // A picker with no error source cannot draw an alert. Still check explicitly bound ids
      // (the Inbox field filters) and spreads, which could supply an error.
      const pickerWithoutError =
        name === "MultiSelect" &&
        attribute(tag, "error") === undefined &&
        attribute(tag, "sr") === undefined &&
        !tag.attributes.properties.some(ts.isJsxSpreadAttribute);
      if (Object.hasOwn(primitives, name) && !pickerWithoutError) add("sr", `<${name}>`);
      if (Object.hasOwn(primitiveHosts, name)) add("sr", `<${name}>`);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return sites;
}

function sampleValue(name: string, where: string): string | number {
  if (!Object.hasOwn(sampleValues, name))
    throw new Error(`${where}: no sample value for {${name}}`);
  return sampleValues[name as keyof typeof sampleValues];
}

const codeAndQuote = /`([^`]+)`(?:: ("(?:[^"\\]|\\.)*"))?/g;
const reference =
  /^((?:[\w-]+\/)*(?:[\w-]+-)?words(?:-[\w-]+)?\.ts)#([\w$]+(?:\.[\w$]+)*)(?:\(([\w, ]*)\))?$/;
const srHeader =
  /^`(?:[\w-]+\/)*[\w-]+\.tsx`(?: \(`[^`]+`\))? — role `(?:status|alert|output)` \(politeness `(?:polite|assertive)`\) — words from /;

async function checkWords(body: string, id: string, line: number): Promise<void> {
  const where = `docs/accessibility.md:${line} [${id}]`;
  const references = [...body.matchAll(codeAndQuote)].filter((match) => match[1].includes("#"));
  if (id.startsWith("sr-")) {
    const header = srHeader.exec(body);
    if (
      header === null ||
      references.length === 0 ||
      body.slice(header[0].length) !== references.map(([pair]) => pair).join(" | ")
    ) {
      throw new Error(
        `${where}: give the file, role, politeness and words, with states separated by ' | '`
      );
    }
  }
  for (const [, name, quote] of references) {
    const context = `${where} ${name}`;
    const parsed = reference.exec(name);
    if (parsed === null || quote === undefined)
      throw new Error(
        `${context}: expected a words-module reference followed by a double-quoted string`
      );
    const [, path, exportPath, args] = parsed;
    const quoted = JSON.parse(quote) as string;
    // The document selects the module at runtime.
    let actual: unknown = await import(join(webSource, path));
    for (const part of exportPath.split(".")) {
      if (typeof actual !== "object" || actual === null || !Object.hasOwn(actual, part)) {
        throw new Error(`${context}: no such export or member`);
      }
      actual = (actual as Record<string, unknown>)[part];
    }
    if (args === undefined) {
      expect(typeof actual, context).toBe("string");
      expect(actual, context).toBe(quoted);
      continue;
    }
    if (typeof actual !== "function") throw new Error(`${context}: expected a template function`);
    const argumentsInOrder = args === "" ? [] : args.split(",").map((argument) => argument.trim());
    const placeholders = [...quoted.matchAll(/\{([\w]+)\}/g)].map((match) => match[1]);
    expect(new Set(placeholders), context).toEqual(new Set(argumentsInOrder));
    const expected = quoted.replace(/\{([\w]+)\}/g, (_, argument: string) =>
      String(sampleValue(argument, context))
    );
    expect(
      actual(...argumentsInOrder.map((argument) => sampleValue(argument, context))),
      context
    ).toBe(expected);
  }
}

test("docs/accessibility.md states WCAG 2.2 level AA and uses unique valid bracketed ids", () => {
  expect(document).toContain("WCAG 2.2 level AA");
  for (const { parsed, text, line } of contractLines) {
    expect(
      parsed,
      `docs/accessibility.md:${line}: malformed contract line: ${text}`
    ).not.toBeNull();
    const [, id, body] = parsed ?? [];
    if (id?.startsWith("focus-")) {
      expect(
        body,
        `docs/accessibility.md:${line}: give the context and focus order or destination`
      ).toMatch(/^\S.* — \S.*$/);
    }
    if (id?.startsWith("off-")) {
      expect(body, `docs/accessibility.md:${line}: describe the press and read offline`).toMatch(
        /^press offline: \S.*; read offline: \S.*$/
      );
    }
  }
  if (ids.size === 0) throw new Error(noIds);
  expect(ids.size, "docs/accessibility.md repeats a contract id").toBe(contractLines.length);
});

test("every live region in the area paths has a data-sr id in docs/accessibility.md, and no fixture leaks in", () => {
  for (const [area, paths] of Object.entries(areas))
    expect(filesInArea(area).sort(), area).toEqual([...paths].sort());
  const sites = areaSources().flatMap(regionsIn);
  const regions = sites.filter(({ prop }) => prop === "data-sr").length;
  if (regions === 0) throw new Error("UNKNOWN: the area paths contain no live regions");
  const seen = new Set<string>();
  const unbound: string[] = [];
  for (const { where, prop, id, forwards } of sites) {
    if (forwards) continue;
    if (id === undefined || !id.startsWith("sr-") || !ids.has(id)) {
      unbound.push(
        `${where}: ${prop}${id === undefined ? ' needs a literal "sr-…" id' : `="${id}" is not a documented sr id`}`
      );
    } else {
      seen.add(id);
    }
  }
  const unused = [...ids].filter((id) => id.startsWith("sr-") && !seen.has(id));
  if (unbound.length > 0 || unused.length > 0) {
    throw new Error(
      [
        `Found ${regions} live regions and ${sites.length - regions} primitive calls.`,
        ...unbound,
        ...unused.map((id) => `[${id}]: no JSX binding in the area paths`),
      ].join("\n")
    );
  }
});

test("every quoted word or template in docs/accessibility.md matches its named words-module export", async () => {
  for (const { parsed, line } of contractLines) {
    if (parsed !== null) await checkWords(parsed[2], parsed[1], line);
  }
});

test("every required focus- and off- member is present", () => {
  const missing = required.filter((id) => !ids.has(id));
  if (missing.length > 0)
    throw new Error(`${ids.size === 0 ? `${noIds}\n` : ""}Missing ids: ${missing.join(", ")}`);
});

test(
  "every id in docs/accessibility.md appears in at least one listed chromium Playwright row",
  async () => {
    const rows = rowsOfListing(
      await listing(import.meta.url, "e2e/playwright.config.ts", {}, ["--project=chromium"])
    );
    if (ids.size === 0) throw new Error(noIds);
    const chromium = rows.filter((row) => row.project === "chromium");
    if (chromium.length === 0) throw new Error("UNKNOWN: Playwright listed no chromium rows");
    const missing = [...ids].filter((id) => !chromium.some((row) => row.title.includes(`[${id}]`)));
    expect(missing, "Contract ids with no listed chromium row").toEqual([]);
  },
  rowLimit("listing")
);
