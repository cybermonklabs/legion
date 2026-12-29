import { directEditId, rawIssueFacts, rawWriteKind } from "./raw-write-receipt";
import { printable } from "./runner-log";

export function dispatchReadBack(path: string): string {
  return `dispatch api --path "${path.replace(/["\\$`]/g, "\\$&")}"`;
}

export function resultReadBack(project: string, commit: string, check: string): string {
  const query = new URLSearchParams({ commit, check });
  return dispatchReadBack(`/api/v1/projects/${encodeURIComponent(project)}/results?${query}`);
}

export function rawWriteReadBack(
  args: Readonly<Record<string, unknown>>,
  artifact?: string
): string {
  const method = args["method"];
  const path = args["path"];
  if (typeof method !== "string" || typeof path !== "string") return "";
  let target: URL;
  try {
    target = new URL(path, "https://dispatch.invalid");
  } catch {
    return "";
  }
  const kind = rawWriteKind(method.toUpperCase(), target.pathname);
  if (kind === "edit") {
    const id = artifact ?? directEditId(target.pathname);
    if (id !== undefined) {
      return `Read back with ${dispatchReadBack(`/api/v1/artifacts/${id}/text`)} before sending another edit.`;
    }
    const text = target.pathname.replace(/\/edits$/, "/text");
    const owner = /^\/api\/v1\/(?:issues|projects)\/[^/]+\/artifacts/.exec(text)?.[0];
    return (
      `Read the current reference with ${dispatchReadBack(text)} before sending another edit.` +
      (owner === undefined
        ? ""
        : ` To locate the original document by UUID, use ${dispatchReadBack(owner)}.`)
    );
  }
  if (kind === "issue") {
    const body = args["body"];
    const facts = typeof body === "string" ? rawIssueFacts(body) : undefined;
    if (facts?.project) {
      const where = new URLSearchParams({ project: facts.project });
      const name = facts.title || facts.external;
      const which =
        name === ""
          ? "the attempted issue"
          : `the issue ${JSON.stringify(printable(name).slice(0, 160))}`;
      return `Look for ${which} with ${dispatchReadBack(`/api/v1/issues?${where}`)} before trying to create it again.`;
    }
  }
  if (
    method.toUpperCase() === "POST" &&
    /^\/api\/v1\/issues\/[^/]+\/status-change$/.test(target.pathname)
  ) {
    const read = dispatchReadBack(target.pathname.replace(/\/status-change$/, ""));
    return `Read the issue with ${read} and check affected children before another status change.`;
  }
  return `Read the resource affected by ${printable(method.toUpperCase())} ${printable(target.pathname)} before retrying.`;
}
