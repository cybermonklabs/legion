import type { ModulePreloadOptions, Plugin } from "vite";

interface OutputFile {
  readonly type: "asset" | "chunk";
  readonly imports?: readonly string[];
}

export type OutputFiles = Readonly<Record<string, OutputFile>>;

export function loadedBefore(files: OutputFiles, host: string): ReadonlySet<string> {
  const loaded = new Set<string>();
  const queue = [host];
  for (let file = queue.pop(); file !== undefined; file = queue.pop()) {
    if (loaded.has(file)) continue;
    loaded.add(file);
    queue.push(...(files[file]?.imports ?? []));
  }
  return loaded;
}

export function preloadWhatIsMissing(): { modulePreload: ModulePreloadOptions; plugin: Plugin } {
  let files: OutputFiles = {};
  return {
    modulePreload: {
      resolveDependencies: (_file, needed, { hostId }) => {
        const loaded = loadedBefore(files, hostId);
        return needed.filter((file) => !loaded.has(file));
      },
    },
    plugin: {
      name: "preload-what-is-missing",
      apply: "build",
      generateBundle: {
        order: "pre",
        handler(_options, bundle) {
          files = bundle;
        },
      },
    },
  };
}
