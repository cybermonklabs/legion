/** The Playwright config of the rows that draw a surface on this tree's dashboard beside the
 *  dashboard built at the merge base (e2e/README.md, "The main-bundle rows"). No CI lane builds
 *  that dashboard, so their files are named `*.main-bundle.ts`, which the `testMatch` of
 *  e2e/playwright.config.ts does not take, and only this config lists them. It is that config with
 *  its one-process `chromium` and `iphone` projects alone, so a row runs on the stack, the global
 *  setup and the projects a row of that config runs on. */
import { defineConfig } from "@playwright/test";

import sharedConfig from "./playwright.config";

const projects = ["chromium", "iphone"].map((name) => {
  const project = sharedConfig.projects?.find((candidate) => candidate.name === name);
  if (project === undefined) {
    throw new Error(
      `e2e/playwright.config.ts declares no project named ${name}, and the main-bundle rows run ` +
        "in its one-process chromium and iphone projects"
    );
  }
  return project;
});

export default defineConfig({ ...sharedConfig, projects, testMatch: /\.main-bundle\.ts$/ });
