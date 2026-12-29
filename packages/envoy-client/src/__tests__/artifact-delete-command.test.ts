import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("artifact-delete-command");

const TOKEN = fixtureSecret("dsp");
const SESSION = "ses-1";

interface Document {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly kind: "doc" | "file" | "image";
  readonly primary: boolean;
  readonly issue: string | null;
  deleted?: { readonly at: string; readonly by: { readonly kind: string; readonly id: string } };
}

let documents: Document[] = [];
let requests: string[] = [];
let stateDir = "";
let refuseDeletedList = false;
let deleteAnswer: (() => Response) | undefined;

beforeEach(() => {
  documents = [
    { id: "spec-1", slug: "spec", name: "spec.md", kind: "doc", primary: true, issue: "DSP-1" },
    {
      id: "design-2",
      slug: "design-md",
      name: "design.md",
      kind: "doc",
      primary: false,
      issue: "DSP-1",
    },
    {
      id: "runbook-3",
      slug: "runbook-md",
      name: "runbook.md",
      kind: "doc",
      primary: false,
      issue: null,
    },
  ];
  requests = [];
  refuseDeletedList = false;
  deleteAnswer = undefined;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

function served(document: Document) {
  const { deleted, ...rest } = document;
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
  return Response.json(
    {
      code: "ARTIFACT_DELETED",
      error: `artifact ${document.slug} (${document.name}) was deleted by ${document.deleted.by.kind} ${document.deleted.by.id} at ${document.deleted.at}; this Dispatch does not restore documents yet`,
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
      primary_artifact_id: "spec-1",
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
  const projectRoute = /^\/api\/v1\/projects\/DSP\/artifacts\/([^/]+)$/.exec(pathname);
  if (request.method === "GET" && projectRoute !== null) {
    const reference = decodeURIComponent(projectRoute[1] ?? "");
    const document = documents.find(
      (candidate) =>
        onProject(candidate) && (candidate.slug === reference || candidate.name === reference)
    );
    if (document === undefined) return notFound();
    if (document.deleted !== undefined) {
      return deletedAnswer({ ...document, deleted: document.deleted });
    }
    return Response.json(served(document));
  }
  const byId = /^\/api\/v1\/artifacts\/([^/]+)(\/restores)?$/.exec(pathname);
  const document = documents.find((candidate) => candidate.id === byId?.[1]);
  if (byId !== null && document === undefined) return notFound();
  if (byId !== null && document !== undefined) {
    if (request.method === "GET" && byId[2] === undefined) {
      return document.deleted === undefined
        ? Response.json(served(document))
        : deletedAnswer({ ...document, deleted: document.deleted });
    }
    if (request.method === "DELETE" && byId[2] === undefined) {
      if (deleteAnswer !== undefined) return deleteAnswer();
      if (document.primary) {
        return Response.json(
          {
            code: "ARTIFACT_NOT_UNTOUCHED",
            error: `artifact ${document.slug} (${document.name}) is not untouched: it is the issue's spec; a document is removed only while it holds nothing`,
          },
          { status: 409 }
        );
      }
      if (document.deleted === undefined) {
        documents = documents.filter((candidate) => candidate.id !== document.id);
      }
      return new Response(null, { status: 204 });
    }
    if (request.method === "POST" && byId[2] === "/restores") {
      return Response.json(
        {
          code: "RESTORE_NOT_AVAILABLE",
          error: `artifact ${document.slug} (${document.name}) is not restored: this Dispatch does not restore documents yet`,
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

function deletedBefore(id: string) {
  const document = documents.find((candidate) => candidate.id === id);
  if (document === undefined) throw new Error(`no document ${id}`);
  document.deleted = { at: "2026-11-29T08:00:00Z", by: { kind: "session", id: "ses-other" } };
}

const DESIGN_GONE =
  "ARTIFACT_DELETED: artifact design-md (design.md) was deleted by session ses-other at 2026-11-29T08:00:00Z; this Dispatch does not restore documents yet";

describe("a command that names a deleted document", () => {
  // If this test fails because it is brittle, delete it.
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", "design-2"],
  ])("dispatch doc-read by %s exits non-zero with the 410's words", async (_by, reference) => {
    deletedBefore("design-2");

    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", reference]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(DESIGN_GONE);
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      `GET /api/v1/issues/DSP-1/artifacts/${reference}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "GET /api/v1/artifacts/design-2",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch doc-read of a project document by its id finds it among the deleted ones", async () => {
    deletedBefore("runbook-3");

    const { code, stdout } = await run(["doc-read", "--project", "DSP", "--artifact", "runbook-3"]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("ARTIFACT_DELETED: artifact runbook-md (runbook.md) was deleted by");
    expect(requests).toEqual([
      "GET /api/v1/projects/DSP/artifacts/runbook-3",
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=runbook-3&limit=200&offset=0",
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=runbook-3&include_deleted=true&limit=200&offset=0",
      "GET /api/v1/artifacts/runbook-3",
    ]);
  });

  test.each(["artifact-delete", "artifact-restore"])(
    "%s resolves a deleted project filename through inclusive pages",
    async (command) => {
      deletedBefore("runbook-3");
      const { code, stdout } = await run([command, "--project", "DSP", "--artifact", "runbook.md"]);
      if (command === "artifact-delete") {
        expect(code, stdout).toBe(0);
        expect(stdout).toContain("was already deleted by session ses-other");
        expect(requests.at(-1)).toBe("DELETE /api/v1/artifacts/runbook-3");
      } else {
        expect(code).not.toBe(0);
        expect(stdout).toContain("RESTORE_NOT_AVAILABLE");
        expect(requests.at(-1)).toBe("POST /api/v1/artifacts/runbook-3/restores");
      }
      expect(requests.slice(0, -1)).toEqual([
        "GET /api/v1/projects/DSP/artifacts/runbook.md",
        "GET /api/v2/projects/DSP/artifacts?issue=none&reference=runbook.md&limit=200&offset=0",
        "GET /api/v2/projects/DSP/artifacts?issue=none&reference=runbook.md&include_deleted=true&limit=200&offset=0",
      ]);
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
    expect(stdout).toContain('"shared.md" names 201 documents on this project');
    expect(requests).toEqual([
      "GET /api/v1/projects/DSP/artifacts/shared.md",
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=shared.md&limit=200&offset=0",
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=shared.md&include_deleted=true&limit=200&offset=0",
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=shared.md&include_deleted=true&limit=200&offset=199",
    ]);
  });

  test("a reference that names no document, live or deleted, keeps the refusal of the live ones", async () => {
    deletedBefore("design-2");

    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "notes-md"]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(
      'document "notes-md" not found by slug; this issue\'s documents: spec (spec.md)'
    );
    expect(stdout).not.toContain("ARTIFACT_DELETED");
  });

  test("an inclusive project-list failure keeps the ordinary refusal unless deleted content was requested", async () => {
    deletedBefore("runbook-3");
    refuseDeletedList = true;
    const read = await run(["doc-read", "--project", "DSP", "--artifact", "runbook-3"]);
    expect(read.code).not.toBe(0);
    expect(read.stdout).toContain(
      'document "runbook-3" not found by slug; this project\'s documents: none'
    );
    expect(read.stdout).not.toContain("BAD_REQUEST");
    const removed = await run(["artifact-delete", "--project", "DSP", "--artifact", "runbook-3"]);
    expect(removed.code).not.toBe(0);
    expect(removed.stdout).toContain("BAD_REQUEST: the list failed");
  });

  test("a list of deleted documents that fails leaves a read the refusal of the live ones", async () => {
    deletedBefore("design-2");
    refuseDeletedList = true;

    const read = await run(["doc-read", "--issue", "DSP-1", "--artifact", "design-md"]);
    const deleted = await run(["artifact-delete", "--issue", "DSP-1", "--artifact", "design-md"]);

    expect(read.code).not.toBe(0);
    expect(read.stdout).toContain('document "design-md" not found by slug');
    expect(deleted.code).not.toBe(0);
    expect(deleted.stdout).toContain("BAD_REQUEST: the list failed");
  });
});

describe("dispatch artifact-delete", () => {
  // If this test fails because it is brittle, delete it.
  test("removes an untouched document for good", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code, stdout).toBe(0);
    expect(documents.find((document) => document.id === "design-2")).toBeUndefined();
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "DELETE /api/v1/artifacts/design-2",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a document a database already holds marked stays as it is, and the command says so", async () => {
    deletedBefore("design-2");

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design-md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "design.md (design-md) of DSP-1 was already deleted by session ses-other at 2026-11-29T08:00:00Z; this delete changed nothing, and this Dispatch does not restore documents yet.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "DELETE /api/v1/artifacts/design-2",
    ]);
  });

  test("a DELETE answered with ARTIFACT_NOT_UNTOUCHED stays unsettled after one send", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "spec",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("HTTP 409");
    expect(stdout).toContain("ARTIFACT_NOT_UNTOUCHED: artifact spec (spec.md) is not untouched");
    expect(stdout).toContain("may or may not have taken effect");
    expect(stdout).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    expect(requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      "DELETE /api/v1/artifacts/spec-1",
    ]);
    expect(
      documents.find(({ id, deleted }) => id === "spec-1" && deleted === undefined)
    ).toMatchObject({ primary: true });
  });

  test("a DELETE answered with TRANSACTION_TIMEOUT preserves the bound and asks for read-back", async () => {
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
    expect(stdout).toContain("HTTP 503 TRANSACTION_TIMEOUT:");
    expect(stdout).toContain("Dispatch reported a transaction bound of 5s");
    expect(stdout).toContain("may or may not have taken effect");
    expect(stdout).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    expect(stdout).not.toMatch(/\b(?:nothing was written|sending it again is safe)\b/i);
    expect(stdout).not.toContain("stopped before its commit");
    expect(requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      "DELETE /api/v1/artifacts/design-2",
    ]);
    expect(
      documents.find(({ id, deleted }) => id === "design-2" && deleted === undefined)
    ).toMatchObject({ name: "design.md" });
  });

  test("a DELETE answered with TRANSACTION_OUTCOME_UNKNOWN preserves the bound and asks for read-back", async () => {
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
    expect(stdout).toContain("HTTP 503 TRANSACTION_OUTCOME_UNKNOWN:");
    expect(stdout).toContain("Dispatch reported a transaction bound of 5s");
    expect(stdout).toContain("may or may not have taken effect");
    expect(stdout).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    expect(stdout).not.toMatch(/\b(?:nothing was written|sending it again is safe)\b/i);
    expect(stdout).not.toContain("while the request's commit ran");
    expect(requests.filter((request) => request.startsWith("DELETE "))).toEqual([
      "DELETE /api/v1/artifacts/design-2",
    ]);
    expect(
      documents.find(({ id, deleted }) => id === "design-2" && deleted === undefined)
    ).toMatchObject({ name: "design.md" });
  });
});

describe("dispatch artifact-restore", () => {
  // If this test fails because it is brittle, delete it.
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", "design-2"],
  ])(
    "a restore of a deleted document named by %s exits non-zero with Dispatch's hold",
    async (_by, reference) => {
      deletedBefore("design-2");

      const { code, stdout } = await run([
        "artifact-restore",
        "--issue",
        "DSP-1",
        "--artifact",
        reference,
      ]);

      expect(code).not.toBe(0);
      expect(stdout).toContain(
        "RESTORE_NOT_AVAILABLE: artifact design-md (design.md) is not restored: this Dispatch does not restore documents yet"
      );
      expect(requests.slice(-1)).toEqual(["POST /api/v1/artifacts/design-2/restores"]);
      expect(documents.find((document) => document.id === "design-2")?.deleted).toBeDefined();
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
    expect(stdout).toContain("RESTORE_NOT_AVAILABLE:");
  });
});
