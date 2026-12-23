import { fileURLToPath } from "node:url";

import type { Listing } from "../configurations";
import { runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

export async function listing(
  from: string,
  configPath: string,
  environment: Record<string, string>,
  extra: readonly string[] = []
): Promise<Listing> {
  const { code, named, stderr, stdout } = await runBounded({
    argv: [
      "bunx",
      "playwright",
      "test",
      "--config",
      configPath,
      ...extra,
      "--list",
      "--reporter=json",
    ],
    bound: "listing",
    cwd: dispatchPackage,
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "", ...environment },
    from,
  });
  if (code !== 0) {
    throw new Error(`listing ${named} exited ${code}:\n${stderr}\n${stdout}`);
  }
  return JSON.parse(stdout) as Listing;
}

export function projectArguments(projects: readonly string[]): string[] {
  return projects.map((project) => `--project=${project}`);
}

export function playwrightArgv(...rest: readonly string[]): readonly string[] {
  return [
    "/usr/local/bin/bun",
    "node_modules/.bun/playwright@1.64.1/node_modules/playwright/cli.js",
    "test",
    "--config",
    "e2e/playwright.config.ts",
    ...rest,
  ];
}

export function retained<T>(promise: Promise<T>): Promise<T> {
  promise.catch(() => {});
  return promise;
}
