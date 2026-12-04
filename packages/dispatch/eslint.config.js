import reactHooks from "eslint-plugin-react-hooks";
import sonarjs from "eslint-plugin-sonarjs";
import tseslint from "typescript-eslint";

/** The one rule every linted file takes, at SonarSource's default threshold. */
const complexity = { "sonarjs/cognitive-complexity": ["error", 15] };

/** Each source extension of the roots that take the complexity rule alone. */
const everySource = "{ts,tsx,mts,cts,js,jsx,mjs,cjs}";

// Each `files` glob is written twice: from the repository root, where `web/scripts/lint-eslint.ts`
// starts ESLint with `--config packages/dispatch/eslint.config.js`, and from `packages/dispatch`,
// where `bunx eslint` finds this file by itself.
export default [
  { linterOptions: { noInlineConfig: true, reportUnusedDisableDirectives: "error" } },
  {
    files: ["packages/dispatch/web/src/**/*.{ts,tsx}", "web/src/**/*.{ts,tsx}"],
    languageOptions: {
      parser: tseslint.parser,
      parserOptions: {
        projectService: {
          allowDefaultProject: ["web/src/features/margin/MentionComposer.margin.test.tsx"],
        },
        tsconfigRootDir: import.meta.dirname,
      },
    },
    plugins: {
      "react-hooks": reactHooks,
      "@typescript-eslint": tseslint.plugin,
      sonarjs,
    },
    rules: {
      ...reactHooks.configs.flat.recommended.rules,
      "react-hooks/rules-of-hooks": "off",
      "react-hooks/exhaustive-deps": "off",
      "react-hooks/incompatible-library": "off",
      "react-hooks/unsupported-syntax": "error",
      "@typescript-eslint/switch-exhaustiveness-check": "error",
      ...complexity,
    },
  },
  {
    files: [
      `packages/dispatch/e2e/**/*.${everySource}`,
      `e2e/**/*.${everySource}`,
      `packages/proof-editor/src/**/*.${everySource}`,
      `packages/proof-editor/tests/**/*.${everySource}`,
    ],
    languageOptions: { parser: tseslint.parser },
    plugins: { sonarjs },
    rules: complexity,
  },
];
