import { describe, expect, test } from "bun:test";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { checkDispatchCall } from "../dispatch-commands/check";
import { readDocumentBlocks } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";
import { artifactBody, askBody, commentBody } from "./dispatch-command-surface-responses";
import {
  classifyArtifactRequest,
  projectDocumentInventory,
  projectDocumentPage,
  serveFixtureRequest,
} from "./dispatch-document-request";
import { executeDispatchTool } from "./whoami-stand-in";

const url = "http://dispatch.test";
const credential = bearerCredential("secret");
const config = { url, credential, enabled: true };
const id = "45679a5e-8008-4fd4-b47a-3c4068255d29";
const alias = "ca24f538-8c7e-4185-9936-a92b52c92959";
const third = "385459b6-f9bf-41a3-9de7-2a007072fc7a";
const quote = "Shared passage.";
const cut = "2026-12-13T12:00:00Z";
const block = { id: "line-1", type: "paragraph", from: 0, to: quote.length, token: "t" };

interface Row {
  readonly owner: string;
  readonly state: "live" | "marked" | "retired";
  readonly id: string;
  readonly primary?: boolean;
  readonly slug: string;
  readonly name: string;
}

function fixture(
  rows: readonly Row[],
  failure?: (path: string) => Response | undefined,
  itemParent: string | null = id
) {
  const metadata: string[] = [];
  const payloads: string[] = [];
  const writes: { path: string; document?: string | undefined }[] = [];
  const replies: unknown[] = [];
  const anchors: unknown[] = [];
  const questions: string[] = [];
  const data = (row: Row) => ({
    ...artifactBody(row.name),
    id: row.id,
    slug: row.slug,
    name: row.name,
    issue_key: row.owner.includes("-") ? row.owner : null,
    project: row.owner.split("-")[0],
    primary: row.primary ?? row.slug === "spec",
    ...(row.state === "marked"
      ? { deleted_at: cut, deleted_by: { kind: "session", id: "s" } }
      : {}),
  });
  const fetchImpl = keyedLayer((input: RequestInfo | URL, init?: RequestInit) =>
    serveFixtureRequest(new Request(input, init), answer)
  ) as typeof fetch;
  async function answer(req: Request): Promise<Response> {
    const uri = new URL(req.url);
    const artifact = classifyArtifactRequest(req.method, uri);
    const content = artifact?.metadata === false;
    if (content) {
      const route = `${uri.pathname}${uri.search}`;
      payloads.push(req.method === "GET" ? route : `${req.method} ${route}`);
    }
    const segments = uri.pathname.slice(1).split("/").map(decodeURIComponent);
    const [api, version, resource, key, ...tail] = segments;
    const path = `/${segments.join("/")}`;
    const json = (body: unknown, status = 200) => {
      const response = Response.json(body, { status });
      const asOf = uri.searchParams.get("as_of");
      if (asOf !== null) response.headers.set(DISPATCH_AS_OF_HEADER, asOf);
      return response;
    };
    const notFound = () => json({ code: "ARTIFACT_NOT_FOUND", error: "Not found." }, 404);
    const deleted = (row: Row) =>
      json({ code: "ARTIFACT_DELETED", error: `${row.name} is marked deleted.` }, 410);
    if (req.method === "POST" || req.method === "DELETE" || req.method === "PATCH") {
      const body = req.method === "DELETE" ? undefined : await req.json();
      writes.push({ path, document: body?.anchor?.artifact });
      if (body?.anchor !== undefined) anchors.push(body.anchor);
      if (typeof body?.question === "string") questions.push(body.question);
      if (body?.reply_to !== undefined || body?.ask_id !== undefined) replies.push(body);
      if (req.method === "DELETE") return new Response(null, { status: 204 });
      const ask = path.endsWith("/asks");
      const row = rows.find((item) => item.id === path.split("/")[4]);
      if (req.method === "PATCH" && row !== undefined)
        return json({ ...data(row), name: body.name });
      if (path.endsWith("/restores") && row !== undefined) return json(data(row));
      if (path === `/api/v1/comments/${third}/resolve`) {
        return json({ ...commentBody(), id: third, issue_key: null, artifact_id: itemParent });
      }
      if (path === `/api/v1/asks/${third}/answer`) {
        return json({
          ...askBody(),
          id: third,
          issue_key: null,
          artifact_id: itemParent,
          state: "answered",
          answer: { user: "alice", selected: [], text: body.text, at: cut },
        });
      }
      return json(
        {
          ...(ask ? askBody() : commentBody()),
          ...(row === undefined ? {} : { artifact_id: row.id }),
          issue_key: path.includes("/issues/") ? path.split("/")[4] : null,
        },
        201
      );
    }
    const itemId =
      api === "api" && (version === "v1" || version === "v2") && resource === "artifacts"
        ? key
        : undefined;
    const itemPart = itemId ? tail[0] : undefined;
    const itemChild = tail.length === 1;
    const itemVersion = itemPart === "versions" && tail.length === 2 && /^\d+$/.test(tail[1] ?? "");
    if (path === `/api/v1/comments/${third}`) {
      payloads.push(path);
      return json({
        comment: {
          ...commentBody(),
          id: third,
          issue_key: null,
          artifact_id: itemParent,
          body: "Retained comment.",
        },
        replies: [],
      });
    }
    if (path === `/api/v1/asks/${third}`) {
      payloads.push(path);
      if (itemParent === null) return notFound();
      return json({
        ask: {
          ...askBody(),
          id: third,
          issue_key: null,
          artifact_id: itemParent,
          question: "Retained ask?",
        },
        replies: [],
      });
    }
    if (
      (itemChild && (itemPart === "asks" || itemPart === "comments")) ||
      /^\/api\/v1\/issues\/[^/]+\/comments$/.test(path)
    )
      return json([]);
    if (artifact?.kind === "socket") return notFound();
    if (itemVersion || (itemChild && (itemPart === "text" || itemPart === "blocks"))) {
      const row = rows.find((item) => item.id === itemId);
      if (row === undefined) return notFound();
      if (row.state === "marked") return deleted(row);
      if (itemPart === "blocks") return json([block]);
      const markdown = `${quote}\n\n${row.id}\n`;
      const number = itemVersion ? Number(tail[1]) : 1;
      return json({ markdown, content: markdown, version: number, token: "t", blocks: [block] });
    }
    if (path === "/api/v1/references") {
      payloads.push(`${path}${uri.search}`);
      return json({ node: { block_id: "line-1", body: quote }, edges: [] });
    }
    if (!content) metadata.push(`${path}${uri.search}`);
    const injected = failure?.(path);
    if (injected !== undefined) return injected;
    if (path === "/api/v1/issues/resolve") return json({ key: "DSP-1" });
    if (
      api === "api" &&
      version === "v2" &&
      resource === "projects" &&
      tail[0] === "artifacts" &&
      tail.length === 1
    ) {
      return projectDocumentPage(
        uri,
        rows.filter((row) => row.owner === key && row.state !== "retired").map(data)
      );
    }
    const scoped =
      api === "api" &&
      version === "v1" &&
      (resource === "issues" || resource === "projects") &&
      tail[0] === "artifacts" &&
      (tail.length === 1 || (tail.length === 2 && Boolean(tail[1])));
    const owner = scoped ? key : undefined;
    const named = scoped ? tail[1] : undefined;
    if (owner !== undefined && named === undefined) {
      const includeMarks = uri.searchParams.get("include_deleted") === "true";
      return json(
        rows
          .filter(
            (row) =>
              row.owner === owner &&
              row.state !== "retired" &&
              (includeMarks || row.state === "live")
          )
          .map(data)
      );
    }
    if ((itemId && tail.length === 0) || named !== undefined) {
      const owned = rows.filter((row) => row.owner === owner);
      const row =
        itemId !== undefined
          ? rows.find((candidate) => candidate.id === itemId)
          : (owned.find((candidate) => candidate.slug === named) ??
            owned.find((candidate) => candidate.name === named));
      if (row === undefined) return notFound();
      if (row.state === "marked") return deleted(row);
      const answer = json(data(row));
      if (row.state === "retired")
        answer.headers.set(DISPATCH_DOCUMENT_RETIRED_HEADER, DISPATCH_DOCUMENT_RETIRED_VALUE);
      return answer;
    }
    const [, issue] = /^\/api\/v1\/issues\/([^/]+)$/.exec(path) ?? [];
    if (issue !== undefined) {
      const owned = rows.filter((row) => row.owner === issue && row.state === "live");
      return json({
        key: issue,
        title: issue,
        primary_artifact_id: owned.find((row) => row.primary ?? row.slug === "spec")?.id,
        artifacts: owned.map(data),
        open_asks: [],
      });
    }
    return json({ code: "NOT_FOUND", error: "Unknown fixture route." }, 404);
  }
  return { fetchImpl, metadata, payloads, writes, questions, replies, anchors };
}

