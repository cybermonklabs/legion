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
