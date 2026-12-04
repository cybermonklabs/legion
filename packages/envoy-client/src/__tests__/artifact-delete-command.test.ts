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
// that marks a document deleted on its delete, clears the mark on its restore, and records each
// request but whoami.

const makeDirectory = temporaryDirectories("artifact-delete-command");

/** The Dispatch bearer each command is handed, and the session the commands act as. */
const TOKEN = fixtureSecret("dsp");
const SESSION = "ses-1";

/** The time the stand-in records a delete at. */
const DELETED_AT = "2026-11-30T10:00:00Z";

interface StoredVersion {
  readonly number: number;
  readonly size: number;
  readonly mime: string;
  readonly bytes?: Uint8Array;
  deleted?: { readonly at: string; readonly by: { readonly kind: string; readonly id: string } };
}

interface LinkedReference {
  readonly kind: string;
  readonly id: string;
  readonly issue_key: string | null;
  readonly project: string;
  readonly excerpt: string;
  readonly ref_key?: string;
  /** The `dispatch://` reference Dispatch built for the item, absent for one with no address. */
  readonly ref?: string;
}

interface LinkedScreenshot {
  readonly result_id: string;
  readonly issue_key: string;
  readonly check_issue_key: string;
  readonly check_block_id: string;
  readonly ref: string;
  readonly screenshot: string;
}

interface Document {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly kind: "doc" | "file" | "image";
  readonly primary: boolean;
  /** The issue that holds the document, or null for a project's own. */
  readonly issue: string | null;
  readonly versions?: StoredVersion[];
  referencedBy?: readonly LinkedReference[];
  readonly screenshots?: readonly LinkedScreenshot[];
  readonly agentOwned?: boolean;
  deleted?: { readonly at: string; readonly by: { readonly kind: string; readonly id: string } };
}

let documents: Document[] = [];
let requests: string[] = [];
let stateDir = "";
/** Whether the stand-in refuses a list asked `include_deleted=true`. */
let refuseDeletedList = false;
/** Whether the stand-in refuses `GET /api/v1/artifacts/{id}/references`. */
let refuseReferences = false;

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
    {
      id: "tarball-4",
      slug: "slot-replay-tar-gz",
      name: "slot-replay.tar.gz",
      kind: "file",
      primary: false,
      issue: "DSP-1",
      versions: [
        { number: 1, size: 128, mime: "application/gzip", bytes: new Uint8Array([1, 2, 3]) },
        { number: 2, size: 256, mime: "application/gzip", bytes: new Uint8Array([4, 5, 6]) },
      ],
    },
    {
      id: "diagram-5",
      slug: "diagram-png",
      name: "diagram.png",
      kind: "image",
      primary: false,
      issue: "DSP-1",
      versions: [
        { number: 1, size: 64, mime: "image/png", bytes: new Uint8Array([0x89, 0x50, 0x4e, 0x47]) },
        { number: 2, size: 96, mime: "image/png", bytes: new Uint8Array([0x89, 0x50, 0x4e, 0x47]) },
      ],
      referencedBy: [
        {
          kind: "artifact",
          id: "design-2",
          issue_key: "DSP-1",
          project: "DSP",
          excerpt: "design.md",
          ref_key: "DSP-1/design-md",
          ref: "dispatch://DSP-1/artifact/design-md",
        },
        {
          kind: "comment",
          id: "comment-1",
          issue_key: "DSP-1",
          project: "DSP",
          excerpt: "See the diagram.",
          ref: "dispatch://DSP-1/comment/comment-1",
        },
        {
          kind: "message",
          id: "message-1",
          issue_key: "DSP-1",
          project: "DSP",
          excerpt: "Review the diagram.",
          ref: "dispatch://DSP-1/message/message-1",
        },
      ],
      screenshots: [
        {
          result_id: "result-1",
          issue_key: "DSP-1",
          check_issue_key: "DSP-1",
          check_block_id: "k1",
          ref: "dispatch://DSP-1/artifact/verification-md#b-k1",
          screenshot: "dispatch://DSP-1/artifact/diagram-png@v1",
        },
      ],
    },
    {
      id: "rubric-6",
      slug: "rubric-tar-gz",
      name: "rubric.tar.gz",
      kind: "file",
      primary: false,
      issue: null,
      versions: [
        { number: 1, size: 14618, mime: "application/gzip", bytes: new Uint8Array([7, 8]) },
        { number: 2, size: 2570, mime: "application/gzip", bytes: new Uint8Array([9, 10]) },
      ],
    },
    {
      id: "huge-7",
      slug: "huge-png",
      name: "huge.png",
      kind: "image",
      primary: false,
      issue: "DSP-1",
      versions: [
        {
          number: 1,
          size: 10_000_000,
          mime: "image/png",
          deleted: { at: "2026-11-29T08:00:00Z", by: { kind: "session", id: "ses-other" } },
        },
        { number: 2, size: 64, mime: "image/png", bytes: new Uint8Array([0x89, 0x50, 0x4e, 0x47]) },
      ],
    },
    {
      id: "conv-8",
      slug: "conv-bin",
      name: "conv.bin",
      kind: "file",
      primary: false,
      issue: "DSP-1",
      agentOwned: true,
      versions: [{ number: 1, size: 16, mime: "application/octet-stream" }],
    },
  ];
  requests = [];
  refuseDeletedList = false;
  refuseReferences = false;
  stateDir = makeDirectory();
  // Each run is its own process in production: nothing the library remembers carries over.
  resetAdviceMemory();
});

