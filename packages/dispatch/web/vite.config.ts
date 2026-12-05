import { mkdir, readdir, rename } from "node:fs/promises";
import { createRequire } from "node:module";
import { basename, dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin, type Rollup } from "vite";
import {
  type GeneratedCode,
  packageRoot,
  thirdPartyNotices,
  viteBundleInputs,
  viteRuntimeGeneratedCode,
} from "../../../scripts/third-party-notices";
import { precompressAssets } from "./src/precompressed-assets";

/**
 * `decode-named-character-reference`'s DOM-free implementation, which micromark decodes every
 * named character reference through in every bundle this config builds. The package's `browser`
 * export condition is a module whose body is `document.createElement('i')`, and Vite resolves a
 * Web Worker's bundle with the client's conditions, so the parse worker
 * (features/refs/markdown-parse.worker.ts) would throw before its first message. Its default
 * condition answers from the `character-entities` table instead - the table Bun, Node, the unit
 * suites and the pmdoc fixture generator already run - so a body reads the same above and below
 * the parse worker's threshold, and the same as the generator that pins Go's fixtures
 * (sjawhar/legion#2519), for 11.6 KB gzipped on the page's bundle.
 *
 * The package publishes no `./index.js` subpath, so the file is resolved rather than named: from
 * the editor, which `micromark-core-commonmark` is a dependency of, and from that package, which
 * decodes references with it. `require`'s own conditions hold no `browser`, so this is `index.js`.
 */
const proofEditor = createRequire(
  fileURLToPath(new URL("../../proof-editor/src/lib-headless.ts", import.meta.url))
);
const characterReferenceDecoder = createRequire(
  proofEditor.resolve("micromark-core-commonmark")
).resolve("decode-named-character-reference");
const vite = packageRoot("vite", fileURLToPath(new URL(".", import.meta.url)));
/**
 * The code the build emits from no source file it records: Vite's own helpers (module preload,
 * and the CommonJS interop of the @rollup/plugin-commonjs build Vite 5 carries inside it), the
 * wrappers that interop puts around a CommonJS module, whose own file the build records, and the
 * source map the build writes of each chunk (`build.sourcemap`), of modules the chunk holds,
 * which `hiddenSourceMaps` then moves to dist/source-maps.
 */
const GENERATED_CODE: GeneratedCode[] = [
  viteRuntimeGeneratedCode(vite),
  { id: /^\0(commonjsHelpers\.js|commonjs-dynamic-modules)$/, packages: [vite] },
  { id: /^\0\/.*\?commonjs-(module|exports)$/, packages: [] },
  { id: /\.js\.map$/, packages: [] },
];

/**
 * Writes dist/THIRD_PARTY_NOTICES.txt, which Dispatch serves at /THIRD_PARTY_NOTICES.txt as text:
 * the license of every third-party package the build copies into dist.
 *
 * A Web Worker (`new Worker(new URL(…), …)`) is a bundle of its own, built while the page's build
 * transforms the module that creates it, so before the page's bundle is generated; the page's
 * build then copies the worker's files in as assets that name no source. So `worker`, the plugin
 * of each worker bundle, records that bundle's files and inputs, and `page` leaves those files
 * out of the page's bundle and adds those inputs to its own.
 */
function thirdPartyNoticesFile(): { page: Plugin; worker: () => Plugin } {
  let root = "";
  const workerFiles = new Set<string>();
  const workerInputs = new Set<string>();
  return {
    page: {
      name: "third-party-notices",
      apply: "build",
      configResolved(config) {
        root = config.root;
      },
      async generateBundle(_options, bundle) {
        const pageBundle = Object.fromEntries(
          Object.entries(bundle).filter(([fileName]) => !workerFiles.has(fileName))
        );
        const inputs = await viteBundleInputs(this, pageBundle, root, GENERATED_CODE);
        for (const input of workerInputs) inputs.add(input);
        this.emitFile({
          type: "asset",
          fileName: "THIRD_PARTY_NOTICES.txt",
          source: await thirdPartyNotices(inputs, root),
        });
      },
    },
    worker: () => ({
      name: "third-party-notices-worker",
      apply: "build",
      async generateBundle(_options, bundle) {
        for (const fileName of Object.keys(bundle)) workerFiles.add(fileName);
        for (const input of await viteBundleInputs(this, bundle, root, GENERATED_CODE)) {
          workerInputs.add(input);
        }
      },
    }),
  };
}

const notices = thirdPartyNoticesFile();

