import { describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { parseCommand } from "../dispatch-command";
import type { ExecFn } from "../dispatch-cwd";
import { DispatchGatewayError } from "../dispatch-http";
import { ToolInputError } from "../tool-input-errors";
import { executeDispatchTool } from "./whoami-stand-in";

const NO_FILES = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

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

const TEXT_READS: Readonly<Record<string, true>> = {
  "GET /api/v1/artifacts/doc-spec/text": true,
  "GET /api/v1/artifacts/doc-plan/text": true,
  "GET /api/v1/artifacts/doc-guide/text": true,
};

const listed = (id: string, slug: string, name: string, kind: "doc" | "file") => ({
  id,
  slug,
  name,
  kind,
  versions: [{ number: 1 }],
});

const CONTENT_WRITES: Readonly<Record<string, true>> = {
  "POST /api/v1/artifacts/doc-spec/edits": true,
  "POST /api/v2/issues/DSP-42/artifacts": true,
  [`PATCH /api/v2/asks/${BLOCK_ASK}`]: true,
};

interface Sent {
  readonly request: string;
  readonly init: RequestInit;
}

function dispatch(
  count: number | undefined,
  text: (request: string) => Response | undefined = () => undefined,
  { fenced = false }: { readonly fenced?: boolean } = {}
) {
  const sent: Sent[] = [];
  const fetchImpl = async (url: RequestInfo | URL, init: RequestInit = {}): Promise<Response> => {
    const target = new URL(String(url));
    const request = `${init.method ?? "GET"} ${target.pathname}`;
    sent.push({ request, init });
    if (TEXT_READS[request] === true) {
      return (
        text(request) ??
        json({
          markdown: "# Spec\n",
          version: 1,
          token: "sha256:live",
          ...(count === undefined ? {} : { delete_count: count }),
          ...(target.searchParams.get("blocks") === "true" ? { blocks: [] } : {}),
        })
      );
    }
    if (fenced && CONTENT_WRITES[request] === true) {
      const body: unknown = JSON.parse(String(init.body));
      const named =
        typeof body === "object" && body !== null && "delete_count" in body ? body.delete_count : 0;
      if (typeof named === "number" && count !== undefined && named > count) {
        return json(
          {
            code: "DELETE_COUNT_NOT_READ",
            error: `This change names delete_count ${named}, but the document's count of deletes is ${count}`,
          },
          400
        );
      }
      if (named !== count) {
        return json(
          {
            code: "DOCUMENT_DELETED_SINCE_READ",
            error: "the document was deleted since the content was read",
          },
          409
        );
      }
    }
    switch (request) {
      case "GET /api/v1/issues/DSP-42":
        return json({
          key: "DSP-42",
          primary_artifact_id: "doc-spec",
          artifacts: [{ id: "doc-spec", slug: "spec", name: "spec.md", primary: true }],
        });
      case "GET /api/v1/issues/DSP-42/comments":
      case "GET /api/v1/issues/DSP-42/asks":
        return json([]);
      case "GET /api/v1/issues/DSP-42/artifacts":
        return json([
          listed("doc-spec", "spec", "spec.md", "doc"),
          listed("doc-plan", "plan-md", "plan.md", "doc"),
          listed("file-verification", "verification-md", "verification.md", "file"),
        ]);
      case "GET /api/v2/projects/CORE/artifacts":
        return json({
          items: [
            {
              id: "doc-guide",
              slug: "guide-md",
              name: "guide.md",
              kind: "doc",
              issue_key: null,
              project: "CORE",
              session_id: null,
              ref_key: "CORE/guide-md",
              primary: false,
              created_by: { kind: "user", id: "alice" },
              created_at: "2026-09-27T00:00:00Z",
              latest_version: 1,
              latest_version_at: "2026-09-27T00:00:00Z",
              latest_version_size: 8,
              version_count: 1,
              unsettled: null,
            },
          ],
          limit: 200,
          offset: 0,
          total: 1,
        });
      case "POST /api/v2/markdown-round-trips":
        return json({ markdown: JSON.parse(String(init.body)).markdown });
      case "POST /api/v2/markdown-file-round-trips": {
        const { file } = JSON.parse(String(init.body)) as { file: string };
        return json({ markdown: Buffer.from(file, "base64").toString("utf8") });
      }
      case "POST /api/v1/artifacts/doc-spec/edits":
        return json(
          routeAnswer("POST /api/v1/artifacts/{id}/edits", {
            applied: 1,
            token: "sha256:after-edit",
          })
        );
      case "POST /api/v2/issues/DSP-42/artifacts":
        return json(
          routeAnswer("POST /api/v2/issues/{key}/artifacts", {
            artifact: { id: "doc-plan", issue_key: "DSP-42", name: "plan.md", slug: "plan-md" },
            version: { number: 2 },
          })
        );
      case "POST /api/v2/projects/CORE/artifacts":
        return json(
          routeAnswer("POST /api/v2/projects/{key}/artifacts", {
            artifact: { id: "doc-guide", project: "CORE", name: "guide.md", slug: "guide-md" },
            version: { number: 2 },
          })
        );
      case `GET /api/v1/asks/${BLOCK_ASK}`:
      case `GET /api/v1/asks/${ROW_ASK}`:
        return json({ ask: ask(request.slice(-BLOCK_ASK.length)), replies: [], answers: [] });
      case `PATCH /api/v2/asks/${BLOCK_ASK}`:
      case `PATCH /api/v2/asks/${ROW_ASK}`:
        return json(routeAnswer("PATCH /api/v2/asks/{id}", ask(request.slice(-BLOCK_ASK.length))));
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
    before: ["POST /api/v2/markdown-round-trips", "GET /api/v1/issues/DSP-42/artifacts"],
    read: "GET /api/v1/artifacts/doc-plan/text",
    write: "POST /api/v2/issues/DSP-42/artifacts",
  },
  {
    command: "artifact --force over a project's document",
    tool: "dispatch_artifact",
    args: { project: "CORE", name: "guide.md", content: "# Guide\n", force: true },
    before: ["POST /api/v2/markdown-round-trips", "GET /api/v2/projects/CORE/artifacts"],
    read: "GET /api/v1/artifacts/doc-guide/text",
    write: "POST /api/v2/projects/CORE/artifacts",
  },
  {
    command: "edit-ask of an ask held in a document's block",
    tool: "dispatch_edit_ask",
    args: { ask: BLOCK_ASK, question: "Which window, now?" },
    before: [`GET /api/v1/asks/${BLOCK_ASK}`],
    read: "GET /api/v1/artifacts/doc-spec/text",
    write: `PATCH /api/v2/asks/${BLOCK_ASK}`,
  },
];

const [DOC_EDIT] = WRITES as [ContentWrite];

describe("a command that writes a document's content names the count of deletes it read", () => {
  test.each(WRITES)("$command reads the text first and sends its delete_count", async (row) => {
    const { sent, fetchImpl } = dispatch(3);

    await run(row.tool, row.args, fetchImpl);

    expect(sent.map((one) => one.request)).toEqual([...row.before, row.read, row.write]);
    expect(bodyOf(sent, row.write)["delete_count"]).toBe(3);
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
      "POST /api/v2/markdown-file-round-trips",
      "GET /api/v1/issues/DSP-42/artifacts",
      "GET /api/v1/artifacts/doc-plan/text",
      "POST /api/v2/issues/DSP-42/artifacts",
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
      "POST /api/v2/markdown-round-trips",
      "GET /api/v1/issues/DSP-42/artifacts",
      "POST /api/v2/issues/DSP-42/artifacts",
    ]);
    expect(bodyOf(sent, "POST /api/v2/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  test("artifact --force of Markdown over a file the name holds reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "verification.md", content: "# Checks\n", force: true },
      fetchImpl
    );

    expect(sent.map((one) => one.request)).toEqual([
      "POST /api/v2/markdown-round-trips",
      "GET /api/v1/issues/DSP-42/artifacts",
      "POST /api/v2/issues/DSP-42/artifacts",
    ]);
    expect(bodyOf(sent, "POST /api/v2/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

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

    expect(bodyOf(sent, "POST /api/v2/issues/DSP-42/artifacts")["delete_count"]).toBe(2);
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

    expect(bodyOf(sent, "POST /api/v2/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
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

    expect(bodyOf(sent, "POST /api/v2/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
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

  test("artifact without --force reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run(
      "dispatch_artifact",
      { issue: "DSP-42", name: "notes.md", content: "# Notes\n" },
      fetchImpl
    );

    expect(sent.map((one) => one.request)).toEqual([
      "POST /api/v2/markdown-round-trips",
      "GET /api/v1/issues/DSP-42/artifacts",
      "POST /api/v2/issues/DSP-42/artifacts",
    ]);
    expect(bodyOf(sent, "POST /api/v2/issues/DSP-42/artifacts")).not.toHaveProperty("delete_count");
  });

  test("edit-ask of an ask held in no block reads no text and sends none", async () => {
    const { sent, fetchImpl } = dispatch(3);

    await run("dispatch_edit_ask", { ask: ROW_ASK, question: "Which window, now?" }, fetchImpl);

    expect(sent.map((one) => one.request)).toEqual([
      `GET /api/v1/asks/${ROW_ASK}`,
      `PATCH /api/v2/asks/${ROW_ASK}`,
    ]);
    expect(bodyOf(sent, `PATCH /api/v2/asks/${ROW_ASK}`)).not.toHaveProperty("delete_count");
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
      `PATCH /api/v2/asks/${BLOCK_ASK}`,
    ]);
    expect(bodyOf(sent, `PATCH /api/v2/asks/${BLOCK_ASK}`)["delete_count"]).toBe(3);
  });
});

describe("a command that names the count its content was made at", () => {
  const EARLIER = { document: "sha256:earlier" };
  const refusal = (promise: Promise<unknown>) =>
    promise.then(
      () => undefined,
      (error: unknown) => error
    );
  const STALE = { code: "DOCUMENT_DELETED_SINCE_READ", status: 409 };

  test("doc-edit with the earlier token and count sends that count, reads no text, and reports the refusal", async () => {
    const { sent, fetchImpl } = dispatch(1, undefined, { fenced: true });

    const refused = await refusal(
      run(
        "dispatch_doc_edit",
        { ...DOC_EDIT.args, precondition: EARLIER, delete_count: 0 },
        fetchImpl
      )
    );

    expect(refused).toMatchObject(STALE);
    expect(sent.map((one) => one.request)).toEqual([...DOC_EDIT.before, DOC_EDIT.write]);
    expect(bodyOf(sent, DOC_EDIT.write)).toMatchObject({ precondition: EARLIER, delete_count: 0 });
  });

  test("doc-edit naming the deletes of its own change as its count reports DELETE_COUNT_NOT_READ, not a delete since the read", async () => {
    const { sent, fetchImpl } = dispatch(0, undefined, { fenced: true });

    const refused = await refusal(
      run(
        "dispatch_doc_edit",
        { ...DOC_EDIT.args, precondition: EARLIER, delete_count: 1 },
        fetchImpl
      )
    );

    expect(refused).toMatchObject({ code: "DELETE_COUNT_NOT_READ", status: 400 });
    expect(sent.map((one) => one.request)).toEqual([...DOC_EDIT.before, DOC_EDIT.write]);
    expect(bodyOf(sent, DOC_EDIT.write)).toMatchObject({ precondition: EARLIER, delete_count: 1 });
  });

  test.each([
    {
      tool: "dispatch_doc_edit",
      given: "a count",
      args: { ...DOC_EDIT.args, precondition: { ...EARLIER, delete_count: 0 } },
    },
    {
      tool: "dispatch_doc_edit",
      given: "--delete-count and a count",
      args: { ...DOC_EDIT.args, precondition: { ...EARLIER, delete_count: 1 }, delete_count: 1 },
    },
    {
      tool: "dispatch_artifact",
      given: "a count",
      args: {
        issue: "DSP-42",
        name: "plan.md",
        content: "# Plan\n",
        force: true,
        precondition: { ...EARLIER, delete_count: 0 },
      },
    },
  ])(
    "$tool with $given inside --precondition-json is refused before any request, naming --delete-count",
    async (row) => {
      const { sent, fetchImpl } = dispatch(1);

      const refused = await refusal(run(row.tool, row.args, fetchImpl));

      expect(refused).toBeInstanceOf(ToolInputError);
      expect((refused as ToolInputError).problems).toEqual([
        'unknown field "delete_count" in --precondition-json; name it with its own flag, --delete-count',
      ]);
      expect(sent).toEqual([]);
    }
  );

  test("doc-edit naming no count reads the text first and sends the read's count", async () => {
    const { sent, fetchImpl } = dispatch(1, undefined, { fenced: true });

    await run("dispatch_doc_edit", { ...DOC_EDIT.args, precondition: EARLIER }, fetchImpl);

    expect(sent.map((one) => one.request)).toEqual([
      ...DOC_EDIT.before,
      DOC_EDIT.read,
      DOC_EDIT.write,
    ]);
    expect(bodyOf(sent, DOC_EDIT.write)["delete_count"]).toBe(1);
  });

  test.each([
    {
      command: "artifact --force",
      tool: "dispatch_artifact",
      args: { issue: "DSP-42", name: "plan.md", content: "# Plan\n", force: true },
      reads: ["POST /api/v2/markdown-round-trips"],
      write: "POST /api/v2/issues/DSP-42/artifacts",
    },
    {
      command: "edit-ask",
      tool: "dispatch_edit_ask",
      args: { ask: BLOCK_ASK, question: "Which window, now?" },
      // The reword reads the ask, whose stored question an older server needs carried, but no
      // document text for a newer count.
      reads: [`GET /api/v1/asks/${BLOCK_ASK}`],
      write: `PATCH /api/v2/asks/${BLOCK_ASK}`,
    },
  ])("$command with the earlier count sends it and reads nothing for it", async (row) => {
    const { sent, fetchImpl } = dispatch(1, undefined, { fenced: true });
    const named = "precondition" in row.args ? row.args : { ...row.args, delete_count: 0 };

    const refused = await refusal(run(row.tool, named, fetchImpl));

    expect(refused).toMatchObject(STALE);
    expect(sent.map((one) => one.request)).toEqual([...row.reads, row.write]);
    expect(bodyOf(sent, row.write)["delete_count"]).toBe(0);
  });

  test.each([-1, 1.5])("a count of %p is refused before any request", async (count) => {
    const { sent, fetchImpl } = dispatch(1);

    const refused = await refusal(
      run("dispatch_doc_edit", { ...DOC_EDIT.args, delete_count: count }, fetchImpl)
    );

    expect(refused).toBeInstanceOf(ToolInputError);
    expect(sent).toEqual([]);
  });

  test("--delete-count is the count, and text that is no number is refused", () => {
    const edit = ["doc-edit", "--issue", "DSP-42", "--artifact", "spec", "--ops-json", "[]"];
    expect(parseCommand([...edit, "--delete-count", "0"], NO_FILES)).toMatchObject({
      kind: "call",
      args: { delete_count: 0 },
    });
    expect(parseCommand([...edit, "--delete-count", "x"], NO_FILES)).toMatchObject({
      kind: "refused",
    });
  });

  test.each([
    ["doc-read", { issue: "DSP-42", artifact: "spec" }],
    ["doc-read --blocks", { issue: "DSP-42", artifact: "spec", blocks: true }],
  ])("%s prints the delete count under the document token", async (_command, args) => {
    const { fetchImpl } = dispatch(3);

    const read = await run("dispatch_doc_read", args, fetchImpl);

    expect(read.text).toContain("Document token: sha256:live\nDelete count: 3");
  });

  test("doc-read prints no delete count where the read answers none", async () => {
    const { fetchImpl } = dispatch(undefined);

    const read = await run("dispatch_doc_read", { issue: "DSP-42", artifact: "spec" }, fetchImpl);

    expect(read.text).toContain("Document token: sha256:live");
    expect(read.text).not.toContain("Delete count:");
  });

  test("doc-edit's result prints the count it was made at under its document token", async () => {
    const { fetchImpl } = dispatch(3);

    const edited = await run("dispatch_doc_edit", DOC_EDIT.args, fetchImpl);

    expect(edited.text).toContain("Document token: sha256:after-edit\nDelete count: 3");
  });
});
