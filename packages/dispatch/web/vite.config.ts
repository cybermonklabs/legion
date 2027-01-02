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
import { dispatchApiOrigin, dispatchProxy } from "./dev-proxy";
import { contributionsIndex } from "./scripts/contributions/vite";
import { preloadWhatIsMissing } from "./scripts/preload-lists";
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

const sourceFile = (path: string) => fileURLToPath(new URL(`./src/${path}`, import.meta.url));

const FIRST_SCRIPT = sourceFile("main.tsx");
const KEPT_IN_FIRST_SCRIPT = [
  "../../../contracts/src/dispatch-snippet.ts",
  "components/PeoplePicker.tsx",
  "components/PinButton.tsx",
  "components/list/ControlRow.tsx",
  "components/list/holder.tsx",
  "components/useNestedPanels.ts",
  "features/conversation/delivery.ts",
  "features/going/answer-status.ts",
  "features/refs/kind-icons.tsx",
  "features/refs/ref-picker.ts",
  "features/search/search-model.ts",
  "features/search/useTieredSearch.ts",
].map(sourceFile);

const keptInFirstScript: Plugin = {
  name: "kept-in-first-script",
  apply: "build",
  transform(source, id) {
    if (KEPT_IN_FIRST_SCRIPT.includes(id)) return { moduleSideEffects: "no-treeshake" };
    if (id !== FIRST_SCRIPT) return undefined;
    const imports = KEPT_IN_FIRST_SCRIPT.map((path) => `import ${JSON.stringify(path)};`);
    return { code: [source, ...imports].join("\n"), map: null };
  },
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

const pageAsksBrowserForCharacterReferences: Plugin = {
  name: "page-asks-browser-for-character-references",
  apply: "build",
  enforce: "pre",
  resolveId(source) {
    if (source !== characterReferenceDecoder) return undefined;
    return join(dirname(characterReferenceDecoder), "index.dom.js");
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

function nativeImport(loader: string, module: string, name: string, load: string): Plugin {
  const loaderPath = fileURLToPath(new URL(loader, import.meta.url));
  const modulePath = fileURLToPath(new URL(module, import.meta.url));
  let chunkReference: string | undefined;
  return {
    name: `dispatch-native-import:${name}`,
    apply: "build",
    enforce: "pre",
    transform(_source, id) {
      if (id !== loaderPath) return;
      const entry = this.emitFile({
        type: "chunk",
        id: modulePath,
        name,
        preserveSignature: "strict",
        implicitlyLoadedAfterOneOf: [loaderPath],
      });
      chunkReference = entry;
      return {
        code: `const url = import.meta.ROLLUP_FILE_URL_${entry};
export const ${load} = () => import(/* @vite-ignore */ url);`,
        map: { mappings: "" },
      };
    },
    generateBundle(_options, bundle) {
      if (chunkReference === undefined) {
        this.error(`Native import loader ${loader} was not transformed`);
      }
      const fileName = this.getFileName(chunkReference);
      const emitted = bundle[fileName];
      const referencedByLoader = Object.values(bundle).some(
        (chunk) =>
          chunk.type === "chunk" &&
          Object.hasOwn(chunk.modules, loaderPath) &&
          chunk.referencedFiles.includes(fileName)
      );
      if (
        emitted?.type !== "chunk" ||
        emitted.facadeModuleId !== modulePath ||
        !referencedByLoader
      ) {
        this.error(`Native import loader ${loader} did not emit a reference to ${module}`);
      }
    },
  };
}

const preloads = preloadWhatIsMissing();

export default defineConfig({
  root: "web",
  plugins: [
    contributionsIndex(),
    preloads.plugin,
    react(),
    tailwindcss(),
    notices.page,
    hiddenSourceMaps,
    keptInFirstScript,
    pageAsksBrowserForCharacterReferences,
    precompressedAssets,
    nativeImport(
      "./src/lib/rum-sdk-loader.ts",
      "./src/lib/dispatch-rum-sdk.ts",
      "dispatch-rum-sdk",
      "importRumSDK"
    ),
    nativeImport(
      "../../design/src/ui/tooltip-popup-loader.ts",
      "../../design/src/ui/TooltipPopup.tsx",
      "TooltipPopup",
      "importTooltipPopup"
    ),
    nativeImport(
      "./src/features/sidebar/account-actions-loader.ts",
      "./src/features/sidebar/AccountActions.tsx",
      "AccountActions",
      "importAccountActions"
    ),
    nativeImport(
      "./src/components/panel-parts-loader.ts",
      "./src/components/panel-parts.ts",
      "panel-parts",
      "importPanelParts"
    ),
    nativeImport(
      "./src/features/refs/date-mention-picker-loader.ts",
      "./src/features/refs/DateMentionPicker.tsx",
      "DateMentionPicker",
      "importDateMentionPicker"
    ),
    nativeImport(
      "./src/features/shell/dialog-parts-loader.ts",
      "./src/features/shell/dialog-parts.ts",
      "dialog-parts",
      "importDialogParts"
    ),
    nativeImport(
      "./src/features/project/access-panel-loader.ts",
      "./src/features/project/ProjectAccessPanel.tsx",
      "ProjectAccessPanel",
      "importAccessPanel"
    ),
  ],
  worker: {
    format: "es",
    plugins: () => [notices.worker()],
    rollupOptions: { output: sourceMapOutput },
  },
  define: {
    __DISPATCH_BUILD__: JSON.stringify(
      process.env.DISPATCH_BUILD ?? process.env.GITHUB_SHA ?? Date.now().toString()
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
    modulePreload: preloads.modulePreload,
    sourcemap: "hidden",
    rollupOptions: { output: sourceMapOutput },
    chunkSizeWarningLimit: 600,
    emptyOutDir: true,
  },
  server: {
    proxy: dispatchProxy(dispatchApiOrigin(process.env.DISPATCH_API)),
  },
});
