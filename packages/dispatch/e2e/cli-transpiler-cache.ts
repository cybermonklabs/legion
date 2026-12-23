import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

export const cliTranspilerCacheVariable = "DISPATCH_E2E_CLI_TRANSPILER_CACHE";

export function openCliTranspilerCache(env: NodeJS.ProcessEnv = process.env): () => void {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-e2e-cli-transpiler-"));
  const previous = env[cliTranspilerCacheVariable];
  env[cliTranspilerCacheVariable] = directory;
  return () => {
    if (env[cliTranspilerCacheVariable] === directory) {
      if (previous === undefined) delete env[cliTranspilerCacheVariable];
      else env[cliTranspilerCacheVariable] = previous;
    }
    rmSync(directory, { force: true, recursive: true });
  };
}

export function cliTranspilerCacheEnv(env: NodeJS.ProcessEnv = process.env): {
  readonly BUN_RUNTIME_TRANSPILER_CACHE_PATH?: string;
} {
  const directory = env[cliTranspilerCacheVariable];
  return directory ? { BUN_RUNTIME_TRANSPILER_CACHE_PATH: directory } : {};
}
