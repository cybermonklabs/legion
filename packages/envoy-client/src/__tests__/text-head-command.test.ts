import { describe, expect, test } from "bun:test";
import { bearerCredential } from "../bearer";
import { ToolInputError } from "../tool-input-errors";
import { executeDispatchTool } from "./whoami-stand-in";

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

function repoExec(repo: string) {
  return async (file: string, args: string[]) => {
    if (file === "jj" && args.join(" ") === "git remote list") {
      return { stdout: `origin https://github.com/${repo}.git\n` };
    }
    throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
  };
}

describe("Dispatch command open ask hints preserve scalars", () => {
  const questionPrefix = "z".repeat(119);
  const longQuestion = `${questionPrefix}\uD83D\uDE00 and more words beyond the head limit`;

  const openAsks = [
    { id: "01234567-0000-4000-8000-000000000001", question: longQuestion },
    { id: "89abcdef-0000-4000-8000-000000000002", question: "A short ask." },
  ];

  function askHintServer(requests: string[]): typeof fetch {
    return (async (url: RequestInfo | URL): Promise<Response> => {
      const pathname = new URL(String(url)).pathname;
      requests.push(pathname);
      if (pathname === "/api/v1/issues/DSP-99") {
        return Response.json({ key: "DSP-99", open_asks: openAsks });
      }
      throw new Error(`unexpected request: ${pathname}`);
    }) as typeof fetch;
  }

  // If this test fails because it is brittle, delete it.
  test("a numbered reply_to_ask error truncates a question without splitting a surrogate pair", async () => {
    const requests: string[] = [];
    const failure = await executeDispatchTool({
      tool: "dispatch_comment",
      args: { issue: "DSP-99", body: "Reply.", reply_to_ask: "12" },
      cwd: "/workspace",
      host: "omp",
      config,
      env: {},
      exec: repoExec("owner/repo"),
      fetchImpl: askHintServer(requests),
    }).then(
      () => undefined,
      (error: unknown) => error
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    if (!(failure instanceof ToolInputError)) throw failure;
    expect(failure.problems).toEqual([
      `ask ids are uuids. Write the whole id, or at least its first 8 characters. The open asks of this issue are: 01234567\u2026 ${questionPrefix}\u2026, 89abcdef\u2026 A short ask..`,
    ]);
    expect(requests).toEqual(["/api/v1/issues/DSP-99"]);
  });

  // If this test fails because it is brittle, delete it.
  test("a reply_to_ask prefix naming no ask shows the truncated question cleanly", async () => {
    const requests: string[] = [];
    const failure = await executeDispatchTool({
      tool: "dispatch_comment",
      args: { issue: "DSP-99", body: "Reply.", reply_to_ask: "deadbeef" },
      cwd: "/workspace",
      host: "omp",
      config,
      env: {},
      exec: repoExec("owner/repo"),
      fetchImpl: askHintServer(requests),
    }).then(
      () => undefined,
      (error: unknown) => error
    );

    expect(failure).toBeInstanceOf(ToolInputError);
    if (!(failure instanceof ToolInputError)) throw failure;
    expect(failure.problems).toEqual([
      `reply_to_ask deadbeef names no open ask of this issue. The open asks of this issue are: 01234567\u2026 ${questionPrefix}\u2026, 89abcdef\u2026 A short ask..`,
    ]);
    expect(requests).toEqual(["/api/v1/issues/DSP-99"]);
  });
});
