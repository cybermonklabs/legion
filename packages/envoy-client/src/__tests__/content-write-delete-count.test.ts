import { describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { DispatchGatewayError } from "../dispatch-http";
import { executeDispatchTool } from "./whoami-stand-in";

// Dispatch refuses a write of caller content made at another count of the document's deletes than
// the document holds (409 DOCUMENT_DELETED_SINCE_READ), and reads a write that names no count as
// one made at 0. Each command that writes content reads the document's text itself, since no
// command holds a read of it from an earlier call, and names the count that read answered.

const workspace = temporaryDirectory("content-write-delete-count");

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

const exec: ExecFn = async (file, args) => {
  if (file === "jj" && args.join(" ") === "git remote list") {
    return { stdout: "origin https://github.com/owner/repo.git\n" };
  }
  throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
};

const BLOCK_ASK = "b10c0a5c-0000-4000-8000-000000000001";
const ROW_ASK = "a5c00000-0000-4000-8000-000000000002";

/** An open ask of DSP-42: the one held in spec.md's block `pick`, or one of no block. */
function ask(id: string) {
  return {
    id,
    issue_key: "DSP-42",
    question: "Which window?",
    state: "open",
    block_id: id === BLOCK_ASK ? "pick" : null,
    ...(id === BLOCK_ASK
      ? { block_artifact: { id: "doc-spec", primary: true, slug: "spec" } }
      : {}),
  };
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

/** The text reads, by id, of the documents the commands below write: DSP-42's spec.md and plan.md,
 *  and project CORE's guide.md. */
const TEXT_READS: Readonly<Record<string, true>> = {
  "GET /api/v1/artifacts/doc-spec/text": true,
  "GET /api/v1/artifacts/doc-plan/text": true,
  "GET /api/v1/artifacts/doc-guide/text": true,
};

/** An artifact of an owner's documents list. */
const listed = (id: string, slug: string, name: string, kind: "doc" | "file") => ({
  id,
  slug,
  name,
  kind,
  versions: [{ number: 1 }],
});

interface Sent {
  readonly request: string;
  readonly init: RequestInit;
}

/**
 * A Dispatch holding issue DSP-42 with its spec.md, plan.md, verification.md (a file) and the two
 * asks above, and project CORE with guide.md. Each text read answers `count` as `delete_count`, or
 * no count where it is undefined, as a Dispatch older than the count answers. `text` answers a
 * text read in its place where it gives an answer. It records each request as `METHOD /path`, with
 * what it sent.
 */
function dispatch(
  count: number | undefined,
  text: (request: string) => Response | undefined = () => undefined
) {
  const sent: Sent[] = [];
  const fetchImpl = async (url: RequestInfo | URL, init: RequestInit = {}): Promise<Response> => {
    const request = `${init.method ?? "GET"} ${new URL(String(url)).pathname}`;
    sent.push({ request, init });
    if (TEXT_READS[request] === true) {
      return (
        text(request) ??
        json({
          markdown: "# Spec\n",
          version: 1,
          token: "sha256:live",
          ...(count === undefined ? {} : { delete_count: count }),
        })
      );
    }
    switch (request) {
      case "GET /api/v1/issues/DSP-42":
        return json({
          key: "DSP-42",
          primary_artifact_id: "doc-spec",
          artifacts: [{ id: "doc-spec", slug: "spec", name: "spec.md", primary: true }],
        });
      case "GET /api/v1/issues/DSP-42/artifacts":
        return json([
          listed("doc-spec", "spec", "spec.md", "doc"),
          listed("doc-plan", "plan-md", "plan.md", "doc"),
          listed("file-verification", "verification-md", "verification.md", "file"),
        ]);
      case "GET /api/v1/projects/CORE/artifacts":
        return json([listed("doc-guide", "guide-md", "guide.md", "doc")]);
      case "POST /api/v1/markdown/round-trip":
        return json({ markdown: JSON.parse(String(init.body)).markdown });
      case "POST /api/v1/markdown/file-round-trip": {
        const { file } = JSON.parse(String(init.body)) as { file: string };
        return json({ markdown: Buffer.from(file, "base64").toString("utf8") });
      }
      case "POST /api/v1/artifacts/doc-spec/edits":
        return json(routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 1 }));
      case "POST /api/v1/issues/DSP-42/artifacts":
        return json(
          routeAnswer("POST /api/v1/issues/{key}/artifacts", {
            artifact: { id: "doc-plan", issue_key: "DSP-42", name: "plan.md", slug: "plan-md" },
            version: { number: 2 },
          })
        );
      case "POST /api/v1/projects/CORE/artifacts":
        return json(
          routeAnswer("POST /api/v1/projects/{key}/artifacts", {
            artifact: { id: "doc-guide", project: "CORE", name: "guide.md", slug: "guide-md" },
            version: { number: 2 },
          })
        );
      case `GET /api/v1/asks/${BLOCK_ASK}`:
      case `GET /api/v1/asks/${ROW_ASK}`:
        return json({ ask: ask(request.slice(-BLOCK_ASK.length)), replies: [], answers: [] });
      case `PATCH /api/v1/asks/${BLOCK_ASK}`:
      case `PATCH /api/v1/asks/${ROW_ASK}`:
        return json(routeAnswer("PATCH /api/v1/asks/{id}", ask(request.slice(-BLOCK_ASK.length))));
    }
    return json({ code: "UNEXPECTED", error: `the stand-in serves no ${request}` }, 404);
  };
  return { sent, fetchImpl: keyedLayer(fetchImpl) as typeof fetch };
}

