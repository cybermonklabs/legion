import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { fakeSearchResponse } from "./fake-search-response";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

// The `dispatch` entry is its own process in production, and every omp session reads it through a
// pipe: Bun's `process.exit` drops what a pipe has not yet taken, so the entry must wait for its
// writes. These tests run the real entry and read its output through a pipe, and hold that stored
// content or a body that is not JSON reaches the pipe as its bytes, unchanged (`stdoutBytes`).

const ENTRY = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
const PROJECTS = 4000;

/** One answered ask, as a server from before the server-side fix sends it: its answer chose no
 *  option, and carries `selected: null` rather than an empty list. */
const ASK_ID = "aaaaaaaa-0000-4000-8000-000000000341";
const ASK_REF = `dispatch://CORE-7/ask/${ASK_ID}`;
const ANSWER_TEXT = "Ship the JSON API once the fix lands.";
const ANSWER = { user: "sami", selected: null, text: ANSWER_TEXT, at: "2026-09-09T00:00:00Z" };
const ASK = {
  id: ASK_ID,
  issue_key: "CORE-7",
  author: { kind: "session", id: "author-1" },
  question: "Which API should ship first?",
  options: [{ label: "JSON API" }, { label: "MCP API" }],
  multiple: false,
  urgency: "med",
  anchor: null,
  state: "answered",
  answer: ANSWER,
  created_at: "2026-09-08T00:00:00Z",
};
const QUERY = "json api";

/** A picture version's route, and its bytes: a PNG's signature, then two bytes no UTF-8 text
 *  holds, which a round trip through text would change. */
const PICTURE_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000003/versions/1";
const PNG = Uint8Array.of(0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0xfe);
/** A file version stored as JSON, and its bytes: an integer past 2^53 and a decimal with a
 *  trailing zero, which a parse and a print again would change. */
const DATA_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000004/versions/1";
const DATA_JSON = new TextEncoder().encode('{"id":12345678901234567890,"ratio":1.10,"name":"x"}');

/** Each file version the stub answers, as `serveFileVersion` does: its stored bytes under its
 *  stored type, as an attachment. */
const FILES: Readonly<
  Record<string, { readonly bytes: Uint8Array<ArrayBuffer>; readonly type: string }>
> = {
  [PICTURE_VERSION]: { bytes: PNG, type: "image/png" },
  [DATA_VERSION]: { bytes: DATA_JSON, type: "application/json;charset=utf-8" },
};

const makeDirectory = temporaryDirectories("dispatch-bin");

/** The Dispatch bearer the entry is handed. */
const TOKEN = fixtureSecret("dsp");

/** Every request the stub served, as `METHOD /path?query`, since the last test began. */
let requests: string[] = [];

