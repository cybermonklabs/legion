import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

// `dispatch doc-read` of an uploaded file or picture names the version it read by its hash in the
// header, on the line under the header's first: the latest version's token in a `Document token:`
// line, which the next version's upload names as its precondition, and a named version's hash in
// a `Content: sha256:` line, as document reads print them. The line goes in the header, so the
// text after it is the stored file unchanged, a leading byte order mark included, but for the line
// feed the dispatch command adds after a file that ends without one. The header's own wording is
// dispatch-execute.test.ts's to pin; the rows of uploaded files read only where the hash line
// sits, what it holds, and the requests made. The command runs whole, through runDispatchCli,
// against a stub Dispatch that records every path it is asked.
//
// At a cut Dispatch leaves out the kind of an issue's document whose kind no record then gives,
// and names it in `Dispatch-As-Of-Absent` (`documentsAtTheCut`,
// packages/envoy/internal/dispatch/api/document_as_of.go). At the cut DSP-1 also holds two such
// documents: plan.md, whose newest version at the cut carries sha256, so it stores bytes, and
// notes.md, whose newest version at the cut stores no markdown, no bytes and no hash, so it names
// no type. `doc-read` reads the first as the file it was, from its version's bytes. It asks the
// text route for the second, which Dispatch refuses as it refuses that version's bytes, here 503
// FILE_STORE_UNAVAILABLE for a server with no file store, and the command fails with that
// refusal, reading no older version in its place.

const makeDirectory = temporaryDirectories("doc-read-file-token");

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

/** The cut a read at a cut sends, and the cut each answer at it names, as Dispatch names it. */
const CUT = "2026-11-10T12:00:00Z";
const ANSWERED_CUT = "2026-11-10T12:00:00.000000Z";

const hexOf = (digit: string) => digit.repeat(64);

/** A version as Dispatch states it: its hash, and its token where `token` is true. */
const version = (number: number, mime: string, size: number, digit: string, token = true) => ({
  number,
  mime,
  size,
  sha256: hexOf(digit),
  ...(token ? { token: `sha256:${hexOf(digit)}` } : {}),
});

/** The eight bytes every PNG starts with, which is what makes these bytes a picture. */
const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];

/** The stored bytes of sweep.json's two versions: the second ends with a line feed, which the
 *  read must keep as the file's last byte. */
const SWEEP = ['{"rows":1}', '{"rows": [1, 2]}\n'] as const;

/** A file that begins with a UTF-8 byte order mark, which the read keeps. */
const WITH_BOM = new Uint8Array([0xef, 0xbb, 0xbf, 0x41, 0x0a]);

/** The bytes plan.md's version 1 stores. */
const PLAN_TEXT = "The plan, typed in an editor.\n";

/** Dispatch's message where a version's bytes are in a store this server is not configured to
 *  read, which the text route at a cut answers for a newest version that names no type. */
const NO_FILE_STORE = "this file's bytes are in a store this server is not configured to read";

const issue = {
  key: "DSP-1",
  primary_artifact_id: "spec-1",
  artifacts: [
    { id: "spec-1", slug: "spec", name: "spec.md", kind: "doc", primary: true, versions: [] },
    {
      id: "file-7",
      slug: "sweep-json",
      name: "sweep.json",
      kind: "file",
      primary: false,
      versions: [version(1, "application/json", 10, "1"), version(2, "application/json", 17, "2")],
    },
    {
      id: "image-8",
      slug: "chart-png",
      name: "chart.png",
      kind: "image",
      primary: false,
      versions: [version(1, "image/png", 12, "3")],
    },
    {
      id: "image-9",
      slug: "huge-png",
      name: "huge.png",
      kind: "image",
      primary: false,
      versions: [version(1, "image/png", 9_000_000, "4")],
    },
    {
      id: "file-10",
      slug: "blob-bin",
      name: "blob.bin",
      kind: "file",
      primary: false,
      versions: [version(1, "application/octet-stream", 2, "5")],
    },
    {
      id: "file-12",
      slug: "bom-txt",
      name: "bom.txt",
      kind: "file",
      primary: false,
      versions: [version(1, "text/plain", 5, "7")],
    },
    {
      // What a Dispatch that states no token for a file's version answers.
      id: "file-11",
      slug: "old-txt",
      name: "old.txt",
      kind: "file",
      primary: false,
      versions: [version(1, "text/plain", 4, "6", false)],
    },
  ],
  open_asks: [],
};

