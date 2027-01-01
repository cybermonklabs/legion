import { describe, expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { descriptionOf, refusesWith, requestErrors, routeOf } from "../../test/route-answers";
import { shellWords } from "../../test/shell-words";
import { cliRefusals, runDispatchCli } from "../dispatch-cli";
import { commandsHelp, parseCommand } from "../dispatch-command";
import { WRITE_ROUTES } from "../dispatch-commands/api";
import { hostlessTools } from "../dispatch-commands/table";

const directory = temporaryDirectories("dispatch-retired-commands");

const SESSION = "ses-retired-caller";

const NODES = "/api/v2/issues/{key}/nodes";
const REMOVED: Readonly<Record<string, string>> = {
  lens: "POST /api/v2/issues/{key}/lenses",
  lenses: "GET /api/v2/lenses",
  finding: `POST ${NODES}/{id}/findings`,
  risk: "POST /api/v2/issues/{key}/risks",
  constraint: "POST /api/v2/issues/{key}/constraints",
  constraints: "GET /api/v2/issues/{key}/constraints",
  pointer: `POST ${NODES}/{id}/pointers`,
  state: `PUT ${NODES}/{id}/state`,
  settle: `PUT ${NODES}/{id}/state`,
  proposed: `GET ${NODES}`,
  "premortem-convert": "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
};
const REPLACED: Readonly<Record<string, { tool: string; sends: string }>> = {
  "spec-source": {
    tool: "dispatch_architecture_source",
    sends:
      "https://dispatch.example.com/api/v2/projects/DSP/architecture-sources?limit=200&offset=0",
  },
};
const apiNames = Object.keys(REMOVED);
const names = [...apiNames, ...Object.keys(REPLACED)];

const noFiles = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

const AGENT = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: SESSION };

async function dispatch(argv: readonly string[], caller: Readonly<Record<string, string>>) {
  const root = directory();
  const home = join(root, "home");
  mkdirSync(home);
  const sent: string[] = [];
  let output = "";
  const print = (text: string): void => {
    output += text;
  };
  const code = await runDispatchCli(
    argv,
    {
      HOME: home,
      DISPATCH_STATE_DIR: join(root, "state"),
      DISPATCH_URL: "https://dispatch.example.com",
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      ...caller,
    },
    {
      cwd: root,
      stdout: print,
      stderr: print,
      readText: noFiles.readText,
      nearestAncestorNamed: () => undefined,
      fetchImpl: Object.assign(
        async (input: Parameters<typeof fetch>[0]) => {
          sent.push(new Request(input).url);
          return Response.json({});
        },
        { preconnect: fetch.preconnect }
      ),
    }
  );
  return { code, output, sent };
}

const CALL = "With your own values";

function callWords(output: string): string[] {
  const at = output.indexOf("dispatch ", output.indexOf(CALL));
  expect(at, output).not.toBe(-1);
  return shellWords(output.slice(at).trimEnd()).slice(1);
}

function callIn(output: string): {
  route: string;
  query: string[];
  method: unknown;
  body: unknown;
} {
  const parsed = parseCommand(callWords(output), noFiles);
  if (parsed.kind !== "call") throw new Error(`the line holds no whole call: ${output}`);
  expect(parsed.tool).toBe("dispatch_api");
  const { path, method, body } = parsed.args as { path: string; method?: string; body?: string };
  const url = new URL(path, "https://dispatch.example.com");
  return {
    route: routeOf(method ?? "GET", url.pathname) ?? `no route takes ${method ?? "GET"} ${path}`,
    query: [...url.searchParams.keys()],
    method,
    body: body === undefined ? undefined : JSON.parse(body),
  };
}

const KINDS = /\b(?:lens|finding|risk|constraint)\b/g;

function beforeCall(output: string): string {
  return output.slice(0, output.indexOf(CALL));
}

