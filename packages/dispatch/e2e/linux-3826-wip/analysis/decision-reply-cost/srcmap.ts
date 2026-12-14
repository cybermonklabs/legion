// Maps a CPU profile frame of the served build to its source through a rebuilt dist's source maps,
// matching each served chunk to the rebuilt chunk of the same name stem.
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { basename, join } from "node:path";

const store = "/legion/workspaces/cybermonklabs/legion/linux-3826/node_modules/.bun";
const found = readdirSync(store).filter((n) => n.startsWith("@jridgewell+trace-mapping@")).sort().at(-1);
const tm = await import(join(store, found ?? "", "node_modules/@jridgewell/trace-mapping/dist/trace-mapping.mjs"));

const reactLines: [number, string][] = [];
readFileSync(
  join(store, "react-dom@19.2.8+0f58469d5b3bd39f/node_modules/react-dom/cjs/react-dom-client.production.js"),
  "utf8"
)
  .split("\n")
  .forEach((line, i) => {
    const m = /^\s*function ([A-Za-z_$][\w$]*)\(/.exec(line);
    if (m) reactLines.push([i + 1, m[1]]);
  });
function reactName(line: number): string {
  let best = "?";
  for (const [l, n] of reactLines) if (l <= line) best = n;
  return best;
}

export interface Frame {
  functionName: string;
  url: string;
  lineNumber: number;
  columnNumber: number;
}

/** `servedLog` and `dist/../build.log` are the two builds' Vite logs: a served chunk maps to the
 *  rebuilt chunk of the same name stem and the same reported size. */
export function placer(dist: string, servedLog: string): (frame: Frame) => string {
  const sizes = (log: string) =>
    [...readFileSync(log, "utf8").matchAll(/dist\/assets\/([\w-]+\.js)\s+([\d,.]+ kB)/g)].map(
      (m) => ({ file: m[1], size: m[2], stem: m[1].replace(/-[\w-]{8}\.js$/, "") })
    );
  const rebuilt = sizes(join(dist, "..", "build.log"));
  const served = new Map<string, string>();
  for (const s of sizes(servedLog)) {
    const match = rebuilt.find((r) => r.stem === s.stem && r.size === s.size);
    if (match !== undefined) served.set(s.file, match.file);
  }
  const mapOf = (file: string) =>
    [join(dist, "source-maps", `${file}.map`), join(dist, "assets", `${file}.map`)].find(existsSync);
  const loaded = new Map<string, unknown>();
  const cache = new Map<string, string>();
  return (frame) => {
    if (frame.url === "") return frame.functionName || "(native)";
    const key = `${frame.url}:${frame.lineNumber}:${frame.columnNumber}:${frame.functionName}`;
    const hit = cache.get(key);
    if (hit !== undefined) return hit;
    const file = basename(new URL(frame.url, "http://x").pathname);
    let map = loaded.get(file);
    if (map === undefined) {
      const twin = served.get(file);
      const path = twin === undefined ? undefined : mapOf(twin);
      map = path === undefined ? null : new tm.TraceMap(readFileSync(path, "utf8"));
      loaded.set(file, map);
    }
    let out: string;
    if (map === null) out = `${frame.functionName || "(anon)"} ${file}`;
    else {
      const pos = tm.originalPositionFor(map, { column: frame.columnNumber, line: frame.lineNumber + 1 });
      const source: string = pos.source ?? file;
      const pkg = /node_modules\/(?:\.bun\/[^/]+\/node_modules\/)?((?:@[^/]+\/)?[^/]+)/.exec(source)?.[1];
      if (pkg === "react-dom") out = `react:${reactName(pos.line ?? 0)}`;
      else {
        const mod = pkg ?? source.replace(/^.*?packages\//, "").replace("dispatch/web/src/", "");
        out = `${pos.name ?? frame.functionName ?? "(anon)"} ${mod}:${pos.line ?? "?"}`;
      }
    }
    cache.set(key, out);
    return out;
  };
}
