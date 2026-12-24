import { devices, type Project } from "@playwright/test";

import base from "./playwright.config";

const lab = /issue-page-lab\.e2e\.ts$/;

const loadProjects = [
  {
    metadata: { cpuRate: 2 },
    name: "chromium-load",
    retries: 0,
    testMatch: lab,
    use: { ...devices["Desktop Chrome"], trace: "off", viewport: { height: 900, width: 1440 } },
    workers: 1,
  },
  {
    metadata: { cpuRate: 4 },
    name: "iphone-load",
    retries: 0,
    testMatch: lab,
    use: {
      ...devices["iPhone 13"],
      browserName: "chromium" as const,
      trace: "off",
      viewport: { height: 844, width: 390 },
    },
    workers: 1,
  },
] satisfies Project[];

export default { ...base, projects: [...(base.projects ?? []), ...loadProjects] };
