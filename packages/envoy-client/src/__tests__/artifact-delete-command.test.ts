import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { sessionDirectory } from "../dispatch-session-directory";
import { readResultsSince } from "../dispatch-session-state";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";
import { projectDocumentInventory } from "./dispatch-document-request";

const makeDirectory = temporaryDirectories("artifact-delete-command");

const TOKEN = fixtureSecret("dsp");
const SESSION = "ses-1";
const SPEC_ID = "00000000-0000-4000-8000-000000000001";
const DESIGN_ID = "00000000-0000-4000-8000-000000000002";
const RUNBOOK_ID = "00000000-0000-4000-8000-000000000003";
const WRITTEN_ID = "00000000-0000-4000-8000-000000000004";
const DELETED_AT = "2026-11-29T08:00:00Z";
const DELETE_REFUSAL = "This document already has writing. document_delete is disabled for DSP.";
const PRIMARY_REFUSAL = "The primary document cannot be removed.";
const RESTORE_REFUSAL = "The document_delete flag does not enable restore for project DSP.";

interface Document {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly kind: "doc" | "file" | "image";
  readonly primary: boolean;
  readonly issue: string | null;
  readonly markdown?: string;
  deleteCount?: number;
  deleted?: { readonly at: string; readonly by: { readonly kind: string; readonly id: string } };
}

let documents: Document[] = [];
let requests: string[] = [];
let stateDir = "";
let refuseDeletedList = false;
let artifactReadRefusal: 400 | 404 | undefined;
let markedDeleteEnabled = false;
let beforeRestore: ((document: Document) => void) | undefined;
let marksAtRestore: boolean[] = [];
let deleteAnswer: (() => Response) | undefined;
let afterDelete: (() => void) | undefined;

beforeEach(() => {
  documents = [
    { id: SPEC_ID, slug: "spec", name: "spec.md", kind: "doc", primary: true, issue: "DSP-1" },
    {
      id: DESIGN_ID,
      slug: "design-md",
      name: "design.md",
      kind: "doc",
      primary: false,
      issue: "DSP-1",
    },
    {
      id: RUNBOOK_ID,
      slug: "runbook-md",
      name: "runbook.md",
      kind: "doc",
      primary: false,
      issue: null,
      markdown: "# On-call runbook\n\nRotate the duty phone.",
    },
  ];
  requests = [];
  refuseDeletedList = false;
  artifactReadRefusal = undefined;
  markedDeleteEnabled = false;
  deleteAnswer = undefined;
  afterDelete = undefined;
  beforeRestore = undefined;
  marksAtRestore = [];
  stateDir = makeDirectory();
  resetAdviceMemory();
});

function served(document: Document) {
  const { deleted, markdown: _markdown, deleteCount: _deleteCount, ...rest } = document;
  return {
    ...rest,
    issue_key: document.issue,
    project: "DSP",
    session_id: null,
    created_by: { kind: "session", id: SESSION },
    created_at: "2026-11-01T00:00:00Z",
    versions: [],
    ...(deleted === undefined ? {} : { deleted_at: deleted.at, deleted_by: deleted.by }),
  };
}

function deletedAnswer(document: Document & { deleted: NonNullable<Document["deleted"]> }) {
  const next = markedDeleteEnabled
    ? "dispatch artifact-restore brings it back"
    : "this Dispatch does not restore documents yet";
  return Response.json(
    {
      code: "ARTIFACT_DELETED",
      error: `artifact ${document.slug} (${document.name}) was deleted by ${document.deleted.by.kind} ${document.deleted.by.id} at ${document.deleted.at}; ${next}`,
      deleted_at: document.deleted.at,
      deleted_by: document.deleted.by,
    },
    { status: 410 }
  );
}

function listed(owner: (document: Document) => boolean, includeDeleted: boolean) {
  return documents
    .filter((document) => owner(document) && (includeDeleted || document.deleted === undefined))
    .map(served);
}

const notFound = () =>
  Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 });