function run(
  tool: string,
  args: Record<string, unknown>,
  fetchImpl: typeof fetch,
  cwd = "/workspace"
) {
  return executeDispatchTool({
    tool,
    args,
    cwd,
    host: "omp",
    sessionId: "session-42",
    config,
    env: {},
    exec,
    fetchImpl,
  });
}

/** The JSON body of the one request `request` names among `sent`. */
function bodyOf(sent: readonly Sent[], request: string): Record<string, unknown> {
  const found = sent.filter((one) => one.request === request);
  expect(found).toHaveLength(1);
  return JSON.parse(String(found[0]?.init.body));
}

interface ContentWrite {
  readonly command: string;
  readonly tool: string;
  readonly args: Record<string, unknown>;
  readonly before: readonly string[];
  readonly read: string;
  readonly write: string;
}

/** Each command that writes the content of a document it reads first, with the requests before
 *  its read, the read and the write. */
const WRITES: ContentWrite[] = [
  {
    command: "doc-edit",
    tool: "dispatch_doc_edit",
    args: {
      issue: "DSP-42",
      artifact: "spec",
      ops: [{ op: "replace", find: "Spec", with: "The spec" }],
    },
    before: ["GET /api/v1/issues/DSP-42"],
    read: "GET /api/v1/artifacts/doc-spec/text",
    write: "POST /api/v1/artifacts/doc-spec/edits",
  },
  {
    command: "artifact --force over an issue's document",
    tool: "dispatch_artifact",
    args: { issue: "DSP-42", name: "plan.md", content: "# Plan\n", force: true },
    before: ["POST /api/v1/markdown/round-trip", "GET /api/v1/issues/DSP-42/artifacts"],
    read: "GET /api/v1/artifacts/doc-plan/text",
    write: "POST /api/v1/issues/DSP-42/artifacts",
  },
  {
    command: "artifact --force over a project's document",
    tool: "dispatch_artifact",
    args: { project: "CORE", name: "guide.md", content: "# Guide\n", force: true },
    before: ["POST /api/v1/markdown/round-trip", "GET /api/v1/projects/CORE/artifacts"],
    read: "GET /api/v1/artifacts/doc-guide/text",
    write: "POST /api/v1/projects/CORE/artifacts",
  },
  {
    command: "edit-ask of an ask held in a document's block",
    tool: "dispatch_edit_ask",
    args: { ask: BLOCK_ASK, question: "Which window, now?" },
    before: [`GET /api/v1/asks/${BLOCK_ASK}`],
    read: "GET /api/v1/artifacts/doc-spec/text",
    write: `PATCH /api/v1/asks/${BLOCK_ASK}`,
  },
];

const [DOC_EDIT] = WRITES as [ContentWrite];