/** Whether `document` is deleted: a document carries its own mark, a file or an image reads its
 *  latest version's mark. */
function deletedMarkOf(document: Document) {
  if (document.kind === "doc") return document.deleted;
  return document.versions?.at(-1)?.deleted;
}

/** A document or file as Dispatch answers it: with its mark where it is deleted. */
function served(document: Document) {
  const {
    deleted: _deleted,
    referencedBy: _referencedBy,
    screenshots: _screenshots,
    agentOwned: _agentOwned,
    versions,
    ...rest
  } = document;
  const mark = deletedMarkOf(document);
  return {
    ...rest,
    issue_key: document.issue,
    project: "DSP",
    session_id: null,
    created_by: { kind: "session", id: SESSION },
    created_at: "2026-11-01T00:00:00Z",
    versions: (versions ?? []).map((version) => ({
      number: version.number,
      named: false,
      summary: null,
      authors: [{ kind: "session", id: SESSION }],
      created_at: "2026-11-01T00:00:00Z",
      size: version.size,
      mime: version.mime,
      ...(version.deleted === undefined
        ? {}
        : { deleted_at: version.deleted.at, deleted_by: version.deleted.by }),
    })),
    ...(mark === undefined ? {} : { deleted_at: mark.at, deleted_by: mark.by }),
  };
}

/** The 410 Dispatch answers a read of a deleted document or file, in its words. */
function deletedAnswer(
  document: Document,
  deleted: NonNullable<Document["deleted"]>,
  version?: number
) {
  const by = `${deleted.by.kind} ${deleted.by.id}`;
  const error =
    document.kind === "doc"
      ? `artifact ${document.slug} (${document.name}) was deleted by ${by} at ${deleted.at}; dispatch artifact-restore brings it back`
      : version === undefined
        ? `${document.name} was deleted by ${by} at ${deleted.at}.`
        : `Version ${version} of ${document.name} was deleted by ${by} at ${deleted.at}.`;
  return Response.json(
    {
      code: "ARTIFACT_DELETED",
      error,
      deleted_at: deleted.at,
      deleted_by: deleted.by,
      ...(version === undefined ? {} : { version }),
    },
    { status: 410 }
  );
}