/**
 * The repository's root, below which each source map names its sources: this file is
 * `packages/dispatch/web/vite.config.ts`.
 */
const repoRoot = fileURLToPath(new URL("../../..", import.meta.url));

/**
 * The source map options of the page's bundle and of each worker's (`build.sourcemap` is
 * "hidden"). A map holds no source text, and names each source by its path from the repository's
 * root, such as `packages/dispatch/web/src/main.tsx`, so it names no directory of the machine
 * that built it. Rollup hands the transform each source as a path relative to the map's directory,
 * and the map's own path: the page's maps are below the out dir's `assets/`, and a worker's below
 * `assets/` of the working directory, since Vite generates a worker's bundle in memory with no out
 * dir and writes its files into the page's `assets/` later. So the source resolves against the
 * map's directory to its file either way. Rollup writes the answer with forward slashes.
 */
const sourceMapOutput: Rollup.OutputOptions = {
  sourcemapExcludeSources: true,
  sourcemapPathTransform: (source, sourcemapPath) =>
    relative(repoRoot, resolve(dirname(sourcemapPath), source)),
};

/**
 * Puts each source map of the build in dist/source-maps, outside dist/assets, the files the
 * server publishes, and keeps every map free of source text.
 *
 * Vite writes the map again for each chunk whose preload calls it rewrites
 * (`vite:build-import-analysis`), after Rollup has written it, and that map holds a
 * `sourcesContent` of nulls; `generateBundle`, ordered after every plugin's own, takes the key out.
 *
 * `writeBundle` moves each map below dist/assets to dist/source-maps, under its own file name.
 * The plugin is in the page's plugin list alone, as `precompressedAssets` is and for the same
 * reason: the page's build writes each worker bundle and its map into the same assets directory
 * as files of its own bundle, so one pass once it has written them reaches every map. Of two maps
 * of one name, the move would keep only the second, so the build refuses two.
 *
 * Rollup runs the `writeBundle` hooks of different plugins at once unless a hook is `sequential`.
 * This one is: it starts once the hooks of the plugins before it have finished, and the hooks of
 * the plugins after it, `precompressedAssets` among them, start once it has finished. So
 * `precompressAssets` never lists dist/assets while a map is moved out of it.
 */
const hiddenSourceMaps: Plugin = {
  name: "hidden-source-maps",
  apply: "build",
  generateBundle: {
    order: "post",
    handler(_options, bundle) {
      for (const file of Object.values(bundle)) {
        if (file.type !== "asset" || !file.fileName.endsWith(".map")) continue;
        const text =
          typeof file.source === "string" ? file.source : Buffer.from(file.source).toString();
        if (!text.includes('"sourcesContent"')) continue;
        const { sourcesContent: _, ...map } = JSON.parse(text);
        file.source = JSON.stringify(map);
      }
    },
  },
  writeBundle: {
    sequential: true,
    async handler(options) {
      if (options.dir === undefined) {
        throw new Error("hidden-source-maps: the build names no output directory");
      }
      const assets = join(options.dir, "assets");
      const sourceMaps = join(options.dir, "source-maps");
      const maps = (await readdir(assets, { recursive: true, encoding: "utf8" })).filter((name) =>
        name.endsWith(".map")
      );
      const names = new Set<string>();
      for (const map of maps) {
        const name = basename(map);
        if (names.has(name)) {
          throw new Error(`hidden-source-maps: two source maps are named ${name}`);
        }
        names.add(name);
      }
      await mkdir(sourceMaps, { recursive: true });
      await Promise.all(
        maps.map((map) => rename(join(assets, map), join(sourceMaps, basename(map))))
      );
    },
  },
};

/**
 * Writes a brotli and a gzip copy beside each JavaScript, CSS and SVG file of the build worth
 * compressing (src/precompressed-assets.ts), which Dispatch sends to a browser that takes that
 * encoding. It is in the page's plugin list alone: the page's build writes each worker bundle into
 * the same assets directory as files of its own bundle, so one pass once it has written them
 * covers every file.
 */
const precompressedAssets: Plugin = {
  name: "precompressed-assets",
  apply: "build",
  async writeBundle(options) {
    if (options.dir === undefined) {
      throw new Error("precompressed-assets: the build names no output directory");
    }
    await precompressAssets(join(options.dir, "assets"));
  },
};

