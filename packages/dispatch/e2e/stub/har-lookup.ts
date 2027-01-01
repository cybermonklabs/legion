import type { Har, HarEntry, HarHeader } from "./recording";

export interface LookedUp {
  readonly headers: readonly HarHeader[];
  readonly isNavigationRequest: boolean;
  readonly method: string;
  readonly postData: Buffer | undefined;
  readonly url: string;
}

export type HarLookup =
  | { readonly action: "error"; readonly message: string }
  | {
      readonly action: "fulfill";
      readonly body: Buffer;
      readonly headers: readonly HarHeader[];
      readonly status: number;
    }
  | { readonly action: "noentry" }
  | { readonly action: "redirect"; readonly redirectURL: string };

const redirectStatus = [301, 302, 303, 307, 308];

function countMatchingHeaders(harHeaders: readonly HarHeader[], headers: readonly HarHeader[]) {
  const set = new Set(headers.map((h) => `${h.name.toLowerCase()}:${h.value}`));
  let matches = 0;
  for (const h of harHeaders) {
    if (set.has(`${h.name.toLowerCase()}:${h.value}`)) ++matches;
  }
  return matches;
}

function multipartBoundary(headers: readonly HarHeader[]): string | undefined {
  const contentType = headers.find((h) => h.name.toLowerCase() === "content-type");
  if (!contentType?.value.includes("multipart/form-data")) return undefined;
  return contentType.value.match(/boundary=(\S+)/)?.[1];
}

function contentOf(content: { readonly [key: string]: unknown }): Buffer {
  if (content._file !== undefined) {
    throw new Error(
      `this recording keeps a body in the file ${String(content._file)}, and a recording ` +
        "holds every body inline (e2e/stub/recording.ts's `normalise`)"
    );
  }
  const text = typeof content.text === "string" ? content.text : "";
  return Buffer.from(text, content.encoding === "base64" ? "base64" : "utf-8");
}

function findEntry(har: Har, request: LookedUp): HarEntry | undefined {
  let { method, url } = request;
  const visited = new Set<HarEntry>();
  while (true) {
    const entries: HarEntry[] = [];
    for (const candidate of har.log.entries) {
      if (candidate.request.url !== url || candidate.request.method !== method) continue;
      if (method === "POST" && request.postData && candidate.request.postData) {
        const buffer = contentOf(candidate.request.postData);
        if (!buffer.equals(request.postData)) {
          const boundary = multipartBoundary(request.headers);
          if (!boundary) continue;
          const candidateBoundary = multipartBoundary(candidate.request.headers);
          if (!candidateBoundary) continue;
          if (
            request.postData.toString().replaceAll(boundary, "") !==
            buffer.toString().replaceAll(candidateBoundary, "")
          ) {
            continue;
          }
        }
      }
      entries.push(candidate);
    }
    let entry = entries[0];
    if (entry === undefined) return undefined;
    if (entries.length > 1) {
      const list = entries.map((candidate) => ({
        candidate,
        matchingHeaders: countMatchingHeaders(candidate.request.headers, request.headers),
      }));
      list.sort((a, b) => b.matchingHeaders - a.matchingHeaders);
      entry = list[0]?.candidate ?? entry;
    }
    if (visited.has(entry)) throw new Error(`Found redirect cycle for ${url}`);
    visited.add(entry);
    const { status } = entry.response;
    const location = entry.response.headers.find((h) => h.name.toLowerCase() === "location");
    if (redirectStatus.includes(status) && location) {
      url = new URL(location.value, url).toString();
      if (
        ((status === 301 || status === 302) && method === "POST") ||
        (status === 303 && !["GET", "HEAD"].includes(method))
      ) {
        method = "GET";
      }
      continue;
    }
    return entry;
  }
}

export function harLookup(har: Har, request: LookedUp): HarLookup {
  let entry: HarEntry | undefined;
  try {
    entry = findEntry(har, request);
  } catch (error) {
    return { action: "error", message: `HAR error: ${(error as Error).message}` };
  }
  if (entry === undefined) return { action: "noentry" };
  if (entry.request.url !== request.url && request.isNavigationRequest) {
    return { action: "redirect", redirectURL: entry.request.url };
  }
  try {
    return {
      action: "fulfill",
      body: contentOf(entry.response.content),
      headers: entry.response.headers,
      status: entry.response.status,
    };
  } catch (error) {
    return { action: "error", message: (error as Error).message };
  }
}