const context = { cwd: "/", env: {}, serverUrls: [url] };
const run = (subject: ReturnType<typeof fixture>, tool: string, args: Record<string, unknown>) =>
  executeDispatchTool({
    ...context,
    tool,
    args,
    config,
    host: "omp",
    fetchImpl: subject.fetchImpl,
  });

const on = (owner: string) => (owner.includes("-") ? { issue: owner } : { project: owner });
const ref = (owner: string, slug: string) => `dispatch://${owner}/artifact/${slug}`;
const entries = ["ref", "artifact", "anchor", "owner plus slug", "exported reader"] as const;
type Entry = (typeof entries)[number];

async function reach(
  entry: Entry,
  subject: ReturnType<typeof fixture>,
  owner: string,
  targetId: string,
  slug: string,
  linkedOwner = owner
): Promise<unknown> {
  const document = ref(linkedOwner, slug);
  switch (entry) {
    case "ref":
      return run(subject, "dispatch_doc_read", {
        ref: document,
        ...(linkedOwner === owner ? {} : on(owner)),
      });
    case "artifact":
      return run(subject, "dispatch_doc_read", { ...on(owner), artifact: targetId.toUpperCase() });
    case "anchor":
      return run(subject, "dispatch_ask", {
        ...on(owner),
        ...(owner.includes("-") ? {} : { artifact: targetId }),
        question: "What is in the passage?",
        anchor: { artifact: targetId, quote },
      });
    case "owner plus slug":
      return run(subject, "dispatch_comment", {
        ...on(owner),
        artifact: slug,
        quote,
        body: "A comment about the passage.",
      });
    case "exported reader":
      return readDocumentBlocks(
        new DispatchClient(url, credential, subject.fetchImpl),
        { ...on(owner), ref: document },
        context
      );
  }
}

function expectNoPayload(subject: ReturnType<typeof fixture>) {
  expect(subject.payloads).toEqual([]);
  expect(subject.writes).toEqual([]);
}

function documentReadPaths(owner: string, targetId: string, withBlocks = false): string[] {
  const path = `/api/v1/artifacts/${targetId}`;
  if (withBlocks) return [`${path}/text?blocks=true`];
  if (owner.includes("-")) return [`${path}/text`];
  return [`${path}/text`, `${path}/asks`, `${path}/comments`];
}