/** The documents a list of `owner` gives: the live ones, and the deleted ones too where asked. */
function listed(owner: (document: Document) => boolean, includeDeleted: boolean) {
  return documents
    .filter(
      (document) => owner(document) && (includeDeleted || deletedMarkOf(document) === undefined)
    )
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
    const mark = deletedMarkOf(document);
    if (mark !== undefined) {
      return deletedAnswer(document, mark);
    }
    return Response.json(served(document));
  }
  const byId = /^\/api\/v1\/artifacts\/([^/]+)(\/restores|\/references|\/versions\/(\d+))?$/.exec(
    pathname
  );
  const document = documents.find((candidate) => candidate.id === byId?.[1]);
  if (byId !== null && document === undefined) return notFound();
  if (byId !== null && document !== undefined) {
    if (request.method === "GET" && byId[2] === undefined) {
      const mark = deletedMarkOf(document);
      return mark === undefined ? Response.json(served(document)) : deletedAnswer(document, mark);
    }
    if (request.method === "GET" && byId[2] === "/references") {
      if (refuseReferences) {
        return Response.json(
          { code: "BAD_REQUEST", error: "the references read failed" },
          { status: 400 }
        );
      }
      return Response.json({
        outgoing: [],
        referenced_by: document.referencedBy ?? [],
        ...(document.kind === "image" ? { screenshots: document.screenshots ?? [] } : {}),
      });
    }
    if (request.method === "GET" && byId[3] !== undefined) {
      const number = Number(byId[3]);
      const version = document.versions?.find((entry) => entry.number === number);
      if (version === undefined) {
        return Response.json(
          { code: "VERSION_NOT_FOUND", error: `${document.name} has no version ${number}` },
          { status: 404 }
        );
      }
      if (version.deleted !== undefined) {
        return deletedAnswer(document, version.deleted, number);
      }
      return new Response(new Uint8Array(version.bytes ?? []), {
        status: 200,
        headers: { "Content-Type": version.mime },
      });
    }
    const { actor } = (await request.json()) as { actor: { kind: string; id: string } };
    if (request.method === "DELETE" && byId[2] === undefined) {
      if (document.agentOwned) {
        return Response.json(
          {
            code: "ARTIFACT_AGENT_OWNED",
            error: `${document.name} belongs to an agent's conversation and cannot be deleted`,
          },
          { status: 400 }
        );
      }
      if (document.primary) {
        return Response.json(
          {
            code: "ARTIFACT_NOT_DELETABLE",
            error: `artifact ${document.slug} (${document.name}) is not deletable: it is the issue's primary document`,
          },
          { status: 409 }
        );
      }
      if (document.kind === "doc") {
        document.deleted ??= { at: DELETED_AT, by: actor };
      } else {
        for (const version of document.versions ?? []) {
          version.deleted ??= { at: DELETED_AT, by: actor };
        }
      }
      return new Response(null, { status: 204 });
    }
    if (request.method === "DELETE" && byId[3] !== undefined) {
      if (document.agentOwned) {
        return Response.json(
          {
            code: "ARTIFACT_AGENT_OWNED",
            error: `${document.name} belongs to an agent's conversation and cannot be deleted`,
          },
          { status: 400 }
        );
      }
      if (document.kind === "doc") {
        return Response.json(
          {
            code: "ARTIFACT_VERSION_DOCUMENT",
            error: `${document.name} is a document: a document's versions cannot be deleted alone`,
          },
          { status: 409 }
        );
      }
      const number = Number(byId[3]);
      const versions = document.versions ?? [];
      const version = versions.find((entry) => entry.number === number);
      if (version === undefined) {
        return Response.json(
          { code: "VERSION_NOT_FOUND", error: `${document.name} has no version ${number}` },
          { status: 404 }
        );
      }
      if (version.deleted !== undefined) {
        return new Response(null, { status: 204 });
      }
      const hasLaterLive = versions.some(
        (later) => later.number > number && later.deleted === undefined
      );
      if (!hasLaterLive) {
        return Response.json(
          {
            code: "ARTIFACT_VERSION_LATEST",
            error: `version ${number} is the latest live version of ${document.name}: upload a new version first, or delete the whole file`,
          },
          { status: 409 }
        );
      }
      version.deleted = { at: DELETED_AT, by: actor };
      return new Response(null, { status: 204 });
    }
    if (request.method === "POST" && byId[2] === "/restores") {
      delete document.deleted;
      return Response.json(served(document));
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

/** Marks a document or every version of a file deleted, as a delete by another session would have. */
function deletedBefore(id: string, version?: number) {
  const document = documents.find((candidate) => candidate.id === id);
  if (document === undefined) throw new Error(`no document ${id}`);
  const mark = { at: "2026-11-29T08:00:00Z", by: { kind: "session", id: "ses-other" } };
  if (document.kind === "doc") {
    document.deleted = mark;
    return;
  }
  for (const entry of document.versions ?? []) {
    if (version === undefined || entry.number === version) {
      entry.deleted = mark;
    }
  }
}

const DESIGN_GONE =
  "ARTIFACT_DELETED: artifact design-md (design.md) was deleted by session ses-other at 2026-11-29T08:00:00Z; dispatch artifact-restore brings it back";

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
      "GET /api/v1/issues/DSP-1",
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
    expect(stdout).toContain('document "notes-md" not found by slug; this issue\'s documents:');
    expect(stdout).toContain("spec (spec.md)");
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
  test("deletes a live document and says who deleted it and when", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      `Deleted design.md (design-md) of DSP-1 by session ${SESSION} at ${DELETED_AT}. Dispatch keeps its versions, comments, asks, reviews and links; dispatch artifact-restore --issue DSP-1 --artifact design-md brings it back.\n`
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "DELETE /api/v1/artifacts/design-2",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
    ]);
  });

  test("a second delete changes nothing and says who deleted the document and when", async () => {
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
      "design.md (design-md) of DSP-1 was already deleted by session ses-other at 2026-11-29T08:00:00Z; this delete changed nothing. dispatch artifact-restore --issue DSP-1 --artifact design-md brings it back.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "DELETE /api/v1/artifacts/design-2",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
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
    expect(stdout).toContain("ARTIFACT_NOT_DELETABLE: artifact spec (spec.md) is not deletable");
  });
});

