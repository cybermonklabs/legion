import { readFileSync, realpathSync, writeFileSync } from "node:fs";
import { isBuiltin } from "node:module";
import { dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { pathToFileURL } from "node:url";

export const BASE_RELEASE_COMMIT = "a8f01faa6a98655bb7396a6a4104f9a272dbd7eb";

export interface BaseReleaseReader {
  readonly DispatchTargetedFrameSchema: {
    safeParse(value: unknown): { readonly success: boolean };
  };
  renderInbound(
    raw: string,
    session: string
  ): {
    readonly skip: boolean;
    readonly content: string;
    readonly delivery?: {
      readonly resource: string;
      readonly id: string;
      readonly attempt: number;
      readonly mode: string;
      readonly body: string;
    };
    readonly rejectedDelivery?: unknown;
    readonly malformedDelivery?: true;
  };
}

type PackageExports = Readonly<Record<string, string | { readonly bun?: string }>>;

function within(root: string, path: string): boolean {
  const fromRoot = relative(root, path);
  return fromRoot !== ".." && !fromRoot.startsWith(`..${sep}`) && !isAbsolute(fromRoot);
}

export async function loadBaseReleaseReader(directory: string): Promise<BaseReleaseReader> {
  const runfile = process.env.BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_BASE_PACKAGE_JSON;
  const runfiles = process.env.TEST_SRCDIR;
  if (runfile === undefined || runfiles === undefined) {
    throw new Error(
      "the archived base reader needs //packages/envoy-client:bun_test_base_release and its declared source archive"
    );
  }
  const archive = dirname(realpathSync(join(runfiles, runfile)));
  const checkout = resolve(import.meta.dir, "../../..");
  const entry = join(realpathSync(directory), "base-release-reader.ts");
  const output = join(dirname(entry), "base-release-reader-bundle.js");
  const manifests = new Map<string, PackageExports>();

  const archived = (path: string): string => {
    const file = realpathSync(path);
    if (!within(archive, file)) {
      throw new Error(
        `the base reader at ${BASE_RELEASE_COMMIT} reached code outside its archive: ${file}`
      );
    }
    return file;
  };
  const packageImport = (specifier: string): string => {
    const [, name, ...subpath] = specifier.split("/");
    if (name === undefined) throw new Error(`invalid archived package import ${specifier}`);
    const root = join(archive, "packages", name);
    let exports = manifests.get(root);
    if (exports === undefined) {
      const manifest = JSON.parse(readFileSync(archived(join(root, "package.json")), "utf8")) as {
        readonly exports: PackageExports;
      };
      exports = manifest.exports;
      manifests.set(root, exports);
    }
    const key = subpath.length === 0 ? "." : `./${subpath.join("/")}`;
    const exported = exports[key];
    const target = typeof exported === "string" ? exported : exported?.bun;
    if (target === undefined) {
      throw new Error(`the archive at ${BASE_RELEASE_COMMIT} has no Bun export for ${specifier}`);
    }
    return archived(resolve(root, target));
  };

  writeFileSync(
    entry,
    `export { renderInbound } from ${JSON.stringify(
      archived(join(archive, "packages/envoy-client/src/delivery.ts"))
    )};\n` + 'export { DispatchTargetedFrameSchema } from "@legion/contracts";\n'
  );
  const result = await Bun.build({
    entrypoints: [entry],
    target: "bun",
    format: "esm",
    plugins: [
      {
        name: `base-release-${BASE_RELEASE_COMMIT}`,
        setup(build) {
          build.onResolve({ filter: /.*/ }, ({ path, importer }) => {
            if (isBuiltin(path)) return { path, external: true };
            if (path.startsWith("@legion/")) return { path: packageImport(path) };
            if (path.startsWith(".") || isAbsolute(path)) {
              const file = Bun.resolveSync(
                path,
                importer === "" ? dirname(entry) : dirname(importer)
              );
              return { path: file === entry ? entry : archived(file) };
            }
            const source = relative(archive, importer).split(sep);
            const packageName = source[0] === "packages" ? source[1] : "envoy-client";
            const installed = realpathSync(
              Bun.resolveSync(path, join(checkout, "packages", packageName ?? "envoy-client"))
            );
            if (!installed.split(sep).includes("node_modules")) {
              throw new Error(
                `the base reader's outside package ${path} is not in the declared install: ${installed}`
              );
            }
            return { path: installed, external: true };
          });
          build.onLoad({ filter: /.*/, namespace: "file" }, ({ path }) => {
            if (path !== entry) archived(path);
          });
        },
      },
    ],
  });
  if (!result.success) {
    throw new AggregateError(
      result.logs,
      `could not load the archived base reader at ${BASE_RELEASE_COMMIT}`
    );
  }
  const [bundle] = result.outputs;
  if (bundle === undefined || result.outputs.length !== 1) {
    throw new Error(`the archived base reader produced ${result.outputs.length} bundles, not one`);
  }
  await Bun.write(output, bundle);
  // A static import cannot name a bundle that this test creates from Bazel's archive.
  return (await import(pathToFileURL(output).href)) as BaseReleaseReader;
}
