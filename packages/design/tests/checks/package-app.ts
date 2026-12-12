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
  headerCards: [],
  exemptions: {
    controlRoots: [],
    // checkboxAccent sets accent-color, not text. disclosureButtonText uses TEXT_DISABLED's
    // WCAG-exempt resting shade for a non-active control (SC 1.4.11).
    textIdentifiers: ["checkboxAccent", "disclosureButtonText"],
    // The asymmetric error-code-block pair reuses primary text on surface in light and danger
    // callout text in dark, so it needs no third contrast registration.
    pairs: ["errorCodeBlockText|errorCodeBlockBg"],
  },
  minimums: {},
  local: [],
};
