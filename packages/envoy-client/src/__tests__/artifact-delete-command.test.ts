import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

// `dispatch artifact-delete` and `dispatch artifact-restore`, and how every command that names a
// document meets a deleted one (`resolveArtifact`): a default read of an issue or a project
// leaves a deleted document out, so a reference that names no live document is looked for in the
// owner's list asked `include_deleted=true`. The delete and the restore act on the document found
// there; any other command reads it by its id, which Dispatch refuses 410 ARTIFACT_DELETED, and
// prints those words. The commands run whole, through runDispatchCli, against a stand-in Dispatch
// that answers as a deployment does while the marked delete and the restore are withheld: a
// delete removes an untouched document for good and leaves one a database already holds marked as
// it is, every restore is refused 409 RESTORE_NOT_AVAILABLE, and each request but whoami is
// recorded.

const makeDirectory = temporaryDirectories("artifact-delete-command");

/** The Dispatch bearer each command is handed, and the session the commands act as. */
const TOKEN = fixtureSecret("dsp");
const SESSION = "ses-1";

interface Document {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly kind: "doc" | "file" | "image";
  readonly primary: boolean;
  /** The issue that holds the document, or null for a project's own. */
  readonly issue: string | null;
  deleted?: { readonly at: string; readonly by: { readonly kind: string; readonly id: string } };
}

let documents: Document[] = [];
let requests: string[] = [];
let stateDir = "";
/** Whether the stand-in refuses a list asked `include_deleted=true`. */
let refuseDeletedList = false;
/** The answer the stand-in gives a delete in place of its own, where set. */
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
  // Each run is its own process in production: nothing the library remembers carries over.
  resetAdviceMemory();
});

/** A document as Dispatch answers it: with its mark where it is deleted. */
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

/** The 410 Dispatch answers a read of a deleted document, in its words. */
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

/** The documents a list of `owner` gives: the live ones, and the deleted ones too where asked. */
function listed(owner: (document: Document) => boolean, includeDeleted: boolean) {
  return documents
    .filter((document) => owner(document) && (includeDeleted || document.deleted === undefined))
    .map(served);
}

const notFound = () =>
  Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 });

/** The stand-in Dispatch: issue DSP-1 with its documents, project DSP with runbook.md. */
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
  if (request.method === "GET" && pathname === "/api/v1/projects/DSP/artifacts") {
    return Response.json(listed(onProject, includeDeleted));
  }
  const projectRoute = /^\/api\/v1\/projects\/DSP\/artifacts\/([^/]+)$/.exec(pathname);
  if (request.method === "GET" && projectRoute !== null) {
    // The route resolves a slug, then a filename, and no id.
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
      // A document a database already holds marked stays as it is; any other is removed whole.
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

/** Marks a document deleted, as a delete by another session would have. */
function deletedBefore(id: string) {
  const document = documents.find((candidate) => candidate.id === id);
  if (document === undefined) throw new Error(`no document ${id}`);
  document.deleted = { at: "2026-11-29T08:00:00Z", by: { kind: "session", id: "ses-other" } };
}

const DESIGN_GONE =
  "ARTIFACT_DELETED: artifact design-md (design.md) was deleted by session ses-other at 2026-11-29T08:00:00Z; this Dispatch does not restore documents yet";

describe("a command that names a deleted document", () => {
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", "design-2"],
  ])("dispatch doc-read by %s exits non-zero with the 410's words", async (_by, reference) => {
    deletedBefore("design-2");

    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", reference]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(DESIGN_GONE);
    // The issue's read leaves the document out, so the list of its deleted documents finds it,
    // and the read of it by its id is what Dispatch refuses.
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      `GET /api/v1/issues/DSP-1/artifacts/${reference}`,
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "GET /api/v1/artifacts/design-2",
    ]);
  });

  test("dispatch doc-read of a project document by its id finds it among the deleted ones", async () => {
    deletedBefore("runbook-3");

    const { code, stdout } = await run(["doc-read", "--project", "DSP", "--artifact", "runbook-3"]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("ARTIFACT_DELETED: artifact runbook-md (runbook.md) was deleted by");
    expect(requests).toEqual([
      "GET /api/v1/projects/DSP/artifacts/runbook-3",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true&include_deleted=true",
      "GET /api/v1/artifacts/runbook-3",
    ]);
  });

  // The control: a reference no document answers to, live or deleted, is refused as before, with
  // the live documents named.
  test("a reference that names no document, live or deleted, keeps the refusal of the live ones", async () => {
    deletedBefore("design-2");

    const { code, stdout } = await run(["doc-read", "--issue", "DSP-1", "--artifact", "notes-md"]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(
      'document "notes-md" not found by slug; this issue\'s documents: spec (spec.md)'
    );
    expect(stdout).not.toContain("ARTIFACT_DELETED");
  });

  // The list is a second look for a read, for the 410's words: where it fails, the read gets the
  // refusal it got before documents were deleted. The delete finds its document there, so the
  // failure is the delete's.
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
  test("removes an untouched document for good and promises no restore", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Removed design.md (design-md) of DSP-1 permanently: Dispatch keeps no row of it, and its name takes a new upload.\n"
    );
    expect(documents.find((document) => document.id === "design-2")).toBeUndefined();
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1?referenced_by_count=none",
      "DELETE /api/v1/artifacts/design-2",
    ]);
  });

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

  test("a delete Dispatch refuses exits non-zero with its code", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "spec",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("ARTIFACT_NOT_UNTOUCHED: artifact spec (spec.md) is not untouched");
  });

  // A delete the bound of one server transaction stopped before its commit is Dispatch's verdict
  // that nothing was written: the command prints Dispatch's refusal as it prints any other, and
  // says nothing of a write that may have taken effect.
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
      "DELETE /api/v1/artifacts/design-2",
    ]);
  });

  // A delete whose bound ended while its commit ran may have been applied: the command says that
  // the outcome is unknown and that sending the delete again is safe, since a second delete makes
  // no second change.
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
      "DELETE /api/v1/artifacts/design-2",
    ]);
  });
});

describe("dispatch artifact-restore", () => {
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
