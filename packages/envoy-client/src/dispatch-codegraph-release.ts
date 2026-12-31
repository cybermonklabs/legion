import { createHash } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const LINUX_BUILDER_ARCHIVE = "codegraph-linux-x64.tar.gz";
const SHA256 = /^[a-f0-9]{64}$/;

export const codegraphReleaseTag =
  /^v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?$/;

/**
 * The settings an engine row may hold: Go's EngineSettings() in
 * packages/envoy/internal/codegraphbases/engine_settings.go, in its order. Dispatch's admin path,
 * its API and the builder accept these names and no other. codegraph-engine-settings.test.ts
 * fails when this list and EngineSettings() differ.
 */
export const codegraphEngineSettings = [
  "CODEGRAPH_AMBIGUOUS_NAME_CEILING",
  "CODEGRAPH_PARSE_TIMEOUT_MS",
  "CODEGRAPH_VALUE_REFS",
] as const;

interface ReleaseEngine {
  readonly hash: string;
  readonly engine: Record<string, unknown>;
  readonly archive_sha256: string;
}

function checksumOf(sums: string, asset: string): string {
  const values = sums.split(/\r?\n/).flatMap((line) => {
    const match = /^([a-f0-9]{64})[ \t]+\*?(\S+)[ \t]*$/.exec(line);
    return match?.[2] === asset && match[1] !== undefined ? [match[1]] : [];
  });
  const checksum = values[0];
  if (values.length !== 1 || checksum === undefined) {
    throw new Error(`SHA256SUMS must name one SHA-256 for ${asset}`);
  }
  return checksum;
}

async function sha256File(path: string): Promise<string> {
  const digest = createHash("sha256");
  for await (const chunk of createReadStream(path)) digest.update(chunk);
  return digest.digest("hex");
}

async function releaseAsset(
  fetchImpl: typeof fetch,
  release: string,
  asset: string,
  signal: AbortSignal
): Promise<Response> {
  const url = `https://github.com/sjawhar/codegraph/releases/download/${encodeURIComponent(release)}/${asset}`;
  const response = await fetchImpl(url, { signal });
  if (!response.ok) {
    await response.body?.cancel();
    throw new Error(
      `CodeGraph release ${release} did not serve ${asset} (HTTP ${response.status})`
    );
  }
  return response;
}

async function run(
  argv: string[],
  directory: string,
  env: Record<string, string>,
  signal: AbortSignal
): Promise<string> {
  const child = Bun.spawn(argv, { cwd: directory, env, signal, stdout: "pipe", stderr: "ignore" });
  const [status, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  if (status !== 0)
    throw new Error(`CodeGraph release step ${argv[0]?.split("/").at(-1)} exited ${status}`);
  return stdout;
}

function checkedEngine(text: string, release: string): Pick<ReleaseEngine, "engine" | "hash"> {
  const answer: { hash?: unknown; engine?: unknown } | null = JSON.parse(text);
  const engine = answer?.engine;
  const hash = answer?.hash;
  if (
    typeof engine !== "object" ||
    engine === null ||
    Array.isArray(engine) ||
    typeof hash !== "string" ||
    !SHA256.test(hash)
  ) {
    throw new Error("CodeGraph base engine-id did not return an engine object and SHA-256");
  }
  if (!("cli" in engine) || engine.cli !== release.slice(1)) {
    throw new Error(
      "CodeGraph base engine-id returned a CLI version that does not match the release tag"
    );
  }
  if (createHash("sha256").update(JSON.stringify(engine)).digest("hex") !== hash) {
    throw new Error(
      "CodeGraph base engine-id returned a SHA-256 that does not match its engine JSON"
    );
  }
  return { engine: engine as Record<string, unknown>, hash };
}

export async function resolveCodegraphRelease(
  release: string,
  settings: Record<string, string>,
  fetchImpl: typeof fetch
): Promise<ReleaseEngine> {
  if (!codegraphReleaseTag.test(release))
    throw new Error("use a CodeGraph release tag such as v1.2.3-fork.1");
  // The engine-id run takes the settings into its environment, where a name such as PATH or HOME
  // would replace the run's own. Refuse any other name before anything is fetched or run.
  const refused = Object.keys(settings).find(
    (name) => !(codegraphEngineSettings as readonly string[]).includes(name)
  );
  if (refused !== undefined) {
    throw new Error(
      `unsupported engine setting ${JSON.stringify(refused)}: use ${codegraphEngineSettings.join(", ")}`
    );
  }
  const { platform, arch } = process;
  if ((platform !== "linux" && platform !== "darwin") || (arch !== "x64" && arch !== "arm64")) {
    throw new Error("CodeGraph release resolution requires Linux or macOS on x64 or arm64");
  }
  const bundle = `codegraph-${platform}-${arch}`;
  const asset = `${bundle}.tar.gz`;
  const signal = AbortSignal.timeout(180_000);
  const sums = await (await releaseAsset(fetchImpl, release, "SHA256SUMS", signal)).text();
  const digest = checksumOf(sums, asset);
  const builderDigest = checksumOf(sums, LINUX_BUILDER_ARCHIVE);
  const directory = await mkdtemp(join(tmpdir(), "dispatch-codegraph-release-"));
  try {
    const archive = join(directory, asset);
    await Bun.write(archive, await releaseAsset(fetchImpl, release, asset, signal));
    if ((await sha256File(archive)) !== digest) throw new Error(`SHA-256 mismatch for ${asset}`);
    const env = { PATH: "/usr/bin:/bin", HOME: directory };
    await run(["tar", "-xzf", archive, bundle], directory, env, signal);
    const result = await run(
      [join(directory, bundle, "bin", "codegraph"), "base", "engine-id"],
      directory,
      { ...env, ...settings },
      signal
    );
    return { ...checkedEngine(result, release), archive_sha256: builderDigest };
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}