const stubDispatch = keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const url = new URL(request.url);
  const { pathname } = url;
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  const query = url.searchParams.toString();
  requests.push(`${request.method} ${pathname}${query === "" ? "" : `?${query}`}`);
  const includeDeleted = url.searchParams.get("include_deleted") === "true";
  if (includeDeleted && refuseDeletedList) {
    return Response.json({ code: "BAD_REQUEST", error: "the list failed" }, { status: 400 });
  }
  const onIssue = (document: Document) => document.issue === "DSP-1";
  const onProject = (document: Document) => document.issue === null;
  if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
    return Response.json({
      key: "DSP-1",
      title: "Native workspace",
      status: "in_progress",
      primary_artifact_id: SPEC_ID,
      artifacts: listed(onIssue, false),
      open_asks: [],
    });
  }
  if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1/artifacts") {
    return Response.json(listed(onIssue, includeDeleted));
  }
  if (request.method === "GET" && pathname === "/api/v2/projects/DSP/artifacts") {
    const reference = url.searchParams.get("reference");
    const rows = listed(onProject, includeDeleted).filter(
      (document) =>
        reference === null ||
        document.id === reference ||
        document.slug === reference ||
        document.name === reference
    );
    const offset = Number(url.searchParams.get("offset"));
    const limit = Number(url.searchParams.get("limit"));
    return Response.json({
      items: rows.slice(offset, offset + limit).map(({ versions, ...document }) => ({
        ...document,
        latest_version: null,
        latest_version_at: null,
        latest_version_size: null,
        version_count: versions.length,
        unsettled: null,
      })),
      limit,
      offset,
      total: rows.length,
    });
  }
  if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1/comments") {
    return Response.json([]);
  }
  if (request.method === "GET" && pathname === "/api/v1/projects/DSP/artifacts") {
    return Response.json(listed(onProject, includeDeleted));
  }
  const projectRoute = /^\/api\/v1\/projects\/DSP\/artifacts\/([^/]+)$/.exec(pathname);
  if (request.method === "GET" && projectRoute !== null) {
    const reference = decodeURIComponent(projectRoute[1] ?? "");
    const slugged = documents.find(
      (candidate) => onProject(candidate) && candidate.slug === reference
    );
    const named =
      slugged === undefined
        ? documents.filter((candidate) => onProject(candidate) && candidate.name === reference)
        : [];
    if (named.length > 1) {
      return Response.json(
        { code: "ARTIFACT_REFERENCE_AMBIGUOUS", error: "Ambiguous filename." },
        { status: 400 }
      );
    }
    const document = slugged ?? named[0];
    if (document === undefined) return notFound();
    if (document.deleted !== undefined) {
      return deletedAnswer({ ...document, deleted: document.deleted });
    }
    return Response.json(served(document));
  }
  const byId = /^\/api\/v1\/artifacts\/([^/]+)(\/restores|\/text|\/asks|\/comments)?$/.exec(
    pathname
  );
  const document = documents.find((candidate) => candidate.id === byId?.[1]);
  if (byId !== null && document === undefined) return notFound();
  if (byId !== null && document !== undefined) {
    if (request.method === "GET" && (byId[2] === undefined || byId[2] === "/text")) {
      if (byId[2] === undefined) {
        if (artifactReadRefusal === 404) return notFound();
        if (artifactReadRefusal === 400) {
          return Response.json({ code: "BAD_REQUEST", error: "the read failed" }, { status: 400 });
        }
      }
      if (document.deleted !== undefined) {
        return deletedAnswer({ ...document, deleted: document.deleted });
      }
      return byId[2] === undefined
        ? Response.json(served(document))
        : Response.json({
            markdown: document.markdown ?? "",
            token: `text-of-${document.id}`,
            version: 1,
            unsettled: false,
            delete_count: document.deleteCount ?? 0,
            document_delete: markedDeleteEnabled,
          });
    }
    if (request.method === "GET" && (byId[2] === "/asks" || byId[2] === "/comments")) {
      return Response.json([]);
    }
    if (request.method === "DELETE" && byId[2] === undefined) {
      if (deleteAnswer !== undefined) return deleteAnswer();
      if (document.deleted !== undefined) return new Response(null, { status: 204 });
      if (document.primary || (!markedDeleteEnabled && document.markdown !== undefined)) {
        return Response.json(
          {
            code:
              document.primary && markedDeleteEnabled
                ? "ARTIFACT_NOT_DELETABLE"
                : "ARTIFACT_NOT_UNTOUCHED",
            error: document.primary ? PRIMARY_REFUSAL : DELETE_REFUSAL,
          },
          { status: 409 }
        );
      }
      if (markedDeleteEnabled) {
        document.deleted = { at: DELETED_AT, by: { kind: "session", id: SESSION } };
        document.deleteCount = (document.deleteCount ?? 0) + 1;
      } else {
        documents = documents.filter((candidate) => candidate.id !== document.id);
      }
      afterDelete?.();
      return new Response(null, { status: 204 });
    }
    if (request.method === "POST" && byId[2] === "/restores") {
      if (markedDeleteEnabled) {
        beforeRestore?.(document);
        marksAtRestore.push(document.deleted !== undefined);
        delete document.deleted;
        return Response.json({
          ...served(document),
          write_recipients: { known: true, items: [], event_ids: [] },
        });
      }
      return Response.json(
        {
          code: "RESTORE_NOT_AVAILABLE",
          error: RESTORE_REFUSAL,
        },
        { status: 409 }
      );
    }
  }
  return Response.json({ code: "NOT_FOUND", error: "no route" }, { status: 404 });
}) as typeof fetch;