describe("a command that writes a document's content names the count of deletes it read", () => {
  test.each(WRITES)("$command reads the text first and sends its delete_count", async (row) => {
    const { sent, fetchImpl } = dispatch(3);

    await run(row.tool, row.args, fetchImpl);

    expect(sent.map((one) => one.request)).toEqual([...row.before, row.read, row.write]);
    expect(bodyOf(sent, row.write).delete_count).toBe(3);
  });

  test.each(WRITES)("$command sends none where the text read answers no count", async (row) => {
    const { sent, fetchImpl } = dispatch(undefined);

    await run(row.tool, row.args, fetchImpl);

    expect(sent.map((one) => one.request)).toEqual([...row.before, row.read, row.write]);
    expect(bodyOf(sent, row.write)).not.toHaveProperty("delete_count");
  });

  test("artifact --force of a Markdown file sends the count as the form field delete_count", async () => {
    writeFileSync(join(workspace, "plan.md"), "# Plan\n");
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "plan.md", path: "plan.md", force: true },
      fetchImpl,
      workspace
    );

    expect(sent.map((one) => one.request)).toEqual([
      "POST /api/v1/markdown/file-round-trip",
      "GET /api/v1/issues/DSP-42/artifacts",
      "GET /api/v1/artifacts/doc-plan/text",
      "POST /api/v1/issues/DSP-42/artifacts",
    ]);
    const upload = sent.at(-1)?.init;
    const form = await new Response(upload?.body, {
      headers: new Headers(upload?.headers),
    }).formData();
    expect(form.get("delete_count")).toBe("3");
  });

  test("artifact --force under a name the list holds nothing under reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "notes.md", content: "# Notes\n", force: true },
      fetchImpl
    );

    expect(sent.map((one) => one.request)).toEqual([
      "POST /api/v1/markdown/round-trip",
      "GET /api/v1/issues/DSP-42/artifacts",
      "POST /api/v1/issues/DSP-42/artifacts",
    ]);
    expect(bodyOf(sent, "POST /api/v1/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  // A Markdown upload over an issue's Verification document held as a file makes that file the
  // document, seeded from the upload's text, which no count judges.
  test("artifact --force of Markdown over a file the name holds reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "verification.md", content: "# Checks\n", force: true },
      fetchImpl
    );

    expect(sent.map((one) => one.request)).toEqual([
      "POST /api/v1/markdown/round-trip",
      "GET /api/v1/issues/DSP-42/artifacts",
      "POST /api/v1/issues/DSP-42/artifacts",
    ]);
    expect(bodyOf(sent, "POST /api/v1/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  // An upload repairs a document whose stored tree is outside the Proof schema, whose text read
  // Dispatch refuses 409 DOC_SCHEMA, naming the document's count of deletes beside the refusal.
  test("artifact --force over a document outside the Proof schema sends the count its refusal names", async () => {
    const { sent, fetchImpl } = dispatch(3, () =>
      json(
        {
          code: "DOC_SCHEMA",
          delete_count: 2,
          error: "the stored document is outside the Proof schema",
        },
        409
      )
    );

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "plan.md", content: "# Plan\n", force: true },
      fetchImpl
    );

    expect(bodyOf(sent, "POST /api/v1/issues/DSP-42/artifacts").delete_count).toBe(2);
  });

  test("artifact --force over a document outside the Proof schema sends none where an older Dispatch's refusal names no count", async () => {
    const { sent, fetchImpl } = dispatch(3, () =>
      json({ code: "DOC_SCHEMA", error: "the stored document is outside the Proof schema" }, 409)
    );

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "plan.md", content: "# Plan\n", force: true },
      fetchImpl
    );

    expect(bodyOf(sent, "POST /api/v1/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  test("a text read refused for another reason sends none, whatever count the refusal holds", async () => {
    const { sent, fetchImpl } = dispatch(3, () =>
      json(
        {
          code: "DOC_NEWER_CONTENT",
          delete_count: 2,
          error: "this build cannot read an element of this document",
        },
        409
      )
    );

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "plan.md", content: "# Plan\n", force: true },
      fetchImpl
    );

    expect(bodyOf(sent, "POST /api/v1/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  test("a text read that something in Dispatch's place answers fails the call before it writes", async () => {
    const { sent, fetchImpl } = dispatch(
      3,
      () =>
        new Response("<html>Forbidden by the proxy</html>", {
          status: 403,
          headers: { "Content-Type": "text/html" },
        })
    );

    await expect(run(DOC_EDIT.tool, DOC_EDIT.args, fetchImpl)).rejects.toBeInstanceOf(
      DispatchGatewayError
    );

    expect(sent.map((one) => one.request)).toEqual([...DOC_EDIT.before, DOC_EDIT.read]);
  });

  // Without --force the command refuses a name the owner holds, so an upload it sends makes a new
  // document, whose count is 0: the list it read already shows nothing under the name.
  test("artifact without --force reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "notes.md", content: "# Notes\n" },
      fetchImpl
    );

    expect(sent.map((one) => one.request)).toEqual([
      "POST /api/v1/markdown/round-trip",
      "GET /api/v1/issues/DSP-42/artifacts",
      "POST /api/v1/issues/DSP-42/artifacts",
    ]);
    expect(bodyOf(sent, "POST /api/v1/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  test("edit-ask of an ask held in no block reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run("dispatch_edit_ask", { ask: ROW_ASK, question: "Which window, now?" }, fetchImpl);

    expect(sent.map((one) => one.request)).toEqual([
      `GET /api/v1/asks/${ROW_ASK}`,
      `PATCH /api/v1/asks/${ROW_ASK}`,
    ]);
    expect(bodyOf(sent, `PATCH /api/v1/asks/${ROW_ASK}`)).not.toHaveProperty("delete_count");
  });

  test("edit-ask of an ask a reference names reads the ask once", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_edit_ask",
      { ask: `dispatch://DSP-42/ask/${BLOCK_ASK}`, question: "Which window, now?" },
      fetchImpl
    );

    expect(sent.map((one) => one.request)).toEqual([
      `GET /api/v1/asks/${BLOCK_ASK}`,
      "GET /api/v1/artifacts/doc-spec/text",
      `PATCH /api/v1/asks/${BLOCK_ASK}`,
    ]);
    expect(bodyOf(sent, `PATCH /api/v1/asks/${BLOCK_ASK}`).delete_count).toBe(3);
  });
});
