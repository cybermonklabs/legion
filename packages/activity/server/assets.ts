import { join } from "node:path";
import { preloadReads, preloadScript } from "./preload";

// The build writes a Brotli and a gzip copy beside each script, stylesheet and SVG of 1 KiB or
// more (`precompressAssets` in vite.config.ts), as Dispatch's build does.
const encodings = [
  { name: "br", suffix: ".br" },
  { name: "gzip", suffix: ".gz" },
] as const;

/** The encodings that `accept` (an `Accept-Encoding` value) allows, in order of preference. */
function accepted(accept: string | null) {
  const allowed = new Set<string>();
  for (const part of (accept ?? "").split(",")) {
    const [name = "", ...parameters] = part.trim().toLowerCase().split(";");
    const quality = parameters.map((p) => p.trim()).find((p) => p.startsWith("q="));
    if (quality === undefined || Number(quality.slice(2)) > 0) allowed.add(name.trim());
  }
  return encodings.filter(({ name }) => allowed.has(name));
}

export function serveAssets(directory: string) {
  const index = Bun.file(join(directory, "index.html"));
  return async (path: string, request?: Request): Promise<Response> => {
    const segments = path.slice(1).split("/");
    if (segments.some((part) => !/^[a-zA-Z0-9_.-]*$/.test(part) || part === "." || part === "..")) {
      return new Response(null, { status: 404 });
    }
    const asset = segments[0] === "assets" || segments.some((part) => part.includes("."));
    const file = asset ? Bun.file(join(directory, ...segments)) : index;
    if (!(await file.exists())) return new Response(null, { status: 404 });
    const headers: Record<string, string> = {
      "Cache-Control":
        segments[0] === "assets" ? "private, max-age=31536000, immutable" : "no-cache",
      "X-Content-Type-Options": "nosniff",
      "Referrer-Policy": "no-referrer",
    };
    if (asset) {
      headers.Vary = "Accept-Encoding";
      for (const { name, suffix } of accepted(request?.headers.get("Accept-Encoding") ?? null)) {
        const encoded = Bun.file(join(directory, ...segments) + suffix);
        if (!(await encoded.exists())) continue;
        return new Response(encoded, {
          headers: { ...headers, "Content-Type": file.type, "Content-Encoding": name },
        });
      }
    } else if (request) {
      const reads = preloadReads(new URL(request.url));
      if (reads.length > 0) {
        // First in the head, before any stylesheet: a script after one waits for it to load.
        const html = (await file.text()).replace(
          /<head[^>]*>/i,
          (head) => head + preloadScript(reads)
        );
        return new Response(html, { headers: { ...headers, "Content-Type": file.type } });
      }
    }
    return new Response(file, { headers });
  };
}