async function run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: SESSION,
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stdout += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout };
}

function lastOutcome() {
  const dir = sessionDirectory({ DISPATCH_STATE_DIR: stateDir }, SESSION);
  return readResultsSince(dir, 0, (problem) => {
    throw new Error(problem);
  }).entries.at(-1);
}

function suggestedCommand(stdout: string, verb: string): string[] | undefined {
  const line = stdout.split("\n").find((line) => line.trimStart().startsWith(`dispatch ${verb} `));
  return line?.trim().split(/\s+/).slice(1);
}

function stored(id: string): Document {
  const document = documents.find((candidate) => candidate.id === id);
  if (document === undefined) throw new Error(`no document ${id}`);
  return document;
}

function deletedBefore(id: string) {
  const document = stored(id);
  document.deleted = { at: DELETED_AT, by: { kind: "session", id: "ses-other" } };
  document.deleteCount = 1;
}

const DESIGN_GONE =
  "ARTIFACT_DELETED: artifact design-md (design.md) was deleted by session ses-other at 2026-11-29T08:00:00Z; this Dispatch does not restore documents yet";

describe("a command that names a deleted document", () => {
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", DESIGN_ID],
  ])("dispatch doc-read by %s exits non-zero with the 410's words", async (_by, reference) => {
    deletedBefore(DESIGN_ID);

    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", reference]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(DESIGN_GONE);
    const inventory = "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true";
    const byId = `GET /api/v1/artifacts/${DESIGN_ID}`;
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      ...(reference === DESIGN_ID ? [byId, inventory] : [inventory, byId]),
    ]);
  });

  test("dispatch doc-read of a project document by its id finds it among the deleted ones", async () => {
    deletedBefore(RUNBOOK_ID);

    const { code, stdout } = await run(["doc-read", "--project", "DSP", "--artifact", RUNBOOK_ID]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("ARTIFACT_DELETED: artifact runbook-md (runbook.md) was deleted by");
    expect(requests).toEqual([
      `GET /api/v1/artifacts/${RUNBOOK_ID}`,
      `GET ${projectDocumentInventory("DSP", RUNBOOK_ID)}`,
    ]);
  });

  test.each(["artifact-delete", "artifact-restore"])(
    "%s resolves a deleted project filename through inclusive pages",
    async (command) => {
      deletedBefore(RUNBOOK_ID);
      const { code, stdout } = await run([command, "--project", "DSP", "--artifact", "runbook.md"]);
      const inventory = `GET ${projectDocumentInventory("DSP", "runbook.md")}`;
      if (command === "artifact-delete") {
        expect(code, stdout).toBe(0);
        expect(stdout).toContain("is deleted by session ses-other");
        expect(requests).toEqual([
          inventory,
          `DELETE /api/v1/artifacts/${RUNBOOK_ID}`,
          "GET /api/v2/projects/DSP/artifacts?issue=none&include_deleted=true&limit=200&offset=0",
        ]);
      } else {
        expect(code).not.toBe(0);
        expect(stdout).toContain("RESTORE_NOT_AVAILABLE");
        expect(requests).toEqual([inventory, `POST /api/v1/artifacts/${RUNBOOK_ID}/restores`]);
      }
    }
  );

  test("inclusive project ambiguity reads every filtered page before choosing its refusal", async () => {
    documents.push(
      ...Array.from({ length: 201 }, (_, index) => ({
        id: `deleted-${index}`,
        slug: `deleted-${index}`,
        name: "shared.md",
        kind: "doc" as const,
        primary: false,
        issue: null,
        deleted: { at: "2026-11-29T08:00:00Z", by: { kind: "session", id: "ses-other" } },
      }))
    );
    const { code, stdout } = await run([
      "artifact-restore",
      "--project",
      "DSP",
      "--artifact",
      "shared.md",
    ]);
    expect(code).not.toBe(0);
    expect(stdout).toContain('"shared.md" names 201 documents on project DSP');
    expect(requests).toEqual([
      `GET ${projectDocumentInventory("DSP", "shared.md")}`,
      `GET ${projectDocumentInventory("DSP", "shared.md", 199)}`,
    ]);
  });

  test("a reference that names no document, live or deleted, keeps the refusal of the live ones", async () => {
    deletedBefore(DESIGN_ID);

    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "notes-md"]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(
      'document "notes-md" not found by slug; this issue\'s documents: spec (spec.md)'
    );
    expect(stdout).not.toContain("ARTIFACT_DELETED");
  });

  test("a failed project inventory preserves the service error for read and delete", async () => {
    deletedBefore(RUNBOOK_ID);
    refuseDeletedList = true;
    const read = await run(["doc-read", "--project", "DSP", "--artifact", RUNBOOK_ID]);
    expect(read.code).not.toBe(0);
    expect(read.stdout).toContain("BAD_REQUEST: the list failed");
    const removed = await run(["artifact-delete", "--project", "DSP", "--artifact", RUNBOOK_ID]);
    expect(removed.code).not.toBe(0);
    expect(removed.stdout).toContain("BAD_REQUEST: the list failed");
  });

  test("a failed list with deleted documents refuses both read and delete with the service error", async () => {
    deletedBefore(DESIGN_ID);
    refuseDeletedList = true;

    const read = await run(["doc-read", "--issue", "DSP-1", "--artifact", "design-md"]);
    const deleted = await run(["artifact-delete", "--issue", "DSP-1", "--artifact", "design-md"]);

    expect(read.code).not.toBe(0);
    expect(read.stdout).toContain("BAD_REQUEST: the list failed");
    expect(deleted.code).not.toBe(0);
    expect(deleted.stdout).toContain("BAD_REQUEST: the list failed");
    expect(stored(DESIGN_ID).deleted).toEqual({
      at: DELETED_AT,
      by: { kind: "session", id: "ses-other" },
    });
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
    ]);
  });
});

