import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { assembleOpenAPI, openAPISource } from "../sameoutput/openapi-files";

const REPO_ROOT = resolve(import.meta.dir, "../../../..");
const ENVOY_DIR = join(REPO_ROOT, "packages/envoy");
export const CORPUS_PATH = join(
  ENVOY_DIR,
  "internal/dispatch/openapifiles/sameoutput/testdata/generated-documents.json"
);
export const RECORDED_DOCUMENTS = [
  {
    name: "recorded dispatch-api-v1",
    path: join(REPO_ROOT, "packages/contracts/generated/dispatch-api-v1/openapi.json"),
  },
  {
    name: "recorded dispatch-api-v2",
    path: join(REPO_ROOT, "packages/contracts/generated/dispatch-api-v2/openapi.json"),
  },
] as const;

/** The shared file is written and held to seed 6472 by the Go comparison, never mirrored here. */
export interface SharedCorpus {
  readonly seed: number;
  readonly documents: readonly {
    readonly name: string;
    readonly document: string;
    readonly files: Readonly<Record<string, string>>;
  }[];
}

/** Runs the retained old Go Split, not a TypeScript reimplementation, on a recorded document. */
export function splitWithOldGoSplit(raw: Buffer): Record<string, string> {
  const done = Bun.spawnSync(
    ["go", "run", "./internal/dispatch/openapifiles/comparisondata/cmd/split"],
    {
      cwd: ENVOY_DIR,
      stdin: raw,
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  if (done.exitCode !== 0) {
    throw new Error(
      `old Go Split failed (exit ${done.exitCode}): ${done.stderr.toString().trim()}`
    );
  }
  return JSON.parse(done.stdout.toString("utf8")) as Record<string, string>;
}

function compareUTF16(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function compareUTF8(a: string, b: string): number {
  return Buffer.compare(Buffer.from(a, "utf8"), Buffer.from(b, "utf8"));
}

function hasKeyOrderDisagreement(keys: readonly string[]): boolean {
  const utf16 = [...keys].sort(compareUTF16);
  const utf8 = [...keys].sort(compareUTF8);
  return utf16.some((key, index) => key !== utf8[index]);
}

/** Tests only path keys and the member keys within each component section, never section order. */
export function hasCrossSurrogateKeyDisagreement(files: Readonly<Record<string, string>>): boolean {
  const paths: string[] = [];
  const components = new Map<string, string[]>();
  for (const relativePath of Object.keys(files)) {
    const parts = relativePath.split("/");
    const name = parts.at(-1) ?? "";
    if (!name.endsWith(".json")) continue;
    if (parts.length === 2 && parts[0] === "paths") {
      paths.push(decodeURIComponent(name.slice(0, -5)));
    } else if (parts.length === 3 && parts[0] === "components") {
      const section = decodeURIComponent(parts[1] ?? "");
      const keys = components.get(section) ?? [];
      keys.push(decodeURIComponent(name.slice(0, -5)));
      components.set(section, keys);
    }
  }
  return [paths, ...components.values()].some(hasKeyOrderDisagreement);
}

/**
 * R44 #b-unicode-document-order under #b-same-output permits only these raw entry moves.
 * Offsets address the original text; values are scanned, never parsed or serialized.
 */
export function reorderTopLevelPathsAndComponentSections(text: string): string {
  type Context = "root" | "components" | "entries" | undefined;
  const replacements: { start: number; end: number; raw: string }[] = [];
  const primitive = /(?:true|false|null|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?)/y;
  let offset = 0;

  function fail(message: string): never {
    throw new Error(`invalid OpenAPI JSON at offset ${offset}: ${message}`);
  }

  function whitespace(): void {
    while (
      text[offset] === " " ||
      text[offset] === "\t" ||
      text[offset] === "\r" ||
      text[offset] === "\n"
    ) {
      offset++;
    }
  }

  function consume(character: string): void {
    if (text[offset] !== character) fail(`expected '${character}'`);
    offset++;
  }

  function string(): void {
    consume('"');
    while (offset < text.length) {
      const character = text[offset++];
      if (character === '"') return;
      if (character === "\\") {
        const escaped = text[offset++];
        if (escaped === "u") {
          if (!/^[0-9a-fA-F]{4}$/.test(text.slice(offset, offset + 4))) {
            fail("expected four hexadecimal digits after '\\u'");
          }
          offset += 4;
        } else if (escaped === undefined || !'"\\/bfnrt'.includes(escaped)) {
          fail("invalid string escape");
        }
      } else if (text.charCodeAt(offset - 1) < 0x20) {
        fail("unescaped control character in string");
      }
    }
    fail("unterminated string");
  }

  function value(context: Context = undefined): void {
    whitespace();
    if (text[offset] === "{") {
      object(context);
    } else if (text[offset] === "[") {
      offset++;
      whitespace();
      if (text[offset] === "]") {
        offset++;
        return;
      }
      while (true) {
        value();
        whitespace();
        if (text[offset] === "]") {
          offset++;
          return;
        }
        consume(",");
      }
    } else if (text[offset] === '"') {
      string();
    } else {
      primitive.lastIndex = offset;
      if (!primitive.exec(text)) fail("expected a JSON value");
      offset = primitive.lastIndex;
    }
  }

  function object(context: Context): void {
    consume("{");
    const members: { key: string; start: number; end: number }[] = [];
    let start = offset;
    whitespace();
    if (text[offset] === "}") {
      offset++;
      return;
    }
    while (true) {
      const keyStart = offset;
      string();
      const key = JSON.parse(text.slice(keyStart, offset)) as string;
      whitespace();
      consume(":");
      let child: Context;
      if (context === "root" && key === "paths") child = "entries";
      else if (context === "root" && key === "components") child = "components";
      else if (context === "components") child = "entries";
      value(child);
      if (context === "entries") members.push({ key, start, end: offset });
      whitespace();
      if (text[offset] === "}") {
        offset++;
        break;
      }
      consume(",");
      start = offset;
      whitespace();
    }
    if (!hasKeyOrderDisagreement(members.map(({ key }) => key))) return;
    const ordered = [...members].sort((a, b) => compareUTF8(a.key, b.key));
    for (const [index, member] of members.entries()) {
      const replacement = ordered[index];
      if (replacement === undefined) fail("missing ordered member");
      replacements.push({
        start: member.start,
        end: member.end,
        raw: text.slice(replacement.start, replacement.end),
      });
    }
  }

  whitespace();
  object("root");
  whitespace();
  if (offset !== text.length) fail("unexpected text after the root object");
  if (replacements.length === 0) return text;
  const chunks: string[] = [];
  let copied = 0;
  for (const replacement of replacements.sort((a, b) => a.start - b.start)) {
    // Commas, trailing whitespace, braces and all bytes outside member spans stay in place.
    chunks.push(text.slice(copied, replacement.start), replacement.raw);
    copied = replacement.end;
  }
  chunks.push(text.slice(copied));
  return chunks.join("");
}

/** A row-named difference, its exact inputs, and the old and new bytes it permits. */
export interface AllowedDifference {
  readonly names: readonly string[];
  readonly inputs: string;
  readonly allows: (files: Readonly<Record<string, string>>, old: string, now: string) => boolean;
}

export const ROW_NAMES = ["R44"];

/** No value, escape, indentation, component section order or nested member order may differ. */
export const ALLOWED: readonly AllowedDifference[] = [
  {
    names: ["R44"],
    inputs:
      "path keys or member keys within one components section whose UTF-16 and UTF-8/code-point " +
      "orders disagree (U+E000..U+FFFF beside U+10000 or above); only those raw entries move " +
      "to Go order under #b-unicode-document-order and #b-same-output",
    allows: (files, old, now) =>
      hasCrossSurrogateKeyDisagreement(files) &&
      reorderTopLevelPathsAndComponentSections(old) === now,
  },
];

/** Compares both retained entry points, allowing only the bounded raw-entry R44 reorder. */
export async function assertAssembledEquals(
  name: string,
  files: Readonly<Record<string, string>>,
  want: string
): Promise<{ allowedDifferenceUsed: boolean }> {
  function assertOutputEquals(old: string, entryPoint: string): boolean {
    // This raw comparison precedes any reorder, including on non-conflicting documents.
    if (old === want) return false;
    const label = `${name}: ${entryPoint} differs from whole-document writer`;
    if (!ALLOWED.some((difference) => difference.allows(files, old, want))) {
      throw new Error(`${label}; no allowed difference permits it`);
    }
    // A permissive entry cannot bypass the independently enforced byte-for-byte bound.
    if (
      !hasCrossSurrogateKeyDisagreement(files) ||
      reorderTopLevelPathsAndComponentSections(old) !== want
    ) {
      throw new Error(`${label}; the allowed difference changes bytes beyond the R44 entry order`);
    }
    return true;
  }

  const scratch = mkdtempSync(join(tmpdir(), "openapi-sameoutput-"));
  const docPath = join(scratch, "openapi.json");
  const dir = join(scratch, "openapi");
  try {
    for (const [relativePath, content] of Object.entries(files)) {
      const target = join(dir, relativePath);
      mkdirSync(dirname(target), { recursive: true });
      writeFileSync(target, content, "utf8");
    }
    const allowedDifferenceUsed = assertOutputEquals(openAPISource(docPath), "openAPISource");
    await assembleOpenAPI(docPath);
    assertOutputEquals(readFileSync(docPath, "utf8"), "assembleOpenAPI");
    return { allowedDifferenceUsed };
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}
