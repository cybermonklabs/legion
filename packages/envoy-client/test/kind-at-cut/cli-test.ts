import { readFileSync } from "node:fs";
import type { WhoamiAgent } from "@legion/contracts";
import type { MeV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { runDispatchCli } from "../../src/dispatch-cli";
import { resetAdviceMemory } from "../../src/dispatch-execute";
import { readerEnvironment } from "./reader";
import { type Capture, jsonBody, replay } from "./recordings";

const RECORDED_WHOAMI = "/api/v1/whoami";

function meOf(whoami: WhoamiAgent): MeV2 {
  return {
    kind: whoami.kind,
    person: whoami.owner,
    session: whoami.session,
    service: whoami.service,
    project: whoami.project,
    project_scope: whoami.project_scope ?? null,
    scopes: whoami.scopes,
    cut: whoami.cut,
    member_kind: whoami.member_kind ?? null,
    sign_in_required: whoami.sign_in_required,
    admin: false,
  };
}

export async function runCapturedCli(
  capture: Capture,
  name: string,
  state: string
): Promise<{
  code: number;
  stdout: string;
  stderr: string;
  requests: string[];
}> {
  const recorded = replay(capture, name);
  const run = capture.runs[name];
  if (run === undefined) throw new Error(`No captured base CLI invocation ${name}`);
  const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
    const { method, url } = new Request(input, init);
    const { pathname } = new URL(url);
    if (pathname === RECORDED_WHOAMI) throw new Error(`the command asked ${pathname}`);
    if (pathname !== "/api/v2/me") return recorded.fetch(input, init);
    recorded.requests.push(`${method} ${pathname}`);
    return Response.json(meOf(jsonBody<WhoamiAgent>(recorded.exchange("GET", RECORDED_WHOAMI))));
  }) as typeof fetch;
  const output: Buffer[] = [];
  let stderr = "";
  resetAdviceMemory();
  const code = await runDispatchCli(
    run.argv,
    readerEnvironment(state, run.dispatch_url, fixtureSecret("dsp")),
    {
      stdout: (text) => output.push(Buffer.from(text)),
      stdoutBytes: (bytes) => output.push(Buffer.from(bytes)),
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf8"),
      cwd: state,
      fetchImpl,
    }
  );
  return {
    code,
    stdout: Buffer.concat(output).toString("utf8"),
    stderr,
    requests: recorded.requests,
  };
}
