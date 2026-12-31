import { expect, spyOn, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { codegraphEngineSettings, resolveCodegraphRelease } from "../dispatch-codegraph-release";
import { REFUSED, USAGE } from "../dispatch-commands/exit-codes";

const makeDirectory = temporaryDirectories("codegraph-release-fixture");
const dispatchOrigin = "https://dispatch.example";
const tag = "v1.2.3-fork.1";
const bundleName = `codegraph-${process.platform}-${process.arch}`;
const token = fixtureSecret("dsp");
// The refusal names the accepted settings; which names those are is codegraph-engine-settings.test.ts's check.
const ACCEPTED = codegraphEngineSettings.join(", ");

const PRINT_ENGINE = `if command -v sha256sum >/dev/null; then
  hash=$(printf '%s' "$engine" | sha256sum)
else
  hash=$(printf '%s' "$engine" | shasum -a 256)
fi
printf '{"engine":%s,"hash":"%s"}\\n' "$engine" "\${hash%% *}"
`;

/** An engine-id whose engine JSON holds the parse timeout it was run with. */
const SETTINGS_ENGINE = `#!/bin/sh
[ "$1 $2" = 'base engine-id' ] || exit 2
[ -z "\${DISPATCH_TOKEN+x}" ] || exit 3
engine=$(printf '{"cli":"1.2.3-fork.1","settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":%s,"CODEGRAPH_VALUE_REFS":true}}' "\${CODEGRAPH_PARSE_TIMEOUT_MS:-20000}")
${PRINT_ENGINE}`;

/** An engine-id whose engine JSON holds the three engine settings, HOME and PATH of its environment. */
const ENVIRONMENT_ENGINE = `#!/bin/sh
[ "$1 $2" = 'base engine-id' ] || exit 2
engine=$(printf '{"cli":"1.2.3-fork.1","environment":{"CODEGRAPH_AMBIGUOUS_NAME_CEILING":"%s","CODEGRAPH_PARSE_TIMEOUT_MS":"%s","CODEGRAPH_VALUE_REFS":"%s","HOME":"%s","PATH":"%s"}}' \\
  "\${CODEGRAPH_AMBIGUOUS_NAME_CEILING-unset}" "\${CODEGRAPH_PARSE_TIMEOUT_MS-unset}" "\${CODEGRAPH_VALUE_REFS-unset}" "\${HOME-unset}" "\${PATH-unset}")
${PRINT_ENGINE}`;

function releaseArchive(script: string) {
  const dir = makeDirectory();
  const bin = join(dir, bundleName, "bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(join(bin, "codegraph"), script, { mode: 0o700 });
  const path = join(dir, "archive.tar.gz");
  const tar = Bun.spawnSync(["tar", "-czf", path, "-C", dir, bundleName]);
  if (tar.exitCode !== 0) throw new Error(tar.stderr.toString());
  const archive = readFileSync(path);
  return { dir, archive, digest: createHash("sha256").update(archive).digest("hex") };
}

function releaseAnswer(
  url: URL,
  archive: Uint8Array,
  digest: string,
  corruptArchive = false
): Response {
  if (
    url.origin !== "https://github.com" ||
    !url.pathname.startsWith(`/sjawhar/codegraph/releases/download/${tag}/`)
  ) {
    throw new Error("unexpected release URL");
  }
  if (url.pathname.endsWith("/SHA256SUMS")) {
    const builder =
      bundleName === "codegraph-linux-x64" ? "" : `${"b".repeat(64)}  codegraph-linux-x64.tar.gz\n`;
    return new Response(`${digest}  ${bundleName}.tar.gz\n${builder}`);
  }
  if (url.pathname.endsWith(`/${bundleName}.tar.gz`)) {
    return new Response(corruptArchive ? "wrong archive" : new Uint8Array(archive));
  }
  throw new Error("unexpected release asset");
}

function fixture(dispatchAnswer = () => new Response(null, { status: 204 })) {
  const { dir, archive, digest } = releaseArchive(SETTINGS_ENGINE);
  const run = async (corruptArchive: boolean, ...settings: string[]) => {
    const requests: {
      origin: string;
      path: string;
      authorization: string | null;
      body: unknown;
    }[] = [];
    const output: string[] = [];
    const fetchImpl = Object.assign(
      async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
        const url = new URL(String(input));
        requests.push({
          origin: url.origin,
          path: url.pathname,
          authorization: new Headers(init?.headers).get("Authorization"),
          body: typeof init?.body === "string" ? JSON.parse(init.body) : null,
        });
        return url.origin === dispatchOrigin
          ? dispatchAnswer()
          : releaseAnswer(url, archive, digest, corruptArchive);
      },
      { preconnect: fetch.preconnect }
    ) as typeof fetch;
    const status = await runDispatchCli(
      ["codegraph-engine", "add", "--test", "--release", tag, ...settings],
      {
        DISPATCH_URL: dispatchOrigin,
        DISPATCH_TOKEN: token,
        CODEGRAPH_PARSE_TIMEOUT_MS: "99999",
      },
      {
        cwd: dir,
        readText: (file) => readFileSync(file, "utf8"),
        stdout: (text) => output.push(text),
        stderr: (text) => output.push(text),
        fetchImpl,
      }
    );
    return { status, output: output.join(""), requests };
  };
  return { run, digest };
}

/** Calls resolveCodegraphRelease against a release of script, and names each asset it fetched and each process it started. */
async function resolveWith(script: string, settings: Record<string, string>) {
  const { archive, digest } = releaseArchive(script);
  const fetched: string[] = [];
  const fetchImpl = Object.assign(
    async (input: Parameters<typeof fetch>[0]) => {
      const url = new URL(String(input));
      fetched.push(url.pathname.split("/").at(-1) ?? "");
      return releaseAnswer(url, archive, digest);
    },
    { preconnect: fetch.preconnect }
  ) as typeof fetch;
  const spawn = spyOn(Bun, "spawn");
  try {
    let engine: Record<string, unknown> | undefined;
    let error: string | undefined;
    try {
      engine = (await resolveCodegraphRelease(tag, settings, fetchImpl)).engine;
    } catch (caught) {
      error = caught instanceof Error ? caught.message : String(caught);
    }
    const spawned = spawn.mock.calls.map(([argv]) =>
      Array.isArray(argv) ? String(argv[0]).split("/").at(-1) : String(argv)
    );
    return { engine, error, fetched, spawned };
  } finally {
    spawn.mockRestore();
  }
}

test("codegraph engine add resolves settings from the verified tagged release", async () => {
  const { run, digest } = fixture();
  for (const [flags, expected] of [
    [[], 20000],
    [["--setting", "CODEGRAPH_PARSE_TIMEOUT_MS=42000"], 42000],
  ] as const) {
    const result = await run(false, ...flags);
    expect({ status: result.status, output: result.output }).toEqual({ status: 0, output: "" });
    const engine = {
      cli: "1.2.3-fork.1",
      settings: { CODEGRAPH_PARSE_TIMEOUT_MS: expected, CODEGRAPH_VALUE_REFS: true },
    };
    expect(result.requests).toHaveLength(3);
    expect(result.requests.slice(0, 2).map((request) => request.authorization)).toEqual([
      null,
      null,
    ]);
    expect(result.requests[2]).toEqual({
      origin: dispatchOrigin,
      path: "/api/v2/codegraph-engines",
      authorization: `Bearer ${token}`,
      body: {
        archive_sha256: bundleName === "codegraph-linux-x64" ? digest : "b".repeat(64),
        engine,
        hash: createHash("sha256").update(JSON.stringify(engine)).digest("hex"),
        release: tag,
        settings: expected === 20000 ? {} : { CODEGRAPH_PARSE_TIMEOUT_MS: "42000" },
        test: true,
      },
    });
  }
});

test("codegraph engine add sends no operator request when the archive checksum disagrees", async () => {
  const result = await fixture().run(true);
  expect(result.status).not.toBe(0);
  expect(result.output).toContain("SHA-256");
  expect(result.requests.map((request) => request.origin)).toEqual([
    "https://github.com",
    "https://github.com",
  ]);
});

test("codegraph engine add sends each named setting for Dispatch to check", async () => {
  const result = await fixture().run(false, "--setting", "CODEGRAPH_AMBIGUOUS_NAME_CEILING=600");
  expect({ status: result.status, output: result.output }).toEqual({ status: 0, output: "" });
  const sent = result.requests.at(-1);
  expect({
    origin: sent?.origin,
    path: sent?.path,
    settings: (sent?.body as { settings?: unknown } | null)?.settings,
  }).toEqual({
    origin: dispatchOrigin,
    path: "/api/v2/codegraph-engines",
    settings: { CODEGRAPH_AMBIGUOUS_NAME_CEILING: "600" },
  });
});

test("codegraph engine add refuses a setting name that is not an engine setting before any request", async () => {
  const names = ["PATH", "HOME", "CODEGRAPH_UNKNOWN_SETTING", "__proto__"];
  const results = [];
  for (const name of names) {
    const { status, output, requests } = await fixture().run(false, "--setting", `${name}=1`);
    results.push({ name, status, output, requests });
  }
  expect(results).toEqual(
    names.map((name) => ({
      name,
      status: REFUSED,
      output: `dispatch codegraph-engine add: unsupported engine setting "${name}": use ${ACCEPTED}\n`,
      requests: [],
    }))
  );
});

test("codegraph engine add refuses a setting that is not NAME=VALUE or repeats a name before any request", async () => {
  for (const settings of [
    ["--setting", "CODEGRAPH_VALUE_REFS"],
    ["--setting", "=0"],
    ["--setting", "CODEGRAPH_VALUE_REFS=0", "--setting", "CODEGRAPH_VALUE_REFS=1"],
  ]) {
    const result = await fixture().run(false, ...settings);
    expect({ settings, status: result.status, requests: result.requests }).toEqual({
      settings,
      status: USAGE,
      requests: [],
    });
  }
});

test("resolveCodegraphRelease refuses PATH, HOME and an unknown setting before it fetches or runs anything", async () => {
  const rows: Record<string, string>[] = [
    { PATH: "/elsewhere/bin" },
    { HOME: "/elsewhere" },
    { CODEGRAPH_UNKNOWN_SETTING: "1" },
    { CODEGRAPH_VALUE_REFS: "0", PATH: "/elsewhere/bin" },
  ];
  const results = [];
  for (const settings of rows)
    results.push({ settings, ...(await resolveWith(ENVIRONMENT_ENGINE, settings)) });
  expect(results).toEqual(
    rows.map((settings) => ({
      settings,
      engine: undefined,
      error: `unsupported engine setting "${Object.keys(settings).at(-1)}": use ${ACCEPTED}`,
      fetched: [],
      spawned: [],
    }))
  );
});

test("resolveCodegraphRelease runs engine-id with each engine setting in its environment", async () => {
  const settings = {
    CODEGRAPH_AMBIGUOUS_NAME_CEILING: "601",
    CODEGRAPH_PARSE_TIMEOUT_MS: "42000",
    CODEGRAPH_VALUE_REFS: "0",
  };
  const result = await resolveWith(ENVIRONMENT_ENGINE, settings);
  const { HOME, ...environment } = (result.engine?.environment ?? {}) as Record<string, string>;
  expect({
    error: result.error,
    environment,
    fetched: result.fetched,
    spawned: result.spawned,
  }).toEqual({
    error: undefined,
    environment: { ...settings, PATH: "/usr/bin:/bin" },
    fetched: ["SHA256SUMS", `${bundleName}.tar.gz`],
    spawned: ["tar", "codegraph"],
  });
  expect(HOME?.startsWith(join(tmpdir(), "dispatch-codegraph-release-"))).toBe(true);
});
