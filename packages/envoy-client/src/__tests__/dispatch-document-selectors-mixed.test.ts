import { describe, expect, test } from "bun:test";
import { checkDispatchCall } from "../dispatch-commands/check";
import { resolveProjectDocument } from "../dispatch-commands/document-targets";
import { readDocumentBlocks } from "../dispatch-execute";
import { DispatchClient, DispatchGatewayError } from "../dispatch-http";
import { artifactBody } from "./dispatch-command-surface-responses";
import { projectDocumentInventory } from "./dispatch-document-request";
import {
  alias,
  context,
  credential,
  cut,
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

const referenceNotDeclared = {
  code: "QUERY_KEY_UNKNOWN",
  error: 'this route does not declare the query key "reference"',
  key: "reference",
};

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
    expect(subject.writes).toEqual([{ path: `/api/v2/artifacts/${id}/asks`, document: id }]);
    expect(subject.payloads).toEqual([`POST /api/v2/artifacts/${id}/asks`]);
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
        { path: `/api/v2/artifacts/${alias}/comments`, document: undefined },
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
        { path: `/api/v2/artifacts/${alias}/comments`, document: undefined },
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
      expect(subject.writes).toEqual([{ path: "/api/v2/issues/DSP-1/asks", document: id }]);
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
    expect(subject.writes).toEqual([{ path: "/api/v2/issues/DSP-1/asks", document: undefined }]);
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
    expect(subject.writes).toEqual([{ path: "/api/v2/issues/DSP-1/asks", document: id }]);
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
    expect(subject.writes).toEqual([{ path: `/api/v2/artifacts/${id}/asks`, document: id }]);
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
      `/api/v2/artifacts/${id}`,
      `/api/v2/artifacts/${id}/restores`,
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

  test("artifact-delete refuses a filename shared by live and deleted project documents", async () => {
    const subject = fixture([
      { owner: "DSP", id, slug: "live-md", name: "Shared.md", state: "live" },
      { owner: "DSP", id: alias, slug: "deleted-md", name: "Shared.md", state: "marked" },
    ]);
    await expect(
      run(subject, "dispatch_artifact_delete", { project: "DSP", artifact: "Shared.md" })
    ).rejects.toThrow(
      `"Shared.md" names 2 documents on project DSP: Shared.md (${id}), Shared.md (${alias})`
    );
    expectNoPayload(subject);
  });

  test.each([
    ["a server that declares reference=", true],
    ["a server that does not declare reference=", false],
  ] as const)(
    "doc-read chooses the live project namesake and artifact-restore selects the deleted slug on %s",
    async (_server, declaresReference) => {
      const subject = fixture(
        [
          { owner: "DSP", id: alias, slug: "deleted-md", name: "Shared.md", state: "marked" },
          { owner: "DSP", id, slug: "live-md", name: "Shared.md", state: "live" },
        ],
        (path) =>
          !declaresReference && path === "/api/v2/projects/DSP/artifacts"
            ? Response.json(referenceNotDeclared, { status: 400 })
            : undefined
      );
      const { text } = await run(subject, "dispatch_doc_read", {
        project: "DSP",
        artifact: "Shared.md",
      });
      expect(text).toContain(id);

      await run(subject, "dispatch_artifact_restore", { project: "DSP", artifact: "deleted-md" });
      expect(subject.writes).toEqual([{ path: `/api/v2/artifacts/${alias}/restores` }]);
    }
  );

  test.each(["DSP", "DSP-1"])(
    "an as-of document read chooses the live namesake on %s",
    async (owner) => {
      const subject = fixture([
        { owner, id: alias, slug: "deleted-md", name: "Shared.md", state: "marked" },
        { owner, id, slug: "live-md", name: "Shared.md", state: "live" },
      ]);
      const { text } = await run(subject, "dispatch_doc_read", {
        ...on(owner),
        artifact: "Shared.md",
        as_of: cut,
      });
      expect(text).toContain(id);
      expect(subject.payloads).toContain(
        `/api/v1/artifacts/${id}/text?as_of=${encodeURIComponent(cut)}`
      );
    }
  );

  test.each([
    ["ask", "Retained ask?"],
    ["comment", "Retained comment."],
  ])(
    "a live %s link agrees with its redundant filename when a deleted document shares it",
    async (kind, body) => {
      const subject = fixture([
        { owner: "DSP", id: alias, slug: "deleted-md", name: "Shared.md", state: "marked" },
        { owner: "DSP", id, slug: "live-md", name: "Shared.md", state: "live" },
      ]);
      const { text } = await run(subject, "dispatch_read", {
        ref: `${ref("DSP", "live-md")}/${kind}/${third}`,
        artifact: "Shared.md",
      });
      expect(text).toContain(body);
      expect(subject.payloads).toContain(`/api/v1/${kind}s/${third}`);
    }
  );

  test("spec-form reads the live project document when a deleted document shares its filename", async () => {
    const route = `/api/v1/artifacts/${id}/spec-form`;
    const subject = fixture(
      [
        { owner: "DSP", id: alias, slug: "deleted-md", name: "Shared.md", state: "marked" },
        { owner: "DSP", id, slug: "live-md", name: "Shared.md", state: "live" },
      ],
      (path) =>
        path === route
          ? Response.json({
              artifact_id: id,
              name: "Shared.md",
              version: 1,
              scope: "outside",
              refuses_approval: false,
              texts: { statement: 1 },
              findings: [],
              findings_total: 0,
            })
          : undefined
    );
    const { details } = await run(subject, "dispatch_spec_form", {
      project: "DSP",
      artifact: "Shared.md",
    });
    expect(details).toMatchObject({ project: "DSP", artifact: id, version: 1 });
    expect(subject.payloads).toEqual([route]);
  });

  test("doc-read finds a project document whose display name cannot be a path segment", async () => {
    const subject = fixture([{ owner: "DSP", id, slug: "dots-md", name: "...", state: "live" }]);
    const { text } = await run(subject, "dispatch_doc_read", { project: "DSP", artifact: "..." });
    expect(text).toContain(id);
  });

  test("project export lookup preserves a gateway refusal from the legacy inventory", async () => {
    const subject = fixture(
      [{ owner: "DSP", id, slug: "other-md", name: "brief-md", state: "live" }],
      (path) => {
        if (path === "/api/v2/projects/DSP/artifacts") {
          return Response.json(referenceNotDeclared, { status: 400 });
        }
        if (path === "/api/v1/projects/DSP/artifacts") {
          return new Response("Not found at the gateway.", { status: 404 });
        }
        return undefined;
      }
    );
    const client = new DispatchClient(url, credential, subject.fetchImpl, { retryNoRoute: false });
    const failure = resolveProjectDocument(client, "DSP", "brief-md");
    await expect(failure).rejects.toBeInstanceOf(DispatchGatewayError);
    await expect(failure).rejects.toMatchObject({
      status: 404,
      fromDispatch: false,
      message: expect.stringContaining("Not found at the gateway."),
    });
  });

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
      `/api/v2/asks/${third}/state`,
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
    expect(subject.payloads).toEqual([
      `/api/v1/artifacts/${id}/versions/1`,
      `/api/v2/artifacts/${id}/reviews?limit=200&offset=0`,
    ]);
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
