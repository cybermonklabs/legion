import { expect, test } from "bun:test";

import { isText } from "./artifact-version";
import { ApiError, createApiClient } from "./client";
import type { ArtifactBlock, DocumentV2, Version } from "./types";

const row: DocumentV2 = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  latest_version: 3,
  latest_version_at: "2026-09-09T00:00:03Z",
  latest_version_size: 12,
  name: "Note.md",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/note",
  session_id: null,
  slug: "note",
  unsettled: false,
  version_count: 3,
};

const file: DocumentV2 = { ...row, kind: "file", name: "plan.pdf", slug: "plan-pdf" };

const version = (number: number, stored: Partial<Version> = {}): Version => ({
  authors: [],
  created_at: `2026-09-09T00:00:0${number}Z`,
  named: false,
  number,
  summary: null,
  ...stored,
});

const block: ArtifactBlock = {
  block_id: "b1",
  from: 1,
  references: { asks: 0, comments: 1 },
  to: 2,
  type: "heading",
};

interface Asked {
  readonly address: string;
  readonly asks: string | null;
  readonly body: unknown;
  readonly cache: RequestCache | undefined;
  readonly key: string | null;
  readonly method: string;
}

function serving(answer: (address: string) => Response) {
  const asked: Asked[] = [];
  const api = createApiClient(async (input, init) => {
    const headers = new Headers(init?.headers);
    asked.push({
      address: input.toString(),
      asks: headers.get("Dispatch-Asks"),
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      cache: init?.cache,
      key: headers.get("Idempotency-Key"),
      method: init?.method ?? "GET",
    });
    return answer(input.toString());
  });
  return { api, asked };
}

const addresses = (asked: readonly Asked[]): string[] =>
  asked.map(({ address, method }) => `${method} ${address}`);

test("a document by its id is one read that answers its row", async () => {
  const { api, asked } = serving(() => Response.json(row));

  expect(await api.getArtifact("artifact-1")).toEqual(row);
  expect(addresses(asked)).toEqual(["GET /api/v2/documents/artifact-1"]);
});

test("a document's text is its markdown, token, version, asks and count of deletes, read as a reader of asks", async () => {
  const text = {
    asks: [],
    delete_count: 2,
    markdown: "# Note\n",
    markdown_tree: { type: "doc" },
    token: "token-3",
    version: 3,
  };
  const { api, asked } = serving(() => Response.json({ ...row, ...text }));

  expect(await api.getArtifactText("artifact-1")).toMatchObject({ ...text, unsettled: false });
  expect(asked).toMatchObject([
    { address: "/api/v2/documents/artifact-1?include=text", asks: "1", method: "GET" },
  ]);
});

test("the text of a document that no version stores yet has no version", async () => {
  const { api } = serving(() =>
    Response.json({ ...row, markdown: "", token: "token-0", unsettled: true })
  );

  expect(await api.getArtifactText("artifact-1")).toMatchObject({
    markdown: "",
    token: "token-0",
    unsettled: true,
    version: null,
  });
});

test("a document's text with its blocks is one read", async () => {
  const { api, asked } = serving(() =>
    Response.json({ ...row, blocks: [block], markdown: "# Note\n", token: "token-3", version: 3 })
  );

  expect(await api.getArtifactTextWithBlocks("artifact-1")).toMatchObject({
    blocks: [block],
    markdown: "# Note\n",
  });
  expect(asked).toMatchObject([
    { address: "/api/v2/documents/artifact-1?include=text&include=blocks", asks: null },
  ]);
});

test("a document's blocks are one read that answers the blocks alone", async () => {
  const { api, asked } = serving(() => Response.json({ ...row, blocks: [block] }));

  expect(await api.getArtifactBlocks("artifact-1")).toEqual([block]);
  expect(addresses(asked)).toEqual(["GET /api/v2/documents/artifact-1?include=blocks"]);
});

