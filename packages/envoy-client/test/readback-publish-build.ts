import { createHash } from "node:crypto";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { isBuiltin } from "node:module";
import { basename, isAbsolute, join, relative, resolve, sep } from "node:path";

type PackageExports = Readonly<Record<string, string | { readonly bun?: string }>>;

const usage =
  "usage: bun readback-publish-build.ts base <commit> <out> | bun readback-publish-build.ts tree checkout <out>";

const [kind, given, out] = process.argv.slice(2);
if ((kind !== "base" && kind !== "tree") || given === undefined || out === undefined) {
  throw new Error(usage);
}
if (kind === "base" && !/^[0-9a-f]{40}$/.test(given)) {
  throw new Error(`the base client is built from a full commit, not ${given}. ${usage}`);
}

const install = resolve(".");

function archiveRoot(commit: string): string {
  const external = join(install, "external");
  const found = existsSync(external)
    ? readdirSync(external)
        .map((name) => join(external, name))
        .filter((dir) => existsSync(join(dir, "packages/envoy-client/src/transport.ts")))
    : [];
  if (found.length !== 1) {
    throw new Error(
      `the copy holds ${found.length} archived trees with packages/envoy-client/src/transport.ts under ${external}, not one`
    );
  }
  const [root] = found;
  if (root === undefined || !basename(root).includes(commit.slice(0, 8))) {
    throw new Error(`the archived tree ${root} is not named for the commit ${commit}`);
  }
  return root;
}

const root = kind === "tree" ? install : archiveRoot(given);

function installed(path: string): boolean {
  return path.split(sep).includes("node_modules");
}

const manifests = new Map<string, PackageExports>();

function packageImport(specifier: string): string {
  const [, name, ...subpath] = specifier.split("/");
  if (name === undefined) throw new Error(`the package import ${specifier} names no package`);
  const packageRoot = join(root, "packages", name);
  let exports = manifests.get(packageRoot);
  if (exports === undefined) {
    const manifest = JSON.parse(readFileSync(join(packageRoot, "package.json"), "utf8")) as {
      readonly exports: PackageExports;
    };
    exports = manifest.exports;
    manifests.set(packageRoot, exports);
  }
  const key = subpath.length === 0 ? "." : `./${subpath.join("/")}`;
  const exported = exports[key];
  const target = typeof exported === "string" ? exported : exported?.bun;
  if (target === undefined) throw new Error(`${packageRoot} has no Bun export for ${specifier}`);
  return resolve(packageRoot, target);
}

const scratch = join(resolve(process.env["TMPDIR"] ?? "/tmp"), "readback-publish");
mkdirSync(scratch, { recursive: true });
const entry = join(scratch, "readback-publish.ts");
const revisionMark = "READBACK_PUBLISH_REVISION";

writeFileSync(
  entry,
  `import { createEnvoyClient, EnvoyApiError } from "@legion/envoy-client/transport";

const builtFrom = ${revisionMark};
const args = process.argv.slice(2);
if (args.includes("--revision")) {
  process.stdout.write(\`\${builtFrom}\\n\`);
  process.exit(0);
}
const named = (flag: string): string => {
  const at = args.indexOf(flag);
  return at < 0 ? "" : (args[at + 1] ?? "");
};
const keepText = named("--keep");
if (keepText !== "" && keepText !== "true" && keepText !== "false") {
  process.stderr.write("--keep takes true or false\\n");
  process.exit(2);
}
const answers: { status: number; body: string }[] = [];
const client = createEnvoyClient({
  baseUrl: named("--listener"),
  retry: false,
  fetch: async (input, init) => {
    const response = await fetch(input, init);
    answers.push({ status: response.status, body: await response.clone().text() });
    return response;
  },
});
let result: unknown;
let failure: unknown;
try {
  result = await client.publish({
    sourceSessionID: named("--source-session"),
    topic: named("--topic"),
    message: named("--message"),
    idempotencyKey: named("--idempotency-key"),
    ...(keepText === "" ? {} : { keep: keepText === "true" }),
  });
} catch (error) {
  failure =
    error instanceof EnvoyApiError
      ? { name: error.name, status: error.details.status, body: error.details.responseBody, message: error.message }
      : { name: "Error", status: 0, body: "", message: String(error) };
}
const last = answers.at(-1);
process.stdout.write(
  \`\${JSON.stringify(
    { revision: builtFrom, status: last?.status ?? 0, body: last?.body ?? "", answers, result, failure },
    (_, value) => (typeof value === "bigint" ? value.toString() : value)
  )}\\n\`
);
`
);

const loaded = new Set<string>();
const result = await Bun.build({
  entrypoints: [entry],
  target: "bun",
  format: "esm",
  plugins: [
    {
      name: `readback-publish-${kind}`,
      setup(build) {
        build.onResolve({ filter: /.*/ }, ({ path, importer }) => {
          if (isBuiltin(path) || path.startsWith("bun:")) return { path, external: true };
          if (path.startsWith("@legion/")) return { path: packageImport(path) };
          if (path.startsWith(".") || isAbsolute(path) || importer === "" || installed(importer)) {
            return undefined;
          }
          const source = relative(root, importer).split(sep);
          const owner =
            source[0] === "packages" && source[1] !== undefined ? source[1] : "envoy-client";
          return { path: Bun.resolveSync(path, join(install, "packages", owner)) };
        });
        build.onLoad({ filter: /.*/, namespace: "file" }, ({ path }) => {
          if (path !== entry && !installed(path)) {
            const fromRoot = relative(root, path);
            if (fromRoot === ".." || fromRoot.startsWith(`..${sep}`) || isAbsolute(fromRoot)) {
              throw new Error(`the ${kind} client reached code outside ${root}: ${path}`);
            }
            loaded.add(path);
          }
          return undefined;
        });
      },
    },
  ],
});
if (!result.success) {
  throw new AggregateError(result.logs, `could not bundle the ${kind} publish client`);
}
const [bundle] = result.outputs;
if (bundle === undefined || result.outputs.length !== 1) {
  throw new Error(`the ${kind} publish client produced ${result.outputs.length} bundles, not one`);
}
const inputs = [...loaded]
  .map(
    (path) =>
      `${relative(root, path)}\t${createHash("sha256").update(readFileSync(path)).digest("hex")}\n`
  )
  .sort()
  .join("");
const revision =
  kind === "base" ? given : `tree-${createHash("sha256").update(inputs).digest("hex")}`;
const text = (await bundle.text()).replaceAll(revisionMark, JSON.stringify(revision));
if (!text.includes(JSON.stringify(revision))) {
  throw new Error(`the ${kind} publish client does not carry its revision ${revision}`);
}
mkdirSync(out, { recursive: true });
writeFileSync(join(out, "readbackpublish.js"), text);
writeFileSync(join(out, "INPUTS"), inputs);
writeFileSync(join(out, "COMMIT"), `${revision}\n`);
const wrapper = join(out, "readbackpublish");
writeFileSync(wrapper, '#!/bin/sh\nexec bun "$(dirname "$0")/readbackpublish.js" "$@"\n');
chmodSync(wrapper, 0o755);
