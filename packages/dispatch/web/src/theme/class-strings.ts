import type { FunctionBranches } from "@legion/design/checks";

import * as classes from "./classes";
import * as shellClasses from "./shell-classes";

export const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", shellClasses.inputClasses(true)],
    ["false", shellClasses.inputClasses(false)],
  ],
};

export const DISPATCH_CLASS_MODULES = [
  [classes],
  [shellClasses, SHELL_CLASS_FUNCTION_BRANCHES],
] as const;
