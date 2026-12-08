import { join } from "node:path";
import type { DesignApp } from "@legion/design/checks/design-app";
import { inputClasses } from "@legion/design/theme/shell-classes";

export const designApp: DesignApp = {
  sourceRoots: [join(import.meta.dir, "src")],
  stylesheet: join(import.meta.dir, "src/styles.css"),
  assetRoots: [],
  classModules: [],
  builtDir: join(import.meta.dir, "dist"),
  functionBranches: [
    {
      inputClasses: [
        ["true", inputClasses(true)],
        ["false", inputClasses(false)],
      ],
    },
  ],
  exemptions: {},
  // Two consumer TSX files must be read; registry/class floors cover the shared recipes,
  // not Dispatch's much larger source tree. The consumer declares no local colour recipes.
  minimums: {
    rawColors: 1,
    themeTokens: 1,
    controls: 1,
    components: 1,
    contrast: 20,
    backgrounds: 15,
    texts: 30,
    registeredPairs: 20,
    classes: 50,
  },
  local: [],
};
