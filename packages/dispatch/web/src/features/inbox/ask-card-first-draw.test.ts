import { expect, test } from "bun:test";
import { existsSync, readFileSync, statSync } from "node:fs";
import { dirname, relative, resolve } from "node:path";

const STATEMENT = /^(import|export)\s+(?:([^;]*?)\s*from\s*)?["']([^"']+)["']/gm;

function runtimeSpecifiers(source: string): string[] {
  return [...source.matchAll(STATEMENT)].flatMap(([, verb, clause = "", specifier = ""]) => {
    if (/^type\s/.test(clause)) return [];
    const named = /^\{([^}]*)\}$/.exec(clause.trim());
    const names = named?.[1]
      ?.split(",")
      .map((name) => name.trim())
      .filter((name) => name !== "");
    if (
      names !== undefined &&
      names.length > 0 &&
      names.every((name) => name.startsWith("type "))
    ) {
      return [];
    }
    if (verb === "export" && clause === "") return [];
    return [specifier];
  });
}
const webSource = resolve(import.meta.dir, "../..");

function sourceFile(from: string, specifier: string): string | undefined {
  if (!specifier.startsWith(".")) return undefined;
  const base = resolve(dirname(from), specifier);
  return [`${base}.ts`, `${base}.tsx`, `${base}/index.ts`, `${base}/index.tsx`].find(
    (candidate) => existsSync(candidate) && statSync(candidate).isFile()
  );
}

function staticallyLoaded(entry: string): string[] {
  const seen = new Set<string>();
  const waiting = [entry];
  for (let file = waiting.pop(); file !== undefined; file = waiting.pop()) {
    if (seen.has(file)) continue;
    seen.add(file);
    for (const specifier of runtimeSpecifiers(readFileSync(file, "utf8"))) {
      const next = sourceFile(file, specifier);
      if (next !== undefined) waiting.push(next);
    }
  }
  return [...seen].map((file) => relative(webSource, file));
}

test("a question card loads no code of the Inbox's head or of a thread's replies before it draws", () => {
  const loaded = staticallyLoaded(resolve(import.meta.dir, "AskCard.tsx"));
  expect(loaded).toContain("features/ask-body/AskBody.tsx");
  expect(loaded).toContain("features/inbox/ask-thread-part.tsx");
  for (const part of [
    "features/inbox/AskCardHeadFrame.tsx",
    "features/inbox/AskFrameHead.tsx",
    "features/inbox/head-parts.tsx",
    "features/inbox/head-more.tsx",
    "features/inbox/pane-card-column.tsx",
    "features/inbox/pane-item-nav.tsx",
    "features/inbox/useAskSnooze.tsx",
    "features/inbox/AskThread.tsx",
    "features/inbox/AskThreadDisclosure.tsx",
    "features/inbox/quote-recovery-place.tsx",
  ]) {
    expect(loaded).not.toContain(part);
  }
});
