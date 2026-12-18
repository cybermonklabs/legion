import { afterAll, beforeEach } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const ISSUE = {
  key: "DSP-1",
  title: "Native workspace",
  status: "in_progress",
  labels: [],
  priority: null,
  assignee: null,
  route: null,
  parent: null,
  blocked_by: [],
  components: { mode: "inherit", ids: null, unknown: null, reason: null, inherited_from: null },
  repo: null,
  resolved_repo: null,
  due_date: null,
  closed_at: null,
  external_links: [],
  artifacts: [],
};

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

export interface CliRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

export interface IssueUpdateCli {
  run(argv: readonly string[]): Promise<CliRun>;
  calls(): string[];
  patchBody(): Record<string, unknown>;
  /** Forgets every request recorded so far, so a second run in one test reads alone. */
  forget(): void;
}

/**
 * Starts a fake Dispatch serving DSP-1 (the fixture above with `overrides` applied) and returns
 * the CLI that runs against it. Its answer to a PATCH is DSP-1 with the sent fields stored, then
 * `answered` laid over it: a field `answered` names keeps that value whatever the PATCH sent.
 * Call it at a test file's module scope: it registers that file's `beforeEach`, which forgets the
 * requests and gives each test a fresh state directory, and the `afterAll` that stops the server,
 * and Bun evaluates this module once per process, so a hook in its body would take the scope of
 * whichever file imported it first.
 */
export function useIssueUpdateCli(
  prefix: string,
  overrides: Partial<Record<keyof typeof ISSUE, unknown>> = {},
  answered: Partial<Record<Exclude<keyof typeof ISSUE, "artifacts">, unknown>> = {}
): IssueUpdateCli {
  const makeDirectory = temporaryDirectories(prefix);
  const issue = { ...ISSUE, ...overrides };
  const requests: Recorded[] = [];

  const server = Bun.serve({
    port: 0,
    fetch: keyedLayer(async (request: Request) => {
      const { pathname } = new URL(request.url);
      const text = await request.text();
      const body: unknown = text === "" ? undefined : JSON.parse(text);
      requests.push({ method: request.method, path: pathname, body });
      if (pathname === "/api/v1/issues/DSP-1" && request.method === "GET") {
        return Response.json(issue);
      }
      if (pathname === "/api/v1/issues/DSP-1" && request.method === "PATCH") {
        const sent = Object.entries((body ?? {}) as Record<string, unknown>).filter(
          ([field]) => field in issue
        );
        const { artifacts: _documents, ...stored } = issue;
        return Response.json(
          routeAnswer("PATCH /api/v1/issues/{key}", {
            ...stored,
            ...Object.fromEntries(sent),
            ...answered,
          })
        );
      }
      return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
    }),
  });

  afterAll(() => server.stop(true));

  let stateDir = "";
  beforeEach(() => {
    requests.length = 0;
    stateDir = makeDirectory();
    resetAdviceMemory();
  });

  return {
    async run(argv) {
      let stdout = "";
      let stderr = "";
      const code = await runDispatchCli(
        argv,
        {
          HOME: stateDir,
          DISPATCH_URL: `http://127.0.0.1:${server.port}`,
          DISPATCH_TOKEN: TOKEN,
          DISPATCH_STATE_DIR: stateDir,
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: "ses-1",
        },
        {
          stdout: (text) => {
            stdout += text;
          },
          stderr: (text) => {
            stderr += text;
          },
          readText: () => "",
          cwd: stateDir,
        }
      );
      return { code, stdout, stderr };
    },
    calls() {
      return requests.map((recorded) => `${recorded.method} ${recorded.path}`);
    },
    patchBody() {
      const patch = requests.find((recorded) => recorded.method === "PATCH");
      if (patch === undefined) throw new Error("no PATCH was sent");
      return patch.body as Record<string, unknown>;
    },
    forget() {
      requests.length = 0;
    },
  };
}
