/** Builders for dashboard shell answers (build poll). */
import { defineBuilder } from "../answer";

export const dashboardBuilds = defineBuilder(
  {
    name: "dashboardBuilds",
    route: "/api/v1/dashboard/builds",
    method: "GET",
    status: 200,
  },
  {
    live: ["/assets/index-stub.js"],
    serving: "/assets/index-stub.js",
  }
);

/** Extracts the built SPA's entry chunk pathname (`/assets/...`) from a built `web/dist/index.html`,
 *  matching `stub-test.ts#readLoadedEntryChunk`'s `script[src^="/assets/"]` lookup (plan D6). */
export function entryChunkFromIndexHtml(html: string): string {
  const scriptPattern = /<script\b[^>]*\bsrc=(["'])(\/assets\/[^"']+)\1/i;
  const match = scriptPattern.exec(html);
  const src = match?.[2];
  if (src === undefined || src.length === 0) {
    throw new Error(
      'web/dist/index.html holds no <script src="/assets/..."> entry chunk for GET /api/v1/dashboard/builds'
    );
  }
  return new URL(src, "http://127.0.0.1").pathname;
}
