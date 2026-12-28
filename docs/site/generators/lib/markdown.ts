import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

const REPO_ROOT = resolve(import.meta.dir, "../../../..");

export function inline(text: string, cell = false): string {
  return text
    .split(/(`[^`]*`)/)
    .map((part, index) => {
      if (index % 2 === 1) return cell ? part.replaceAll("|", "\\|") : part;
      return part
        .replace(/[\\*_[\]<>|#~&]/g, "\\$&")
        .replace(/^(\s*)([-+=])/gm, "$1\\$2")
        .replace(/^(\s*\d+)([.)])/gm, "$1\\$2");
    })
    .join("");
}

export function fence(text: string): string {
  const longest = Math.max(0, ...[...text.matchAll(/`+/g)].map((match) => match[0].length));
  return "`".repeat(Math.max(3, longest + 1));
}

interface Page {
  path: string;
  title: string;
  description: string;
  sources: readonly string[];
  body: () => string;
}

export function writePage({ path, title, description, sources, body }: Page): void {
  const generator = relative(REPO_ROOT, Bun.main);
  const [contentDir, ...extra] = process.argv.slice(2);
  if (contentDir === undefined || extra.length > 0) {
    console.error(`usage: ${generator} <content dir>`);
    process.exit(2);
  }
  for (const source of sources) {
    if (!existsSync(join(REPO_ROOT, source))) {
      throw new Error(`${generator} names ${source} as a source, and that file does not exist`);
    }
  }
  const markdown = [
    "---",
    `title: ${JSON.stringify(title)}`,
    `description: ${JSON.stringify(description)}`,
    "editUrl: false",
    "---",
    "",
    `> Generated from ${sources.map((source) => `\`${source}\``).join(" and ")} by \`${generator}\`. Edit the source, not this page.`,
    "",
    body(),
  ].join("\n");
  const file = join(resolve(contentDir), path);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, markdown);
  console.log(`wrote ${file}`);
}
