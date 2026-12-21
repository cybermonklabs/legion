/** The pair verdict of `e2e/two-builds-pair.ts`: which files of two web dists a page loads lazily,
 *  and which of them only one build holds - the witnesses a roll row fetches from the surviving
 *  process after the outgoing one stopped.
 *
 *  Each row builds its dists in a directory of its own from the fixtures under
 *  `fixtures/two-builds-pair/<name>/`: `index.html` copied as Vite wrote it, and `assets.txt`,
 *  the dist's file list with the compressed copies and source maps left out. They are captured
 *  from `bun run build:web` (for `head`) and
 *  `packages/envoy/scripts/build-dispatch-build.sh --commit legion-envoy-v35.106.0 --out <dir>`
 *  (for the release) by copying `index.html` and running
 *  `find assets -type f ! -name '*.br' ! -name '*.gz' ! -name '*.map' | LC_ALL=C sort > assets.txt`
 *  inside the dist directory. A file's bytes are its own path, unless the row sets them, so two
 *  dists hold a file with the same bytes exactly where both lists name it.
 */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { lazyFiles, pairVerdict, readDist } from "../two-builds-pair";

const fixtures = fileURLToPath(new URL("fixtures/two-builds-pair", import.meta.url));
const makeDirectory = temporaryDirectories("two-builds-pair");

/** The two captured builds: this tree's head and the release legion-envoy-v35.106.0. */
type Captured = "head" | "legion-envoy-v35.106.0";

/** What a captured `index.html` names, read from the capture itself so a row can say it. */
const headEntry = "/assets/index-Dio7WxLP.js";
const headStylesheet = "/assets/index-OW9-9ML4.css";
const releaseEntry = "/assets/index-BTq_5I2e.js";

interface DistShape {
  /** The `index.html` to write, the captured one where unset. */
  readonly page?: string;
  /** The files under `assets/`, by path from the dist, the captured list where unset. */
  readonly assets?: readonly string[];
  /** Bytes for a file, by its path from the dist; every other file's bytes are its path. */
  readonly bytes?: Readonly<Record<string, string>>;
}

function capturedPage(name: Captured): string {
  return readFileSync(join(fixtures, name, "index.html"), "utf8");
}

function capturedAssets(name: Captured): string[] {
  return readFileSync(join(fixtures, name, "assets.txt"), "utf8")
    .split("\n")
    .filter(Boolean);
}

/** A web dist in a directory of this row's own, built from the capture `name`. */
function distFrom(name: Captured, shape: DistShape = {}): string {
  const dist = makeDirectory();
  writeFileSync(join(dist, "index.html"), shape.page ?? capturedPage(name));
  for (const file of shape.assets ?? capturedAssets(name)) {
    mkdirSync(dirname(join(dist, file)), { recursive: true });
    writeFileSync(join(dist, file), shape.bytes?.[file] ?? file);
  }
  return dist;
}

/** A runfiles copy of a real dist, with each file a symbolic link. */
function linkedDist(real: string, files: readonly string[]): string {
  const runfiles = makeDirectory();
  symlinkSync(join(real, "index.html"), join(runfiles, "index.html"));
  for (const file of files) {
    mkdirSync(dirname(join(runfiles, file)), { recursive: true });
    symlinkSync(join(real, file), join(runfiles, file));
  }
  return runfiles;
}

test("the lazy files of a captured dist are every script and stylesheet its index.html does not name", () => {
  const lazy = lazyFiles(readDist(distFrom("head")));

  // The capture names its entry chunk and its stylesheet, and no module preload.
  expect(lazy).not.toContain(headEntry);
  expect(lazy).not.toContain(headStylesheet);
  // The workers are loaded by the code, never by the page, so each is lazy.
  expect(lazy).toContain("/assets/markdown-parse.worker-CEkQcQ-d.js");
  expect(lazy).toContain("/assets/mermaid-render.worker-zV4qaloj.js");
  // Each route's chunk is too.
  expect(lazy).toContain("/assets/IssuePage-Cb5SCwaa.js");
  // The capture lists 70 scripts and stylesheets beside 9 pictures and fonts; the page names two.
  expect(lazy).toHaveLength(68);
  expect(lazy.filter((file) => !/\.(js|css)$/.test(file))).toEqual([]);

  // A module preload Vite writes into the page is the page's, so it leaves the lazy files.
  const preloaded = distFrom("head", {
    page: capturedPage("head").replace(
      "</head>",
      '<link rel="modulepreload" crossorigin href="/assets/IssuePage-Cb5SCwaa.js">\n  </head>'
    ),
  });
  const lazyWithPreload = lazyFiles(readDist(preloaded));
  expect(lazyWithPreload).not.toContain("/assets/IssuePage-Cb5SCwaa.js");
  expect(lazyWithPreload).toHaveLength(67);
});

test("two dists with the same files and bytes are one build, and need a retention pair", () => {
  const verdict = pairVerdict(readDist(distFrom("head")), readDist(distFrom("head")));

  expect(verdict).toEqual({
    verdict: "one build",
    aToB: [],
    bToA: [],
    lacking: ["A→B", "B→A"],
    needsRetention: true,
  });
});

