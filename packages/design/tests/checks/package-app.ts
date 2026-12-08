import { join } from "node:path";
import { DESIGN_ROOT, DESIGN_SOURCE, type DesignApp } from "../../src/checks/design-app";
import { inputClasses } from "../../src/theme/shell-classes";
export const packageApp: DesignApp = {
  sourceRoots: [DESIGN_SOURCE],
  stylesheet: join(DESIGN_ROOT, "css/theme.css"),
  assetRoots: [],
  classModules: [],
  builtDir: join(DESIGN_ROOT, "dist"),
  functionBranches: [
    {
      inputClasses: [
        ["true", inputClasses(true)],
        ["false", inputClasses(false)],
      ],
    },
  ],
  exemptions: {
    controlRoots: [],
    textIdentifiers: ["checkboxAccent", "disclosureButtonText"],
    pairs: ["errorCodeBlockText|errorCodeBlockBg"],
  },
  minimums: {},
  local: [],
};
