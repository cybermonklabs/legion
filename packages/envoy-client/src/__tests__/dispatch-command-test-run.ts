import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { type ExecuteDispatchToolInput, executeDispatchTool } from "../dispatch-execute";

export const noFiles = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

export const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

export function run(
  tool: string,
  args: Record<string, unknown>,
  answer: (call: FakeDispatchCall) => Response,
  waits: Pick<ExecuteDispatchToolInput, "sleep"> = {}
) {
  const dispatch = fakeDispatchFetch({ handler: answer });
  const result = executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config,
    env: {},
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    fetchImpl: dispatch.fetchImpl,
    ...waits,
  });
  return { result, requests: dispatch.calls };
}

export const commit = "1111111111111111111111111111111111111111";

export const result = (...rest: string[]): string[] => [
  "result",
  "--issue",
  "DSP-1",
  "--check",
  "k1",
  "--verdict",
  "pass",
  "--commit",
  commit,
  ...rest,
];

export const resultArgs = {
  issue: "DSP-1",
  check: "k1",
  verdict: "pass",
  commit,
};