/** plan.md at the cut: its kind left out, its version 1 the file's bytes. */
const plan = {
  id: "plan-1",
  slug: "plan-md",
  name: "plan.md",
  primary: false,
  versions: [version(1, "text/plain", PLAN_TEXT.length, "8")],
};

/** notes.md at the cut: its kind left out, its version 1 bytes with their token left out, as
 *  Dispatch reads it as a document, and its version 2 a version that stores nothing. */
const notes = {
  id: "notes-1",
  slug: "notes-md",
  name: "notes.md",
  primary: false,
  versions: [version(1, "text/plain", 4, "9", false), { number: 2 }],
};

/** DSP-1 at the cut: its files, then plan.md and notes.md, whose kinds the answer leaves out with
 *  notes.md's version token, each named by its place in `artifacts`. */
const issueAtCut = { ...issue, artifacts: [...issue.artifacts, plan, notes] };
const planAt = `/artifacts/${issueAtCut.artifacts.indexOf(plan)}`;
const notesAt = `/artifacts/${issueAtCut.artifacts.indexOf(notes)}`;
const LEFT_OUT_AT_CUT = [`${planAt}/kind`, `${notesAt}/kind`, `${notesAt}/versions/0/token`];

const served: Record<string, readonly [string, Uint8Array<ArrayBuffer>]> = {
  "/api/v1/artifacts/file-7/versions/1": ["application/json", new TextEncoder().encode(SWEEP[0])],
  "/api/v1/artifacts/file-7/versions/2": ["application/json", new TextEncoder().encode(SWEEP[1])],
  "/api/v1/artifacts/image-8/versions/1": ["image/png", new Uint8Array([...PNG, 0, 0, 0, 0])],
  "/api/v1/artifacts/file-10/versions/1": [
    "application/octet-stream",
    new Uint8Array([0xff, 0xfe]),
  ],
  "/api/v1/artifacts/file-11/versions/1": ["text/plain", new TextEncoder().encode("old\n")],
  "/api/v1/artifacts/file-12/versions/1": ["text/plain", WITH_BOM],
  "/api/v1/artifacts/plan-1/versions/1": ["text/plain", new TextEncoder().encode(PLAN_TEXT)],
};

const requests: string[] = [];
let stateDir = "";

beforeEach(() => {
  requests.length = 0;
  stateDir = makeDirectory();
  // Each run is its own process in production: nothing the library remembers carries over.
  resetAdviceMemory();
});

/** The headers of an answer at the cut, as Dispatch writes them: the cut, and each member the
 *  answer leaves out. */
const atCut = (absent: readonly string[] = []): Record<string, string> => ({
  [DISPATCH_AS_OF_HEADER]: ANSWERED_CUT,
  ...(absent.length === 0 ? {} : { [DISPATCH_AS_OF_ABSENT_HEADER]: absent.join(",") }),
});

/** A Dispatch that answers DSP-1's read and its files' versions, and nothing else; a read that
 *  sends `as_of` is answered at the cut, with notes.md's text refused. */
const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const { pathname, searchParams } = new URL(request.url);
  // Every read command reads whoami first (`whoami-stand-in.ts`); it is not recorded.
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  requests.push(`${request.method} ${pathname}`);
  const cutHeaders = searchParams.has("as_of") ? atCut() : undefined;
  if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
    return cutHeaders === undefined
      ? Response.json(issue)
      : Response.json(issueAtCut, { headers: atCut(LEFT_OUT_AT_CUT) });
  }
  if (cutHeaders !== undefined && pathname === "/api/v1/issues/DSP-1/comments") {
    return Response.json([], { headers: cutHeaders });
  }
  if (pathname === "/api/v1/artifacts/notes-1/text") {
    // A refusal names no cut.
    return Response.json({ code: "FILE_STORE_UNAVAILABLE", error: NO_FILE_STORE }, { status: 503 });
  }
  const file = served[pathname];
  if (request.method === "GET" && file !== undefined) {
    return new Response(file[1], {
      status: 200,
      headers: { "Content-Type": file[0], ...cutHeaders },
    });
  }
  return Response.json({ error: "not found", code: "NOT_FOUND" }, { status: 404 });
}) as typeof fetch;

async function run(
  argv: readonly string[]
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout, stderr };
}

/** The read's second line, where the header names the version's hash. */
const secondLine = (stdout: string) => stdout.split("\n")[1];

