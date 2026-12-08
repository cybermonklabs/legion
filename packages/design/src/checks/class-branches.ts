import { inputClasses } from "../theme/shell-classes";
import type { FunctionBranches } from "./class-strings";

/** Every labelled branch of the shared shell's class functions. */
export const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", inputClasses(true)],
    ["false", inputClasses(false)],
  ],
};
