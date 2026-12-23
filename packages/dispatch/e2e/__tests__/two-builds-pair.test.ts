import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { lazyFiles, pairVerdict, readDist } from "../two-builds-pair";

const fixtures = fileURLToPath(new URL("fixtures/two-builds-pair", import.meta.url));
const makeDirectory = temporaryDirectories("two-builds-pair");

type Captured = "head" | "legion-envoy-v35.106.0";

const headEntry = "/assets/index-Dio7WxLP.js";
const headStylesheet = "/assets/index-OW9-9ML4.css";
const releaseEntry = "/assets/index-BTq_5I2e.js";

interface DistShape {
  readonly page?: string;
  readonly assets?: readonly string[];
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

function distFrom(name: Captured, shape: DistShape = {}): string {
  const dist = makeDirectory();
  writeFileSync(join(dist, "index.html"), shape.page ?? capturedPage(name));
  for (const file of shape.assets ?? capturedAssets(name)) {
    mkdirSync(dirname(join(dist, file)), { recursive: true });
    writeFileSync(join(dist, file), shape.bytes?.[file] ?? file);
  }
  return dist;
}

test("the lazy files of a captured dist are every script and stylesheet its index.html does not name", () => {
  const lazy = lazyFiles(readDist(distFrom("head")));

  expect(lazy).not.toContain(headEntry);
  expect(lazy).not.toContain(headStylesheet);
  expect(lazy).toContain("/assets/markdown-parse.worker-CEkQcQ-d.js");
  expect(lazy).toContain("/assets/mermaid-render.worker-zV4qaloj.js");
  expect(lazy).toContain("/assets/IssuePage-Cb5SCwaa.js");
  expect(lazy).toHaveLength(68);
  expect(lazy.filter((file) => !/\.(js|css)$/.test(file))).toEqual([]);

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
  expect(verdict.aToB).toHaveLength(52);
  expect(verdict.bToA).toHaveLength(52);
  expect(verdict.aToB).toContain("/assets/IssuePage-Cb5SCwaa.js");
  expect(verdict.bToA).toContain("/assets/IssuePage-CLIsDGwL.js");
  expect(verdict.aToB).not.toContain(headEntry);
  expect(verdict.bToA).not.toContain(releaseEntry);
  expect(verdict.aToB.filter((file) => !lazyFiles(a).includes(file) || b.files.has(file))).toEqual(
    []
  );
  expect(verdict.bToA.filter((file) => !lazyFiles(b).includes(file) || a.files.has(file))).toEqual(
    []
  );
  expect(verdict.aToB).not.toContain("/assets/markdown-parse.worker-CEkQcQ-d.js");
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
