import { COMMIT_ID_PATTERN } from "@legion/contracts";
import { dispatchPathSegments, matchesDispatchPath } from "./dispatch-route-path";
import { rawIssueFacts, rawWriteReceiptRoute } from "./raw-write-receipt";
import { printable } from "./runner-log";
import { canonicalReportUUID } from "./workflow-report-facts";

export function dispatchReadBack(path: string): string {
  return `dispatch api --path "${path.replace(/["\\$`]/g, "\\$&")}"`;
}

export function resultReadBack(project: string, commit: string, check: string): string | undefined {
  if (COMMIT_ID_PATTERN.exec(commit)?.[0] !== commit) return undefined;
  const query = new URLSearchParams({ commit, check });
  return dispatchReadBack(`/api/v1/projects/${encodeURIComponent(project)}/results?${query}`);
}

export function rawWriteReadBack(
  args: Readonly<Record<string, unknown>>,
  artifact?: string
): string {
  const { method, path } = args;
  if (typeof method !== "string" || typeof path !== "string") return "";
  let target: URL;
  try {
    target = new URL(path, "https://dispatch.invalid");
  } catch {
    return "";
  }
  const verb = method.toUpperCase();
  const segments = dispatchPathSegments(target.pathname);
  const route =
    verb === "POST" && segments !== undefined ? rawWriteReceiptRoute(segments) : undefined;
  if (route?.kind === "edit") {
    const id =
      artifact ??
      (route.directReference === undefined
        ? undefined
        : canonicalReportUUID(route.directReference));
    if (id !== undefined) {
      return `Read back with ${dispatchReadBack(`/api/v1/artifacts/${id}/text`)} before sending another edit.`;
    }
    const escaped = target.pathname.split("/");
    const text = [...escaped.slice(0, -1), "text"].join("/");
    const owner = route.directReference === undefined ? escaped.slice(0, -2).join("/") : undefined;
    return (
      `Read the current reference with ${dispatchReadBack(text)} before sending another edit.` +
      (owner === undefined
        ? ""
        : ` To locate the original document by UUID, use ${dispatchReadBack(owner)}.`)
    );
  }
  if (route?.kind === "issue") {
    const { body } = args;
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
    verb === "POST" &&
    segments !== undefined &&
    matchesDispatchPath(segments, ["api", "v1", "issues", null, "status-change"])
  ) {
    const read = dispatchReadBack(target.pathname.slice(0, target.pathname.lastIndexOf("/")));
    return `Read the issue with ${read} and check affected children before another status change.`;
  }
  return `Read the resource affected by ${printable(verb)} ${printable(target.pathname)} before retrying.`;
}
