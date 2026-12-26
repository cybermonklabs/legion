import type { CodeLanguage } from "./code-languages";

// Deeply nested constructs in these grammars lose tokens under the JavaScript engine.
export const ONIGURUMA_LANGUAGES: readonly CodeLanguage[] = ["cpp", "go", "markdown"];
