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

const proofEditor = createRequire(
  createRequire(import.meta.url).resolve("@legion/proof-editor/headless")
);
const characterReferenceDecoder = createRequire(
  proofEditor.resolve("micromark-core-commonmark")
).resolve("decode-named-character-reference");
const vite = packageRoot("vite", fileURLToPath(new URL(".", import.meta.url)));
const GENERATED_CODE: GeneratedCode[] = [
  viteRuntimeGeneratedCode(vite),
  { id: /^\0(commonjsHelpers\.js|commonjs-dynamic-modules)$/, packages: [vite] },
  { id: /^\0\/.*\?commonjs-(module|exports)$/, packages: [] },
  { id: /\.js\.map$/, packages: [] },
];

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

const repoRoot = fileURLToPath(new URL("../../..", import.meta.url));

const sourceMapOutput: Rollup.OutputOptions = {
  sourcemapExcludeSources: true,
  sourcemapPathTransform: (source, sourcemapPath) =>
    relative(repoRoot, resolve(dirname(sourcemapPath), source)),
};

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

const rumSDKLoader = fileURLToPath(new URL("./src/lib/rum-sdk-loader.ts", import.meta.url));
const rumSDK: Plugin = {
  name: "dispatch-rum-sdk-loader",
  apply: "build",
  enforce: "pre",
  transform(_source, id) {
    if (id !== rumSDKLoader) return;
    const entry = this.emitFile({
      type: "chunk",
      id: fileURLToPath(new URL("./src/lib/dispatch-rum-sdk.ts", import.meta.url)),
      name: "dispatch-rum-sdk",
      preserveSignature: "strict",
    });
    return {
      code: `const url = import.meta.ROLLUP_FILE_URL_${entry};
export const importRumSDK = () => import(/* @vite-ignore */ url);`,
      map: { mappings: "" },
    };
  },
};

export default defineConfig({
  root: "web",
  plugins: [react(), tailwindcss(), notices.page, hiddenSourceMaps, precompressedAssets, rumSDK],
  worker: {
    format: "es",
    plugins: () => [notices.worker()],
    rollupOptions: { output: sourceMapOutput },
  },
  define: {
    __DISPATCH_BUILD__: JSON.stringify(
      process.env.DISPATCH_BUILD ?? process.env.GITHUB_SHA ?? Date.now().toString()
    ),
    // The thread comparison's delay controls (e2e/acceptance/inbox-open-press.md): a build whose
    // DISPATCH_E2E_DELAYED_EVENT names a live event type draws the update that event brings one
    // animation frame late (`src/lib/e2e-delay.ts`), in every pair, or with
    // DISPATCH_E2E_DELAY_ONE_IN=k and DISPATCH_E2E_DELAY_SEED in the one pair of each k the seed
    // picks. Every other build gets null, which makes the hook's guard constant false, so
    // Rollup's tree-shaking leaves the hook out of the bundle.
    __DISPATCH_E2E_DELAY__: JSON.stringify(
      process.env.DISPATCH_E2E_DELAYED_EVENT
        ? {
            event: process.env.DISPATCH_E2E_DELAYED_EVENT,
            oneIn: Number(process.env.DISPATCH_E2E_DELAY_ONE_IN ?? 1),
            seed: Number(process.env.DISPATCH_E2E_DELAY_SEED ?? 0),
          }
        : null
    ),
    __DISPATCH_TEST_HOOKS__: JSON.stringify(process.env.DISPATCH_TEST_HOOKS === "1"),
  },
  resolve: {
    dedupe: ["prosemirror-model"],
    alias: {
      "decode-named-character-reference": characterReferenceDecoder,
    },
  },
  build: {
    outDir: "dist",
    sourcemap: "hidden",
    rollupOptions: { output: sourceMapOutput },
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
