import { expect, test } from "bun:test";
import { bundledLanguages } from "shiki";
import { createHighlighterCore, type HighlighterCore } from "shiki/core";
import { createJavaScriptRegexEngine } from "shiki/engine/javascript";
import { createOnigurumaEngine } from "shiki/engine/oniguruma";
import { ONIGURUMA_LANGUAGES } from "./code-highlighting-languages";
import type { CodeLanguage } from "./code-languages";

const corpus = {
  lean4: true,
  c: true,
  cpp: true,
  rust: true,
  go: true,
  python: true,
  typescript: true,
  javascript: true,
  json: true,
  yaml: true,
  toml: true,
  bash: true,
  diff: true,
  sql: true,
  markdown: true,
  coq: true,
} satisfies Record<CodeLanguage, true>;
const themes = ["github-light-high-contrast", "github-dark-default"] as const;
const themeInputs = [
  import("shiki/themes/github-light-high-contrast.mjs"),
  import("shiki/themes/github-dark-default.mjs"),
];

for (const language of Object.keys(corpus) as CodeLanguage[]) {
  test(`${language} selects an engine that preserves its tokens`, async () => {
    const text = await Bun.file(
      new URL(`./__fixtures__/code/${language}.txt`, import.meta.url)
    ).text();
    expect(text.trimEnd().split("\n").length).toBeGreaterThanOrEqual(40);
    const { default: grammar } = await bundledLanguages[language]();
    // Each comparison starts with the same cold grammar, regardless of the
    // order in which other tests loaded embedded languages into their engines.
    const [javascript, oniguruma] = await Promise.all([
      createHighlighterCore({
        engine: createJavaScriptRegexEngine(),
        langs: [structuredClone(grammar)],
        themes: themeInputs,
      }),
      createHighlighterCore({
        engine: createOnigurumaEngine(import("shiki/wasm")),
        langs: [structuredClone(grammar)],
        themes: themeInputs,
      }),
    ]);
    try {
      const tokens = (engine: HighlighterCore, theme: (typeof themes)[number]) =>
        engine
          // The corpus compares tokens, not whether a busy host hit the worker's 500 ms line limit.
          .codeToTokensBase(text, { lang: language, theme, tokenizeTimeLimit: 0 })
          .map((line) => line.map(({ content, color, fontStyle }) => [content, color, fontStyle]));
      const reference = themes.map((theme) => tokens(oniguruma, theme));
      // Both reference themes must actually highlight the fixture.
      for (const lines of reference)
        expect(new Set(lines.flat().map((token) => token[1])).size).toBeGreaterThan(1);
      const candidate = themes.map((theme) => tokens(javascript, theme));
      const fallback = ONIGURUMA_LANGUAGES.includes(language);
      expect(
        Bun.deepEquals(candidate, reference),
        `${language} token content, colour and font style`
      ).toBe(!fallback);
      if (process.env.SHIKI_THEME_CONTROL === "1") {
        const selected = fallback ? oniguruma : javascript;
        expect(
          Bun.deepEquals(
            themes.map(() => tokens(selected, themes[1])),
            reference
          )
        ).toBe(true);
      }
    } finally {
      javascript.dispose();
      oniguruma.dispose();
    }
  });
}
