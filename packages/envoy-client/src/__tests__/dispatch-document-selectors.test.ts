import { describe, expect, test } from "bun:test";
import { readDocumentBlocks } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";
import { projectDocumentInventory } from "./dispatch-document-request";
import {
  alias,
  context,
  credential,
  cut,
  type DocumentSelectorFixture,
  expectNoPayload,
  fixture,
  id,
  on,
  quote,
  type Row,
  ref,
  run,
  third,
  url,
} from "./dispatch-document-selectors.fixture";

const entries = ["ref", "artifact", "anchor", "owner plus slug", "exported reader"] as const;
type Entry = (typeof entries)[number];

async function reach(
  entry: Entry,
  subject: DocumentSelectorFixture,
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
                { path: `/api/v2/${ownerRoute}/${suffix}`, document: id },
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
    `/api/v2/artifacts/${id}?include=blocks`,
    (client: DispatchClient) => client.artifactBlocks(id),
  ],
  [
    "the document socket",
    `/ws/doc/${id}`,
    (_client: DispatchClient, subject: DocumentSelectorFixture) =>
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
        { path: `/api/v2/artifacts/${id}/comments`, document: undefined },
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