beforeEach(() => {
  requests = [];
});

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const url = new URL(request.url);
    requests.push(`${request.method} ${url.pathname}${url.search}`);
    if (request.method !== "GET") return Response.json({ error: "unexpected" }, { status: 500 });
    if (url.pathname === "/api/v1/whoami") return Response.json(WHOAMI_NO_CUT);
    if (url.pathname === "/api/v1/projects") {
      return Response.json(
        Array.from({ length: PROJECTS }, (_, index) => ({
          key: `P${index}`,
          name: `Project number ${index}`,
          open_asks: 0,
          gated_steps: [],
          created_at: "2026-09-01T00:00:00Z",
        }))
      );
    }
    // `dispatch read --ref` of a whole ask id reads the ask (`readAskRef`), then its reference
    // graph in both directions (`readCommand`); the ask's texts embed no picture to read.
    if (url.pathname === `/api/v1/asks/${ASK_ID}`) {
      return Response.json({ ask: ASK, replies: [], answers: [] });
    }
    if (url.pathname === "/api/v1/references") {
      return Response.json({ node: { kind: "ask", id: ASK_ID }, edges: [] });
    }
    // `dispatch search --query` is one read of `/api/v1/search` (`searchCommand`).
    if (url.pathname === "/api/v1/search") {
      return Response.json(
        fakeSearchResponse([
          {
            kind: "ask",
            owner: { kind: "issue", key: "CORE-7", title: "Public API", status: "in_progress" },
            id: ASK_ID,
            snippet: "Which <mark>API</mark> should ship first?",
            rank: 0.5,
            href: `/issues/CORE-7/ask/${ASK_ID}`,
            ask: { state: "answered", answer: ANSWER },
          },
        ])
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

/** The session an Oh My Pi shell names, which a run with a host is handed. */
const OMP = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-bin" };

/** Runs `dispatch <args>` with `host`'s variables beside Dispatch's URL and bearer. */
async function runEntry(
  args: readonly string[],
  host: Readonly<Record<string, string>>
): Promise<{ code: number; stdout: Uint8Array; stderr: string }> {
  const state = makeDirectory();
  // Bun.spawn's own stdout pipe drains fast enough to hide the loss, so the entry writes into a
  // shell pipe to `cat`, the way a bash tool captures it; pipefail keeps the entry's exit code.
  // The shell runs the same Bun as the test, not whatever `bun` its PATH resolves, and passes the
  // command's own arguments on after the entry.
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
      // Bun 1.3 returns an ArrayBuffer from `.bytes()` for some chunkings, so wrap the buffer.
      new Response(child.stdout).arrayBuffer().then((buffer) => new Uint8Array(buffer)),
      new Response(child.stderr).text(),
      child.exited,
    ])
  );
  return { code, stdout, stderr };
}

describe("the dispatch entry", () => {
  // The row runs the entry as a child process and reads its whole pipe, and bun's unwritten 5,000
  // ms per-test default is a limit on that work rather than on a hang. Measured in a 2-CPU pod:
  // 0.36 s idle; under 16 busy loops (8 x nproc), 6.71 s at most in a whole-suite run and 6.94 s
  // with this file alone, which passes that default. A child that never exits, or a pipe that never
  // ends, fails the wait for them by name.
  test("writes all of its output to a pipe, however long", async () => {
    const { code, stdout, stderr } = await runEntry(["projects"], OMP);
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const text = new TextDecoder().decode(stdout);
    expect(stdout.length).toBeGreaterThan(64 * 1024);
    expect(text).toContain(`P${PROJECTS - 1}`);
    expect(text.endsWith("\n")).toBe(true);
  });

  // A server from before the server-side fix sends an answer that chose no option with
  // `selected: null`. Each read that prints the answer still prints its text, and exits 0. The
  // printed text is read first, so a read that failed shows what it printed instead.
  test("dispatch read --ref prints an answer whose selected is null, and exits 0", async () => {
    const { code, stdout, stderr } = await runEntry(["read", "--ref", ASK_REF], OMP);
    const text = new TextDecoder().decode(stdout);
    expect(text).toContain(`- Text: ${ANSWER_TEXT}\n`);
    expect(text).toContain("- Selected: none\n");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    // The two directions of the graph are read at once, so their order is not the read's.
    expect([...requests].sort()).toEqual([
      `GET /api/v1/asks/${ASK_ID}`,
      `GET /api/v1/references?${new URLSearchParams({ from: ASK_REF })}`,
      `GET /api/v1/references?${new URLSearchParams({ to: ASK_REF })}`,
      "GET /api/v1/whoami",
    ]);
  });

  test("dispatch search prints an answer whose selected is null, and exits 0", async () => {
    const { code, stdout, stderr } = await runEntry(["search", "--query", QUERY], OMP);
    const text = new TextDecoder().decode(stdout);
    expect(text).toContain(`  Answer text: ${ANSWER_TEXT}\n`);
    expect(text).toContain("options chosen: none\n");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(requests).toEqual([
      "GET /api/v1/whoami",
      `GET /api/v1/search?${new URLSearchParams({ q: QUERY })}`,
    ]);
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
    },
    30_000
  );
});
