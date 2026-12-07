import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { ReadCut } from "../dispatch-commands/as-of";
import { resetAdviceMemory } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";
import { readPictures } from "../dispatch-picture-tools";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

// At a cut Dispatch leaves out the kind of an issue's document whose kind no record then gives,
// and names it in `Dispatch-As-Of-Absent` (`documentsAtTheCut`,
// packages/envoy/internal/dispatch/api/document_as_of.go). These rows run the reads that route or
// print by a document's kind against a stub Dispatch at a cut whose issue holds two such
// documents: plan.md, whose newest version at the cut carries sha256, so it stores bytes, and
// notes.md, whose newest version at the cut stores no markdown, no bytes and no hash, so it names
// no type. `doc-read` reads the first as the file it was, from its version's bytes. It asks the
// text route for the second, which Dispatch refuses as it refuses that version's bytes, here 503
// FILE_STORE_UNAVAILABLE for a server with no file store, and the command fails with that
// refusal, reading no older version in its place. A picture line names a kind left out in words,
// never as `undefined`. dispatch-as-of.test.ts holds the issue read's list of documents to the
// same words.

const makeDirectory = temporaryDirectories("kind-left-out-at-cut");

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

/** The cut each read sends, and the cut each answer names, as Dispatch names it. */
const CUT = "2026-11-10T12:00:00Z";
const ANSWERED_CUT = "2026-11-10T12:00:00.000000Z";

/** The bytes plan.md's version 1 stores, and their digest as Dispatch states it. */
const PLAN_TEXT = "The plan, typed in an editor.\n";
const PLAN_DIGEST = "1".repeat(64);

/** Dispatch's message where a version's bytes are in a store this server is not configured to
 *  read, which the text route at a cut answers for a newest version that names no type. */
const NO_FILE_STORE = "this file's bytes are in a store this server is not configured to read";

/** plan.md at the cut: its kind left out, its version 1 the file's bytes. */
const plan = {
  id: "plan-1",
  slug: "plan-md",
  name: "plan.md",
  primary: false,
  versions: [
    {
      number: 1,
      mime: "text/plain",
      size: PLAN_TEXT.length,
      sha256: PLAN_DIGEST,
      token: `sha256:${PLAN_DIGEST}`,
    },
  ],
};

/** notes.md at the cut: its kind left out, its version 1 bytes with their token left out, as
 *  Dispatch reads it as a document, and its version 2 a version that stores nothing. */
const notes = {
  id: "notes-1",
  slug: "notes-md",
  name: "notes.md",
  primary: false,
  versions: [{ number: 1, mime: "text/plain", size: 4, sha256: "2".repeat(64) }, { number: 2 }],
};

/** data.txt, a file whose kind the answer gives. */
const data = {
  id: "data-1",
  slug: "data-txt",
  name: "data.txt",
  kind: "file",
  primary: false,
  versions: [{ number: 1, mime: "text/plain", size: 5, sha256: "3".repeat(64) }],
};

const issue = {
  key: "DSP-1",
  primary_artifact_id: "spec-1",
  artifacts: [
    { id: "spec-1", slug: "spec", name: "spec.md", kind: "doc", primary: true, versions: [] },
    plan,
    notes,
    data,
  ],
  open_asks: [],
};

/** A 200 answered at the cut, naming the members it left out. */
function atCut(body: BodyInit, type: string, absent: readonly string[] = []): Response {
  const headers: Record<string, string> = {
    "Content-Type": type,
    [DISPATCH_AS_OF_HEADER]: ANSWERED_CUT,
  };
  if (absent.length > 0) headers[DISPATCH_AS_OF_ABSENT_HEADER] = absent.join(",");
  return new Response(body, { status: 200, headers });
}

function json(body: unknown, absent?: readonly string[]): Response {
  return atCut(JSON.stringify(body), "application/json", absent);
}

const requests: string[] = [];
let stateDir = "";

beforeEach(() => {
  requests.length = 0;
  stateDir = makeDirectory();
  // Each run is its own process in production: nothing the library remembers carries over.
  resetAdviceMemory();
});

/** A Dispatch that answers DSP-1's reads at the cut, and nothing else. */
const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const { pathname } = new URL(request.url);
  // Every read command reads whoami first (`whoami-stand-in.ts`); it is not recorded.
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  requests.push(`${request.method} ${pathname}`);
  switch (pathname) {
    case "/api/v1/issues/DSP-1":
      return json(issue, [
        "/artifacts/1/kind",
        "/artifacts/2/kind",
        "/artifacts/2/versions/0/token",
      ]);
    case "/api/v1/issues/DSP-1/artifacts/plan-md":
      return json(plan, ["/kind"]);
    case "/api/v1/issues/DSP-1/artifacts/data-txt":
      return json(data);
    case "/api/v1/artifacts/plan-1/versions/1":
      return atCut(new TextEncoder().encode(PLAN_TEXT), "text/plain");
    case "/api/v1/artifacts/notes-1/text":
      // A refusal names no cut.
      return Response.json(
        { code: "FILE_STORE_UNAVAILABLE", error: NO_FILE_STORE },
        { status: 503 }
      );
    case "/api/v1/issues/DSP-1/comments":
      return json([]);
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

describe("a document whose kind Dispatch left out at the cut", () => {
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

  test("a picture line names its kind left out at the cut in words, and a file's kind as before", async () => {
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      stubDispatch
    );
    const address = (slug: string) => `dispatch://DSP-1/artifact/${slug}@v1`;

    const read = await readPictures(
      client,
      [address("plan-md"), address("data-txt")],
      undefined,
      new ReadCut(CUT)
    );

    expect(read.lines).toEqual([
      "Pictures:",
      `- not shown: ${address("plan-md")} (plan.md's kind is left out at ${CUT}, so it is not shown as a picture)`,
      `- not shown: ${address("data-txt")} (data.txt is a file, not a picture)`,
    ]);
    expect(read.images).toEqual([]);
  });
});