for (const owner of ["DSP-1", "DSP"]) {
  describe(`document selectors on ${owner}`, () => {
    for (const entry of entries) {
      test.each(["live", "marked", "retired", "removed", "alias", "foreign"] as const)(
        `%s through ${entry}`,
        async (state) => {
          const foreign = owner === "DSP-1" ? "DSP-2" : "ALT";
          const row: Row = {
            owner,
            id,
            slug: "brief-md",
            name: "Brief.md",
            state: state === "marked" || state === "retired" ? state : "live",
          };
          const slug = state === "alias" && entry !== "owner plus slug" ? id : row.slug;
          const other: Row =
            state === "alias"
              ? {
                  owner,
                  id: alias,
                  slug: entry === "owner plus slug" ? "another-md" : id,
                  name: entry === "owner plus slug" ? row.slug : id,
                  state: "live",
                }
              : {
                  owner: foreign,
                  id: alias,
                  slug: row.slug,
                  name: "Foreign brief.md",
                  state: "live",
                };
          const subject = fixture(state === "removed" ? [other] : [row, other]);
          const result = reach(
            entry,
            subject,
            owner,
            state === "foreign" ? alias : id,
            slug,
            state === "foreign" && (entry === "ref" || entry === "exported reader")
              ? foreign
              : owner
          );
          if (state === "marked") {
            await expect(result).rejects.toThrow("Brief.md is marked deleted");
            expectNoPayload(subject);
          } else if (state === "retired") {
            if (entry === "ref" || entry === "artifact") {
              await result;
              expect(subject.payloads).toEqual(documentReadPaths(owner, id));
              expect(subject.writes).toEqual([]);
            } else {
              await expect(result).rejects.toThrow(`Dispatch retired Brief.md (${id})`);
              expectNoPayload(subject);
            }
          } else if (state === "removed") {
            if (entry === "exported reader") await expect(result).resolves.toBe("not-found");
            else await expect(result).rejects.toThrow(/not found|no document/i);
            expectNoPayload(subject);
          } else if (state === "foreign" && entry !== "owner plus slug") {
            await expect(result).rejects.toThrow(/not found|two owners|do not agree|different/i);
            expectNoPayload(subject);
          } else if (state === "alias" && entry === "owner plus slug") {
            await expect(result).rejects.toThrow(/ambiguous|names 2/i);
            expectNoPayload(subject);
          } else {
            await result;
            const metadataCount = entry === "owner plus slug" && owner.includes("-") ? 2 : 1;
            expect(subject.metadata).toHaveLength(metadataCount);
            if (entry === "anchor" || entry === "owner plus slug") {
              const ownerRoute = owner.includes("-") ? `issues/${owner}` : `artifacts/${id}`;
              const suffix = entry === "anchor" ? "asks" : "comments";
              expect(subject.writes).toEqual([
                { path: `/api/v1/${ownerRoute}/${suffix}`, document: id },
              ]);
            } else {
              const expected = state === "alias" && entry !== "artifact" ? alias : id;
              expect(subject.payloads).toEqual(
                documentReadPaths(owner, expected, entry === "exported reader")
              );
            }
          }
          if (state !== "foreign" || (entry !== "ref" && entry !== "exported reader")) {
            expect(subject.metadata.length).toBeGreaterThan(0);
          }
        }
      );
    }
  });
}

test.each([
  [
    "version 2",
    `/api/v1/artifacts/${id}/versions/2`,
    (client: DispatchClient) => client.docRead(id, 2),
  ],
  [
    "blocks",
    `/api/v1/artifacts/${id}/blocks`,
    (client: DispatchClient) => client.artifactBlocks(id),
  ],
  [
    "the document socket",
    `/ws/doc/${id}`,
    (_client: DispatchClient, subject: ReturnType<typeof fixture>) =>
      subject.fetchImpl(`${url}/ws/doc/${id}`, { headers: { Upgrade: "websocket" } }),
  ],
] as const)("the marked matrix detects an injected %s read", async (_name, route, read) => {
  const subject = fixture([
    { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "marked" },
  ]);
  const client = new DispatchClient(url, credential, subject.fetchImpl);
  await read(client, subject).catch(() => undefined);
  await expect(reach("ref", subject, "DSP-1", id, "brief-md")).rejects.toThrow(
    "Brief.md is marked deleted"
  );
  expect(() => expectNoPayload(subject)).toThrow();
  expect(subject.payloads).toEqual([route]);
});

test.each([
  `/api/v2/artifacts/${id}?include=text`,
  `/api/v2/artifacts/${id}?include=blocks`,
  `/api/v2/artifacts/${id}?include=foo`,
  `/api/v2/%61rtifacts/${id}?include=foo`,
  `/api/v2/artifacts/${id}?as_of=${cut}&as_of=${cut}`,
  `/api/v1/artifacts/${id}/unknown`,
  `/api/v1/artifacts/${id}/%ZZ`,
  `/api/v2/artifacts/${id}//`,
  "/api/v2/issues/DSP-1/artifacts?include=text",
  "/api/v1/issues/DSP-1/artifacts?include_deleted=true&include_deleted=true",
  "/api/v2/projects/DSP/artifacts?unlinked=true",
  `${projectDocumentInventory("DSP", "brief-md")}&reference=other`,
  `/api//v2/artifacts/${id}?include=text`,
  `/api/v2/artifacts//${id}/versions/1`,
  `/ws/doc/${id}`,
  `/ws/%64oc/${id}`,
  "/api/v2/issues/DSP-1/artifacts/future",
  "/api/v2/projects/DSP/artifacts/future",
  "/api/v2/agents/session-1/artifacts/future",
])("document request classification records %s before a marked refusal", async (route) => {
  const subject = fixture([
    { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "marked" },
  ]);
  const client = new DispatchClient(url, credential, subject.fetchImpl);
  await client.readRoute(route).catch(() => undefined);
  await expect(reach("ref", subject, "DSP-1", id, "brief-md")).rejects.toThrow(
    "Brief.md is marked deleted"
  );
  expect(subject.payloads).toEqual([route]);
  expect(() => expectNoPayload(subject)).toThrow();
});

