/**
 * The Dispatch link to an issue, or to one of its comments, asks or documents. It uses the
 * Dispatch web origin when that origin is an http or https URL, and a `dispatch://` link otherwise.
 * An empty object id, or one that is `.` or `..`, links the issue.
 */
export function dispatchLink(
  origin: string | undefined,
  key: string,
  kind?: "comment" | "ask" | "artifact",
  id?: string
) {
  const linkId = id && id !== "." && id !== ".." ? encodeURIComponent(id) : null;
  const object = kind && linkId ? { kind, id: linkId } : null;
  const url = origin === undefined ? null : URL.parse(origin);
  if (url?.protocol === "https:" || url?.protocol === "http:")
    return new URL(`/issues/${key}${object ? `/${object.kind}s/${object.id}` : ""}`, url).href;
  return `dispatch://${key}${object ? `/${object.kind}/${object.id}` : ""}`;
}
