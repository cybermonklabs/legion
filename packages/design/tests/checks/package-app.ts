import { join } from "node:path";
import { SHELL_CLASS_FUNCTION_BRANCHES } from "../../src/checks/class-branches";
import { DESIGN_ROOT, DESIGN_SOURCE, type DesignApp } from "../../src/checks/design-app";
export const packageApp: DesignApp = {
  sourceRoots: [DESIGN_SOURCE],
  stylesheet: join(DESIGN_ROOT, "css/theme.css"),
  assetRoots: [],
  classModules: [],
  builtDir: join(DESIGN_ROOT, "dist"),
  functionBranches: [SHELL_CLASS_FUNCTION_BRANCHES],
  exemptions: {
    controlRoots: [],
    textIdentifiers: ["checkboxAccent", "disclosureButtonText"],
    pairs: ["errorCodeBlockText|errorCodeBlockBg"],
  },
  minimums: {},
  local: [],
};
