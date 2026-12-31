import type { QueryKey } from "@tanstack/react-query";

import type { KeptWrite, WriteLabelSource } from "./write-storage";

const ASK_LABELS = [
  { prefix: "Reply on “", fallback: "Reply", subject: "reply:", route: "comments" },
  {
    prefix: "Question back on “",
    fallback: "Question back",
    subject: "clarification:",
    route: "comments",
  },
  { prefix: "Answer to “", fallback: "Answer", subject: "answer:", route: "answer" },
  { prefix: "Decline of “", fallback: "Decline", subject: "decline:", route: "decline" },
  { prefix: "Rewrite of “", fallback: "Rewrite", route: "rewrites" },
] as const;

const DOCUMENT_LABELS = [
  { prefix: "New version of ", fallback: "Create version", route: "versions" },
  { prefix: "Rebuild of ", fallback: "Rebuild", route: "rebuild" },
] as const;

function idAfter(subject: string | undefined, prefix: string | undefined): string | undefined {
  return prefix !== undefined && subject?.startsWith(prefix)
    ? subject.slice(prefix.length) || undefined
    : undefined;
}

function stringField(value: unknown, field: string): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const item: unknown = Reflect.get(value, field);
  return typeof item === "string" && item !== "" ? item : undefined;
}

function decodeId(id: string | undefined): string | undefined {
  if (id === undefined) return undefined;
  try {
    return decodeURIComponent(id);
  } catch {
    return undefined;
  }
}

function askCommentOwner(request: KeptWrite["request"]): QueryKey | undefined {
  if (request?.method !== "POST" || typeof request.path !== "string") return undefined;
  const [, owner, encoded] =
    /^\/api\/v1\/(issues|artifacts)\/([^/]+)\/comments$/.exec(request.path) ?? [];
  const id = decodeId(encoded);
  return id === undefined ? undefined : [owner === "issues" ? "issue" : "artifact", id];
}

function askIdInRequest(request: KeptWrite["request"], route: string): string | undefined {
  if (request?.method !== "POST" || typeof request.path !== "string") return undefined;
  if (route === "comments") {
    return "body" in request && askCommentOwner(request) !== undefined
      ? stringField(request.body, "ask_id")
      : undefined;
  }
  const [, id, endpoint] = /^\/api\/v1\/asks\/([^/]+)\/([^/]+)$/.exec(request.path) ?? [];
  return endpoint === route || (route === "rewrites" && endpoint === "instructed-rewrites")
    ? decodeId(id)
    : undefined;
}

export function keptWriteLabel({
  issue,
  label,
  labelSource,
  request,
  subject,
}: KeptWrite): WriteLabelSource | undefined {
  const ask = ASK_LABELS.find(({ prefix }) => label.startsWith(prefix) && label.endsWith("”"));
  if (ask !== undefined) {
    const id =
      idAfter(subject, "subject" in ask ? ask.subject : undefined) ??
      askIdInRequest(request, ask.route);
    const fallback = labelSource?.fallback ?? ask.fallback;
    if (id === undefined) return labelSource ?? { fallback, reads: [] };
    const reads = labelSource?.reads ?? [["ask-thread", id]];
    const commentOwner = ask.route === "comments" ? askCommentOwner(request) : undefined;
    const owner = commentOwner ?? (issue == null ? undefined : ["issue", issue]);
    if (
      owner === undefined ||
      reads.length === 0 ||
      reads.some((key) => key.length === 2 && key[0] === owner[0] && key[1] === owner[1])
    ) {
      return { fallback, reads };
    }
    return { fallback, reads: [...reads, owner] };
  }
  if (labelSource !== undefined) return labelSource;
  if (idAfter(subject, "approval:") !== undefined && label.startsWith("Approval of ")) {
    return { fallback: "Approve", reads: [] };
  }
  const documentWrite = DOCUMENT_LABELS.find(({ prefix }) => label.startsWith(prefix));
  if (documentWrite !== undefined) {
    const path = request?.method === "POST" ? request.path : undefined;
    const [, encoded, route] = /^\/api\/v1\/artifacts\/([^/]+)\/([^/]+)$/.exec(path ?? "") ?? [];
    const fromRequest = route === documentWrite.route ? decodeId(encoded) : undefined;
    const artifact = fromRequest ?? idAfter(subject, "artifact:");
    return {
      fallback: documentWrite.fallback,
      reads: artifact === undefined ? [] : [["artifact", artifact]],
    };
  }
  const artifactAction =
    request?.method === "DELETE" && label.startsWith("Delete ")
      ? "Delete"
      : request?.method === "PATCH" && label.startsWith("Rename ") && label.includes(" to ")
        ? "Rename"
        : undefined;
  if (artifactAction !== undefined && request !== null) {
    const path = request.path;
    const match = typeof path === "string" ? /^\/api\/v1\/artifacts\/([^/]+)$/.exec(path) : null;
    if (match !== null || path === undefined) {
      const id = decodeId(match?.[1]);
      return { fallback: artifactAction, reads: id === undefined ? [] : [["artifact", id]] };
    }
  }
  if (
    subject?.startsWith("change:") &&
    label.startsWith("Change ") &&
    request !== null &&
    "body" in request
  ) {
    const body = request.body;
    const anchor =
      typeof body === "object" && body !== null && "anchor" in body ? body.anchor : undefined;
    const id = stringField(anchor, "artifact");
    if (id !== undefined) {
      const reads =
        issue == null
          ? [["artifact", id]]
          : [
              ["artifact", id],
              ["decisions", issue],
            ];
      return { fallback: "Change", reads };
    }
  }
  if (
    issue != null &&
    request?.method === "POST" &&
    request.path === undefined &&
    label.startsWith("Keep ")
  ) {
    return { fallback: "Keep", reads: [] };
  }
  return undefined;
}