describe("a command that went", () => {
  test.each(names)("%s is refused with exit 2 and one line, before any request", async (name) => {
    const { output: bare } = await dispatch([name], AGENT);
    for (const argv of [
      [name],
      [name, "--help"],
      [name, "--dry-run"],
      [name, "--issue", "DSP-1", "--no-such-flag", "x"],
    ]) {
      const ran = await dispatch(argv, AGENT);
      expect(ran).toEqual({ code: 2, output: bare, sent: [] });
    }
    expect(bare.trimEnd().split("\n")).toHaveLength(1);
    expect(cliRefusals(bare)).toEqual([{ line: bare.trimEnd(), command: name }]);
  });

  test.each(Object.entries(REPLACED))(
    "%s names a whole call of a command that stands, and that call reaches the server",
    async (name, { tool, sends }) => {
      const words = callWords((await dispatch([name], AGENT)).output);
      expect(parseCommand(words, noFiles)).toMatchObject({ kind: "call", tool });
      expect((await dispatch(words, AGENT)).sent).toEqual([sends]);
    }
  );

  test.each(apiNames)("%s names a whole call that the server's route takes", async (name) => {
    const { route, query, method, body } = callIn((await dispatch([name], AGENT)).output);
    expect(route).toBe(REMOVED[name] as string);
    expect(method).toBe(route.startsWith("GET ") ? undefined : route.split(" ")[0]);
    expect(requestErrors(route, query, body)).toEqual([]);
  });

  test.each(apiNames)(
    "%s says who may make its call exactly where the server refuses others",
    async (name) => {
      const { output } = await dispatch([name], AGENT);
      const route = REMOVED[name] as string;
      const ruled = refusesWith(route, ["STATE_NOT_PERMITTED", "SETTLE_NOT_PERMITTED"]);
      const [goneAlone = ""] =
        /gone goes only on .*?, is a person's alone/.exec(descriptionOf(route)) ?? [];
      const [goneRule = ""] =
        /Only a person can move [^.]* to gone\b/.exec(beforeCall(output)) ?? [];
      expect({
        name,
        ruled: /\bperson or the node's author\b/.test(beforeCall(output)),
        gone: goneRule.match(KINDS) ?? [],
      }).toEqual({
        name,
        ruled,
        gone: name === "state" ? (goneAlone.match(KINDS) ?? ["a kind that the route names"]) : [],
      });
    }
  );

  test("a write is the calling session's, and names no actor where there is no session", async () => {
    const callers: { env: Record<string, string>; actor: unknown }[] = [
      { env: AGENT, actor: { kind: "session", id: SESSION } },
      {
        env: { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: SESSION },
        actor: { kind: "session", id: SESSION },
      },
      { env: { DISPATCH_SESSION_ID: SESSION }, actor: { kind: "session", id: SESSION } },
      { env: {}, actor: undefined },
      { env: { DISPATCH_SESSION_ID: "  " }, actor: undefined },
      { env: { DISPATCH_HOST: "omp" }, actor: undefined },
    ];
    for (const name of apiNames) {
      for (const { env, actor } of callers) {
        const { body } = callIn((await dispatch([name], env)).output);
        if (body === undefined) continue;
        expect({ name, env, actor: (body as { actor?: unknown }).actor }).toEqual({
          name,
          env,
          actor,
        });
      }
    }
  });

  const TOKEN =
    /with a token .* first set (\w+) to the id of your session and run `dispatch (\S+)` again/;
  const REFUSED_TOO =
    /`dispatch (\S+)` is refused here too: (.+) Set that right first, and run `dispatch (\S+)` again/;

  test.each(names)(
    "%s with no host and no session tells a token's write to name one, and its command then does",
    async (name) => {
      const named = (await dispatch([name], { DISPATCH_SESSION_ID: SESSION })).output;
      const isWrite = name in REMOVED && callIn(named).body !== undefined;
      const unnamed: Record<string, string>[] = [{}, { DISPATCH_SESSION_ID: "  " }];
      for (const env of unnamed) {
        const before = beforeCall((await dispatch([name], env)).output);
        const [, variable, command] = TOKEN.exec(before) ?? [];
        expect(before).not.toMatch(REFUSED_TOO);
        expect<string | undefined>(command, before).toBe(isWrite ? name : undefined);
        if (variable === undefined) continue;
        expect((await dispatch([name], { ...env, [variable]: SESSION })).output).toBe(named);
      }
      expect(beforeCall(named)).not.toMatch(TOKEN);
      expect(beforeCall(named)).not.toMatch(REFUSED_TOO);
    }
  );

  test.each(names)(
    "%s in a host that names no session says why its call is refused there too",
    async (name) => {
      const named = (await dispatch([name], AGENT)).output;
      const hosts: {
        env: Record<string, string>;
        wrong: string;
        repair: Record<string, string>;
      }[] = [
        {
          env: { DISPATCH_HOST: "omp" },
          wrong: "DISPATCH_SESSION_ID",
          repair: { DISPATCH_SESSION_ID: SESSION },
        },
        {
          env: { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "  " },
          wrong: '"  "',
          repair: { DISPATCH_SESSION_ID: SESSION },
        },
        {
          env: { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "bad/id" },
          wrong: '"bad/id"',
          repair: { DISPATCH_SESSION_ID: SESSION },
        },
        {
          env: { DISPATCH_HOST: "claude" },
          wrong: "CLAUDE_CODE_SESSION_ID",
          repair: { CLAUDE_CODE_SESSION_ID: SESSION },
        },
        {
          env: { DISPATCH_HOST: "claude" },
          wrong: "ENVOY_SESSION_ID",
          repair: { ENVOY_SESSION_ID: SESSION },
        },
        {
          env: { DISPATCH_HOST: "codex" },
          wrong: "CODEX_THREAD_ID",
          repair: { CODEX_THREAD_ID: SESSION },
        },
        { env: { DISPATCH_HOST: "emacs" }, wrong: '"emacs"', repair: AGENT },
      ];
      for (const { env, wrong, repair } of hosts) {
        const { output } = await dispatch([name], env);
        const before = beforeCall(output);
        const [, called, problem, command] = REFUSED_TOO.exec(before) ?? [];
        const words = callWords(output);
        const call = await dispatch(words, env);
        expect({ env, called, command, code: call.code, sent: call.sent }).toEqual({
          env,
          called: words[0],
          command: name,
          code: 2,
          sent: [],
        });
        expect(problem).toContain(wrong);
        expect(problem).toMatch(/^(?!dispatch: ).*[^.]\.$/);
        expect(call.output).toContain(problem?.replace(/\.$/, "") ?? "no problem");
        expect(before).not.toMatch(TOKEN);
        expect((await dispatch([name], { ...env, ...repair })).output).toBe(named);
      }
    }
  );

  test("no list of commands offers one, and no write route names one", async () => {
    const help = commandsHelp(hostlessTools);
    const unknown = (await dispatch(["no-such-command"], AGENT)).output;
    const routes = WRITE_ROUTES.flatMap(({ commands }) => commands);
    for (const name of names) {
      expect(help).not.toMatch(new RegExp(`^  ${name}\\b`, "m"));
      expect(unknown.split(/[,:\s]+/)).not.toContain(name);
      expect(routes).not.toContain(name);
    }
  });
});