test("a file holds no text and no blocks, so each of those reads fails", async () => {
  const { api } = serving(() => Response.json(file));

  await expect(api.getArtifactText("artifact-1")).rejects.toThrow("the document answered no text");
  await expect(api.getArtifactTextWithBlocks("artifact-1")).rejects.toThrow(
    "the document answered no text"
  );
  await expect(api.getArtifactBlocks("artifact-1")).rejects.toThrow(
    "the document answered no blocks"
  );
});

test("a version's text is that version's record with its markdown", async () => {
  const stored = version(2, { named: true, summary: "Second" });
  const { api, asked } = serving(() =>
    Response.json({
      ...row,
      markdown: "Old\n",
      markdown_tree: { type: "doc" },
      selected_version: stored,
      version: 2,
    })
  );

  const read = await api.getArtifactVersionText("artifact-1", 2);

  expect(read).toEqual({ ...stored, markdown: "Old\n", markdown_tree: { type: "doc" } });
  expect(isText(read)).toBe(true);
  expect(addresses(asked)).toEqual(["GET /api/v2/documents/artifact-1?version=2&include=text"]);
});

test("a version of a document that is a file answers its record and no text", async () => {
  const stored = version(1, { mime: "application/pdf", size: 4 });
  const { api } = serving(() => Response.json({ ...row, selected_version: stored }));

  const read = await api.getArtifactVersionText("artifact-1", 1);

  expect(read).toEqual(stored);
  expect(isText(read)).toBe(false);
});

test("a version that the document does not hold is refused as not found", async () => {
  const { api } = serving(() =>
    Response.json(
      { code: "VERSION_NOT_FOUND", error: "Note.md has no version 9" },
      { status: 404 }
    )
  );

  const refusal = await api.getArtifactVersionText("artifact-1", 9).then(
    () => undefined,
    (thrown: unknown) => thrown
  );

  expect(refusal).toBeInstanceOf(ApiError);
  expect(refusal).toMatchObject({ code: "VERSION_NOT_FOUND", status: 404 });
});

test("a version's bytes are read raw, under the type that the answer states", async () => {
  const { api, asked } = serving(
    () =>
      new Response("%PDF", {
        headers: {
          "Content-Disposition": 'attachment; filename="plan.pdf"',
          "Content-Type": "application/pdf",
        },
      })
  );

  const bytes = await api.getArtifactVersionBytes("artifact-1", 2);

  expect(bytes).toMatchObject({ mime: "application/pdf", version: 2 });
  expect(await bytes.blob.text()).toBe("%PDF");
  expect(addresses(asked)).toEqual(["GET /api/v2/documents/artifact-1?version=2&raw=true"]);
});

test("a document saved as JSON stays its bytes when read raw", async () => {
  const stored = '{"markdown":"","number":1}';
  const { api } = serving(
    () => new Response(stored, { headers: { "Content-Type": "application/json" } })
  );

  const bytes = await api.getArtifactVersionBytes("artifact-1", 1);

  expect(bytes.mime).toBe("application/json");
  expect(await bytes.blob.text()).toBe(stored);
});

test("a rename is one keyed write of the new name that answers the document's row", async () => {
  const renamed = { ...row, name: "Renamed.md" };
  const { api, asked } = serving(() => Response.json(renamed));

  expect(await api.renameArtifact("artifact-1", { name: "Renamed.md" }, { key: "press-1" })).toEqual(
    renamed
  );
  expect(asked).toMatchObject([
    {
      address: "/api/v2/documents/artifact-1",
      body: { name: "Renamed.md" },
      key: "press-1",
      method: "PATCH",
    },
  ]);
});

test("a delete is one keyed write at the document's address", async () => {
  const { api, asked } = serving(() => new Response(null, { status: 204 }));

  await api.deleteArtifact("artifact-1", { key: "press-2" });

  expect(asked).toMatchObject([
    { address: "/api/v2/documents/artifact-1", key: "press-2", method: "DELETE" },
  ]);
});