const collisionId = "ca24f538-8c7e-4185-9936-a92b52c92959";
const idSpellings = [
  collisionId,
  collisionId.toUpperCase(),
  collisionId.replaceAll("-", ""),
  `urn:uuid:${collisionId}`,
  `URN:UUID:${collisionId.replaceAll("-", "").toUpperCase()}`,
  `{${collisionId}}`,
  `{${collisionId.toUpperCase()}}`,
];
const idCases = (
  [
    ["--issue", "DSP-1", "DSP-1"],
    ["--project", "DSP", null],
  ] as const
).flatMap(([flag, owner, issue]) =>
  idSpellings.map((reference) => [flag, owner, issue, reference] as const)
);

test.each([
  ["DSP-1", "DSP-1"],
  ["DSP", null],
] as const)(
  "doc-read refuses an ID and a ref that name different documents (%s)",
  async (owner, issue) => {
    documents.push(
      {
        id: collisionId,
        slug: "real-id",
        name: "Real ID.md",
        kind: "doc",
        primary: false,
        issue,
        markdown: "# Real ID body",
      },
      {
        id: "alias-7",
        slug: collisionId,
        name: collisionId,
        kind: "doc",
        primary: false,
        issue,
        markdown: "# Alias body",
      }
    );
    const ref = `dispatch://${owner}/artifact/${collisionId}`;
    const ownerFlags = [issue === null ? "--project" : "--issue", owner];
    const byId = await run(["doc-read", ...ownerFlags, "--artifact", collisionId]);
    const byRef = await run(["doc-read", "--ref", ref]);
    expect(byId.code, byId.stdout).toBe(0);
    expect(byId.stdout).toContain("# Real ID body");
    expect(byRef.code, byRef.stdout).toBe(0);
    expect(byRef.stdout).toContain("# Alias body");
    requests = [];

    const result = await run([
      "doc-read",
      ...(issue === null ? ownerFlags : []),
      "--artifact",
      collisionId,
      "--ref",
      ref,
    ]);

    expect(result.code, result.stdout).not.toBe(0);
    expect(result.stdout).toContain(ref);
    expect(result.stdout).toContain(`--artifact ${collisionId}`);
    expect(result.stdout).toContain(`Real ID.md (${collisionId})`);
    expect(result.stdout).toContain("alias-7");
    expect(requests.filter((request) => request.includes("/text"))).toEqual([]);
  }
);

test("doc-read accepts both selectors when their ID and slug name the same document", async () => {
  documents.push({
    id: collisionId,
    slug: collisionId,
    name: "Same document.md",
    kind: "doc",
    primary: false,
    issue: "DSP-1",
    markdown: "# Same body",
  });
  const result = await run([
    "doc-read",
    "--artifact",
    collisionId,
    "--ref",
    `dispatch://DSP-1/artifact/${collisionId}`,
  ]);

  expect(result.code, result.stdout).toBe(0);
  expect(result.stdout).toContain("# Same body");
  expect(requests.filter((request) => request.includes("/text"))).toEqual([
    `GET /api/v1/artifacts/${collisionId}/text`,
  ]);
});

