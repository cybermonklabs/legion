import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

function object(entries: [string, string][]): string {
  if (entries.length === 0) return "{}";
  return `{\n${entries.map(([key, raw]) => `  ${JSON.stringify(key)}: ${raw.replace(/\n/g, "\n  ")}`).join(",\n")}\n}`;
}

function ordered(entries: [string, string][]): [string, string][] {
  return entries.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}

// Matches internal/dispatch/openapifiles. Keep raw entry values: JSON.stringify would move
// numeric response codes before the emitter's default response, changing its bytes.
export function openAPISource(path: string, onRead?: (file: string) => void): string {
  const directory = path.replace(/\.json$/, "");
  const metadataFile = join(directory, "metadata.json");
  const metadata = JSON.parse(readFileSync(metadataFile, "utf8"));
  onRead?.(metadataFile);
  const paths: [string, string][] = [];
  const components: Record<string, [string, string][]> = Object.fromEntries(
    Object.keys(metadata.components).map((section) => [section, []])
  );
  for (const entry of readdirSync(directory, { recursive: true, withFileTypes: true })) {
    if (entry.isDirectory()) continue;
    const file = join(entry.parentPath, entry.name);
    const relative = file.slice(directory.length + 1).split("/");
    if (relative.length === 1 && relative[0] === "metadata.json") continue;
    if (!entry.name.endsWith(".json")) throw new Error(`unexpected OpenAPI entry ${file}`);
    const key = decodeURIComponent(entry.name.slice(0, -5));
    const raw = readFileSync(file, "utf8").trimEnd();
    onRead?.(file);
    // Refuse malformed entries before an aggregate replaces a previously usable file.
    JSON.parse(raw);
    if (relative.length === 2 && relative[0] === "paths") {
      paths.push([key, raw]);
    } else if (relative.length === 3 && relative[0] === "components") {
      const section = decodeURIComponent(relative[1] ?? "");
      const members = components[section];
      if (!members) throw new Error(`unknown component section ${section}`);
      members.push([key, raw]);
    } else {
      throw new Error(`unexpected OpenAPI entry ${file}`);
    }
  }
  const source = object([
    ["openapi", JSON.stringify(metadata.openapi)],
    ["info", JSON.stringify(metadata.info, null, 2)],
    ["paths", object(ordered(paths))],
    [
      "components",
      object(
        ordered(Object.entries(components).map(([key, entries]) => [key, object(ordered(entries))]))
      ),
    ],
  ]);
  // Go's json.Encoder escapes HTML and JavaScript line separators.
  return `${source.replace(/[<>&\u2028\u2029]/g, (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`)}\n`;
}

export async function assembleOpenAPI(
  path: string,
  onRead?: (file: string) => void,
  outputPath = path
): Promise<Record<string, unknown>> {
  const rendered = openAPISource(path, onRead);
  const output = Bun.file(outputPath);
  if (!(await output.exists()) || (await output.text()) !== rendered)
    await Bun.write(output, rendered);
  return JSON.parse(rendered);
}
