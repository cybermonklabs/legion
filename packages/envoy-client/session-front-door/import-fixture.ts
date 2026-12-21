import { expect } from "bun:test";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { timeLeft } from "@legion/test-fixtures/wait";

/** One file of an import manifest, as omp-session-import reads it. */
export type ImportFile = {
  path: string;
  file: string;
  mtimeMs: number;
  title?: string;
  titleSource?: "auto" | "user";
  titleUpdatedAt?: string;
};

/** The manifest omp-session-import reads on standard input. */
export type Manifest = { url: string; files: ImportFile[]; blobsDir?: string };

/** The importer's source entry, which a test runs when no packed command is named. */
export const importEntry = join(import.meta.dir, "import.ts");

/**
 * The importer's runner for a test file whose broker stand-ins give `podEnvironment`. It runs the
 * real entry (or the packed command `LEGION_TEST_OMP_SESSION_IMPORT` names) with `input`, a manifest
 * or raw text, on stdin. Without `brokerUrl` the child has no broker identity to trade.
 */
export function importRunner(
  podEnvironment: (brokerUrl: string) => Readonly<Record<string, string | undefined>>
) {
  return async function runImport(
    input: Manifest | string,
    brokerUrl: string | undefined,
    overrides: Readonly<Record<string, string>> = {}
  ) {
    const command = process.env.LEGION_TEST_OMP_SESSION_IMPORT;
    const child = Bun.spawn(command ? [command] : [process.execPath, importEntry], {
      env: {
        PATH: process.env.PATH ?? "",
        ...(brokerUrl === undefined ? {} : podEnvironment(brokerUrl)),
        ...bunCacheOff,
        AGENT_SECRETS_SESSION: "ses-import-test",
        ...overrides,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      // A real child must be stopped if it hangs; a fake clock cannot stop an OS process.
      signal: AbortSignal.timeout(timeLeft()),
    });
    child.stdin.write(typeof input === "string" ? input : JSON.stringify(input));
    child.stdin.end();
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    return { stdout, stderr, code };
  };
}

/** The import said it sent nothing: exit non-zero, `NOT_SENT` on stdout, no request at the door. */
export function expectNotSent(result: { stdout: string; code: number }, requests: number) {
  expect(requests).toBe(0);
  expect(result.code).not.toBe(0);
  expect(JSON.parse(result.stdout)).toEqual({
    code: "NOT_SENT",
    message: expect.stringMatching(/\S/),
  });
}
