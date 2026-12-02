import { createRequire } from "node:module";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { build, defineConfig, type Plugin } from "vite";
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
 * source map a `--sourcemap` build writes beside each chunk, of modules the chunk holds.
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

/** The element index.html holds where the head script is written. */
const HEAD_SCRIPT = "<script data-head-script></script>";

/**
 * The page's head script, web/src/head.ts (`entry`), which opens the Evals tab's live socket while
 * the page's scripts load (dispatch://INFRA-2918): a module script runs only once the document is
 * parsed and the modules it imports have loaded, so the head script is bundled on its own, with
 * every module it imports, into one classic script (an IIFE), and written whole into index.html in
 * place of HEAD_SCRIPT, in a build and in the dev server alike. The dev server builds it again at
 * the next page load once one of the modules it holds changes, and after a build that failed. Its
 * modules are the app's own, so THIRD_PARTY_NOTICES.txt lists nothing of it; a module of a package
 * it came to import would need its notice there.
 */
export function headScript(entry = fileURLToPath(new URL("src/head.ts", import.meta.url))): Plugin {
  let bundled: Promise<string> | undefined;
  /** The modules the bundle in `bundled` was built from. */
  let held = new Set<string>();
  const bundle = async () => {
    const result = await build({
      build: {
        rollupOptions: { input: entry, output: { format: "iife" } },
        write: false,
      },
      configFile: false,
      logLevel: "warn",
      publicDir: false,
    });
    const chunks = (Array.isArray(result) ? result : [result]).flatMap((one) =>
      "output" in one ? one.output : []
    );
    const [chunk] = chunks;
    if (chunks.length !== 1 || chunk?.type !== "chunk") {
      throw new Error(`${entry} bundled into ${chunks.length} files, not one script`);
    }
    // HTML ends a script at its end tag in any case.
    if (/<\/script/i.test(chunk.code)) {
      throw new Error(`${entry} bundled into a script that holds "</script", which ends it early`);
    }
    held = new Set(chunk.moduleIds);
    return chunk.code.trim();
  };
  return {
    name: "head-script",
    // The dev server's watcher reports each changed file; a build reports none.
    watchChange(id) {
      if (held.has(id)) bundled = undefined;
    },
    transformIndexHtml: {
      order: "pre",
      async handler(html) {
        if (!html.includes(HEAD_SCRIPT)) {
          throw new Error(`index.html holds no ${HEAD_SCRIPT} to write ${entry} in`);
        }
        bundled ??= bundle().catch((error: unknown) => {
          bundled = undefined;
          throw error;
        });
        const code = await bundled;
        return html.replace(HEAD_SCRIPT, () => `<script>${code}</script>`);
      },
    },
  };
}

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
  plugins: [react(), tailwindcss(), notices.page, headScript(), precompressedAssets],
  // The Mermaid worker (features/refs/mermaid-render.worker.ts) is created with
  // `{ type: "module" }`, so it is bundled as an ES module.
  worker: { format: "es", plugins: () => [notices.worker()] },
  define: {
    // Keep the entry chunk distinct across deployments, including no-source-change image rebuilds.
    // DISPATCH_BUILD wins over GITHUB_SHA, which CI sets on every step, so one job can build two
    // distinct dashboards of one commit (`bun run e2e:multiprocess`'s second build).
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
    // The two largest chunks are the entry, 1,163,903 bytes raw, and ECharts (an `index-*.js` of
    // 1,134,772 bytes), which the Evals tab's merge timeline loads once it is opened
    // (features/evals/OpenTimeline.tsx, features/delivery/Timeline.tsx), both past Vite's 500 kB
    // default.
    // beautiful-mermaid and ELK live only in the Mermaid worker's bundle
    // (features/refs/mermaid-render.worker.ts, 1,565,608 bytes), fetched once a body or a
    // document holds a mermaid block; Vite emits it as an asset and holds it to no chunk limit.
    // The editor's lazy chunk (`lib-*.js`, 204,492 bytes) carries none of the renderer.
    chunkSizeWarningLimit: 1200,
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
