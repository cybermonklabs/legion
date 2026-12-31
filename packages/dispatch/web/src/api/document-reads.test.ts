import { expect, test } from "bun:test";

import { documentRow, pageOf } from "../__tests__/document-rows";
import { ApiError, createApiClient, isArtifactDeleted } from "./client";
import type { Artifact, ArtifactBlock, ArtifactV2, Version } from "./types";

const version = (number: number): Version => ({
  authors: [],
  created_at: `2026-09-09T00:00:${String(number % 60).padStart(2, "0")}Z`,
  named: false,
  number,
  summary: null,
});

const artifact = (position: number, overrides: Partial<Artifact> = {}): Artifact => ({
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: `artifact-${position}`,
  issue_key: "CORE-1",
  kind: "doc",
  name: `Note ${position}.md`,
  primary: false,
  project: "CORE",
  ref_key: `CORE-1/note-${position}`,
  session_id: null,
  slug: `note-${position}`,
  versions: [version(1), version(2)],
  ...overrides,
});

const rows = (count: number): ArtifactV2[] =>
  Array.from({ length: count }, (_, index) => documentRow(artifact(index + 1)));

function serving(answer: (address: string, request: RequestInit | undefined) => Response) {
  const asked: string[] = [];
  const api = createApiClient(async (input, init) => {
    asked.push(input.toString());
    return answer(input.toString(), init);
  });
  return { api, asked };
}

const refusal = async (read: Promise<unknown>): Promise<ApiError> => {
  const error = await read.then(
    () => undefined,
    (thrown: unknown) => thrown
  );
  if (!(error instanceof ApiError)) throw new Error(`the read was not refused: ${error}`);
  return error;
};

const paged = [
  {
    address: "/api/v2/issues/CORE-1/artifacts",
    name: "an issue's documents",
    read: (api: ReturnType<typeof createApiClient>) => api.listArtifacts("CORE-1"),
    rows: rows(450),
  },
  {
    address: "/api/v2/artifacts/artifact-1/versions",
    name: "a document's versions",
    query: "&sort=number",
    read: (api: ReturnType<typeof createApiClient>) => api.listEveryArtifactVersion("artifact-1"),
    rows: Array.from({ length: 450 }, (_, index) => version(index + 1)),
  },
  ...(
    [
      ["comments", (api) => api.listArtifactComments("artifact-1")],
      ["reviews", (api) => api.listArtifactReviews("artifact-1")],
      ["asks", (api) => api.listArtifactAsks("artifact-1"), "&state=all"],
    ] as readonly [string, (api: ReturnType<typeof createApiClient>) => Promise<unknown>, string?][]
  ).map(([member, read, query]) => ({
    address: `/api/v2/artifacts/artifact-1/${member}`,
    name: `a document's ${member}`,
    query,
    read,
    rows: Array.from({ length: 450 }, (_, index) => ({ id: `${member}-${index + 1}` })),
  })),
  {
    address: "/api/v2/artifacts/artifact-1/subscribers",
    name: "a document's subscribers",
    read: (api: ReturnType<typeof createApiClient>) => api.getArtifactSubscribers("artifact-1"),
    rows: Array.from({ length: 450 }, (_, index) => ({ session_id: `session-${index + 1}` })),
  },
];

for (const { address, name, query = "", read, rows: held } of paged) {
  test(`${name}: every row of a list longer than one page is read, in the server's order`, async () => {
    const { api, asked } = serving((at) => Response.json(pageOf<unknown>(held, at)));

    expect(await read(api)).toEqual(held);
    expect(asked).toEqual(
      [0, 200, 400].map((offset) => `${address}?limit=200&offset=${offset}${query}`)
    );
  });
}

test("a list that grows while its pages are read is read again, and no row is lost or doubled", async () => {
  let held = rows(201);
  let grown = false;
  const { api } = serving((address) => {
    const page = pageOf(held, address);
    if (!grown) {
      grown = true;
      held = [documentRow(artifact(0)), ...held];
    }
    return Response.json(page);
  });

  expect((await api.listArtifacts("CORE-1")).map(({ id }) => id)).toEqual(held.map(({ id }) => id));
});

const bySlug = [
  {
    address: "/api/v2/issues/CORE-1/artifacts?include_deleted=true&slug=note-1",
    owner: "an issue",
    read: (api: ReturnType<typeof createApiClient>, slug: string) =>
      api.getIssueArtifact("CORE-1", slug),
  },
  {
    address: "/api/v2/projects/CORE/artifacts?include_deleted=true&issue=none&slug=note-1",
    owner: "a project",
    read: (api: ReturnType<typeof createApiClient>, slug: string) =>
      api.getProjectArtifact("CORE", slug),
  },
  {
    address: "/api/v2/agents/ses-1/artifacts?slug=note-1",
    owner: "a session",
    read: (api: ReturnType<typeof createApiClient>, slug: string) =>
      api.getAgentArtifact("ses-1", slug),
  },
] as const;

for (const { address, owner, read } of bySlug) {
  test(`a document of ${owner} by its slug is one read that answers its row`, async () => {
    const row = documentRow(artifact(1));
    const { api, asked } = serving((at) => Response.json(pageOf([row], at)));

    expect(await read(api, "note-1")).toEqual(row);
    expect(asked).toEqual([address]);
  });

  test(`a slug that names no document of ${owner} is refused as not found`, async () => {
    const { api } = serving((at) => Response.json(pageOf([], at)));

    expect(await refusal(read(api, "gone-md"))).toMatchObject({
      code: "ARTIFACT_NOT_FOUND",
      message: 'document "gone-md" not found',
      status: 404,
    });
  });
}

