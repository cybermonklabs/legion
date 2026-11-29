import { join } from "node:path";

type Fixture = { name: string; mime?: string; data?: string; uri?: string };
const [source, casesPath, output] = Bun.argv.slice(2);
const packages = join(source, "packages");
const mime = await Bun.file(join(packages, "utils/src/mime.ts")).text();
const loading = await Bun.file(join(packages, "tui/src/chat/image-loading.ts")).text();
const budget = await Bun.file(
  join(packages, "coding-agent/src/session/provider-image-budget.ts")
).text();
const uri = await Bun.file(join(packages, "ai/src/providers/openai-data-uri.ts")).text();
const lru = await Bun.file(join(packages, "utils/src/lru.ts")).text();
const typeGuards = await Bun.file(join(packages, "utils/src/type-guards.ts")).text();

// These functions have other imports in the monorepo. Copy their source text
// into one module so we can run it with the release binary and no install.
function excerpt(text: string, start: string, end: string) {
  const first = text.indexOf(start);
  const last = text.indexOf(end, first + start.length);
  if (first < 0 || last < 0) throw new Error(`Missing pinned source excerpt: ${start}`);
  return text.slice(first, last);
}
// OMP_IMAGE_PIN_NO_PIXEL_LIMIT=1 lifts Bun's default maxPixels from the pin's
// decode probe: the image differential check's third negative control.
const probe = excerpt(loading, "const DECODE_PROBE_EDGE_PX", "/** Converts an image to PNG");
const unlimited = probe.replaceAll(
  "new Bun.Image(bytes)",
  "new Bun.Image(bytes, { maxPixels: Number.MAX_SAFE_INTEGER })"
);
if (unlimited === probe) throw new Error("Missing the pinned decode probe's Bun.Image call");
const module = [
  excerpt(
    mime,
    "export const IMAGE_METADATA_HEADER_BYTES",
    "export function readImageMetadataSync"
  ),
  process.env.OMP_IMAGE_PIN_NO_PIXEL_LIMIT === "1" ? unlimited : probe,
  uri,
  lru,
  typeGuards,
  // No fixture supplies a remote ImageContent URL. Fail if one ever does,
  // rather than silently implementing different remote URL policy.
  'function supportsRemoteImageUrls() { throw new Error("fixture unexpectedly reached remote URL policy"); }',
  budget.slice(budget.indexOf("const IMAGE_DECODE_CACHE_MAX_ENTRIES")),
].join("\n");
// The module is assembled from the checked-out pin, not from an installed package.
const { dropUnreadableContextImages } = await import(
  `data:text/typescript;base64,${Buffer.from(module).toString("base64")}`
);
const cases: Fixture[] = await Bun.file(casesPath).json();
const results: Record<string, string> = {};
for (const row of cases) {
  const message =
    row.uri === undefined
      ? { role: "user", content: [{ type: "image", mimeType: row.mime, data: row.data }] }
      : {
          role: "user",
          providerPayload: {
            type: "openaiResponsesHistory",
            items: [{ type: "input_image", image_url: row.uri }],
          },
        };
  const {
    messages: [rewritten],
  } = await dropUnreadableContextImages({ messages: [message] }, { api: "openai-responses" });
  const part = row.uri === undefined ? rewritten.content[0] : rewritten.providerPayload.items[0];
  results[row.name] = part.text ?? "";
  if (row.name.endsWith("-pixels-at") || row.name.includes("-budget-")) Bun.gc(true);
}
await Bun.write(output, JSON.stringify(results));
