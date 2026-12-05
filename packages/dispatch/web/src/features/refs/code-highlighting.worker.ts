import type { CodeToken } from "@legion/proof-editor";
import { createHighlighterCore, type HighlighterCore } from "shiki/core";
import { createOnigurumaEngine } from "shiki/engine/oniguruma";
import type { CodeLanguage } from "./code-languages";
import type { WorkerReply } from "./worker-queue";

export interface HighlightRequest {
  id: number;
  language: CodeLanguage;
  text: string;
}

export type HighlightAnswer = { tokens: CodeToken[] } | { error: string };
export type HighlightReply = WorkerReply<HighlightAnswer>;

// Explicit imports keep unrelated grammars out of the build. Dependencies embedded in a
// grammar (for example C in C++) load with that grammar, not with the first route.
const grammars = {
  lean4: () => import("shiki/langs/lean4.mjs"),
  c: () => import("shiki/langs/c.mjs"),
  cpp: () => import("shiki/langs/cpp.mjs"),
  rust: () => import("shiki/langs/rust.mjs"),
  go: () => import("shiki/langs/go.mjs"),
  python: () => import("shiki/langs/python.mjs"),
  typescript: () => import("shiki/langs/typescript.mjs"),
  javascript: () => import("shiki/langs/javascript.mjs"),
  json: () => import("shiki/langs/json.mjs"),
  yaml: () => import("shiki/langs/yaml.mjs"),
  toml: () => import("shiki/langs/toml.mjs"),
  bash: () => import("shiki/langs/bash.mjs"),
  diff: () => import("shiki/langs/diff.mjs"),
  sql: () => import("shiki/langs/sql.mjs"),
  markdown: () => import("shiki/langs/markdown.mjs"),
  coq: () => import("shiki/langs/coq.mjs"),
} satisfies Record<CodeLanguage, () => Promise<unknown>>;

let engine: Promise<HighlighterCore> | undefined;
function highlighter(): Promise<HighlighterCore> {
  engine ??= createHighlighterCore({
    engine: createOnigurumaEngine(import("shiki/wasm")),
    langs: [],
    themes: [
      import("shiki/themes/github-light-high-contrast.mjs"),
      import("shiki/themes/github-dark-default.mjs"),
    ],
  }).catch((error: unknown) => {
    engine = undefined;
    throw error;
  });
  return engine;
}
const loading = new Map<CodeLanguage, Promise<void>>();

function reply(answer: HighlightReply): void {
  self.postMessage(answer);
}

self.onmessage = async ({ data }: MessageEvent<HighlightRequest>) => {
  try {
    const highlighterReady = await highlighter();
    const load = grammars[data.language];
    let ready = loading.get(data.language);
    if (ready === undefined) {
      ready = load()
        .then((grammar) => highlighterReady.loadLanguage(grammar))
        .catch((error: unknown) => {
          loading.delete(data.language);
          throw error;
        });
      loading.set(data.language, ready);
    }
    await ready;
    const lines = highlighterReady.codeToTokensWithThemes(data.text, {
      lang: data.language,
      themes: { light: "github-light-high-contrast", dark: "github-dark-default" },
    });
    const tokens: CodeToken[] = [];
    for (const line of lines) {
      for (const token of line) {
        if (token.content.length === 0) continue;
        tokens.push({
          from: token.offset,
          to: token.offset + token.content.length,
          style: `--code-light:${token.variants.light.color ?? "#0e1116"};--code-dark:${token.variants.dark.color ?? "#e6edf3"}`,
        });
      }
    }
    reply({ id: data.id, tokens });
  } catch (error) {
    reply({ id: data.id, error: String(error) });
  }
};

reply({ ready: true });