test("a deleted document by its slug is refused as deleted, with who deleted it and when", async () => {
  const row = documentRow(
    artifact(1, {
      deleted_at: "2026-10-01T00:00:00Z",
      deleted_by: { id: "bob", kind: "user" },
    })
  );
  const { api } = serving((at) => Response.json(pageOf([row], at)));

  for (const read of [
    api.getIssueArtifact("CORE-1", "note-1"),
    api.getProjectArtifact("CORE", "note-1"),
    api.getIssueArtifactTextWithBlocks("CORE-1", "note-1"),
  ]) {
    const error = await refusal(read);
    expect(isArtifactDeleted(error)).toBe(true);
    expect(error).toMatchObject({
      deletedAt: "2026-10-01T00:00:00Z",
      deletedBy: { id: "bob", kind: "user" },
      status: 410,
    });
  }
});

test("a name that several documents hold is refused with their slugs, and an exact slug wins", async () => {
  const held = [1, 2].map((position) => documentRow(artifact(position, { name: "Notes.md" })));
  const { api } = serving((at) => Response.json(pageOf(held, at)));

  expect(await refusal(api.getIssueArtifact("CORE-1", "Notes.md"))).toMatchObject({
    code: "ARTIFACT_REFERENCE_AMBIGUOUS",
    message: '"Notes.md" names 2 documents; use a slug: note-1 (Notes.md), note-2 (Notes.md)',
    status: 400,
  });
  expect((await api.getIssueArtifact("CORE-1", "note-2")).id).toBe("artifact-2");
});

test("a document's text and blocks are one read", async () => {
  const blocks: ArtifactBlock[] = [
    {
      from: 0,
      id: "b-1",
      references: { asks: 0, comments: 0 },
      to: 8,
      token: "sha256:block",
      type: "paragraph",
    },
  ];
  const row = { ...documentRow(artifact(1)), blocks, markdown: "Words.\n" };
  const { api, asked } = serving((at) =>
    Response.json(at.includes("/issues/") ? pageOf([row], at) : row)
  );

  expect(await api.getArtifactTextWithBlocks("artifact-1")).toEqual({
    blocks,
    markdown: "Words.\n",
  });
  expect(await api.getIssueArtifactTextWithBlocks("CORE-1", "note-1")).toEqual({
    blocks,
    markdown: "Words.\n",
  });
  expect(asked).toEqual([
    "/api/v2/artifacts/artifact-1?include=text&include=blocks",
    "/api/v2/issues/CORE-1/artifacts?include=text&include=blocks&include_deleted=true&slug=note-1",
  ]);
});

test("the text and the blocks of an upload that is no document are refused", async () => {
  const { api } = serving(() => Response.json(documentRow(artifact(1, { kind: "image" }))));

  for (const read of [
    api.getArtifactTextWithBlocks("artifact-1"),
    api.getArtifactBlocks("artifact-1"),
  ]) {
    expect(await refusal(read)).toMatchObject({ code: "NOT_DOCUMENT", status: 400 });
  }
});

test("a version is read by the document's id and its number, and one that is not there is refused", async () => {
  const { api, asked } = serving((at) =>
    at.endsWith("/versions/3")
      ? Response.json({ ...version(3), markdown: "# Third\n" })
      : Response.json(
          { code: "VERSION_NOT_FOUND", error: "no version 9", status: 404 },
          { headers: { "Content-Type": "application/problem+json" }, status: 404 }
        )
  );

  expect(await api.getArtifactVersion("artifact-1", 3)).toMatchObject({
    markdown: "# Third\n",
    number: 3,
  });
  expect(await refusal(api.getArtifactVersion("artifact-1", 9))).toMatchObject({
    code: "VERSION_NOT_FOUND",
    status: 404,
  });
  expect(asked).toEqual([
    "/api/v2/artifacts/artifact-1/versions/3",
    "/api/v2/artifacts/artifact-1/versions/9",
  ]);
});

test("a second read of an unchanged list asks the same pages, so the browser's cache answers each from its 304", async () => {
  const held = Array.from({ length: 250 }, (_, index) => ({ id: `comment-${index + 1}` }));
  const kept = new Map<string, { body: string; etag: string }>();
  const statuses: number[] = [];
  const { api } = serving((address, init) => {
    expect(init?.cache).toBeUndefined();
    expect(new Headers(init?.headers).has("If-None-Match")).toBe(false);
    const body = JSON.stringify(pageOf(held, address));
    const etag = `"${Bun.hash(body)}"`;
    const cached = kept.get(address);
    statuses.push(cached?.etag === etag ? 304 : 200);
    kept.set(address, { body, etag });
    return new Response(cached?.etag === etag ? cached.body : body, {
      headers: { "Content-Type": "application/json", ETag: etag },
    });
  });

  const first: unknown = await api.listArtifactComments("artifact-1");
  const second: unknown = await api.listArtifactComments("artifact-1");

  expect(second).toEqual(first);
  expect(second).toEqual(held);
  expect(statuses).toEqual([200, 200, 304, 304]);
});
