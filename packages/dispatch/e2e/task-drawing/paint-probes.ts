/**
 * The tree each production drawing and projection function was handed, read in the built page.
 *
 * The functions that draw a stored text's tree - `paintInlineMarkdown` (every `MarkdownPreview`
 * and `MarkdownBody`'s inline variant), `MarkdownBody`'s `paintBlock` and its sliced paths
 * `replaceBlockInSlices` and `buildBlockInSlices`, and `plainLines` under every plain-words
 * projection (`markdown-engine.ts`) - live in a minified Vite build, where no hook of this suite
 * reaches them and their names are gone. Each build writes a source map of every chunk beside
 * its dist (`dist/source-maps/`, `hiddenSourceMaps` in `web/vite.config.ts`), which names each
 * generated position's place in the source. So for each function this reads the line of the
 * checkout's source that declares it, finds the first generated position the map sends to that
 * line, reads the function's parameter list from the generated code there, and, as the chunk is
 * served (`context.route`, as `e2e/parse-counting.ts` rewrites its chunks), puts one statement at
 * the start of the function's body:
 *
 *     globalThis.__taskDrawingProbe&&globalThis.__taskDrawingProbe("paintInlineMarkdown",t,r);
 *
 * The statement reads the arguments and changes none: the function runs with the very values it
 * was called with. The probe keeps each document it was handed, with its JSON at the call
 * (`before`) and the scope it was drawn under; `readPaintInputs` reads each document's JSON again
 * (`after`) once the row has drawn, so a drawing that changed its input or drew a tree other than
 * the one the response carried is seen either way. Only a document whose JSON holds one of the
 * row's own words is kept, so the pages' other drawings cost nothing.
 *
 * A function the map does not place and a parameter list that is not where the map says fail the
 * install, naming what was read. A served chunk whose bytes are not the dist's is served unprobed
 * and recorded (`ProbeInstall.mismatched`), and `probeMismatches` hands it to the row, which fails
 * on it: no row passes on no probe.
 */

import { readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { BrowserContext, Page } from "../test";

/** A probed function. */
export type ProbedFunction =
  | "paintInlineMarkdown"
  | "paintBlock"
  | "replaceBlockInSlices"
  | "buildBlockInSlices"
  | "plainLines";

/** How a probed function is found and read. */
interface ProbeTarget {
  readonly name: ProbedFunction;
  /** Its source file, from the repository's root, as the build's maps name it. */
  readonly source: string;
  /** The line that declares it, which must match exactly one line of the source. */
  readonly declaration: RegExp;
  readonly form: "arrow" | "function";
  readonly parameters: number;
  /** The parameter that is the drawn document, and the one that is its task-comment scope. */
  readonly document: number;
  readonly scope: number;
  /** Characters the function's own generated body holds near its start, which a minifier keeps
   *  (a property name or a string), so a parameter list found elsewhere is refused. */
  readonly body: string;
}

const refs = "packages/dispatch/web/src/features/refs";

const TARGETS: readonly ProbeTarget[] = [
  {
    body: "createDocumentFragment",
    declaration: /^export const paintInlineMarkdown\b/,
    document: 1,
    form: "arrow",
    name: "paintInlineMarkdown",
    parameters: 5,
    scope: 3,
    source: `${refs}/paint-inline-markdown.ts`,
  },
  {
    body: ".serializeFragment(",
    declaration: /^const paintBlock\b/,
    document: 1,
    form: "arrow",
    name: "paintBlock",
    parameters: 6,
    scope: 3,
    source: `${refs}/MarkdownBody.tsx`,
  },
  {
    body: "createDocumentFragment",
    declaration: /^function\* replaceBlockInSlices\(/,
    document: 1,
    form: "function",
    name: "replaceBlockInSlices",
    parameters: 6,
    scope: 3,
    source: `${refs}/MarkdownBody.tsx`,
  },
  {
    body: ".childCount",
    declaration: /^function\* buildBlockInSlices\(/,
    document: 0,
    form: "function",
    name: "buildBlockInSlices",
    parameters: 4,
    scope: 2,
    source: `${refs}/MarkdownBody.tsx`,
  },
  {
    body: '"table_header_row"',
    declaration: /^function plainLines\(/,
    document: 0,
    form: "function",
    name: "plainLines",
    parameters: 3,
    scope: 2,
    source: `${refs}/markdown-engine.ts`,
  },
];

const repositoryRoot = fileURLToPath(new URL("../../../../", import.meta.url));

/** One statement put into one chunk. */
interface Insertion {
  readonly at: number;
  readonly text: string;
  readonly name: ProbedFunction;
}

/** The statements each chunk of a dist takes, by the chunk's path (`/assets/<file>`). */
type ProbePlan = ReadonlyMap<string, { readonly code: string; readonly insertions: Insertion[] }>;

const BASE64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
const BASE64_DIGITS = new Map([...BASE64].map((character, value) => [character, value]));

/** The values of one source-map segment, each a base64 VLQ. */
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

/** For each wanted (source index, line), the first generated position the map sends there, as
 *  [line, column] of the generated code. */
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

/** The 0-based line of `target`'s source that declares it. */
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

/** The statement put at the start of `target`'s body, the function's own parameter names taken
 *  from the generated code that starts at `from`. */
function insertionFor(target: ProbeTarget, code: string, from: number, chunk: string): Insertion {
  const header =
    target.form === "arrow"
      ? /\(((?:[A-Za-z_$][\w$]*|\{[\w$,:]+\})(?:,(?:[A-Za-z_$][\w$]*|\{[\w$,:]+\}))*)\)=>\{/g
      : /function\*?\s*[A-Za-z_$][\w$]*\s*\(([A-Za-z_$][\w$]*(?:,[A-Za-z_$][\w$]*)*)\)\{/g;
  header.lastIndex = from;
  const match = header.exec(code);
  if (match === null || match.index > from + 400) {
    throw new Error(
      `${chunk}: no ${target.form} header of ${target.name} within 400 characters of the ` +
        `position its source map gives, ${from}: ${JSON.stringify(code.slice(from, from + 200))}`
    );
  }
  // The paint functions can destructure the engine (e.g. `{serializer:r}`), which is one
  // parameter even if it binds several properties. The probe reads only the document and scope.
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

/** Where each probed function stands in the dist at `dist`, read from its source maps. */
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
    // A map's `file` may name its chunk with or without the `assets/` directory it was built in.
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

/** `code` with each insertion made, from the last to the first so no offset moves. */
function probed(code: string, insertions: readonly Insertion[]): string {
  let out = code;
  for (const insertion of [...insertions].sort((a, b) => b.at - a.at)) {
    out = out.slice(0, insertion.at) + insertion.text + out.slice(insertion.at);
  }
  return out;
}

/** What a context's probes did: the functions they were put into, and each served chunk whose
 *  bytes were not its dist's, which was served unprobed. */
export interface ProbeInstall {
  readonly probed: readonly ProbedFunction[];
  readonly mismatched: string[];
}

/** The plan of each dist, read once. */
const plans = new Map<string, ProbePlan>();

/** Each probed context's install, so a row reads the chunks it was served unprobed. */
const installs = new WeakMap<BrowserContext, ProbeInstall>();

/** The chunks `context` was served whose bytes were not its dist's, and so carried no probe. */
export function probeMismatches(context: BrowserContext): readonly string[] {
  return installs.get(context)?.mismatched ?? [];
}

/**
 * Probes every page of `context`, from now on, for the functions of the dist at `dist` (a page
 * of that build, which the row must load from it), keeping each document whose JSON holds one of
 * `words`. Install it before the first page is opened: an asset already in the browser's cache is
 * served unprobed.
 */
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
      // The body is the decoded one, so what the response said about its encoding and its length
      // no longer holds.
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

/** One document a probed function was handed. */
export interface PaintInput {
  readonly name: ProbedFunction;
  /** Its JSON as the call began. */
  readonly before: DocumentJSON;
  /** Its JSON read again after the drawing. */
  readonly after: DocumentJSON;
  /** The scope it was drawn under (`TaskCommentScope`). */
  readonly scope:
    | { readonly kind: "whole" }
    | { readonly kind: "cut"; readonly eligible: number[] };
}

/** Every document `page`'s probed functions were handed since it opened, and any error a probe
 *  met reading one. */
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
