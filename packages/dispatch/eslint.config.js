import reactHooks from "eslint-plugin-react-hooks";
import tseslint from "typescript-eslint";

export default [
  { linterOptions: { noInlineConfig: true } },
  {
    files: ["**/web/src/**/*.{ts,tsx}"],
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
      "@typescript-eslint/consistent-type-assertions": ["error", { assertionStyle: "as" }],
      "no-warning-comments": ["error", { terms: ["$flowfixme"], location: "anywhere" }],
    },
  },
];
