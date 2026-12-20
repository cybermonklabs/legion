// js-map.ts, a browser-cover plant: `bun js-map.ts <dist> <out.json> <rows.jsonl>...`. Maps
// each row's covered script ranges (cover-hook.ts) to the source files the web build's hidden
// source maps name, and writes every chunk's and style sheet's sources. A served script whose
// length differs from the dist file of its name is counted, not mapped.
import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { basename, join, relative } from "node:path";

const [dist, outPath, ...inputs] = process.argv.slice(2);
if (!dist || !outPath) throw new Error("usage: bun js-map.ts <dist> <out.json> <rows.jsonl>...");

function walk(dir: string, found: string[] = []): string[] {
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) walk(path, found);
    else found.push(path);
  }
  return found;
}

const files = walk(dist);
const scripts = new Map<string, string>();
const maps = new Map<string, string>();
const sheets = new Map<string, string>();
for (const path of files) {
  const name = basename(path);
  if (name.endsWith(".map")) maps.set(name.slice(0, -4), path);
  else if (/\.(?:m?js)$/.test(name)) scripts.set(name, path);
  else if (name.endsWith(".css")) sheets.set(name, path);
}

const B64 = new Int8Array(128).fill(-1);
"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
  .split("")
  .forEach((c, i) => {
    B64[c.charCodeAt(0)] = i;
  });

interface Mapped {
  length: number;
  offsets: Int32Array;
  sources: Int32Array;
  names: string[];
}

function lineStarts(text: string): number[] {
  const starts = [0];
  for (let i = 0; i < text.length; i++) if (text.charCodeAt(i) === 10) starts.push(i + 1);
  return starts;
}

function decode(mappings: string, starts: number[]): { offsets: Int32Array; sources: Int32Array } {
  const offsets: number[] = [];
  const sources: number[] = [];
  let line = 0;
  let column = 0;
  let source = 0;
  let sourceLine = 0;
  let sourceColumn = 0;
  let name = 0;
  let i = 0;
  const fields: number[] = [];
  while (i < mappings.length) {
    const c = mappings.charCodeAt(i);
    if (c === 59) {
      line += 1;
      column = 0;
      i += 1;
      continue;
    }
    if (c === 44) {
      i += 1;
      continue;
    }
    fields.length = 0;
    while (i < mappings.length) {
      const ch = mappings.charCodeAt(i);
      if (ch === 44 || ch === 59) break;
      let value = 0;
      let shift = 0;
      let digit = 0;
      do {
        digit = B64[mappings.charCodeAt(i++)];
        value += (digit & 31) * 2 ** shift;
        shift += 5;
      } while (digit & 32);
      fields.push(value % 2 === 1 ? -Math.floor(value / 2) : Math.floor(value / 2));
    }
    column += fields[0];
    let mapped = -1;
    if (fields.length >= 4) {
      source += fields[1];
      sourceLine += fields[2];
      sourceColumn += fields[3];
      if (fields.length >= 5) name += fields[4];
      mapped = source;
    }
    offsets.push((starts[line] ?? starts[starts.length - 1]) + column);
    sources.push(mapped);
  }
  return { offsets: Int32Array.from(offsets), sources: Int32Array.from(sources) };
}

const loaded = new Map<string, Mapped | null>();
function load(name: string): Mapped | null {
  if (loaded.has(name)) return loaded.get(name)!;
  const script = scripts.get(name);
  const map = maps.get(name);
  let result: Mapped | null = null;
  if (script && map) {
    const text = readFileSync(script, "utf8");
    const parsed = JSON.parse(readFileSync(map, "utf8")) as { sources: string[]; mappings: string };
    const { offsets, sources } = decode(parsed.mappings, lineStarts(text));
    result = { length: text.length, offsets, sources, names: parsed.sources };
  }
  loaded.set(name, result);
  return result;
}

const table = new Map<string, number>();
const index = (path: string): number => {
  let i = table.get(path);
  if (i === undefined) {
    i = table.size;
    table.set(path, i);
  }
  return i;
};

function upperBound(values: Int32Array, target: number): number {
  let lo = 0;
  let hi = values.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (values[mid] <= target) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

function scriptName(url: string): string {
  try {
    return basename(new URL(url).pathname);
  } catch {
    return basename(url.split(/[?#]/)[0]);
  }
}

const rows: unknown[] = [];
const unmatched = new Map<string, number>();
let mismatched = 0;
for (const input of inputs) {
  for (const text of readFileSync(input, "utf8").split("\n")) {
    if (!text) continue;
    const row = JSON.parse(text) as {
      js: Record<string, number[]>;
      jsLength: Record<string, number>;
      css: string[];
      [key: string]: unknown;
    };
    const touched = new Set<number>();
    const misses: string[] = [];
    for (const [url, ranges] of Object.entries(row.js)) {
      const name = scriptName(url);
      const mapped = load(name);
      if (!mapped) {
        const where = url.replace(/^https?:\/\/[^/]+/, "").replace(/[0-9a-f-]{8,}/gi, "*");
        unmatched.set(where, (unmatched.get(where) ?? 0) + 1);
        misses.push(url.slice(0, 160));
        continue;
      }
      const length = row.jsLength[url];
      if (length !== undefined && length !== mapped.length) {
        mismatched += 1;
        misses.push(`length ${length} != ${mapped.length}: ${url.slice(0, 120)}`);
        continue;
      }
      for (let r = 0; r < ranges.length; r += 2) {
        const start = ranges[r];
        const end = ranges[r + 1];
        let j = Math.max(upperBound(mapped.offsets, start) - 1, 0);
        while (j < mapped.offsets.length && mapped.offsets[j] < end) {
          const source = mapped.sources[j];
          if (source >= 0) touched.add(index(mapped.names[source]));
          j += 1;
        }
      }
    }
    const { js: _js, jsLength: _lengths, ...rest } = row;
    rows.push({
      ...rest,
      css: row.css.map(scriptName),
      jsFiles: [...touched].sort((a, b) => a - b),
      // Every script the row ran any of, matched to the build or not: the chunk-level reach.
      loadedChunks: Object.keys(row.js).map(scriptName),
      jsMisses: misses,
    });
  }
}

// Each chunk's and style sheet's sources, from its map: what a change to a source can reach at
// most, and the web build's whole source list.
const chunks: Record<string, number[]> = {};
for (const [name, mapPath] of maps) {
  try {
    const parsed = JSON.parse(readFileSync(mapPath, "utf8")) as { sources?: string[] };
    chunks[relative(dist, scripts.get(name) ?? sheets.get(name) ?? mapPath)] = (parsed.sources ?? []).map(index);
  } catch {
    chunks[name] = [];
  }
}

writeFileSync(
  outPath,
  JSON.stringify({
    files: [...table.keys()],
    rows,
    chunks,
    unmatched: Object.fromEntries(unmatched),
    mismatched,
    distFiles: files.map((path) => relative(dist, path)),
  })
);
console.log(
  `js-map: ${rows.length} rows, ${table.size} sources, ${Object.keys(chunks).length} maps, ` +
    `${unmatched.size} unmatched script names, ${mismatched} length mismatches`
);