test("doc-read names the found slug and missing ID without reading the slug document", async () => {
  documents.push({
    id: "alias-7",
    slug: collisionId,
    name: "Canonical-only.md",
    kind: "doc",
    primary: false,
    issue: "DSP-1",
  });
  const ref = `dispatch://DSP-1/artifact/${collisionId}`;
  const result = await run(["doc-read", "--artifact", collisionId, "--ref", ref]);

  expect(result.code, result.stdout).not.toBe(0);
  expect(result.stdout).toContain(`--artifact ${collisionId} names no document`);
  expect(result.stdout).toContain(`--ref ${ref} names Canonical-only.md (alias-7)`);
  expect(requests.filter((request) => request.includes("/text"))).toEqual([]);
});

test.each(idCases)(
  "restore by ID ignores a live title matching the ID (%s %s, issue %s, spelling %s)",
  async (flag, owner, issue, reference) => {
    markedDeleteEnabled = true;
    const id = collisionId;
    documents.push(
      { id, slug: "witness-md", name: "Witness.md", kind: "doc", primary: false, issue },
      { id: "alias-7", slug: "alias-md", name: reference, kind: "doc", primary: false, issue }
    );
    deletedBefore(id);

    const restored = await run(["artifact-restore", flag, owner, "--artifact", reference]);

    expect(restored.code, restored.stdout).toBe(0);
    expect(stored(id).deleted).toBeUndefined();
    expect(requests.filter((request) => request.startsWith("POST "))).toEqual([
      `POST /api/v1/artifacts/${id}/restores`,
    ]);
  }
);

test("project read by ID ignores a deleted document whose slug matches the ID", async () => {
  const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
  const markdown = "# The live project document";
  documents.push(
    {
      id,
      slug: "witness-md",
      name: "Witness.md",
      kind: "doc",
      primary: false,
      issue: null,
      markdown,
    },
    { id: "alias-7", slug: id, name: id, kind: "doc", primary: false, issue: null }
  );
  deletedBefore("alias-7");

  const result = await run(["doc-read", "--project", "DSP", "--artifact", id]);

  expect(result.code, result.stdout).toBe(0);
  expect(result.stdout).toContain(markdown);
  expect(requests).not.toContain(`GET /api/v1/projects/DSP/artifacts/${id}`);
  expect(requests).toContain(`GET /api/v1/artifacts/${id}/text`);
  expect(stored("alias-7").deleted).toBeDefined();
});

test("project read of a full ID does not use the ambiguous filename route", async () => {
  const id = collisionId;
  const markdown = "# The exact ID";
  documents.push(
    { id, slug: "exact", name: "Exact.md", kind: "doc", primary: false, issue: null, markdown },
    { id: "alias-7", slug: `${id}-1`, name: id, kind: "doc", primary: false, issue: null },
    { id: "alias-8", slug: `${id}-2`, name: id, kind: "doc", primary: false, issue: null }
  );

  const result = await run(["doc-read", "--project", "DSP", "--artifact", id]);

  expect(result.code, result.stdout).toBe(0);
  expect(result.stdout).toContain(markdown);
  expect(requests).not.toContain(`GET /api/v1/projects/DSP/artifacts/${id}`);
  expect(requests).toContain(`GET /api/v1/artifacts/${id}/text`);
});

test("rename by marked ID refuses instead of mutating a live title alias", async () => {
  const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
  documents.push(
    { id, slug: "witness-md", name: "Witness.md", kind: "doc", primary: false, issue: "DSP-1" },
    { id: "alias-7", slug: "alias-md", name: id, kind: "doc", primary: false, issue: "DSP-1" }
  );
  deletedBefore(id);

  const renamed = await run([
    "artifact-rename",
    "--issue",
    "DSP-1",
    "--artifact",
    id,
    "--name",
    "New title.md",
  ]);

  expect(renamed.code).toBe(1);
  expect(renamed.stdout).toContain("ARTIFACT_DELETED:");
  expect(requests.some((request) => request.startsWith("PATCH "))).toBe(false);
});

test.each(idCases)(
  "a missing full ID cannot delete a namesake (%s %s, issue %s, spelling %s)",
  async (flag, owner, issue, reference) => {
    markedDeleteEnabled = true;
    documents.push({
      id: "alias-7",
      slug: collisionId,
      name: reference,
      kind: "doc",
      primary: false,
      issue,
    });

    const removed = await run(["artifact-delete", flag, owner, "--artifact", reference]);

    expect(removed.code, removed.stdout).toBe(1);
    expect(requests.some((request) => request.startsWith("DELETE "))).toBe(false);
    expect(stored("alias-7").deleted).toBeUndefined();
  }
);