export default defineConfig({
  root: "web",
  plugins: [react(), tailwindcss(), notices.page, hiddenSourceMaps, precompressedAssets],
  // The Mermaid worker (features/refs/mermaid-render.worker.ts) is created with
  // `{ type: "module" }`, so it is bundled as an ES module.
  worker: {
    format: "es",
    plugins: () => [notices.worker()],
    rollupOptions: { output: sourceMapOutput },
  },
  define: {
    // Keep the entry chunk distinct across deployments, including no-source-change image rebuilds.
    // DISPATCH_BUILD, where a caller sets it, wins over GITHUB_SHA, which is the run's commit and
    // not always the one built, and over the clock, which differs per build. Its one caller,
    // packages/envoy/scripts/build-dispatch-build.sh, sets it to the commit it builds, so one
    // commit builds the same bytes in every run. No script in packages/dispatch sets it: the
    // two-process rows take a B of their own from a release's web dist, not from this commit.
    __DISPATCH_BUILD__: JSON.stringify(
      process.env.DISPATCH_BUILD ?? process.env.GITHUB_SHA ?? Date.now().toString()
    ),
  },
  resolve: {
    // The source-only editor and Dispatch both reach this constructor. Historical-version
    // rendering passes a Proof document to Dispatch's DOMSerializer, so Vite must emit one
    // module identity rather than one per workspace import path.
    dedupe: ["prosemirror-model"],
    alias: {
      "decode-named-character-reference": characterReferenceDecoder,
      // Every subpath of `@legion/contracts` this tree reads, named before the package itself:
      // Vite's alias matches a prefix, so `@legion/contracts` alone would resolve every subpath
      // to a path inside `index.ts`. The subpaths are what keeps the barrel out of this bundle
      // - one import of it reaches every module of the package, and rollup may drop none whose
      // top level builds anything, so one constant read through it would bring the whole
      // `DISPATCH_TEXT_REFERENCES` table and zod's schema modules with it. Each is published by
      // that package's own `exports`, which
      // is what Bun, tsc and every other consumer read. Three keys are read by no shipped module
      // of this bundle today - `dispatch-api` by nothing in the repository,
      // `dispatch-text-references` by two Bun tests, and `dispatch-tools` by a type import
      // (`features/issue/parent-status/useParentStatusMove.ts`, which the build erases), Bun
      // tests and browser rows, all of which Bun and Playwright resolve through `exports` - and
      // those keys are kept so that a value import of one resolves to its module rather than
      // being rewritten into `index.ts` by the bare key below it. `legion-api` has no key: the
      // dashboard imports it as types alone, which the build erases.
      "@legion/contracts/actor-label": fileURLToPath(
        new URL("../../contracts/src/actor-label.ts", import.meta.url)
      ),
      "@legion/contracts/agent-stream": fileURLToPath(
        new URL("../../contracts/src/agent-stream.ts", import.meta.url)
      ),
      "@legion/contracts/claim-holds": fileURLToPath(
        new URL("../../contracts/src/claim-holds.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-api": fileURLToPath(
        new URL("../../contracts/src/dispatch-api.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-api-constants": fileURLToPath(
        new URL("../../contracts/src/dispatch-api-constants.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-api-graph": fileURLToPath(
        new URL("../../contracts/src/dispatch-api-graph.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-api-limits": fileURLToPath(
        new URL("../../contracts/src/dispatch-api-limits.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-block-ref": fileURLToPath(
        new URL("../../contracts/src/dispatch-block-ref.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-href": fileURLToPath(
        new URL("../../contracts/src/dispatch-href.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-issue-tabs": fileURLToPath(
        new URL("../../contracts/src/dispatch-issue-tabs.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-mention-sign": fileURLToPath(
        new URL("../../contracts/src/dispatch-mention-sign.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-mentions": fileURLToPath(
        new URL("../../contracts/src/dispatch-mentions.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-text-references": fileURLToPath(
        new URL("../../contracts/src/dispatch-text-references.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-text-rules": fileURLToPath(
        new URL("../../contracts/src/dispatch-text-rules.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-writing-boxes": fileURLToPath(
        new URL("../../contracts/src/dispatch-writing-boxes.ts", import.meta.url)
      ),
      "@legion/contracts/elapsed-text": fileURLToPath(
        new URL("../../contracts/src/elapsed-text.ts", import.meta.url)
      ),
      "@legion/contracts/github-addresses": fileURLToPath(
        new URL("../../contracts/src/github-addresses.ts", import.meta.url)
      ),
      "@legion/contracts/github-repository-names": fileURLToPath(
        new URL("../../contracts/src/github-repository-names.ts", import.meta.url)
      ),
      "@legion/contracts/ids": fileURLToPath(
        new URL("../../contracts/src/ids.ts", import.meta.url)
      ),
      "@legion/contracts/legion-roles": fileURLToPath(
        new URL("../../contracts/src/legion-roles.ts", import.meta.url)
      ),
      "@legion/contracts/related-forms": fileURLToPath(
        new URL("../../contracts/src/related-forms.ts", import.meta.url)
      ),
      "@legion/contracts/reference-spans": fileURLToPath(
        new URL("../../contracts/src/reference-spans.ts", import.meta.url)
      ),
      "@legion/contracts/step-answers": fileURLToPath(
        new URL("../../contracts/src/step-answers.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-snippet": fileURLToPath(
        new URL("../../contracts/src/dispatch-snippet.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-tools": fileURLToPath(
        new URL("../../contracts/src/dispatch-tools.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-tools-constants": fileURLToPath(
        new URL("../../contracts/src/dispatch-tools-constants.ts", import.meta.url)
      ),
      "@legion/contracts/http-status": fileURLToPath(
        new URL("../../contracts/src/http-status.ts", import.meta.url)
      ),
      "@legion/contracts/text-cut": fileURLToPath(
        new URL("../../contracts/src/text-cut.ts", import.meta.url)
      ),
      "@legion/contracts": fileURLToPath(new URL("../../contracts/src/index.ts", import.meta.url)),
      "@legion/proof-editor/document-json": fileURLToPath(
        new URL("../../proof-editor/src/document-json.ts", import.meta.url)
      ),
      "@legion/proof-editor/headless": fileURLToPath(
        new URL("../../proof-editor/src/lib-headless.ts", import.meta.url)
      ),
      "@legion/proof-editor/mermaid": fileURLToPath(
        new URL("../../proof-editor/src/mermaid-svg.ts", import.meta.url)
      ),
      "@legion/proof-editor/mermaid-render": fileURLToPath(
        new URL("../../proof-editor/src/mermaid-render.ts", import.meta.url)
      ),
      "@legion/proof-editor/style.css": fileURLToPath(
        new URL("../../proof-editor/src/lib.css", import.meta.url)
      ),
      "@legion/proof-editor/block-nesting": fileURLToPath(
        new URL("../../proof-editor/src/block-nesting.ts", import.meta.url)
      ),
      "@legion/proof-editor/raw-html": fileURLToPath(
        new URL("../../proof-editor/src/raw-html.ts", import.meta.url)
      ),
      "@legion/proof-editor": fileURLToPath(
        new URL("../../proof-editor/src/lib.ts", import.meta.url)
      ),
      // The upstream package declares no main, no module, no types, no exports and no files,
      // so it publishes no entry point at all and the editor's upstream imports reach its
      // src/ by path. Same mapping as packages/proof-editor/tsconfig.json, which Bun and tsc read.
      "proof-sdk-upstream/src": fileURLToPath(
        new URL("../../proof-editor/node_modules/proof-sdk-upstream/src", import.meta.url)
      ),
    },
  },
  build: {
    outDir: "dist",
    // Each chunk's source map, which `hiddenSourceMaps` moves to dist/source-maps; "hidden"
    // adds no `sourceMappingURL` comment to the chunk, so a browser never fetches a map.
    sourcemap: "hidden",
    rollupOptions: { output: sourceMapOutput },
    // The largest chunk is the entry (`index-*.js`, 1,236,176 bytes raw), past Vite's 500 kB
    // default and past this limit, so every build warns about it. ECharts is in
    // `echarts-parts-*.js` (541,778 bytes), the chunk of features/delivery/echarts-parts.ts,
    // which registers only the parts the Delivery timeline draws and which only the Delivery page
    // loads. `web/scripts/today-chunks.ts` (rule 4) holds the ECharts chunks to 600,000 bytes,
    // and this limit matches it (Vite counts it in thousands of characters of a chunk's code), so
    // the build also warns about any other chunk that grows past it.
    // beautiful-mermaid and ELK live only in the Mermaid worker's bundle
    // (features/refs/mermaid-render.worker.ts, 1,565,608 bytes), fetched once a body or a
    // document holds a mermaid block; Vite emits it as an asset and holds it to no chunk limit.
    // The editor's lazy chunk (`lib-*.js`, 198,591 bytes) carries none of the renderer.
    chunkSizeWarningLimit: 600,
    emptyOutDir: true,
  },
  server: {
    proxy: {
      "/api": "http://localhost:8766",
      "/auth": "http://localhost:8766",
      "/ws": {
        target: "ws://localhost:8766",
        ws: true,
      },
    },
  },
});