test.each([
  `/api/v2/artifacts/${id}`,
  `/api/v1/artifacts/${id}?as_of=${cut}`,
  "/api/v1/issues/DSP-1/artifacts?include_deleted=true",
  `/api/v1/projects/DSP/artifacts?unlinked=true&include_deleted=true&as_of=${cut}`,
  projectDocumentInventory("DSP", "brief-md"),
  "/api/v1/issues/DSP-1/artifacts/brief-md",
])("document request classification records %s as metadata only", async (route) => {
  const subject = fixture([
    { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" },
  ]);
  const client = new DispatchClient(url, credential, subject.fetchImpl);
  await expect(client.readRoute(route)).resolves.toMatchObject({ status: 200 });
  expect(subject.metadata).toEqual([route]);
  expectNoPayload(subject);
});

test("document request classification keeps an encoded slash inside a route segment", async () => {
  const subject = fixture([
    { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" },
  ]);
  const response = await subject.fetchImpl(`${url}/api/v2/artifacts%2F${id}`);
  expect(response.status).toBe(404);
  expectNoPayload(subject);
});

test("document request classification records a followed relative 307 and keeps the refusal", async () => {
  const start = "/api/v2/probe/redirect";
  const target = `/api/v2/artifacts/${id}`;
  const subject = fixture(
    [{ owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "marked" }],
    (path) =>
      path === start
        ? new Response(null, {
            status: 307,
            headers: { Location: `../artifacts/${id}?include=text` },
          })
        : undefined
  );
  const client = new DispatchClient(url, credential, subject.fetchImpl);
  await expect(client.readRoute(start)).rejects.toThrow("which this client does not follow");
  expectNoPayload(subject);
  const followed = await subject.fetchImpl(`${url}${start}`, { redirect: "follow" });
  expect(followed.status).toBe(410);
  expect(await followed.json()).toMatchObject({ code: "ARTIFACT_DELETED" });
  expect(subject.payloads).toEqual([`${target}?include=text`]);
  expect(() => expectNoPayload(subject)).toThrow();
});

test("document request classification follows a relative 307 to served metadata only in follow mode", async () => {
  const start = "/api/v1/issues/DSP-1/redirect";
  const missing = "/api/v1/issues/DSP-1/missing";
  const target = "/api/v1/issues/DSP-1/artifacts";
  const subject = fixture(
    [{ owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" }],
    (path) =>
      path === start || path === missing
        ? new Response(null, {
            status: 307,
            headers: { Location: path === start ? "artifacts" : "nowhere" },
          })
        : undefined
  );
  const client = new DispatchClient(url, credential, subject.fetchImpl);
  await expect(client.readRoute(start)).rejects.toThrow("which this client does not follow");
  await expect(subject.fetchImpl(`${url}${start}`, { redirect: "error" })).rejects.toThrow();
  expect(subject.metadata).toEqual([start, start]);
  const followed = await subject.fetchImpl(`${url}${start}`);
  expect(followed.status).toBe(200);
  expect(await followed.json()).toEqual([expect.objectContaining({ id, slug: "brief-md" })]);
  expect(subject.metadata).toEqual([start, start, start, target]);
  const notFound = await subject.fetchImpl(`${url}${missing}`);
  expect(notFound.status).toBe(404);
  expect(await notFound.json()).toMatchObject({ code: "NOT_FOUND" });
  expectNoPayload(subject);
});

test.each([
  ["reply_to", "comment", "reply_to", "live"],
  ["reply_to", "comment", "reply_to", "retired"],
  ["reply_to_ask", "ask", "ask_id", "live"],
  ["reply_to_ask", "ask", "ask_id", "retired"],
] as const)(
  "%s (%s, %s) sends a reply on a %s project document",
  async (field, kind, sentField, state) => {
    const rows: readonly Row[] = [
      { owner: "DSP", id, slug: "notes-md", name: "Notes.md", state },
      { owner: "DSP", id: alias, slug: "other-md", name: "Other.md", state: "live" },
    ];
    const named = `${ref("DSP", "notes-md")}/${kind}/${third}`;
    for (const target of [named, third]) {
      const args = {
        project: "DSP",
        artifact: id,
        [field]: target,
        body: "Follow up on this thread.",
      };
      const matching = fixture(rows, undefined, id);
      const result = await run(matching, "dispatch_comment", args).then(
        () => undefined,
        (error: Error) => error.message
      );
      expect(matching.writes, result).toEqual([
        { path: `/api/v1/artifacts/${id}/comments`, document: undefined },
      ]);
      expect(matching.replies).toEqual([expect.objectContaining({ [sentField]: third })]);
      if (target === named || state === "retired") {
        expect(matching.payloads).toContain(`/api/v1/${kind}s/${third}`);
        const wrongParent = fixture(rows, undefined, alias);
        await expect(run(wrongParent, "dispatch_comment", args)).rejects.toThrow(
          "another document"
        );
        expect(wrongParent.writes).toEqual([]);
      }
    }
  }
);

test("a quoted reply cannot edit a retired project's saved text", async () => {
  const subject = fixture([
    { owner: "DSP", id, slug: "notes-md", name: "Notes.md", state: "retired" },
  ]);
  await expect(
    run(subject, "dispatch_comment", {
      project: "DSP",
      artifact: id,
      reply_to: third,
      body: "Do not mark this passage.",
      quote,
    })
  ).rejects.toThrow(`Dispatch retired Notes.md (${id})`);
  expectNoPayload(subject);
});

describe("mixed selectors", () => {
  test("a marked issue slug must not turn into a live UUID when posting a comment", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "live-md", name: "Live.md", state: "live" },
      { owner: "DSP-1", id: alias, slug: id, name: "Marked.md", state: "marked" },
    ]);
    const document = ref("DSP-1", id);
    await expect(run(subject, "dispatch_doc_read", { ref: document })).rejects.toThrow(
      "Marked.md is marked deleted"
    );
    subject.payloads.length = 0;
    const result = run(subject, "dispatch_comment", {
      artifact: id,
      ref: document,
      quote,
      body: "A test observation about the quoted passage.",
    });
    const refusal = await result.then(
      () => "",
      (failure: Error) => failure.message
    );
    expect(subject.writes).toEqual([]);
    expect(refusal).toMatch(new RegExp(`Live\\.md.*${id}.*Marked\\.md.*${alias}`));
    expectNoPayload(subject);
  });

  test("a project ref must not replace anchor.artifact in a posted ask", async () => {
    const subject = fixture([
      { owner: "DSP", id, slug: "live-md", name: "Live.md", state: "live" },
      { owner: "DSP", id: alias, slug: id, name: "Alias.md", state: "live" },
    ]);
    const args = { question: "What is in the passage?", anchor: { artifact: id, quote } };
    await run(subject, "dispatch_ask", { ...args, project: "DSP", artifact: id });
    expect(subject.writes).toEqual([{ path: `/api/v1/artifacts/${id}/asks`, document: id }]);
    expect(subject.payloads).toEqual([`POST /api/v1/artifacts/${id}/asks`]);
    subject.payloads.length = 0;
    subject.writes.length = 0;
    const refusal = await run(subject, "dispatch_ask", { ...args, ref: ref("DSP", id) }).then(
      () => "",
      (failure: Error) => failure.message
    );
    expect(subject.writes).toEqual([]);
    expect(refusal).toContain(`anchor.artifact ${id} names Live.md (${id})`);
    expect(refusal).toContain(`--ref ${ref("DSP", id)} names Alias.md (${alias})`);
    expectNoPayload(subject);
  });

  test.each(["DSP-1", "DSP"])(
    "a retired slug and a live title are ambiguous before deletion on %s",
    async (owner) => {
      const subject = fixture([
        { owner, id, slug: "retired-slug", name: "Retired report.md", state: "retired" },
        { owner, id: alias, slug: "live-slug", name: "retired-slug", state: "live" },
      ]);
      const message = await run(subject, "dispatch_artifact_delete", {
        ...on(owner),
        artifact: "retired-slug",
      }).then(
        () => "",
        (failure: Error) => failure.message
      );
      expectNoPayload(subject);
      expect(message).toContain(`Retired report.md (${id})`);
      expect(message).toContain(`retired-slug (${alias})`);
      expect(message).toContain(ref(owner, "retired-slug"));
      expect(message).toContain(ref(owner, "live-slug"));
    }
  );

  test.each([
    ["reply_to", "comment", "reply_to"],
    ["reply_to_ask", "ask", "ask_id"],
  ] as const)(
    "a %s link selects a document and verifies the item's parent",
    async (field, kind, sentField) => {
      const rows: readonly Row[] = [
        { owner: "DSP", id, slug: "one", name: "One.md", state: "live" },
        { owner: "DSP", id: alias, slug: "two", name: "Two.md", state: "live" },
        {
          owner: "ALT",
          id: alias.toUpperCase(),
          slug: "foreign",
          name: "Foreign.md",
          state: "live",
        },
      ];
      const link = (owner: string, slug: string) => `${ref(owner, slug)}/${kind}/${third}#b-line-1`;
      const reply = { project: "DSP", artifact: alias, body: "Reply to the named part." };
      for (const [owner, slug] of [
        ["DSP", "one"],
        ["ALT", "foreign"],
      ] as const) {
        const conflict = fixture(rows, undefined, alias);
        const outcome = await run(conflict, "dispatch_comment", {
          ...reply,
          [field]: link(owner, slug),
        }).then(
          () => "",
          (failure: Error) => failure.message
        );
        expectNoPayload(conflict);
        expect(outcome).toContain(link(owner, slug));
      }
      const wrong = fixture(rows, undefined, id);
      const mismatch = await run(wrong, "dispatch_comment", {
        ...reply,
        [field]: link("DSP", "two"),
      }).then(
        () => "",
        (failure: Error) => failure.message
      );
      expect(wrong.writes).toEqual([]);
      expect(mismatch).toContain("another document");
      const correct = fixture(rows, undefined, alias);
      await run(correct, "dispatch_comment", { ...reply, [field]: link("DSP", "two") });
      expect(correct.writes).toEqual([
        { path: `/api/v1/artifacts/${alias}/comments`, document: undefined },
      ]);
      expect(correct.replies).toEqual([
        expect.objectContaining({ [sentField]: third, reply_to_block: "line-1" }),
      ]);
      expect(correct.payloads).toContain(`/api/v1/${kind}s/${third}`);
      const linkOnly = fixture(rows, undefined, alias);
      await run(linkOnly, "dispatch_comment", {
        body: reply.body,
        [field]: link("DSP", "two").split("#")[0],
      });
      expect(linkOnly.writes).toEqual([
        { path: `/api/v1/artifacts/${alias}/comments`, document: undefined },
      ]);
    }
  );

  test("an issue document ref without an anchor resolves metadata and sends no ask", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" },
    ]);
    const document = ref("DSP-1", "brief-md");
    const message = await run(subject, "dispatch_ask", {
      ref: document,
      question: "Can this proceed?",
    }).then(
      () => "",
      (failure: Error) => failure.message
    );
    expectNoPayload(subject);
    expect(subject.metadata.some((path) => path.startsWith("/api/v1/issues/DSP-1?"))).toBe(true);
    expect(message).toContain(id);
    expect(message).toContain("--anchor-json");
    expect(message).toContain("--issue");
  });

  test.each([{ quote }, { mark_id: "known-ask-mark" }])(
    "an issue document ref binds its explicit anchor to the resolved ID (%j)",
    async (passage) => {
      const subject = fixture([
        { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" },
      ]);
      const result = await run(subject, "dispatch_ask", {
        ref: ref("DSP-1", "brief-md"),
        question: "Can this proceed?",
        anchor: passage,
      }).then(
        () => undefined,
        (failure: Error) => failure.message
      );
      expect(subject.writes).toEqual([{ path: "/api/v1/issues/DSP-1/asks", document: id }]);
      expect(subject.anchors).toEqual([{ artifact: id, ...passage }]);
      expect(result).toBeUndefined();
    }
  );

  test("an explicit project ask anchor is not silently discarded", async () => {
    const subject = fixture([
      { owner: "DSP", id, slug: "brief-md", name: "Brief.md", state: "live" },
    ]);
    const message = await run(subject, "dispatch_ask", {
      project: "DSP",
      artifact: id,
      question: "Can this proceed?",
      anchor: { artifact: id },
    }).then(
      () => "",
      (failure: Error) => failure.message
    );
    expectNoPayload(subject);
    expect(message).toContain("quote");
  });

  test("an explicit issue keeps a separate document ref as a citation", async () => {
    const subject = fixture([]);
    const document = ref("DSP-2", "citation");
    await run(subject, "dispatch_ask", {
      issue: "DSP-1",
      ref: document,
      question: "Can this proceed?",
    });
    expect(subject.writes).toEqual([{ path: "/api/v1/issues/DSP-1/asks", document: undefined }]);
    expect(subject.questions).toEqual([expect.stringContaining(document)]);
    expect(subject.metadata).toEqual([]);
  });

  test("the block reader refuses an external issue and a ref into a different issue", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "brief-md", name: "First issue brief.md", state: "live" },
      { owner: "DSP-2", id: alias, slug: "brief-md", name: "Second issue brief.md", state: "live" },
    ]);
    const client = new DispatchClient(url, credential, subject.fetchImpl);
    const document = ref("DSP-2", "brief-md");
    await expect(readDocumentBlocks(client, { ref: document }, context)).resolves.toMatchObject({
      name: "Second issue brief.md",
    });
    expect(subject.payloads).toEqual([`/api/v1/artifacts/${alias}/text?blocks=true`]);
    subject.payloads.length = 0;
    const refusal = await readDocumentBlocks(
      client,
      { issue: "owner/repo#41", ref: document },
      context
    ).then(
      () => "",
      (failure: Error) => failure.message
    );
    expect(subject.payloads).toEqual([]);
    expect(refusal).toMatch(/DSP-1.*DSP-2|DSP-2.*DSP-1/);
    expectNoPayload(subject);
    await expect(
      readDocumentBlocks(
        client,
        {
          issue: "owner/repo#41",
          ref: ref("DSP-1", "brief-md"),
        },
        context
      )
    ).resolves.toMatchObject({ name: "First issue brief.md" });
    expect(subject.metadata).toContain("/api/v1/issues/resolve?ref=owner%2Frepo%2341");
    expect(subject.payloads).toEqual([`/api/v1/artifacts/${id}/text?blocks=true`]);
  });

  test("an explicit issue keeps an ask citation separate from the attached document", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "local-md", name: "Local.md", state: "live" },
      { owner: "DSP-2", id: alias, slug: "elsewhere-md", name: "Foreign.md", state: "live" },
    ]);
    await run(subject, "dispatch_ask", {
      issue: "DSP-1",
      ref: ref("DSP-2", "elsewhere-md"),
      question: "What is in the passage?",
      anchor: { artifact: id, quote },
    });
    expect(subject.writes).toEqual([{ path: "/api/v1/issues/DSP-1/asks", document: id }]);
    expect(subject.questions).toEqual([
      `What is in the passage?\n\nRef: ${ref("DSP-2", "elsewhere-md")}`,
    ]);
  });

  test("matching ID, canonical slug and anchor resolve to one ask target", async () => {
    const subject = fixture([
      { owner: "DSP", id, slug: "brief-md", name: "Brief.md", state: "live" },
    ]);
    await run(subject, "dispatch_ask", {
      artifact: id.toUpperCase(),
      ref: ref("DSP", "brief-md"),
      anchor: { artifact: "Brief.md", quote },
      question: "What is in the passage?",
    });
    expect(subject.writes).toEqual([{ path: `/api/v1/artifacts/${id}/asks`, document: id }]);
    expect(
      subject.metadata.filter((request) => request.startsWith("/api/v2/projects/DSP/artifacts?"))
    ).toEqual([projectDocumentInventory("DSP", "Brief.md")]);
  });

  test("a reference and an unavailable ID are not a new document for the block reader", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" },
    ]);
    await expect(
      readDocumentBlocks(
        new DispatchClient(url, credential, subject.fetchImpl),
        { artifact: third, ref: ref("DSP-1", "brief-md") },
        context
      )
    ).rejects.toThrow(new RegExp(`${third}.*names no document.*${id}`));
    expectNoPayload(subject);
  });

  test("a retired document is not a missing target for the exported block reader", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "old-md", name: "Retired.md", state: "retired" },
    ]);
    const result = readDocumentBlocks(
      new DispatchClient(url, credential, subject.fetchImpl),
      { artifact: id, ref: ref("DSP-1", "old-md") },
      context
    );
    await expect(result).rejects.toThrow(`Dispatch retired Retired.md (${id})`);
    expect(subject.metadata).toContain(`/api/v1/artifacts/${id}`);
    expect(subject.metadata).toContain("/api/v1/issues/DSP-1/artifacts/old-md");
    expectNoPayload(subject);
  });

  test("a retired slug can be read at a cut but cannot receive a comment", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "old-md", name: "Retired.md", state: "retired" },
    ]);
    await expect(
      run(subject, "dispatch_doc_read", { ref: ref("DSP-1", "old-md"), as_of: cut })
    ).resolves.toMatchObject({ text: expect.stringContaining("Retired:") });
    expect(subject.payloads[0]).toContain(`/api/v1/artifacts/${id}/text?as_of=`);
    subject.payloads.length = 0;
    await expect(
      run(subject, "dispatch_comment", { ref: ref("DSP-1", "old-md"), quote, body: "A comment." })
    ).rejects.toThrow(/retired/i);
    expectNoPayload(subject);
  });

  test.each(["old-md", id])(
    "retired project rename by %s still updates its exact ID",
    async (artifact) => {
      const subject = fixture([
        { owner: "DSP", id, slug: "old-md", name: "Retired.md", state: "retired" },
      ]);
      await expect(
        run(subject, "dispatch_artifact_rename", { project: "DSP", artifact, name: "Renamed.md" })
      ).resolves.toMatchObject({ text: expect.stringContaining("Renamed.md") });
      expect(subject.writes.map(({ path }) => path)).toEqual([`/api/v1/artifacts/${id}`]);
      expect(subject.payloads).toEqual([`PATCH /api/v1/artifacts/${id}`]);
    }
  );

  test("an eligible marked document can be addressed by delete and restore", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "marked" },
    ]);
    await run(subject, "dispatch_artifact_delete", { issue: "DSP-1", artifact: id });
    await run(subject, "dispatch_artifact_restore", { issue: "DSP-1", artifact: id });
    expect(subject.writes.map(({ path }) => path)).toEqual([
      `/api/v1/artifacts/${id}`,
      `/api/v1/artifacts/${id}/restores`,
    ]);
  });

  test.each(["dispatch_artifact_delete", "dispatch_artifact_restore"] as const)(
    "%s rejects a marked slug that also names a live file",
    async (tool) => {
      const subject = fixture([
        { owner: "DSP-1", id, slug: "marked-md", name: "Marked.md", state: "marked" },
        { owner: "DSP-1", id: alias, slug: "live-md", name: "marked-md", state: "live" },
      ]);
      const refusal = await run(subject, tool, { issue: "DSP-1", artifact: "marked-md" }).then(
        () => "",
        (error: Error) => error.message
      );
      expectNoPayload(subject);
      expect(refusal).toContain(id);
      expect(refusal).toContain(alias);
      expect(refusal).toMatch(/DSP-1/);
      expect(refusal).toMatch(/--artifact|dispatch:\/\//);
    }
  );

  test("the project canonical slug ignores a named route that returns the matching live ID", async () => {
    const subject = fixture(
      [
        { owner: "DSP", id, slug: "other-md", name: "Matching ID.md", state: "live" },
        { owner: "DSP", id: alias, slug: id, name: "Owns the slug.md", state: "marked" },
      ],
      (path) =>
        path === `/api/v1/projects/DSP/artifacts/${id}`
          ? Response.json({
              ...artifactBody("Matching ID.md"),
              id,
              slug: "other-md",
              issue_key: null,
            })
          : undefined
    );
    await expect(run(subject, "dispatch_doc_read", { ref: ref("DSP", id) })).rejects.toThrow(
      "Owns the slug.md is marked deleted"
    );
    expectNoPayload(subject);
  });

  test.each(["comment", "ask"] as const)(
    "a retained project %s must belong to the document named by its slug",
    async (kind) => {
      const rows: readonly Row[] = [
        { owner: "DSP", id, slug: "other-md", name: "Matching ID.md", state: "live" },
        { owner: "DSP", id: alias, slug: id, name: "Owns the slug.md", state: "marked" },
      ];
      const named = `${ref("DSP", id)}/${kind}/${third}`;
      const itemRoute = `/api/v1/${kind}s/${third}`;
      const correct = fixture(rows, undefined, alias);
      await expect(run(correct, "dispatch_read", { ref: named })).resolves.toMatchObject({
        text: expect.stringContaining(kind === "ask" ? "Retained ask?" : "Retained comment."),
      });
      expect(correct.payloads.filter((path) => !path.startsWith("/api/v1/references"))).toEqual([
        itemRoute,
      ]);
      expect(correct.metadata.some((path) => path.includes("include_deleted=true"))).toBe(true);
      const wrong = fixture(rows, undefined, id);
      await expect(run(wrong, "dispatch_read", { ref: named })).rejects.toThrow(/another document/);
      expect(wrong.payloads).toEqual([itemRoute]);
      expect(wrong.writes).toEqual([]);
    }
  );

  test("a project ask block does not read the graph if it cannot verify the ask's parent", async () => {
    const rows: readonly Row[] = [
      { owner: "DSP", id: alias, slug: "brief-md", name: "Brief.md", state: "marked" },
    ];
    const subject = fixture(rows, undefined, null);
    const link = `${ref("DSP", "brief-md")}/ask/${third}#b-line-1`;
    const result = run(subject, "dispatch_read", { ref: link });
    const refusal = await result.then(
      () => "",
      (failure: Error) => failure.message
    );

    expect(subject.payloads).toEqual([`/api/v1/asks/${third}`]);
    expect(refusal).toContain("Not found.");
  });

  for (const [tool, options] of [
    ["dispatch_resolve_comment", { comment: `${ref("DSP", id)}/comment/${third}` }],
    [
      "dispatch_answer",
      { ask: `${ref("DSP", id)}/ask/${third}`, edited_at: "null", text: "An answer." },
    ],
  ] as const) {
    test(`${tool} cannot update an item from the live ID behind a marked alias`, async () => {
      const subject = fixture([
        { owner: "DSP", id, slug: "other-md", name: "Matching ID.md", state: "live" },
        { owner: "DSP", id: alias, slug: id, name: "Owns the slug.md", state: "marked" },
      ]);
      await expect(run(subject, tool, options)).rejects.toThrow(
        "Owns the slug.md is marked deleted"
      );
      expect(subject.writes).toEqual([]);
      expect(subject.metadata).toContain(`/api/v1/artifacts/${alias}`);
    });
  }

  test.each([
    [
      "dispatch_resolve_comment",
      { comment: `${ref("DSP", id)}/comment/${third}` },
      `/api/v1/comments/${third}/resolve`,
    ],
    [
      "dispatch_answer",
      { ask: `${ref("DSP", id)}/ask/${third}`, edited_at: "null", text: "An answer." },
      `/api/v1/asks/${third}/answer`,
    ],
  ] as const)(
    "%s still updates its retained item on a retired project document",
    async (tool, args, path) => {
      const rows: readonly Row[] = [
        { owner: "DSP", id, slug: "different", name: "Matching ID.md", state: "live" },
        { owner: "DSP", id: alias, slug: id, name: "Retired.md", state: "retired" },
      ];
      const correct = fixture(rows, undefined, alias);
      const result = await run(correct, tool, args).then(
        () => "",
        (failure: Error) => failure.message
      );
      expect(correct.writes.map((write) => write.path)).toEqual([path]);
      expect(result).toBe("");
      const wrong = fixture(rows, undefined, id);
      await expect(run(wrong, tool, args)).rejects.toThrow(/another document/);
      expect(wrong.writes).toEqual([]);
    }
  );

  test("an owner plus slug does not search a different issue", async () => {
    const subject = fixture([
      { owner: "DSP-2", id, slug: "foreign-md", name: "Private brief.md", state: "live" },
    ]);
    const refusal = await run(subject, "dispatch_comment", {
      issue: "DSP-1",
      artifact: "foreign-md",
      quote,
      body: "A comment.",
    }).then(
      () => "",
      (error: Error) => error.message
    );
    expect(refusal).toMatch(/not found/);
    expect(refusal).not.toContain("Private brief.md");
    expectNoPayload(subject);
  });

  test("matching version selectors read one version of the canonical document", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "brief-md", name: "Brief.md", state: "live" },
    ]);
    await expect(
      run(subject, "dispatch_doc_read", {
        artifact: id,
        ref: `${ref("DSP-1", "brief-md")}@v1`,
        version: 1,
      })
    ).resolves.toMatchObject({ text: expect.stringContaining(id) });
    expect(subject.payloads).toEqual([`/api/v1/artifacts/${id}/versions/1`]);
  });

  test("the issue spec and its canonical block refer to its primary record", async () => {
    const subject = fixture([{ owner: "DSP-1", id, slug: "spec", name: "Spec.md", state: "live" }]);
    await run(subject, "dispatch_doc_read", { artifact: "spec", ref: "dispatch://DSP-1/spec" });
    await run(subject, "dispatch_read", {
      ref: "dispatch://DSP-1/spec#b-line-1",
      artifact: id,
      as_of: cut,
    });
    expect(subject.payloads[0]).toBe(`/api/v1/artifacts/${id}/text`);
    expect(subject.payloads[1]).toContain(`/api/v1/artifacts/${id}/text?`);
  });

  test("an artifact block with slug spec is distinct from the primary spec block", async () => {
    const subject = fixture([
      { owner: "DSP-1", id, slug: "primary-doc", name: "Primary.md", primary: true, state: "live" },
      { owner: "DSP-1", id: alias, slug: "spec", name: "Other.md", primary: false, state: "live" },
    ]);
    await run(subject, "dispatch_read", {
      ref: "dispatch://DSP-1/artifact/spec#b-line-1",
      as_of: cut,
    });
    expect(subject.payloads).toHaveLength(1);
    expect(subject.payloads[0]).toContain(`/api/v1/artifacts/${alias}/text?`);
    subject.payloads.length = 0;
    await run(subject, "dispatch_read", { ref: "dispatch://DSP-1/spec#b-line-1", as_of: cut });
    expect(subject.payloads[0]).toContain(`/api/v1/artifacts/${id}/text?`);
  });

  for (const [path, args] of [
    [`/api/v1/artifacts/${id}`, { artifact: id, ref: ref("DSP", "brief-md") }],
    ["/api/v1/projects/DSP/artifacts/brief-md", { ref: ref("DSP", "brief-md") }],
    ["/api/v2/projects/DSP/artifacts", { project: "DSP", artifact: "Brief.md" }],
    ["/api/v1/issues/DSP-1", { issue: "DSP-1", artifact: id }],
    ["/api/v1/issues/DSP-1/artifacts", { issue: "DSP-1", artifact: "Brief.md" }],
  ] as const) {
    test.each([403, 503])(`a %i from ${path} is not a missing selector`, async (status) => {
      const subject = fixture([], (candidate) =>
        candidate === path
          ? Response.json(
              { code: "FIXTURE_FAILURE", error: "Target metadata was refused." },
              { status }
            )
          : undefined
      );
      await expect(run(subject, "dispatch_doc_read", args)).rejects.toThrow(
        "Target metadata was refused."
      );
      expect(subject.metadata.some((candidate) => candidate.split("?")[0] === path)).toBe(true);
      expectNoPayload(subject);
    });
  }

  test("an exact hidden ID is missing without leaking the hidden document's name", async () => {
    const subject = fixture(
      [
        { owner: "DSP", id, slug: "hidden-md", name: "Private brief.md", state: "live" },
        { owner: "DSP", id: alias, slug: "brief-md", name: "Visible brief.md", state: "live" },
      ],
      (path) =>
        path === `/api/v1/artifacts/${id}`
          ? Response.json({ code: "ARTIFACT_NOT_FOUND", error: "Not found." }, { status: 404 })
          : undefined
    );
    const refusal = await run(subject, "dispatch_doc_read", {
      artifact: id,
      ref: ref("DSP", "brief-md"),
    }).then(
      () => "",
      (error: Error) => error.message
    );
    expect(refusal).toContain(`--artifact ${id} names no document`);
    expect(refusal).toContain(`Visible brief.md (${alias})`);
    expect(refusal).not.toContain("Private brief.md");
    expectNoPayload(subject);
  });

  test("a failed metadata connection is not counted as a missing selector", async () => {
    const subject = fixture(
      [{ owner: "DSP", id, slug: "brief-md", name: "Brief.md", state: "live" }],
      (path) => {
        if (path === `/api/v1/artifacts/${id}`)
          throw new Error("Fixture metadata connection dropped.");
        return undefined;
      }
    );
    const refusal = await run(subject, "dispatch_doc_read", {
      artifact: id,
      ref: ref("DSP", "brief-md"),
    }).then(
      () => "",
      (error: Error) => error.message
    );
    expect(refusal).toContain("Fixture metadata connection dropped.");
    expect(refusal).not.toContain("names no document");
    expect(subject.metadata).toContain(`/api/v1/artifacts/${id}`);
    expectNoPayload(subject);
  });

  test("dry-run validation does not pretend to compare document identities", async () => {
    const valid = await checkDispatchCall({
      ...context,
      tool: "dispatch_doc_read",
      args: { artifact: id, ref: ref("DSP-1", "brief-md") },
    });
    expect(valid.problems).toEqual([]);
    const invalid = await checkDispatchCall({
      ...context,
      tool: "dispatch_doc_read",
      args: { issue: "DSP-2", ref: `${ref("DSP-1", "brief-md")}@v1`, version: 2 },
    });
    expect(invalid.problems.join("\n")).toMatch(/two owners[\s\S]*two versions/);
  });
});