test("a pair whose only different file is its entry chunk has no witness either way, and needs a retention pair", () => {
  const otherEntry = "/assets/index-0ther000.js";
  const b = distFrom("head", {
    page: capturedPage("head").replace(headEntry, otherEntry),
    assets: capturedAssets("head").map((file) =>
      `/${file}` === headEntry ? otherEntry.slice(1) : file
    ),
  });

  const verdict = pairVerdict(readDist(distFrom("head")), readDist(b));

  expect(verdict).toEqual({
    verdict: "two builds",
    aToB: [],
    bToA: [],
    lacking: ["A→B", "B→A"],
    needsRetention: true,
  });
});

test("a pair with an outgoing-only lazy file in one direction alone needs a retention pair, naming the direction", () => {
  const extra = "assets/OnlyOneBuild-x1y2z3.js";
  const withExtra = readDist(distFrom("head", { assets: [...capturedAssets("head"), extra] }));
  const captured = readDist(distFrom("head"));

  expect(pairVerdict(withExtra, captured)).toEqual({
    verdict: "two builds",
    aToB: [`/${extra}`],
    bToA: [],
    lacking: ["B→A"],
    needsRetention: true,
  });
  expect(pairVerdict(captured, withExtra)).toEqual({
    verdict: "two builds",
    aToB: [],
    bToA: [`/${extra}`],
    lacking: ["A→B"],
    needsRetention: true,
  });
});

test("a pair with outgoing-only lazy files both ways needs none, and names each witness", () => {
  const a = readDist(distFrom("head"));
  const b = readDist(distFrom("legion-envoy-v35.106.0"));

  const verdict = pairVerdict(a, b);

  expect(verdict.verdict).toBe("two builds");
  expect(verdict.lacking).toEqual([]);
  expect(verdict.needsRetention).toBe(false);
  // The two captures differ in 53 scripts each way, and one of each 53 is the entry chunk, which
  // the page names and so is no lazy file.
  expect(verdict.aToB).toHaveLength(52);
  expect(verdict.bToA).toHaveLength(52);
  expect(verdict.aToB).toContain("/assets/IssuePage-Cb5SCwaa.js");
  expect(verdict.bToA).toContain("/assets/IssuePage-CLIsDGwL.js");
  expect(verdict.aToB).not.toContain(headEntry);
  expect(verdict.bToA).not.toContain(releaseEntry);
  // A witness is a lazy file of its own side that the other side does not hold.
  expect(verdict.aToB.filter((file) => !lazyFiles(a).includes(file) || b.files.has(file))).toEqual(
    []
  );
  expect(verdict.bToA.filter((file) => !lazyFiles(b).includes(file) || a.files.has(file))).toEqual(
    []
  );
  // The stylesheet and the workers are the same file in both, so neither is a witness.
  expect(verdict.aToB).not.toContain("/assets/markdown-parse.worker-CEkQcQ-d.js");
});

test("a dist whose files are symbolic links, as a Bazel test's runfiles hold them, reads as the files they name", () => {
  const real = pairVerdict(
    readDist(distFrom("head")),
    readDist(distFrom("legion-envoy-v35.106.0"))
  );
  const release = "legion-envoy-v35.106.0";

  const runfiles = pairVerdict(
    readDist(linkedDist(distFrom("head"), capturedAssets("head"))),
    readDist(linkedDist(distFrom(release), capturedAssets(release)))
  );

  // Read past its links, the pair holds the 52 witnesses each way the real dists hold.
  expect(runfiles).toEqual(real);
  expect(runfiles.aToB).toHaveLength(52);
  expect(runfiles.needsRetention).toBe(false);
});

test("symlinked assets with the same name but different bytes witness both directions", () => {
  const changed = "assets/IssuePage-Cb5SCwaa.js";
  const files = capturedAssets("head");
  const a = linkedDist(distFrom("head"), files);
  const b = linkedDist(
    distFrom("head", { bytes: { [changed]: "the same path with other bytes" } }),
    files
  );

  expect(pairVerdict(readDist(a), readDist(b))).toEqual({
    verdict: "two builds",
    aToB: [`/${changed}`],
    bToA: [`/${changed}`],
    lacking: [],
    needsRetention: false,
  });
});

test("a lazy file under one path with other bytes is outgoing-only", () => {
  const changed = "assets/IssuePage-Cb5SCwaa.js";
  const b = distFrom("head", { bytes: { [changed]: "the same path with other bytes" } });

  expect(pairVerdict(readDist(distFrom("head")), readDist(b))).toEqual({
    verdict: "two builds",
    aToB: [`/${changed}`],
    bToA: [`/${changed}`],
    lacking: [],
    needsRetention: false,
  });
});

test("a dist with no index.html, or one whose index.html names no entry chunk, is refused by name", () => {
  const noPage = makeDirectory();
  mkdirSync(join(noPage, "assets"));
  writeFileSync(join(noPage, "assets", "index-abc.js"), "index");
  expect(() => readDist(noPage)).toThrow(`${noPage} holds no index.html`);

  const noEntry = distFrom("head", {
    page: capturedPage("head").replace(
      `<script type="module" crossorigin src="${headEntry}"></script>`,
      ""
    ),
  });
  expect(() => readDist(noEntry)).toThrow(`${join(noEntry, "index.html")} names no entry chunk`);
});
