import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";

const makeDirectory = temporaryDirectories("codegraph-release-fixture");
const dispatchOrigin = "https://dispatch.example";
const tag = "v1.2.3-fork.1";
const bundleName = `codegraph-${process.platform}-${process.arch}`;
const token = fixtureSecret("dsp");

function fixture() {
  const dir = makeDirectory();
  const bin = join(dir, bundleName, "bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(join(bin, "codegraph"), `#!/bin/sh
[ "$1 $2" = 'base engine-id' ] || exit 2
[ -z "\${DISPATCH_TOKEN+x}" ] || exit 3
engine=$(printf '{"cli":"1.2.3-fork.1","settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":%s,"CODEGRAPH_VALUE_REFS":true}}' "\${CODEGRAPH_PARSE_TIMEOUT_MS:-20000}")
if command -v sha256sum >/dev/null; then
  hash=$(printf '%s' "$engine" | sha256sum)
else
  hash=$(printf '%s' "$engine" | shasum -a 256)
fi
printf '{"engine":%s,"hash":"%s"}\\n' "$engine" "\${hash%% *}"
`, { mode: 0o700 });
  const path = join(dir, "archive.tar.gz");
  const tar = Bun.spawnSync(["tar", "-czf", path, "-C", dir, bundleName]);
  if (tar.exitCode !== 0) throw new Error(tar.stderr.toString());
  const archive = readFileSync(path);
  const digest = createHash("sha256").update(archive).digest("hex");
  const run = async (corruptArchive: boolean, ...settings: string[]) => {
    const requests: { origin: string; path: string; authorization: string | null; body: unknown }[] = [];
    const output: string[] = [];
    const fetchImpl = Object.assign(async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const url = new URL(String(input));
      requests.push({
        origin: url.origin,
        path: url.pathname,
        authorization: new Headers(init?.headers).get("Authorization"),
        body: typeof init?.body === "string" ? JSON.parse(init.body) : null,
      });
      if (url.origin === dispatchOrigin) return new Response(null, { status: 204 });
      if (url.origin !== "https://github.com" || !url.pathname.startsWith(`/sjawhar/codegraph/releases/download/${tag}/`)) {
        throw new Error("unexpected release URL");
      }
      if (url.pathname.endsWith("/SHA256SUMS")) {
        const builder = bundleName === "codegraph-linux-x64" ? "" : `${"b".repeat(64)}  codegraph-linux-x64.tar.gz\n`;
        return new Response(`${digest}  ${bundleName}.tar.gz\n${builder}`);
      }
      if (url.pathname.endsWith(`/${bundleName}.tar.gz`)) {
        return new Response(corruptArchive ? "wrong archive" : new Uint8Array(archive));
      }
      throw new Error("unexpected release asset");
    }, { preconnect: fetch.preconnect }) as typeof fetch;
    const status = await runDispatchCli(["codegraph-engine", "add", "--test", "--release", tag, ...settings], {
      DISPATCH_URL: dispatchOrigin,
      DISPATCH_TOKEN: token,
      CODEGRAPH_PARSE_TIMEOUT_MS: "99999",
    }, { cwd: dir, readText: (file) => readFileSync(file, "utf8"), stdout: (text) => output.push(text), stderr: (text) => output.push(text), fetchImpl });
    return { status, output: output.join(""), requests };
  };
  return { run, digest };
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
    expect(result.requests.slice(0, 2).map((request) => request.authorization)).toEqual([null, null]);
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
  expect(result.requests.map((request) => request.origin)).toEqual(["https://github.com", "https://github.com"]);
});
