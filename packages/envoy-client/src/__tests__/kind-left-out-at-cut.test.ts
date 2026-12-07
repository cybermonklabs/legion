import { describe, expect, test } from "bun:test";
import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { bearerCredential } from "../bearer";
import { ReadCut } from "../dispatch-commands/as-of";
import { DispatchClient } from "../dispatch-http";
import { readPictures } from "../dispatch-picture-tools";

// At a cut Dispatch leaves out the kind of an issue's document whose kind no record then gives,
// and names it in `Dispatch-As-Of-Absent` (`documentsAtTheCut`,
// packages/envoy/internal/dispatch/api/document_as_of.go). This row reads two pictures at a cut
// from a stub Dispatch: plan.md, whose kind the answer leaves out, and data.txt, a file whose kind
// it gives. A picture line names a kind left out in words, never as `undefined`.
// doc-read-file-token.test.ts holds `doc-read` of such documents, and dispatch-as-of.test.ts the
// issue read's list of documents, to the same words.

/** The cut the read sends, and the cut each answer names, as Dispatch names it. */
const CUT = "2026-11-10T12:00:00Z";
const ANSWERED_CUT = "2026-11-10T12:00:00.000000Z";

/** plan.md at the cut: its kind left out, its version 1 the file's bytes. */
const plan = {
  id: "plan-1",
  slug: "plan-md",
  name: "plan.md",
  primary: false,
  versions: [{ number: 1, mime: "text/plain", size: 30, sha256: "1".repeat(64) }],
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

/** A JSON 200 answered at the cut, naming the members it left out. */
function json(body: unknown, absent: readonly string[] = []): Response {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    [DISPATCH_AS_OF_HEADER]: ANSWERED_CUT,
  };
  if (absent.length > 0) headers[DISPATCH_AS_OF_ABSENT_HEADER] = absent.join(",");
  return new Response(JSON.stringify(body), { status: 200, headers });
}

/** A Dispatch that answers DSP-1's two documents at the cut, and nothing else. */
const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const { pathname } = new URL(new Request(input, init).url);
  switch (pathname) {
    case "/api/v1/issues/DSP-1/artifacts/plan-md":
      return json(plan, ["/kind"]);
    case "/api/v1/issues/DSP-1/artifacts/data-txt":
      return json(data);
  }
  return Response.json({ error: "not found", code: "NOT_FOUND" }, { status: 404 });
}) as typeof fetch;

describe("a document whose kind Dispatch left out at the cut", () => {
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
