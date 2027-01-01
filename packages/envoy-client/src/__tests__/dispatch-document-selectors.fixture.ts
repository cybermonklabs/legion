import { expect } from "bun:test";
import {
  DISPATCH_AS_OF_HEADER,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { artifactBody, askBody, commentBody } from "./dispatch-command-surface-responses";
import {
  classifyArtifactRequest,
  projectDocumentPage,
  serveFixtureRequest,
} from "./dispatch-document-request";
import { executeDispatchTool } from "./whoami-stand-in";

export const url = "http://dispatch.test";
export const credential = bearerCredential("secret");
const config = { url, credential, enabled: true };
export const id = "45679a5e-8008-4fd4-b47a-3c4068255d29";
export const alias = "ca24f538-8c7e-4185-9936-a92b52c92959";
export const third = "385459b6-f9bf-41a3-9de7-2a007072fc7a";
export const quote = "Shared passage.";
export const cut = "2026-12-13T12:00:00Z";
const block = { id: "line-1", type: "paragraph", from: 0, to: quote.length, token: "t" };

export interface Row {
  readonly owner: string;
  readonly state: "live" | "marked" | "retired";
  readonly id: string;
  readonly primary?: boolean;
  readonly slug: string;
  readonly name: string;
}

export interface DocumentSelectorFixture {
  fetchImpl: typeof fetch;
  metadata: string[];
  payloads: string[];
  writes: { path: string; document?: string | undefined }[];
  questions: string[];
  replies: unknown[];
  anchors: unknown[];
}

export function fixture(
  rows: readonly Row[],
  failure?: (path: string) => Response | undefined,
  itemParent: string | null = id
): DocumentSelectorFixture {
  const metadata: string[] = [];
  const payloads: string[] = [];
  const writes: DocumentSelectorFixture["writes"] = [];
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
    if (
      req.method === "POST" ||
      req.method === "DELETE" ||
      req.method === "PATCH" ||
      req.method === "PUT"
    ) {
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
      if (path === `/api/v2/asks/${third}/state`) {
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
      (itemChild && (itemPart === "asks" || itemPart === "comments" || itemPart === "reviews")) ||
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

export const context = { cwd: "/", env: {}, serverUrls: [url] };
export const run = (
  subject: DocumentSelectorFixture,
  tool: string,
  args: Record<string, unknown>
) =>
  executeDispatchTool({
    ...context,
    tool,
    args,
    config,
    host: "omp",
    fetchImpl: subject.fetchImpl,
  });

export const on = (owner: string) => (owner.includes("-") ? { issue: owner } : { project: owner });
export const ref = (owner: string, slug: string) => `dispatch://${owner}/artifact/${slug}`;

export function expectNoPayload(subject: DocumentSelectorFixture) {
  expect(subject.payloads).toEqual([]);
  expect(subject.writes).toEqual([]);
}