test("a bare missing full ID cannot read a matching slug, but a canonical reference can", async () => {
  const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
  documents.push({
    id: "alias-7",
    slug: id,
    name: id,
    kind: "doc",
    primary: false,
    issue: "DSP-1",
    markdown: "# This is a different document.",
  });

  const byId = await run(["doc-read", "--issue", "DSP-1", "--artifact", id]);
  expect(byId.code, byId.stdout).toBe(1);

  const bySlug = await run(["doc-read", "--ref", `dispatch://DSP-1/artifact/${id}`]);
  expect(bySlug.code, bySlug.stdout).toBe(0);
  expect(bySlug.stdout).toContain("# This is a different document.");
});

describe("dispatch artifact-delete", () => {
  test("removes an untouched document for good and promises no restore", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toContain("design.md (design-md) of DSP-1 was permanently removed.");
    expect(stdout).not.toContain("dispatch artifact-restore");
    expect(documents.find((document) => document.id === DESIGN_ID)).toBeUndefined();
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `GET /api/v1/artifacts/${DESIGN_ID}`,
    ]);

    const refused = await run(["artifact-restore", "--issue", "DSP-1", "--artifact", "design.md"]);
    expect(refused.code).not.toBe(0);
    expect(requests.some((request) => request.startsWith("POST "))).toBe(false);
  });

  test("a retained mark outside the flag is unchanged and the server refuses its restore", async () => {
    deletedBefore(DESIGN_ID);

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design-md",
    ]);

    expect(code, stdout).toBe(0);
    expect(lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_delete",
      details: {
        artifact: DESIGN_ID,
        deleted_at: DELETED_AT,
        deleted_by: { kind: "session", id: "ses-other" },
      },
    });
    expect(lastOutcome()?.details).not.toHaveProperty("changed");
    expect(stdout).toContain("design.md (design-md) of DSP-1 is deleted");
    expect(stored(DESIGN_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { at: DELETED_AT, by: { id: "ses-other" } },
    });
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
    ]);

    const restore = suggestedCommand(stdout, "artifact-restore");
    expect(restore, stdout).toBeDefined();
    if (restore === undefined) return;
    const refused = await run(restore);
    expect(refused.code).not.toBe(0);
    expect(refused.stdout).toContain(`RESTORE_NOT_AVAILABLE: ${RESTORE_REFUSAL}`);
    expect(stored(DESIGN_ID).deleted).toEqual({
      at: DELETED_AT,
      by: { kind: "session", id: "ses-other" },
    });
  });

  test("a written project document retains its text and can be restored with the suggested command", async () => {
    markedDeleteEnabled = true;
    const target = ["--project", "DSP", "--artifact", "runbook.md"];
    const deleted = await run(["artifact-delete", ...target]);
    expect(deleted.code, deleted.stdout).toBe(0);
    expect(deleted.stdout).toContain("runbook.md (runbook-md) of DSP/runbook-md is deleted");
    expect(stored(RUNBOOK_ID)).toMatchObject({ deleteCount: 1, deleted: { by: { id: SESSION } } });
    expect(stored(DESIGN_ID).deleted).toBeUndefined();
    const gone = await run(["doc-read", ...target]);
    expect(gone.code).not.toBe(0);
    expect(gone.stdout).toContain("ARTIFACT_DELETED");

    const restore = suggestedCommand(deleted.stdout, "artifact-restore");
    expect(restore, deleted.stdout).toBeDefined();
    if (restore === undefined) return;
    const restored = await run(restore);
    expect(restored.code, restored.stdout).toBe(0);
    expect(restored.stdout).toContain("runbook.md (runbook-md) of DSP/runbook-md is live.");
    expect(stored(RUNBOOK_ID).deleted).toBeUndefined();
    expect(lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_restore",
      details: {
        artifact: RUNBOOK_ID,
        write_recipients: { known: true, items: [], event_ids: [] },
      },
    });
    const read = suggestedCommand(restored.stdout, "doc-read");
    expect(read, restored.stdout).toBeDefined();
    if (read === undefined) return;
    const result = await run(read);
    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("# On-call runbook\n\nRotate the duty phone.");
    expect(stored(RUNBOOK_ID).deleteCount).toBe(1);
    expect(requests).toContain(`POST /api/v1/artifacts/${RUNBOOK_ID}/restores`);
    expect(requests).toContain(`GET /api/v1/artifacts/${RUNBOOK_ID}/text`);
  });

  test("repeat delete keeps the mark and its restore command bypasses a live name collision", async () => {
    markedDeleteEnabled = true;
    deletedBefore(DESIGN_ID);
    const deleted = await run(["artifact-delete", "--issue", "DSP-1", "--artifact", DESIGN_ID]);
    expect(deleted.code, deleted.stdout).toBe(0);
    expect(lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_delete",
      details: {
        artifact: DESIGN_ID,
        deleted_at: DELETED_AT,
        deleted_by: { kind: "session", id: "ses-other" },
      },
    });
    expect(stored(DESIGN_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { at: DELETED_AT, by: { id: "ses-other" } },
    });
    documents.push({
      id: "other-4",
      slug: "design-md-2",
      name: "design-md",
      kind: "doc",
      primary: false,
      issue: "DSP-1",
    });

    const restore = suggestedCommand(deleted.stdout, "artifact-restore");
    expect(restore, deleted.stdout).toBeDefined();
    if (restore === undefined) return;
    const restored = await run(restore);
    expect(restored.code, restored.stdout).toBe(0);
    expect(stored(DESIGN_ID).deleted).toBeUndefined();
    expect(requests).toContain(`POST /api/v1/artifacts/${DESIGN_ID}/restores`);
  });

  test.each([400, 404] as const)("%i after delete does not prove removal", async (status) => {
    const args = ["artifact-delete", "--issue", "DSP-1", "--artifact", "design.md"];
    const document = stored(DESIGN_ID);
    const removal = await run(args);
    expect(removal.code, removal.stdout).toBe(0);
    expect(removal.stdout).toContain("design.md (design-md) of DSP-1 was permanently removed.");
    expect(documents.some(({ id }) => id === document.id)).toBe(false);
    documents.push(document);
    requests = [];

    markedDeleteEnabled = true;
    afterDelete = () => {
      artifactReadRefusal = status;
      refuseDeletedList = true;
    };
    const deleted = await run(args);

    expect(deleted.code, deleted.stdout).toBe(0);
    expect(stored(DESIGN_ID)).toMatchObject({
      deleteCount: 1,
      deleted: { at: DELETED_AT, by: { kind: "session", id: SESSION } },
    });
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      `GET /api/v1/artifacts/${DESIGN_ID}`,
    ]);
    expect(deleted.stdout).toContain("could not confirm the document's state");
    expect(deleted.stdout.split("\n")).toContain(
      `dispatch api --path /api/v1/artifacts/${DESIGN_ID}/text`
    );
    expect(deleted.stdout).not.toContain("was permanently removed");
    expect(deleted.stdout).not.toContain("dispatch artifact-restore");
  });

  test.each([
    ["a written document", false, WRITTEN_ID, "ARTIFACT_NOT_UNTOUCHED", DELETE_REFUSAL],
    ["the spec outside the flag", false, SPEC_ID, "ARTIFACT_NOT_UNTOUCHED", PRIMARY_REFUSAL],
    ["the spec inside the flag", true, SPEC_ID, "ARTIFACT_NOT_DELETABLE", PRIMARY_REFUSAL],
  ] as const)("%s keeps the server's refusal", async (_case, enabled, id, refusal, message) => {
    markedDeleteEnabled = enabled;
    documents.push({
      id: WRITTEN_ID,
      slug: "written-md",
      name: "written.md",
      kind: "doc",
      primary: false,
      issue: "DSP-1",
      markdown: "# A written document",
    });
    const { code, stdout } = await run(["artifact-delete", "--issue", "DSP-1", "--artifact", id]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(`${refusal}: ${message}`);
    expect(stored(id).deleted).toBeUndefined();
    expect(requests.at(-1)).toBe(`DELETE /api/v1/artifacts/${id}`);
  });

  test("delete reports the mark made by another caller between lookup and DELETE", async () => {
    markedDeleteEnabled = true;
    deleteAnswer = () => {
      deletedBefore(DESIGN_ID);
      return new Response(null, { status: 204 });
    };

    const result = await run(["artifact-delete", "--issue", "DSP-1", "--artifact", "design.md"]);

    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain(
      "design.md (design-md) of DSP-1 is deleted by session ses-other"
    );
    expect(lastOutcome()?.details).not.toHaveProperty("changed");
    expect(stored(DESIGN_ID).deleteCount).toBe(1);
  });

  test("delete reports a live document if its follow-up finds a competing restore", async () => {
    markedDeleteEnabled = true;
    deleteAnswer = () => {
      deletedBefore(DESIGN_ID);
      delete stored(DESIGN_ID).deleted;
      return new Response(null, { status: 204 });
    };

    const result = await run(["artifact-delete", "--issue", "DSP-1", "--artifact", "design.md"]);

    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("design.md (design-md) of DSP-1 is live.");
    expect(suggestedCommand(result.stdout, "artifact-restore")).toBeUndefined();
    expect(stored(DESIGN_ID).deleteCount).toBe(1);
  });

  test("a delete stopped before its commit prints Dispatch's refusal and is sent once", async () => {
    const stopped =
      "the request ran past the 5s bound of one server transaction and was stopped before its commit, so nothing was written, and sending it again is safe";
    deleteAnswer = () =>
      Response.json({ code: "TRANSACTION_TIMEOUT", error: stopped }, { status: 503 });

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(`TRANSACTION_TIMEOUT: ${stopped}`);
    expect(stdout).not.toContain("may or may not have taken effect");
    expect(requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
    ]);
  });

  test("a delete whose commit's answer was lost says the outcome is unknown and that sending it again is safe", async () => {
    deleteAnswer = () =>
      Response.json(
        {
          code: "TRANSACTION_OUTCOME_UNKNOWN",
          error: "the 5s bound of one server transaction ended while the request's commit ran",
        },
        { status: 503 }
      );

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("TRANSACTION_OUTCOME_UNKNOWN: ");
    expect(stdout).toContain("outcome is unknown");
    expect(stdout).toContain("sending it again is safe");
    expect(stdout).not.toContain("may or may not have taken effect");
    expect(requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      `DELETE /api/v1/artifacts/${DESIGN_ID}`,
    ]);
  });
});

