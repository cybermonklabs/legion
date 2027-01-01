import reactHooks from "eslint-plugin-react-hooks";
import tseslint from "typescript-eslint";

// ESLint runs only the rules Biome lacks: React's hook rules, the React Compiler's among them, and
// the switch rule, which needs type information. Biome holds every other rule, the hooks-at-top-level
// rule among them.
//
// Each `files` glob is written twice: from the repository root, where `web/scripts/lint-eslint.ts`
// starts ESLint with `--config packages/dispatch/eslint.config.js`, and from `packages/dispatch`,
// where `bunx eslint` finds this file by itself.
export default [
  { linterOptions: { noInlineConfig: true } },
  {
    files: ["packages/dispatch/web/src/**/*.{ts,tsx}", "web/src/**/*.{ts,tsx}"],
    languageOptions: {
      parser: tseslint.parser,
      parserOptions: {
        projectService: true,
        tsconfigRootDir: import.meta.dirname,
      },
    },
    plugins: {
      "react-hooks": reactHooks,
      "@typescript-eslint": tseslint.plugin,
    },
    rules: {
      ...reactHooks.configs.flat.recommended.rules,
      "react-hooks/rules-of-hooks": "off",
      "react-hooks/exhaustive-deps": "error",
      "react-hooks/incompatible-library": "off",
      "react-hooks/unsupported-syntax": "error",
      "@typescript-eslint/switch-exhaustiveness-check": "error",
    },
  },
];
