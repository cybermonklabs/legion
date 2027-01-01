import { describe, expect, test } from "bun:test";
import type { ArtifactBlock } from "@legion/contracts";
import { bearerCredential } from "../bearer";
import { readDocumentBlocks } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";
import { projectDocumentInventory } from "./dispatch-document-request";

const SERVER = "https://dispatch.example";
const CREDENTIAL = bearerCredential("token");
const BRIEF_ID = "00000000-0000-4000-8000-000000000005";

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const artifact = (id: string, slug: string, name: string, primary = false) => ({
  id,
  issue_key: "DSP-1",
  project: "DSP",
  slug,
  name,
  kind: "doc",
  primary,
  versions: [{ number: 1 }],
});

const issue = {
  key: "DSP-1",
  primary_artifact_id: "doc-spec",
  artifacts: [
    artifact("doc-spec", "spec", "spec.md", true),
    artifact(BRIEF_ID, "brief-md", "brief.md"),
    artifact("doc-plan", "plan", "plan.md"),
    artifact("doc-plan-file", "plan-2", "plan"),
  ],
  open_asks: [],
};

const block = (id: string, type: string, from: number, to: number) => ({
  id,
  type,
  from,
  to,
  token: `sha256:${id}`,
  references: { comments: 0, asks: 0 },
});

const documents: Record<string, { markdown: string; blocks: ArtifactBlock[] }> = {
  "doc-spec": {
    markdown: "# Café\n\nÜber den Fluss.\n\n:::ask{#window}\nWhich window?\n:::\n",
    blocks: [
      block("h-1", "heading", 0, 7),
      block("p-1", "paragraph", 9, 25),
      block("window", "ask", 27, 60),
      block("p-2", "paragraph", 43, 56),
    ],
  },
  [BRIEF_ID]: { markdown: "The brief.\n", blocks: [block("b-1", "paragraph", 0, 10)] },
  "doc-plan": { markdown: "The plan.\n", blocks: [block("plan-1", "paragraph", 0, 9)] },
  "doc-plan-file": { markdown: "A file.\n", blocks: [block("file-1", "paragraph", 0, 7)] },
};

const ISSUE_READ = "/api/v1/issues/DSP-1?referenced_by_count=none&versions=latest";

function dispatch(
  override: (path: string) => Response | Promise<Response> | undefined = () => undefined
) {
  const requests: string[] = [];
  const fetchImpl = async (input: RequestInfo | URL): Promise<Response> => {
    const url = new URL(input instanceof Request ? input.url : input.toString());
    const path = `${url.pathname}${url.search}`;
    requests.push(path);
    const answer = await override(path);
    if (answer !== undefined) return answer;
    if (path === ISSUE_READ) return json(issue);
    if (path === "/api/v1/issues/DSP-1/artifacts?include_deleted=true&versions=latest")
      return json(issue.artifacts);
    const document = /^\/api\/v1\/artifacts\/([^/]+)\/(text|blocks)$/.exec(url.pathname);
    const served = document === null ? undefined : documents[document[1] ?? ""];
    if (served === undefined) return json({ code: "NOT_FOUND", error: "not found" }, 404);
    if (document?.[2] === "text") {
      return json({
        markdown: served.markdown,
        version: 1,
        token: "sha256:doc",
        ...(url.searchParams.get("blocks") === "true" ? { blocks: served.blocks } : {}),
      });
    }
    return json(served.blocks);
  };
  return { requests, fetchImpl: fetchImpl as typeof fetch };
}

const context = { cwd: "/", env: {}, serverUrls: [SERVER] };