describe("dispatch doc-read of an uploaded file or picture", () => {
  // R1: the latest version's token on the header's second line, and after the header's blank
  // line the stored file whole, ending where it ends.
  test("prints the latest version's token in the header, and the stored file after it", async () => {
    const { code, stdout } = await run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      "sweep-json",
    ]);

    expect(code, stdout).toBe(0);
    expect(secondLine(stdout)).toBe(`Document token: sha256:${hexOf("2")}`);
    expect(stdout.split("\n")[2]).toBe("");
    expect(stdout.endsWith(`\n\n${SWEEP[1]}`)).toBe(true);
    expect(stdout.split("\n").filter((line) => line.startsWith("Document token:"))).toHaveLength(1);
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/file-7/versions/2",
    ]);
  });

  // R1: a named version's hash in a Content line, as a named document version's read prints it,
  // and no token, which names the latest version alone.
  test("prints a named version's hash in a Content line, and no token", async () => {
    const { code, stdout } = await run([
      "doc-read",
      "--ref",
      "dispatch://DSP-1/artifact/sweep-json@v1",
    ]);

    expect(code, stdout).toBe(0);
    expect(secondLine(stdout)).toBe(`Content: sha256:${hexOf("1")}`);
    expect(stdout).not.toContain("Document token:");
    // The file ends without a line feed, and the dispatch command ends every output with one.
    expect(stdout.endsWith(`\n\n${SWEEP[0]}\n`)).toBe(true);
  });

  test("prints a shown picture's token in the header", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "chart-png"]);

    expect(code, stdout).toBe(0);
    expect(secondLine(stdout)).toBe(`Document token: sha256:${hexOf("3")}`);
  });

  // The token comes from the version list, so a picture too large to show is not fetched for it.
  test("prints the token of a picture too large to show without fetching it", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "huge-png"]);

    expect(code, stdout).toBe(0);
    expect(secondLine(stdout)).toBe(`Document token: sha256:${hexOf("4")}`);
    expect(requests).toEqual(["GET /api/v1/issues/DSP-1"]);
  });

  test("prints the token of a file that is not UTF-8 text", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "blob-bin"]);

    expect(code, stdout).toBe(0);
    expect(secondLine(stdout)).toBe(`Document token: sha256:${hexOf("5")}`);
  });

  // R1: the text after the header is the stored file, so a leading byte order mark stays.
  test("keeps a file's leading byte order mark", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "bom-txt"]);

    expect(code, stdout).toBe(0);
    const printed = new TextEncoder().encode(stdout);
    expect([...printed.subarray(printed.length - WITH_BOM.length)]).toEqual([...WITH_BOM]);
    // U+FEFF is the byte order mark as text: EF BB BF in UTF-8.
    expect(stdout.endsWith("\n\n\uFEFFA\n")).toBe(true);
  });

  // A version Dispatch states no token for takes none on an upload, so no line is printed.
  test("prints no token line when Dispatch states none", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "old-txt"]);

    expect(code, stdout).toBe(0);
    expect(stdout).not.toContain("Document token:");
    expect(stdout.endsWith("\n\nold\n")).toBe(true);
  });
});

describe("dispatch doc-read of a document whose kind Dispatch left out at the cut", () => {
  test("doc-read reads one whose newest version stores bytes as the file it was, not through its text route", async () => {
    const { code, stdout } = await run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      "plan-md",
      "--as-of",
      CUT,
    ]);

    expect(code, stdout).toBe(0);
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/plan-1/versions/1",
    ]);
    const [leftOut, header] = stdout.split("\n");
    expect(leftOut).toStartWith(`Left out at ${CUT}: `);
    expect(leftOut).toContain(
      "the kind of each document that a Markdown upload may have made of a file"
    );
    // The issue read names notes.md's version token by the version's index, which the words of
    // its field name.
    expect(leftOut).toContain("the version tokens of each document whose kind no record gives");
    expect(leftOut).not.toContain("the block tokens");
    expect(header).toBe(`File plan.md: text/plain, version 1, ${PLAN_TEXT.length} bytes.`);
    expect(stdout.endsWith(`\n\n${PLAN_TEXT}`)).toBe(true);
  });

  test("doc-read fails with Dispatch's refusal of one whose newest version names no type, and reads no older version", async () => {
    const { code, stdout, stderr } = await run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      "notes-md",
      "--as-of",
      CUT,
    ]);

    expect(code, `${stdout}${stderr}`).toBe(1);
    expect(`${stdout}${stderr}`).toContain(`FILE_STORE_UNAVAILABLE: ${NO_FILE_STORE}`);
    expect(requests).toContain("GET /api/v1/artifacts/notes-1/text");
    expect(requests.filter((request) => request.includes("/versions/"))).toEqual([]);
  });
});
