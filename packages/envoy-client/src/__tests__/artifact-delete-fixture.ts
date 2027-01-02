import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { sessionDirectory } from "../dispatch-session-directory";
import { readResultsSince } from "../dispatch-session-state";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const TOKEN = fixtureSecret("dsp");
export const SESSION = "ses-1";
export const SPEC_ID = "00000000-0000-4000-8000-000000000001";
export const DESIGN_ID = "00000000-0000-4000-8000-000000000002";
export const RUNBOOK_ID = "00000000-0000-4000-8000-000000000003";
export const DELETED_AT = "2026-11-29T08:00:00Z";
export const DELETE_REFUSAL =
  "This document already has writing. document_delete is disabled for DSP.";
export const PRIMARY_REFUSAL = "The primary document cannot be removed.";
export const RESTORE_REFUSAL = "The document_delete flag does not enable restore for project DSP.";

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

const notFound = () =>
  Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 });

export class ArtifactDeleteFixture {
  documents: Document[] = [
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
  requests: string[] = [];
  readonly deleteKeys: (string | null)[] = [];
  refuseDeletedList = false;
  refuseLiveList = false;
  artifactReadRefusal: 400 | 404 | undefined;
  markedDeleteEnabled = false;
  beforeRestore: ((document: Document) => void) | undefined;
  readonly marksAtRestore: boolean[] = [];
  deleteAnswer: (() => Response) | undefined;
  afterDelete: (() => void) | undefined;
  private readonly stateDir: string;

  constructor(stateDir: string) {
    this.stateDir = stateDir;
    resetAdviceMemory();
  }

  private deletedAnswer(document: Document & { deleted: NonNullable<Document["deleted"]> }) {
    const next = this.markedDeleteEnabled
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

  private listed(owner: (document: Document) => boolean, includeDeleted: boolean) {
    return this.documents
      .filter((document) => owner(document) && (includeDeleted || document.deleted === undefined))
      .map(served);
  }

  private readonly stubDispatch = keyedLayer(this.respond.bind(this)) as typeof fetch;

  private async respond(input: string | URL | Request, init?: RequestInit): Promise<Response> {
    const request = new Request(input, init);
    const url = new URL(request.url);
    const { pathname } = url;
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    const query = url.searchParams.toString();
    this.requests.push(`${request.method} ${pathname}${query === "" ? "" : `?${query}`}`);
    const includeDeleted = url.searchParams.get("include_deleted") === "true";
    if (includeDeleted && this.refuseDeletedList) {
      return Response.json({ code: "BAD_REQUEST", error: "the list failed" }, { status: 400 });
    }
    if (!includeDeleted && this.refuseLiveList && pathname === "/api/v2/projects/DSP/artifacts") {
      return Response.json({ code: "UNAVAILABLE", error: "the list failed" }, { status: 503 });
    }
    const onIssue = (document: Document) => document.issue === "DSP-1";
    const onProject = (document: Document) => document.issue === null;
    if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
      return Response.json({
        key: "DSP-1",
        title: "Native workspace",
        status: "in_progress",
        primary_artifact_id: SPEC_ID,
        artifacts: this.listed(onIssue, false),
        open_asks: [],
      });
    }
    if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1/artifacts") {
      return Response.json(this.listed(onIssue, includeDeleted));
    }
    if (request.method === "GET" && pathname === "/api/v2/projects/DSP/artifacts") {
      const reference = url.searchParams.get("reference");
      const rows = this.listed(onProject, includeDeleted).filter(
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
      return Response.json(this.listed(onProject, includeDeleted));
    }
    const projectRoute = /^\/api\/v1\/projects\/DSP\/artifacts\/([^/]+)$/.exec(pathname);
    if (request.method === "GET" && projectRoute !== null) {
      const reference = decodeURIComponent(projectRoute[1] ?? "");
      const slugged = this.documents.find(
        (candidate) => onProject(candidate) && candidate.slug === reference
      );
      const named =
        slugged === undefined
          ? this.documents.filter(
              (candidate) => onProject(candidate) && candidate.name === reference
            )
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
        return this.deletedAnswer({ ...document, deleted: document.deleted });
      }
      return Response.json(served(document));
    }
    const byId = (
      request.method === "GET"
        ? /^\/api\/v1\/artifacts\/([^/]+)(\/text|\/asks|\/comments)?$/
        : /^\/api\/v2\/artifacts\/([^/]+)(\/restores)?$/
    ).exec(pathname);
    const document = this.documents.find((candidate) => candidate.id === byId?.[1]);
    if (byId !== null && document === undefined) return notFound();
    if (byId !== null && document !== undefined) {
      if (request.method === "GET" && (byId[2] === undefined || byId[2] === "/text")) {
        if (byId[2] === undefined) {
          if (this.artifactReadRefusal === 404) return notFound();
          if (this.artifactReadRefusal === 400) {
            return Response.json(
              { code: "BAD_REQUEST", error: "the read failed" },
              { status: 400 }
            );
          }
        }
        if (document.deleted !== undefined) {
          return this.deletedAnswer({ ...document, deleted: document.deleted });
        }
        return byId[2] === undefined
          ? Response.json(served(document))
          : Response.json({
              markdown: document.markdown ?? "",
              token: `text-of-${document.id}`,
              version: 1,
              unsettled: false,
              delete_count: document.deleteCount ?? 0,
              document_delete: this.markedDeleteEnabled,
            });
      }
      if (request.method === "GET" && (byId[2] === "/asks" || byId[2] === "/comments")) {
        return Response.json([]);
      }
      if (request.method === "DELETE" && byId[2] === undefined) {
        this.deleteKeys.push(request.headers.get("Idempotency-Key"));
        if (this.deleteAnswer !== undefined) return this.deleteAnswer();
        if (document.deleted !== undefined) return new Response(null, { status: 204 });
        if (document.primary || (!this.markedDeleteEnabled && document.markdown !== undefined)) {
          return Response.json(
            {
              code:
                document.primary && this.markedDeleteEnabled
                  ? "ARTIFACT_NOT_DELETABLE"
                  : "ARTIFACT_NOT_UNTOUCHED",
              error: document.primary ? PRIMARY_REFUSAL : DELETE_REFUSAL,
            },
            { status: 409 }
          );
        }
        if (this.markedDeleteEnabled) {
          document.deleted = { at: DELETED_AT, by: { kind: "session", id: SESSION } };
          document.deleteCount = (document.deleteCount ?? 0) + 1;
        } else {
          this.documents = this.documents.filter((candidate) => candidate.id !== document.id);
        }
        this.afterDelete?.();
        return new Response(null, { status: 204 });
      }
      if (request.method === "POST" && byId[2] === "/restores") {
        if (this.markedDeleteEnabled) {
          this.beforeRestore?.(document);
          this.marksAtRestore.push(document.deleted !== undefined);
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
  }

  async run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
    let stdout = "";
    const code = await runDispatchCli(
      argv,
      {
        HOME: this.stateDir,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: SESSION,
        DISPATCH_URL: "http://127.0.0.1:9",
        DISPATCH_TOKEN: TOKEN,
        DISPATCH_STATE_DIR: this.stateDir,
      },
      {
        stdout: (text) => {
          stdout += text;
        },
        stderr: (text) => {
          stdout += text;
        },
        readText: (path) => readFileSync(path, "utf-8"),
        cwd: this.stateDir,
        fetchImpl: this.stubDispatch,
      }
    );
    return { code, stdout };
  }

  lastOutcome() {
    const dir = sessionDirectory({ DISPATCH_STATE_DIR: this.stateDir }, SESSION);
    return readResultsSince(dir, 0, (problem) => {
      throw new Error(problem);
    }).entries.at(-1);
  }

  stored(id: string): Document {
    const document = this.documents.find((candidate) => candidate.id === id);
    if (document === undefined) throw new Error(`no document ${id}`);
    return document;
  }

  deletedBefore(id: string) {
    const document = this.stored(id);
    document.deleted = { at: DELETED_AT, by: { kind: "session", id: "ses-other" } };
    document.deleteCount = 1;
  }
}