describe("dispatch artifact-restore", () => {
  test.each([
    ["its slug", "design-md"],
    ["its filename", "design.md"],
    ["its id", "design-2"],
  ])("restores a deleted document named by %s and prints it", async (_by, reference) => {
    deletedBefore("design-2");

    const { code, stdout } = await run([
      "artifact-restore",
      "--issue",
      "DSP-1",
      "--artifact",
      reference,
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Restored design.md (design-md) of DSP-1: it reads again with every version, comment, ask, review and link it kept. dispatch doc-read --issue DSP-1 --artifact design-md reads it.\n"
    );
    expect(requests.slice(-1)).toEqual(["POST /api/v1/artifacts/design-2/restores"]);
    expect(documents.find((document) => document.id === "design-2")?.deleted).toBeUndefined();
  });

  test("restores a deleted project document named by its slug", async () => {
    deletedBefore("runbook-3");

    const { code, stdout } = await run([
      "artifact-restore",
      "--project",
      "DSP",
      "--artifact",
      "runbook-md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Restored runbook.md (runbook-md) of DSP/runbook-md:");
    // The project's route answers the deleted slug 410, which the restore looks past.
    expect(requests).toEqual([
      "GET /api/v1/projects/DSP/artifacts/runbook-md",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true&include_deleted=true",
      "POST /api/v1/artifacts/runbook-3/restores",
    ]);
  });

  test("a restore of a live document changes nothing and prints it", async () => {
    const { code, stdout } = await run([
      "artifact-restore",
      "--issue",
      "DSP-1",
      "--artifact",
      "design.md",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "design.md (design-md) of DSP-1 is not deleted: the restore changed nothing. dispatch doc-read --issue DSP-1 --artifact design-md reads it.\n"
    );
  });
});

describe("dispatch artifact-delete for a file or an image", () => {
  test.each([
    ["its filename", "slot-replay.tar.gz"],
    ["its slug", "slot-replay-tar-gz"],
    ["its id", "tarball-4"],
  ])("deletes a whole issue file by %s when nothing links to it", async (_by, reference) => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      reference,
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Deleted slot-replay.tar.gz (dispatch://DSP-1/artifact/slot-replay-tar-gz).\n" +
        "Nothing links to this file.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/tarball-4/references",
      "DELETE /api/v1/artifacts/tarball-4",
    ]);
  });

  test("deletes a whole image and lists every linking edge and screenshot check result", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "diagram.png",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      [
        "Deleted diagram.png (dispatch://DSP-1/artifact/diagram-png).",
        "4 items link to this file:",
        "dispatch://DSP-1/artifact/design-md",
        "dispatch://DSP-1/comment/comment-1",
        "dispatch://DSP-1/message/message-1",
        "dispatch://DSP-1/artifact/verification-md#b-k1",
        "",
      ].join("\n")
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/diagram-5/references",
      "DELETE /api/v1/artifacts/diagram-5",
    ]);
  });

  test("uses singular when exactly one item links to the file", async () => {
    const target = documents.find((doc) => doc.id === "tarball-4");
    if (target === undefined) throw new Error("missing tarball-4");
    target.referencedBy = [
      {
        kind: "comment",
        id: "comment-9",
        issue_key: "DSP-1",
        project: "DSP",
        excerpt: "Uploaded tarball.",
        ref: "dispatch://DSP-1/comment/comment-9",
      },
    ];

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "slot-replay.tar.gz",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      [
        "Deleted slot-replay.tar.gz (dispatch://DSP-1/artifact/slot-replay-tar-gz).",
        "1 item links to this file:",
        "dispatch://DSP-1/comment/comment-9",
        "",
      ].join("\n")
    );
  });

  test("deletes a project file with --project", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--project",
      "DSP",
      "--artifact",
      "rubric.tar.gz",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Deleted rubric.tar.gz (dispatch://DSP/artifact/rubric-tar-gz).\n" +
        "Nothing links to this file.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/projects/DSP/artifacts/rubric.tar.gz",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true",
      "GET /api/v1/artifacts/rubric-6/references",
      "DELETE /api/v1/artifacts/rubric-6",
    ]);
  });

  test("lists a project document's comment and ask by the reference Dispatch built for each", async () => {
    const target = documents.find((doc) => doc.id === "rubric-6");
    if (target === undefined) throw new Error("missing rubric-6");
    // A comment and an ask of a project document name no issue: Dispatch addresses each under
    // the document that owns it.
    target.referencedBy = [
      {
        kind: "ask",
        id: "ask-7",
        issue_key: null,
        project: "DSP",
        excerpt: "Do we keep the rubric?",
        ref: "dispatch://DSP/artifact/runbook-md/ask/ask-7",
      },
      {
        kind: "comment",
        id: "comment-7",
        issue_key: null,
        project: "DSP",
        excerpt: "The rubric is out of date.",
        ref: "dispatch://DSP/artifact/runbook-md/comment/comment-7",
      },
    ];

    const { code, stdout } = await run([
      "artifact-delete",
      "--project",
      "DSP",
      "--artifact",
      "rubric.tar.gz",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      [
        "Deleted rubric.tar.gz (dispatch://DSP/artifact/rubric-tar-gz).",
        "2 items link to this file:",
        "dispatch://DSP/artifact/runbook-md/ask/ask-7",
        "dispatch://DSP/artifact/runbook-md/comment/comment-7",
        "",
      ].join("\n")
    );
  });

  test("a failed references read stops the command before it sends the delete", async () => {
    refuseReferences = true;

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "slot-replay.tar.gz",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain("BAD_REQUEST: the references read failed");
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/tarball-4/references",
    ]);
    const target = documents.find((doc) => doc.id === "tarball-4");
    expect(target?.versions?.map((version) => version.deleted)).toEqual([undefined, undefined]);
  });

  test("deletes one earlier version of an issue file with --version", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "slot-replay.tar.gz",
      "--version",
      "1",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Deleted version 1 of slot-replay.tar.gz (dispatch://DSP-1/artifact/slot-replay-tar-gz).\n" +
        "Nothing links to this file.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/tarball-4/references",
      "DELETE /api/v1/artifacts/tarball-4/versions/1",
    ]);
  });

  test("deletes one earlier version of a project file with --project and --version", async () => {
    const { code, stdout } = await run([
      "artifact-delete",
      "--project",
      "DSP",
      "--artifact",
      "rubric-tar-gz",
      "--version",
      "1",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Deleted version 1 of rubric.tar.gz (dispatch://DSP/artifact/rubric-tar-gz).\n" +
        "Nothing links to this file.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/projects/DSP/artifacts/rubric-tar-gz",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true",
      "GET /api/v1/artifacts/rubric-6/references",
      "DELETE /api/v1/artifacts/rubric-6/versions/1",
    ]);
  });

  test("a second delete of a deleted whole file prints who deleted it and when and exits 0", async () => {
    deletedBefore("tarball-4");

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "slot-replay.tar.gz",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "slot-replay.tar.gz was already deleted by session ses-other at 2026-11-29T08:00:00Z.\n" +
        "Nothing links to this file.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/issues/DSP-1/artifacts?include_deleted=true",
      "GET /api/v1/artifacts/tarball-4/references",
      "DELETE /api/v1/artifacts/tarball-4",
    ]);
  });

  test("a second delete of a deleted version prints who deleted it and when and exits 0", async () => {
    deletedBefore("tarball-4", 1);

    const { code, stdout } = await run([
      "artifact-delete",
      "--issue",
      "DSP-1",
      "--artifact",
      "slot-replay.tar.gz",
      "--version",
      "1",
    ]);

    expect(code, stdout).toBe(0);
    expect(stdout).toBe(
      "Version 1 of slot-replay.tar.gz was already deleted by session ses-other at 2026-11-29T08:00:00Z.\n" +
        "Nothing links to this file.\n"
    );
    expect(requests).toEqual([
      "GET /api/v1/issues/DSP-1",
      "GET /api/v1/artifacts/tarball-4/references",
      "DELETE /api/v1/artifacts/tarball-4/versions/1",
    ]);
  });

  test.each([
    [
      "the latest live version",
      ["artifact-delete", "--issue", "DSP-1", "--artifact", "slot-replay.tar.gz", "--version", "2"],
      "ARTIFACT_VERSION_LATEST: version 2 is the latest live version of slot-replay.tar.gz: upload a new version first, or delete the whole file",
    ],
    [
      "a document's version",
      ["artifact-delete", "--issue", "DSP-1", "--artifact", "design.md", "--version", "1"],
      "ARTIFACT_VERSION_DOCUMENT: design.md is a document: a document's versions cannot be deleted alone",
    ],
    [
      "a missing version",
      ["artifact-delete", "--issue", "DSP-1", "--artifact", "slot-replay.tar.gz", "--version", "9"],
      "VERSION_NOT_FOUND: slot-replay.tar.gz has no version 9",
    ],
    [
      "a conversation file",
      ["artifact-delete", "--issue", "DSP-1", "--artifact", "conv.bin"],
      "ARTIFACT_AGENT_OWNED: conv.bin belongs to an agent's conversation and cannot be deleted",
    ],
  ])("exits non-zero with Dispatch's refusal for %s", async (_what, argv, expected) => {
    const { code, stdout } = await run(argv);

    expect(code).not.toBe(0);
    expect(stdout).toContain(expected);
  });

  test("dispatch doc-read --version of a file's deleted version exits non-zero with the 410's words", async () => {
    deletedBefore("tarball-4", 1);

    const { code, stdout } = await run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      "slot-replay.tar.gz",
      "--version",
      "1",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(
      "ARTIFACT_DELETED: Version 1 of slot-replay.tar.gz was deleted by session ses-other at 2026-11-29T08:00:00Z."
    );
  });

  test("dispatch doc-read --version of an oversize image's deleted version still exits non-zero with 410", async () => {
    const { code, stdout } = await run([
      "doc-read",
      "--issue",
      "DSP-1",
      "--artifact",
      "huge.png",
      "--version",
      "1",
    ]);

    expect(code).not.toBe(0);
    expect(stdout).toContain(
      "ARTIFACT_DELETED: Version 1 of huge.png was deleted by session ses-other at 2026-11-29T08:00:00Z."
    );
  });
});