describe("readDocumentBlocks", () => {
  test("each block's text is the UTF-8 byte range Dispatch reports, multi-byte text before it included", async () => {
    const { fetchImpl, requests } = dispatch();
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    expect(await readDocumentBlocks(client, { issue: "DSP-1", artifact: "spec" }, context)).toEqual(
      {
        name: "spec.md",
        slug: "spec",
        blocks: [
          { id: "h-1", text: "# Café" },
          { id: "p-1", text: "Über den Fluss." },
          { id: "window", text: ":::ask{#window}\nWhich window?\n:::" },
          { id: "p-2", text: "Which window?" },
        ],
      }
    );
    expect(requests).toEqual([ISSUE_READ, "/api/v1/artifacts/doc-spec/text?blocks=true"]);
  });

  test("a block past the document's first 64 KiB holds its whole text", async () => {
    const markdown = `${"x".repeat(70_000)}\n\nThe far block, read whole.\n`;
    const { fetchImpl } = dispatch((path) => {
      if (path !== "/api/v1/artifacts/doc-spec/text?blocks=true") return undefined;
      return json({
        markdown,
        version: 1,
        token: "t",
        blocks: [block("p-1", "paragraph", 0, 70_000), block("p-far", "paragraph", 70_002, 70_028)],
      });
    });
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    const read = await readDocumentBlocks(client, { issue: "DSP-1", artifact: "spec" }, context);
    expect(read === "not-found" ? undefined : read.blocks[1]).toEqual({
      id: "p-far",
      text: "The far block, read whole.",
    });
  });

  test("a Dispatch that answers the text without blocks is refused, never read as a document with none", async () => {
    const { fetchImpl } = dispatch((path) =>
      path === "/api/v1/artifacts/doc-spec/text?blocks=true"
        ? json({ markdown: "The spec.\n", version: 1, token: "t" })
        : undefined
    );
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    await expect(
      readDocumentBlocks(client, { issue: "DSP-1", artifact: "spec" }, context)
    ).rejects.toThrow("spec.md was read from a Dispatch older than this command");
  });

  test("an issue with no document of that name has none: a first upload", async () => {
    const { fetchImpl, requests } = dispatch();
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    expect(await readDocumentBlocks(client, { issue: "DSP-1", artifact: "new.md" }, context)).toBe(
      "not-found"
    );
    expect(requests).toEqual([
      ISSUE_READ,
      "/api/v1/issues/DSP-1/artifacts?include_deleted=true&versions=latest",
    ]);
  });

  test("two missing document selectors let the block reader report not-found", async () => {
    const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
    const { fetchImpl, requests } = dispatch();
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    const target = { ref: `dispatch://DSP-1/artifact/${id}`, artifact: id };

    await expect(readDocumentBlocks(client, target, context)).resolves.toBe("not-found");
    expect(requests).toContain(ISSUE_READ);
    expect(requests.filter((path) => /\/(?:text|blocks)(?:\?|$)/.test(path))).toEqual([]);
  });

  test("a project with no document of that name has none: a first upload", async () => {
    const inventory = projectDocumentInventory("CORE", "new.md");
    const ordinary = projectDocumentInventory("CORE");
    const { fetchImpl, requests } = dispatch((path) =>
      path === inventory || path === ordinary
        ? json({ items: [], limit: 200, offset: 0, total: 0 })
        : undefined
    );
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    expect(await readDocumentBlocks(client, { project: "CORE", artifact: "new.md" }, context)).toBe(
      "not-found"
    );
    expect(requests).toEqual([inventory, ordinary]);
  });

  test("a failed project inventory preserves the service error instead of reporting a first upload", async () => {
    const inventory = projectDocumentInventory("CORE", "new.md");
    const { fetchImpl, requests } = dispatch((path) =>
      path === inventory ? json({ code: "BAD_REQUEST", error: "the list failed" }, 400) : undefined
    );
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);

    await expect(
      readDocumentBlocks(client, { project: "CORE", artifact: "new.md" }, context)
    ).rejects.toMatchObject({ status: 400, code: "BAD_REQUEST", message: "the list failed" });
    expect(requests).toEqual([inventory]);
  });

  // If this test fails because it is brittle, delete it.
  test("a read that fails on a document that exists is no first upload", async () => {
    const { fetchImpl } = dispatch((path) =>
      path === "/api/v1/artifacts/doc-spec/text?blocks=true"
        ? json({ error: "boom" }, 500)
        : undefined
    );
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    await expect(
      readDocumentBlocks(client, { issue: "DSP-1", artifact: "spec" }, context)
    ).rejects.toThrow();
  });

  test("a bare selector that names a slug and a different filename refuses before reading any blocks", async () => {
    const { fetchImpl, requests } = dispatch();
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    await expect(
      readDocumentBlocks(client, { issue: "DSP-1", artifact: "plan" }, context)
    ).rejects.toThrow(
      /"plan" names 2 documents on issue DSP-1: (?=.*\(doc-plan\))(?=.*\(doc-plan-file\)).*Use a full document ID or a dispatch:\/\/ document reference/
    );
    expect(requests).toEqual([
      ISSUE_READ,
      "/api/v1/issues/DSP-1/artifacts?include_deleted=true&versions=latest",
    ]);
  });

  for (const [name, target, document, first] of [
    ["an id", { issue: "DSP-1", artifact: BRIEF_ID }, "brief.md", "b-1"],
    ["a filename", { issue: "DSP-1", artifact: "brief.md" }, "brief.md", "b-1"],
    ["a slug", { issue: "DSP-1", artifact: "brief-md" }, "brief.md", "b-1"],
    ["a dispatch:// reference", { ref: "dispatch://DSP-1/artifact/brief-md" }, "brief.md", "b-1"],
    [
      "a dispatch:// reference, whose document is a slug where another's filename is the same",
      { ref: "dispatch://DSP-1/artifact/plan" },
      "plan.md",
      "plan-1",
    ],
    [
      "a dashboard URL on the session's Dispatch",
      { ref: `${SERVER}/issues/DSP-1/artifacts/brief-md` },
      "brief.md",
      "b-1",
    ],
    ["the issue's spec reference", { ref: "dispatch://DSP-1/spec" }, "spec.md", "h-1"],
  ] as const) {
    test(`the document ${name} names`, async () => {
      const { fetchImpl } = dispatch();
      const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
      const read = await readDocumentBlocks(client, target, context);
      expect(read === "not-found" ? read : [read.name, read.blocks[0]?.id]).toEqual([
        document,
        first,
      ]);
    });
  }

  test("a project document, by the project route's slug", async () => {
    const notes = {
      ...artifact(BRIEF_ID, "notes", "notes.md"),
      issue_key: null,
      project: "CORE",
    };
    const { fetchImpl, requests } = dispatch((path) =>
      path === "/api/v1/projects/CORE/artifacts/notes" ? json(notes) : undefined
    );
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    expect(
      await readDocumentBlocks(client, { ref: "dispatch://CORE/artifact/notes" }, context)
    ).toEqual({ name: "notes.md", slug: "notes", blocks: [{ id: "b-1", text: "The brief." }] });
    expect(requests[0]).toBe("/api/v1/projects/CORE/artifacts/notes");
  });

  test("the issue LEGION_ISSUE names, when the target names no owner", async () => {
    const { fetchImpl } = dispatch();
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    const read = await readDocumentBlocks(
      client,
      { artifact: "brief.md" },
      { ...context, env: { LEGION_ISSUE: "DSP-1" } }
    );
    expect(read === "not-found" ? read : read.blocks.map((entry) => entry.id)).toEqual(["b-1"]);
  });

  test("a target that names no owner is refused before any request", async () => {
    const { fetchImpl, requests } = dispatch();
    const client = new DispatchClient(SERVER, CREDENTIAL, fetchImpl);
    await expect(readDocumentBlocks(client, { artifact: "spec" }, context)).rejects.toThrow(
      "issue is required"
    );
    expect(requests).toEqual([]);
  });

  test("a stop during the read ends it", async () => {
    const stop = new AbortController();
    const { fetchImpl, requests } = dispatch((path) => {
      if (path !== "/api/v1/artifacts/doc-spec/text?blocks=true") return undefined;
      stop.abort(new Error("the gate stopped"));
      return new Promise<Response>(() => {});
    });
    const waiting: typeof fetch = Object.assign(
      (input: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((resolve, reject) => {
          init?.signal?.addEventListener("abort", () => reject(init.signal?.reason), {
            once: true,
          });
          fetchImpl(input, init).then(resolve, reject);
        }),
      { preconnect: fetch.preconnect }
    );
    const client = new DispatchClient(SERVER, CREDENTIAL, waiting, { signal: stop.signal });
    await expect(
      readDocumentBlocks(client, { issue: "DSP-1", artifact: "spec" }, context)
    ).rejects.toThrow("the gate stopped");
    expect(requests).toEqual([ISSUE_READ, "/api/v1/artifacts/doc-spec/text?blocks=true"]);
  });
});
