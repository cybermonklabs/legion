import type { CodeToken } from "@legion/proof-editor";
import { createHighlighterCore, type HighlighterCore, type LanguageRegistration } from "shiki/core";
import { createJavaScriptRegexEngine } from "shiki/engine/javascript";
import { ONIGURUMA_LANGUAGES } from "./code-highlighting-languages";
import type { CodeLanguage } from "./code-languages";
import type { WorkerReply } from "./worker-queue";

export interface HighlightRequest {
  id: number;
  language: CodeLanguage;
  priorLanguages?: readonly CodeLanguage[] | undefined;
  text: string;
}

/** A token as the worker answers it: the `style` the editor and `colorCode` set, which writes
 *  `--code-light` and `--code-dark`, and those two colours apart, for a reader that sets them
 *  itself. */
export interface HighlightToken extends CodeToken {
  light: string;
  dark: string;
}

export type HighlightAnswer = { tokens: HighlightToken[] } | { error: string };
export type HighlightReply = WorkerReply<HighlightAnswer>;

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

const engines = new Map<"javascript" | "oniguruma", Promise<HighlighterCore>>();

function highlighter(language: CodeLanguage): Promise<HighlighterCore> {
  const name = ONIGURUMA_LANGUAGES.includes(language) ? "oniguruma" : "javascript";
  const existing = engines.get(name);
  if (existing !== undefined) return existing;
  const engine =
    name === "oniguruma"
      ? import("shiki/engine/oniguruma").then(({ createOnigurumaEngine }) =>
          createOnigurumaEngine(import("shiki/wasm"))
        )
      : createJavaScriptRegexEngine();
  const created = createHighlighterCore({
    engine,
    langs: [],
    themes: [
      import("shiki/themes/github-light-high-contrast.mjs"),
      import("shiki/themes/github-dark-default.mjs"),
    ],
  }).catch((error: unknown) => {
    engines.delete(name);
    throw error;
  });
  engines.set(name, created);
  return created;
}
const loading = new Map<CodeLanguage, Promise<void>>();
const registrations: LanguageRegistration[][] = [];
const nextRegistration = new WeakMap<HighlighterCore, number>();

function loadGrammar(language: CodeLanguage): Promise<void> {
  const existing = loading.get(language);
  if (existing !== undefined) return existing;
  const started = grammars[language]()
    .then(({ default: grammar }) => {
      registrations.push(grammar);
    })
    .catch((error: unknown) => {
      loading.delete(language);
      throw error;
    });
  loading.set(language, started);
  return started;
}

function reply(answer: HighlightReply): void {
  self.postMessage(answer);
}

self.onmessage = async ({ data }: MessageEvent<HighlightRequest>) => {
  try {
    const highlighterReady = await highlighter(data.language);
    for (const language of data.priorLanguages ?? []) {
      await loadGrammar(language);
    }
    await loadGrammar(data.language);
    // TextMate grammars can include scopes registered by an earlier request,
    // even when that request used the other engine.
    let next = nextRegistration.get(highlighterReady) ?? 0;
    for (let grammar = registrations[next]; grammar !== undefined; grammar = registrations[next]) {
      highlighterReady.loadLanguageSync(grammar);
      nextRegistration.set(highlighterReady, ++next);
    }
    const themes = { light: "github-light-high-contrast", dark: "github-dark-default" } as const;
    // The JavaScript engine compiles regexes in the first line. Shiki does not
    // report partial tokens at its line cutoff, so rely on the whole-job limit.
    const tokenizeTimeLimit = ONIGURUMA_LANGUAGES.includes(data.language) ? 500 : 0;
    const lines = highlighterReady.codeToTokensWithThemes(data.text, {
      lang: data.language,
      themes,
      tokenizeTimeLimit,
    });
    const lightForeground = highlighterReady.getTheme(themes.light).fg;
    const darkForeground = highlighterReady.getTheme(themes.dark).fg;
    const tokens: HighlightToken[] = [];
    for (const line of lines) {
      for (const token of line) {
        if (token.content.length === 0) continue;
        const light = token.variants.light.color ?? lightForeground;
        const dark = token.variants.dark.color ?? darkForeground;
        tokens.push({
          dark,
          from: token.offset,
          light,
          to: token.offset + token.content.length,
          style: `--code-light:${light};--code-dark:${dark}`,
        });
      }
    }
    reply({ id: data.id, tokens });
  } catch (error) {
    reply({ id: data.id, error: String(error) });
  }
};

reply({ ready: true });
