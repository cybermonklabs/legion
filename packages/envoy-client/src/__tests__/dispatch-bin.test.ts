import { afterAll, describe, expect, test } from "bun:test";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { dispatchEntry } from "../../test/dispatch-entry";
import { pageOf } from "../../test/page-answer";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const ENTRY = dispatchEntry();
const PROJECTS = 4000;

const PICTURE_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000003/versions/1";
const PNG = Uint8Array.of(0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0xfe);
const DATA_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000004/versions/1";
const DATA_JSON = new TextEncoder().encode('{"id":12345678901234567890,"ratio":1.10,"name":"x"}');

const FILES: Readonly<
  Record<string, { readonly bytes: Uint8Array<ArrayBuffer>; readonly type: string }>
> = {
  [PICTURE_VERSION]: { bytes: PNG, type: "image/png" },
  [DATA_VERSION]: { bytes: DATA_JSON, type: "application/json;charset=utf-8" },
};

const makeDirectory = temporaryDirectories("dispatch-bin");

const TOKEN = fixtureSecret("dsp");

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const url = new URL(request.url);
    if (request.method !== "GET") return Response.json({ error: "unexpected" }, { status: 500 });
    if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
    if (url.pathname === "/api/v2/projects") {
      return Response.json(
        pageOf(
          Array.from({ length: PROJECTS }, (_, index) => ({
            key: `P${index}`,
            name: `Project number ${index}`,
            gated_steps: [],
            created_at: "2026-09-01T00:00:00Z",
          })),
          url
        )
      );
    }
    const file = FILES[url.pathname];
    if (file !== undefined) {
      return new Response(file.bytes, {
        headers: {
          "Content-Type": file.type,
          "Content-Disposition": `attachment; filename="file"; filename*=UTF-8''file`,
        },
      });
    }
    return Response.json(
      { error: `unexpected ${request.method} ${url.pathname}` },
      { status: 500 }
    );
  },
});

afterAll(() => server.stop(true));

const OMP = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-bin" };

async function runEntry(
  args: readonly string[],
  host: Readonly<Record<string, string>>
): Promise<{ code: number; stdout: Uint8Array; stderr: string }> {
  const state = makeDirectory();
  const child = Bun.spawn(
    [
      "bash",
      "-c",
      'set -o pipefail; runtime="$1"; shift; "$runtime" "$0" "$@" | cat',
      ENTRY,
      process.execPath,
      ...args,
    ],
    {
      env: {
        ...bunCacheOff,
        PATH: process.env.PATH,
        HOME: state,
        DISPATCH_STATE_DIR: state,
        ...host,
        DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        DISPATCH_TOKEN: TOKEN,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, code] = await settled(
    "the entry's exit and its whole output",
    Promise.all([
      new Response(child.stdout).arrayBuffer().then((buffer) => new Uint8Array(buffer)),
      new Response(child.stderr).text(),
      child.exited,
    ])
  );
  return { code, stdout, stderr };
}

describe("the dispatch entry", () => {
  // If this test fails because it is brittle, delete it.
  test("writes all of its output to a pipe, however long", async () => {
    const { code, stdout, stderr } = await runEntry(["projects"], OMP);
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const text = new TextDecoder().decode(stdout);
    expect(stdout.length).toBeGreaterThan(64 * 1024);
    expect(text).toContain(`P${PROJECTS - 1}`);
    expect(text.endsWith("\n")).toBe(true);
  });

  test.each([
    ["a picture, with a host", PICTURE_VERSION, OMP],
    ["a picture, with no host", PICTURE_VERSION, {}],
    ["a file stored as JSON, with a host", DATA_VERSION, OMP],
    ["a file stored as JSON, with no host", DATA_VERSION, {}],
  ] as const)(
    "writes stored content to a pipe as its bytes, unchanged: %s",
    async (_, path, host) => {
      const { code, stdout, stderr } = await runEntry(["api", "--path", path], host);
      expect(stderr).toBe("");
      expect(code).toBe(0);
      expect(stdout).toEqual(FILES[path]?.bytes);
    }
  );
});
