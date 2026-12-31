import { readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { BrowserContext, Page } from "../test";

export type ProbedFunction =
  | "paintInlineMarkdown"
  | "paintBlock"
  | "replaceBlockInSlices"
  | "buildBlockInSlices"
  | "plainLines";

interface ProbeTarget {
  readonly name: ProbedFunction;
  readonly source: string;
  readonly declaration: RegExp;
  readonly form: "arrow" | "function";
  readonly parameters: number;
  readonly document: number;
  readonly scope: number;
  readonly body: string;
}

const refs = "packages/dispatch/web/src/features/refs";

const TARGETS: readonly ProbeTarget[] = [
  {
    body: "createDocumentFragment",
    declaration: /^export function paintInlineMarkdown\(/,
    document: 1,
    form: "function",
    name: "paintInlineMarkdown",
    parameters: 6,
    scope: 3,
    source: `${refs}/paint-inline-markdown.ts`,
  },
  {
    body: ".serializeFragment(",
    declaration: /^const paintBlock\b/,
    document: 1,
    form: "arrow",
    name: "paintBlock",
    parameters: 5,
    scope: 3,
    source: `${refs}/MarkdownBody.tsx`,
  },
  {
    body: "createDocumentFragment",
    declaration: /^function\* replaceBlockInSlices\(/,
    document: 1,
    form: "function",
    name: "replaceBlockInSlices",
    parameters: 5,
    scope: 3,
    source: `${refs}/MarkdownBody.tsx`,
  },
  {
    body: ".childCount",
    declaration: /^function\* buildBlockInSlices\(/,
    document: 0,
    form: "function",
    name: "buildBlockInSlices",
    parameters: 3,
    scope: 2,
    source: `${refs}/MarkdownBody.tsx`,
  },
  {
    body: '"table_header_row"',
    declaration: /^function plainLines\(/,
    document: 0,
    form: "function",
    name: "plainLines",
    parameters: 4,
    scope: 2,
    source: `${refs}/markdown-engine.ts`,
  },
];

const repositoryRoot = fileURLToPath(new URL("../../../../", import.meta.url));

interface Insertion {
  readonly at: number;
  readonly text: string;
  readonly name: ProbedFunction;
}

type ProbePlan = ReadonlyMap<string, { readonly code: string; readonly insertions: Insertion[] }>;

const BASE64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
const BASE64_DIGITS = new Map([...BASE64].map((character, value) => [character, value]));

function segmentValues(segment: string): number[] {
  const values: number[] = [];
  let value = 0;
  let shift = 0;
  for (const character of segment) {
    const digit = BASE64_DIGITS.get(character);
    if (digit === undefined) throw new Error(`a source map holds ${character} in a segment`);
    value += (digit & 31) * 2 ** shift;
    if ((digit & 32) !== 0) {
      shift += 5;
      continue;
    }
    const magnitude = Math.floor(value / 2);
    values.push(value % 2 === 1 ? -magnitude : magnitude);
    value = 0;
    shift = 0;
  }
  return values;
}

function firstGenerated(
  mappings: string,
  wanted: ReadonlyMap<string, ProbeTarget>
): Map<string, [number, number]> {
  const found = new Map<string, [number, number]>();
  let source = 0;
  let line = 0;
  let generatedLine = 0;
  for (const generated of mappings.split(";")) {
    let column = 0;
    for (const segment of generated === "" ? [] : generated.split(",")) {
      const values = segmentValues(segment);
      column += values[0] ?? 0;
      if (values.length < 4) continue;
      source += values[1];
      line += values[2];
      const key = `${source}:${line}`;
      if (wanted.has(key) && !found.has(key)) found.set(key, [generatedLine, column]);
    }
    generatedLine += 1;
  }
  return found;
}

function declarationLine(target: ProbeTarget): number {
  const lines = readFileSync(join(repositoryRoot, target.source), "utf8").split("\n");
  const matches = lines.flatMap((text, index) => (target.declaration.test(text) ? [index] : []));
  if (matches.length !== 1) {
    throw new Error(
      `${target.source} holds ${matches.length} lines matching ${target.declaration} where one ` +
        `declares ${target.name}`
    );
  }
  return matches[0];
}

function insertionFor(target: ProbeTarget, code: string, from: number, chunk: string): Insertion {
  const binding = /(?:[A-Za-z_$][\w$]*|\{[\w$,:]+\})/.source;
  const parameter = target.form === "arrow" ? binding : `${binding}(?:=(?:![01]|true|false))?`;
  const parameterList = `\\((${parameter}(?:,${parameter})*)\\)`;
  const header =
    target.form === "arrow"
      ? new RegExp(String.raw`${parameterList}=>\{`, "g")
      : new RegExp(String.raw`function\*?\s*[A-Za-z_$][\w$]*\s*${parameterList}\{`, "g");
  header.lastIndex = from;
  const match = header.exec(code);
  if (match === null || match.index > from + 400) {
    throw new Error(
      `${chunk}: no ${target.form} header of ${target.name} within 400 characters of the ` +
        `position its source map gives, ${from}: ${JSON.stringify(code.slice(from, from + 200))}`
    );
  }
  const parameters = match[1].match(/\{[^{}]*\}|[^,]+/g) ?? [];
  const documentArg = parameters[target.document];
  const scopeArg = parameters[target.scope];
  const identifier = /^[A-Za-z_$][\w$]*$/;
  const at = match.index + match[0].length;
  if (
    parameters.length !== target.parameters ||
    documentArg === undefined ||
    scopeArg === undefined ||
    !identifier.test(documentArg) ||
    !identifier.test(scopeArg) ||
    !code.slice(at, at + 4_000).includes(target.body)
  ) {
    throw new Error(
      `${chunk}: the header at ${match.index} for ${target.name} has the wrong parameters ` +
        `or its body holds no ${target.body}: ${JSON.stringify(match[0])}`
    );
  }
  const name = JSON.stringify(target.name);
  return {
    at,
    name: target.name,
    text: `globalThis.__taskDrawingProbe&&globalThis.__taskDrawingProbe(${name},${documentArg},${scopeArg});`,
  };
}

function probePlan(dist: string): ProbePlan {
  const maps = join(dist, "source-maps");
  const lines = new Map(TARGETS.map((target) => [target.name, declarationLine(target)]));
  const plan = new Map<string, { code: string; insertions: Insertion[] }>();
  const placed = new Set<ProbedFunction>();
  for (const file of readdirSync(maps).filter((name) => name.endsWith(".js.map"))) {
    const map = JSON.parse(readFileSync(join(maps, file), "utf8")) as {
      readonly file?: string;
      readonly sources: readonly string[];
      readonly mappings: string;
    };
    const wanted = new Map<string, ProbeTarget>();
    for (const target of TARGETS) {
      const index = map.sources.findIndex((source) => source.endsWith(target.source));
      if (index >= 0) wanted.set(`${index}:${lines.get(target.name)}`, target);
    }
    if (wanted.size === 0) continue;
    const chunkFile = basename(map.file ?? file.slice(0, -".map".length));
    const code = readFileSync(join(dist, "assets", chunkFile), "utf8");
    const lineStarts = [0];
    for (let index = code.indexOf("\n"); index >= 0; index = code.indexOf("\n", index + 1)) {
      lineStarts.push(index + 1);
    }
    const insertions: Insertion[] = [];
    for (const [key, [line, column]] of firstGenerated(map.mappings, wanted)) {
      const target = wanted.get(key);
      if (target === undefined) continue;
      insertions.push(insertionFor(target, code, (lineStarts[line] ?? 0) + column, chunkFile));
      placed.add(target.name);
    }
    if (insertions.length > 0) plan.set(`/assets/${chunkFile}`, { code, insertions });
  }
  const missing = TARGETS.filter((target) => !placed.has(target.name)).map((t) => t.name);
  if (missing.length > 0) {
    throw new Error(`the source maps of ${dist} place no generated code of ${missing.join(", ")}`);
  }
  return plan;
}

function probed(code: string, insertions: readonly Insertion[]): string {
  let out = code;
  for (const insertion of [...insertions].sort((a, b) => b.at - a.at)) {
    out = out.slice(0, insertion.at) + insertion.text + out.slice(insertion.at);
  }
  return out;
}

export interface ProbeInstall {
  readonly probed: readonly ProbedFunction[];
  readonly mismatched: string[];
}

const plans = new Map<string, ProbePlan>();

const installs = new WeakMap<BrowserContext, ProbeInstall>();

export function probeMismatches(context: BrowserContext): readonly string[] {
  return installs.get(context)?.mismatched ?? [];
}

export async function probePaintInputs(
  context: BrowserContext,
  dist: string,
  words: readonly string[]
): Promise<ProbeInstall> {
  const plan = plans.get(dist) ?? probePlan(dist);
  plans.set(dist, plan);
  const install: ProbeInstall = {
    mismatched: [],
    probed: [
      ...new Set([...plan.values()].flatMap((chunk) => chunk.insertions.map((i) => i.name))),
    ],
  };
  installs.set(context, install);
  await context.addInitScript((kept) => {
    const inputs: {
      name: string;
      doc: { toJSON(): unknown };
      before: unknown;
      scope: unknown;
    }[] = [];
    const errors: string[] = [];
    const page = window as unknown as Record<string, unknown>;
    page.__taskDrawingInputs = inputs;
    page.__taskDrawingProbeErrors = errors;
    page.__taskDrawingProbe = (name: string, doc: { toJSON(): unknown }, scope: unknown) => {
      try {
        const before = doc.toJSON();
        const json = JSON.stringify(before);
        if (!kept.some((word) => json.includes(word))) return;
        inputs.push({
          before,
          doc,
          name,
          scope: scope === undefined ? null : JSON.parse(JSON.stringify(scope)),
        });
      } catch (error) {
        errors.push(`${name}: ${String(error)}`);
      }
    };
  }, words);
  await context.route(
    (url) => plan.has(url.pathname),
    async (route) => {
      const path = new URL(route.request().url()).pathname;
      const chunk = plan.get(path);
      if (chunk === undefined) {
        await route.fallback();
        return;
      }
      const response = await route.fetch();
      const served = await response.text();
      const headers = { ...response.headers() };
      delete headers["content-encoding"];
      delete headers["content-length"];
      if (served !== chunk.code) {
        install.mismatched.push(path);
        await route.fulfill({ body: served, headers, status: response.status() });
        return;
      }
      await route.fulfill({
        body: probed(served, chunk.insertions),
        headers,
        status: response.status(),
      });
    }
  );
  return install;
}

export interface PaintInput {
  readonly name: ProbedFunction;
  readonly before: DocumentJSON;
  readonly after: DocumentJSON;
  readonly scope:
    | { readonly kind: "whole" }
    | { readonly kind: "cut"; readonly eligible: number[] };
}

export function readPaintInputs(
  page: Page
): Promise<{ readonly inputs: PaintInput[]; readonly errors: string[] }> {
  return page.evaluate(() => {
    const kept = window as unknown as {
      __taskDrawingInputs?: {
        name: string;
        doc: { toJSON(): unknown };
        before: unknown;
        scope: unknown;
      }[];
      __taskDrawingProbeErrors?: string[];
    };
    return {
      errors: kept.__taskDrawingProbeErrors ?? ["the page ran no probe's setup"],
      inputs: (kept.__taskDrawingInputs ?? []).map((input) => ({
        after: input.doc.toJSON(),
        before: input.before,
        name: input.name,
        scope: input.scope,
      })),
    };
  }) as Promise<{ readonly inputs: PaintInput[]; readonly errors: string[] }>;
}
