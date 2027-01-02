import { expect, test } from "bun:test";
import { bundledLanguages } from "shiki";
import { createHighlighterCore, type HighlighterCore } from "shiki/core";
import { createJavaScriptRegexEngine } from "shiki/engine/javascript";
import { createOnigurumaEngine } from "shiki/engine/oniguruma";
import type { HighlightReply, HighlightRequest } from "./code-highlighting.worker";
import { ONIGURUMA_LANGUAGES } from "./code-highlighting-languages";
import { type CodeLanguage, fileLanguage } from "./code-languages";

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

test("a .tsx file's language reads TSX as the grammar of TSX does", async () => {
  const text = await Bun.file(new URL("./__fixtures__/code/tsx.txt", import.meta.url)).text();
  const language = fileLanguage("web/App.tsx");
  if (language === undefined) throw new Error("no language for .tsx");
  const grammars = await Promise.all([bundledLanguages[language](), bundledLanguages.tsx()]);
  const [page, reference] = await Promise.all(
    [createJavaScriptRegexEngine(), createOnigurumaEngine(import("shiki/wasm"))].map(
      (engine, index) =>
        createHighlighterCore({
          engine,
          langs: [structuredClone(grammars[index].default)],
          themes: themeInputs,
        })
    )
  );
  try {
    expect(ONIGURUMA_LANGUAGES).not.toContain(language);
    for (const theme of themes) {
      const colours = (engine: HighlighterCore, lang: string) =>
        engine
          .codeToTokensBase(text, { lang, theme, tokenizeTimeLimit: 0 })
          .map((line) => line.map(({ content, color, fontStyle }) => [content, color, fontStyle]));
      expect(colours(page, language)).toEqual(colours(reference, "tsx"));
    }
  } finally {
    page.dispose();
    reference.dispose();
  }
});

test.each(["markdown", "javascript", "typescript", "restarted Markdown"] as const)(
  "the warmed worker preserves %s tokens",
  async (mode) => {
    const target = mode === "restarted Markdown" ? "markdown" : mode;
    let worker = new Worker(new URL("./code-highlighting.worker.ts", import.meta.url), {
      type: "module",
    });
    const reference = await createHighlighterCore({
      engine: createOnigurumaEngine(import("shiki/wasm")),
      langs: [],
      themes: themeInputs,
    });
    let id = 0;
    const highlight = (
      language: CodeLanguage,
      text: string,
      priorLanguages?: readonly CodeLanguage[]
    ) =>
      new Promise<Exclude<HighlightReply, { ready: true }>>((resolve) => {
        const request: HighlightRequest = {
          id: ++id,
          language,
          text,
          ...(priorLanguages === undefined ? {} : { priorLanguages }),
        };
        const answer = ({ data }: MessageEvent<HighlightReply>) => {
          if ("ready" in data || data.id !== request.id) return;
          worker.removeEventListener("message", answer);
          resolve(data);
        };
        worker.addEventListener("message", answer);
        worker.postMessage(request);
      });
    try {
      const examples = {
        python: 'def greet(name):\n    return f"hello {name}"',
        rust: "fn main() { let x = 1; }",
        sql: "SELECT 1 FROM example;",
        bash: 'printf "%s" "$HOME"',
      } as const;
      const languages = ["python", "rust", "sql", "bash"] as const;
      for (const language of languages) {
        await reference.loadLanguage((await bundledLanguages[language]()).default);
        expect(await highlight(language, examples[language])).toHaveProperty("tokens");
      }
      const text =
        target === "javascript"
          ? `const greet = (name) => \`hello \${name}\`;`
          : target === "typescript"
            ? `const greet = (name: string) => \`hello \${name}\`;`
            : Object.entries(examples)
                .map(([language, code]) => `\`\`\`${language}\n${code}\n\`\`\``)
                .join("\n\n");
      await reference.loadLanguage((await bundledLanguages[target]()).default);
      const referenceThemes = { light: themes[0], dark: themes[1] };
      const light = reference.getTheme(themes[0]).fg;
      const dark = reference.getTheme(themes[1]).fg;
      const tokens = reference
        .codeToTokensWithThemes(text, {
          lang: target,
          themes: referenceThemes,
          tokenizeTimeLimit: 0,
        })
        .flatMap((line) =>
          line
            .filter((token) => token.content.length > 0)
            .map((token) => ({
              from: token.offset,
              to: token.offset + token.content.length,
              style: `--code-light:${token.variants.light.color ?? light};--code-dark:${token.variants.dark.color ?? dark}`,
            }))
        );
      if (mode === "restarted Markdown") {
        worker.terminate();
        worker = new Worker(new URL("./code-highlighting.worker.ts", import.meta.url), {
          type: "module",
        });
      }
      expect(
        await highlight(target, text, mode === "restarted Markdown" ? languages : undefined)
      ).toMatchObject({ tokens });
    } finally {
      worker.terminate();
      reference.dispose();
    }
  }
);