describe("dispatch artifact-restore", () => {
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", DESIGN_ID],
  ])(
    "a restore of a deleted document named by %s exits non-zero with Dispatch's hold",
    async (_by, reference) => {
      deletedBefore(DESIGN_ID);

      const { code, stdout } = await run([
        "artifact-restore",
        "--issue",
        "DSP-1",
        "--artifact",
        reference,
      ]);

      expect(code).not.toBe(0);
      expect(stdout).toContain(`RESTORE_NOT_AVAILABLE: ${RESTORE_REFUSAL}`);
      expect(requests.slice(-1)).toEqual([`POST /api/v1/artifacts/${DESIGN_ID}/restores`]);
      expect(documents.find((document) => document.id === DESIGN_ID)?.deleted).toBeDefined();
    }
  );

  test.each(["restored", "deleted"] as const)(
    "restore reports the live result when another caller %s between lookup and POST",
    async (competingWrite) => {
      markedDeleteEnabled = true;
      if (competingWrite === "restored") deletedBefore(DESIGN_ID);
      beforeRestore = (document) => {
        if (competingWrite === "restored") delete document.deleted;
        else deletedBefore(document.id);
      };

      const result = await run(["artifact-restore", "--issue", "DSP-1", "--artifact", "design.md"]);

      expect(result.code, result.stdout).toBe(0);
      expect(result.stdout).toContain("design.md (design-md) of DSP-1 is live.");
      expect(lastOutcome()?.details).not.toHaveProperty("changed");
      expect(marksAtRestore).toEqual([competingWrite === "deleted"]);
      expect(stored(DESIGN_ID).deleted).toBeUndefined();
      expect(stored(DESIGN_ID).deleteCount).toBe(1);
    }
  );

  test("a restore of a live document is refused too", async () => {
    const { code, stdout } = await run([
      "artifact-restore",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(`RESTORE_NOT_AVAILABLE: ${RESTORE_REFUSAL}`);
  });

  test("a repeated restore changes nothing and its suggested command reads the live document", async () => {
    markedDeleteEnabled = true;
    deletedBefore(RUNBOOK_ID);
    const args = ["artifact-restore", "--project", "DSP", "--artifact", RUNBOOK_ID];
    const first = await run(args);
    expect(first.code, first.stdout).toBe(0);
    const repeated = await run(args);
    expect(repeated.code, repeated.stdout).toBe(0);
    expect(lastOutcome()).toMatchObject({
      tool: "dispatch_artifact_restore",
      details: { artifact: RUNBOOK_ID },
    });
    expect(lastOutcome()?.details).not.toHaveProperty("changed");
    expect(repeated.stdout).toContain("runbook.md (runbook-md) of DSP/runbook-md is live.");
    expect(stored(RUNBOOK_ID)).toMatchObject({ deleteCount: 1 });
    expect(stored(RUNBOOK_ID).deleted).toBeUndefined();

    const read = suggestedCommand(repeated.stdout, "doc-read");
    expect(read, repeated.stdout).toBeDefined();
    if (read === undefined) return;
    const result = await run(read);
    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("# On-call runbook\n\nRotate the duty phone.");
    expect(requests).toContain(`GET /api/v1/artifacts/${RUNBOOK_ID}/text`);
  });
});
