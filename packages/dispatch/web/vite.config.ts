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
import { codeMetaName, ENTRY_META, type FirstByteCode } from "./src/features/shell/first-byte-code";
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
 * Writes into index.html's head, ahead of the head script, the code of each page an address draws
 * as it loads whose code loads apart from the entry (src/features/shell/first-byte-code.ts): for
 * each of `pages`, the module the page's chunk holds (a chunk Rollup shares with other code gives
 * it no facade, so the chunk is found by its modules), a meta element (`codeMetaName`) whose
 * content is the path of that chunk and of every chunk it imports but the page's entry, its whole
 * import closure; and a meta element (`ENTRY_META`) whose content is the path of the entry's own
 * chunk. The head script preloads the entry and then the page's code the address draws at the
 * first byte (`preloadAtFirstByte`; dispatch://INFRA-2918, the architect's Option A). A build
 * whose bundle holds no entry, or no chunk of its own for one of the pages, fails: that page's
 * code would be in the entry, and every address would evaluate it there. The dev server serves no
 * bundle, and writes none.
 */
export function firstByteCode(
  pages: Readonly<Record<FirstByteCode, string>> = {
    inbox: fileURLToPath(new URL("src/features/inbox/Inbox.tsx", import.meta.url)),
    "project-page": fileURLToPath(new URL("src/features/project/ProjectPage.tsx", import.meta.url)),
  }
): Plugin {
  let base = "/";
  return {
    name: "first-byte-code",
    configResolved(config) {
      base = config.base;
    },
    transformIndexHtml: {
      order: "post",
      handler(html, { bundle }) {
        if (bundle === undefined) return html;
        const chunks = Object.values(bundle).flatMap((one) => (one.type === "chunk" ? [one] : []));
        const entries = new Set(chunks.filter((one) => one.isEntry).map((one) => one.fileName));
        /** The path of `fileName` and of every chunk it imports but an entry, each once. */
        const closure = (fileName: string, paths: string[] = []): string[] => {
          if (entries.has(fileName) || paths.includes(fileName)) return paths;
          paths.push(fileName);
          const chunk = bundle[fileName];
          if (chunk?.type === "chunk") for (const next of chunk.imports) closure(next, paths);
          return paths;
        };
        const entry = chunks.find((one) => one.isEntry);
        if (entry === undefined) throw new Error("the build holds no entry chunk to preload");
        const metas: { content: string; name: string }[] = [
          { content: `${base}${entry.fileName}`, name: ENTRY_META },
        ];
        for (const [code, module] of Object.entries(pages) as [FirstByteCode, string][]) {
          const own = chunks.find((one) => one.moduleIds.includes(module));
          if (own === undefined || own.isEntry) {
            throw new Error(`the build holds no chunk of its own for ${module} to preload`);
          }
          const content = closure(own.fileName)
            .map((path) => `${base}${path}`)
            .join(" ");
          metas.push({ content, name: codeMetaName(code) });
        }
        // Right after the page's `<meta charset>`, which the HTML standard wants within the
        // document's first 1024 bytes, and so still ahead of the head script that reads them.
        const charset = /<meta\s+charset=[^>]*>/i.exec(html);
        if (charset === null) throw new Error("index.html holds no <meta charset> to write after");
        const at = charset.index + charset[0].length;
        const written = metas
          .map(({ content, name }) => `\n    <meta name="${name}" content="${content}" />`)
          .join("");
        return `${html.slice(0, at)}${written}${html.slice(at)}`;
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
  plugins: [
    react(),
    tailwindcss(),
    notices.page,
    headScript(),
    firstByteCode(),
    precompressedAssets,
  ],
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
      "@legion/contracts/dispatch-snippet": fileURLToPath(
        new URL("../../contracts/src/dispatch-snippet.ts", import.meta.url)
      ),
      "@legion/contracts/dispatch-tools": fileURLToPath(
        new URL("../../contracts/src/dispatch-tools.ts", import.meta.url)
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
    // The two largest chunks are ECharts (an `index-*.js` of 1,134,772 bytes), which the Evals
    // tab's merge timeline loads once it is opened (features/evals/OpenTimeline.tsx,
    // features/delivery/Timeline.tsx), and the entry, 918,351 bytes raw, both past Vite's 500 kB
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
