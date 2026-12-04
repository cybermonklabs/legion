// Job: List the two captured artifact dry-run titles from one loop, without running their browser stack.
import { test } from "@playwright/test";

for (const name of ["new", "held"]) {
  const combination = `text past the bytes one document holds: --content-file - (stdin), no --force, over a ${name} name`;
  test(combination, () => {});
}
