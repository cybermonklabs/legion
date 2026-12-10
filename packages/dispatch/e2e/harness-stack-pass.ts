/** Selection and signing for the inherited-rank row's additional real Dispatch process. */
import { createHmac } from "node:crypto";
import { fileURLToPath } from "node:url";

import { valuesTakenAt } from "./playwright-argv";

export const stackPassSharedInput = "DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY";
const spec = fileURLToPath(new URL("./issues-list-inherited-rank.e2e.ts", import.meta.url));

/** A full suite can reach the bridge. A file-only run must actually select its spec.
 *  Option values are not file filters. Playwright's parser makes every token after an untaken
 *  `--` a filter too, then drops as many filters from the end as there are tokens after its
 *  first `--`, even when an option consumed that separator as a value
 *  (`e2e/configurations.ts`, clockFileOnCommandLine). */
export function stackPassSelected(options: {
  readonly argv: readonly string[];
  readonly env: NodeJS.ProcessEnv;
  readonly projects: readonly string[];
  readonly processes: number;
  readonly signIn: "dev" | "oidc";
}): boolean {
  const { argv, env, projects, processes, signIn } = options;
  if (
    env.PLAYWRIGHT_BASE_URL ||
    env.DISPATCH_E2E_REUSE_SERVERS === "1" ||
    processes !== 1 ||
    signIn !== "dev" ||
    !projects.includes("chromium")
  )
    return false;
  const command = argv.indexOf("test");
  if (command === -1) return false;
  const filters: string[] = [];
  for (let index = command + 1; index < argv.length; index += 1) {
    const word = argv[index] ?? "";
    if (word === "--") {
      filters.push(...argv.slice(index + 1));
      break;
    }
    const values = valuesTakenAt(argv, index);
    if (values > 0) {
      index += values;
      continue;
    }
    if (!word.startsWith("-")) filters.push(word);
  }
  const separator = argv.indexOf("--");
  const selected =
    separator === -1 ? filters : filters.slice(0, filters.length - (argv.length - separator - 1));
  return (
    selected.length === 0 ||
    selected.some((filter) => {
      const file = /^(.*?):(\d+):?(\d+)?$/.exec(filter)?.[1] ?? filter;
      const literal = /^\/(.*)\/([gi]*)$/.exec(file);
      const pattern = literal ? new RegExp(literal[1], literal[2]) : new RegExp(file, "gi");
      return pattern.test(spec);
    })
  );
}

/** Match cmd/dispatch/startup_auth.go's devSignInSharedSigningKey exactly.
 *  The header-auth child receives this derived key, never the shared input. */
export function stackPassSigningKey(shared: string): string {
  return createHmac("sha256", shared).update("dispatch dev sign-in", "utf8").digest("base64url");
}
