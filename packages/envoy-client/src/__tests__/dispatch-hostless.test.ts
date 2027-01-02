import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import {
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins";
import { TEXT_REFUSAL_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { artifactListAnswer, artifactRow } from "../../test/artifact-list";
import { withoutVersions } from "../../test/issue-answers";
import { keyedLayer } from "../../test/keyed-layer";
import { leastAnswerFor, routeAnswer } from "../../test/route-answers";
import { forgetBrokerClients } from "../broker-credential";
import { cliRefusals, runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { forgetShownPictures } from "../dispatch-picture-tools";
import { deviceLoginStandIns } from "./broker-stand-ins";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const { servers, tempDir } = deviceLoginStandIns("dispatch-hostless");

const SESSION = WHOAMI_NO_CUT.session;

const CREDENTIAL_VARIABLES = [
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_MACHINE_IDENTITY",
];

function expectRefusalNaming(
  { stdout, stderr }: { readonly stdout: string; readonly stderr: string },
  command: string,
  variables: readonly string[]
) {
  expect(stdout).toBe("");
  expect(cliRefusals(stderr), stderr).toEqual([{ line: stderr.trimEnd(), command }]);
  for (const variable of variables) expect(stderr).toContain(variable);
}

function stringMember(body: string, name: string): string {
  const parsed: unknown = JSON.parse(body);
  const value =
    typeof parsed === "object" && parsed !== null
      ? Object.entries(parsed).find(([key]) => key === name)?.[1]
      : undefined;
  if (typeof value !== "string") throw new Error(`the body holds no string ${name}: ${body}`);
  return value;
}

function documentOf(id: string, name: string, slug: string) {
  return {
    id,
    issue_key: "DSP-1",
    project: "DSP",
    session_id: null,
    ref_key: "DSP-1",
    slug,
    name,
    kind: "doc",
    primary: false,
    created_by: { kind: "session", id: "ses-0" },
    created_at: "2026-12-01T00:00:00Z",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [{ kind: "session", id: "ses-0" }],
        created_at: "2026-12-01T00:00:00Z",
        size: 8,
        mime: "text/markdown",
      },
    ],
  };
}

const SPEC = documentOf("doc-spec", "spec.md", "spec-md");
const NOTES = documentOf("doc-notes", "notes.md", "notes-md");

const PNG = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
const SHOT = {
  id: "pic-1",
  issue_key: null,
  project: "",
  session_id: "ses-pic",
  slug: "shot-png",
  name: "shot.png",
  kind: "image",
  versions: [{ number: 1, mime: "image/png", size: PNG.length }],
};
const PICTURED = "11111111-1111-4111-8111-111111111111";

const UPLOAD = "POST /api/v2/issues/{key}/artifacts";

const ANSWERS: Readonly<Record<string, (body: string, url: URL) => Response>> = {
  "GET /api/v1/whoami": () => Response.json(WHOAMI_NO_CUT),
  "GET /api/v2/issues/DSP-1": () =>
    Response.json(
      routeAnswer("GET /api/v2/issues/{key}", {
        key: "DSP-1",
        title: "A program a timer starts reads Dispatch",
        artifacts: [SPEC, NOTES].map((artifact) => ({
          ...withoutVersions(artifact),
          latest_version: 1,
          latest_version_at: artifact.created_at,
          latest_version_size: 8,
          version_count: 1,
          unsettled: null,
        })),
      })
    ),
  "GET /api/v2/issues/DSP-1/artifacts": (_body, url) => artifactListAnswer(url, [SPEC, NOTES]),
  "POST /api/v2/markdown-round-trips": (body) =>
    Response.json({ markdown: stringMember(body, "markdown") }),
  "POST /api/v2/issues/DSP-1/artifacts": (body) => {
    const name = stringMember(body, "name");
    const { versions, ...artifact } = documentOf("doc-fresh", name, name.replaceAll(".", "-"));
    return Response.json(routeAnswer(UPLOAD, { artifact, version: versions[0] }, 201), {
      status: 201,
    });
  },
  "POST /api/v2/artifacts/doc-spec/edits": () =>
    Response.json(
      routeAnswer("POST /api/v2/artifacts/{id}/edits", { applied: 1, version: { number: 2 } })
    ),
  [`GET /api/v1/messages/${PICTURED}`]: () =>
    Response.json({
      message: {
        id: PICTURED,
        issue_key: null,
        author: { kind: "human", id: "h" },
        body: "![shot.png](dispatch://agent/ses-pic/artifact/shot-png@v1)",
        target: null,
        in_reply_to: null,
        deliveries: [],
        created_at: "2026-12-01T00:00:00Z",
      },
      replies: [],
    }),
  "GET /api/v2/agents/ses-pic/artifacts": (_body, url) => artifactListAnswer(url, [SHOT]),
  "GET /api/v2/artifacts/pic-1": () =>
    Response.json({ ...artifactRow(SHOT), selected_version: SHOT.versions[0] }),
  "GET /api/v2/artifacts/pic-1/versions/1": () =>
    new Response(PNG, { headers: { "Content-Type": "image/png" } }),
};

interface Sent {
  readonly method: string;
  readonly path: string;
  readonly authorization: string;
  readonly body: string;
}

function stubDispatch(answers: Readonly<Record<string, (body: string, url: URL) => Response>>): {
  readonly url: string;
  readonly sent: Sent[];
} {
  const sent: Sent[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: keyedLayer(async (request: Request) => {
      const url = new URL(request.url);
      const { pathname } = url;
      const body = await request.text();
      sent.push({
        method: request.method,
        path: pathname,
        authorization: request.headers.get("Authorization") ?? "",
        body,
      });
      const route = `${request.method} ${pathname}`;
      const answer = answers[route] ?? ANSWERS[route];
      if (answer !== undefined) return answer(body, url);
      const least = leastAnswerFor(request.method, pathname);
      if (least === undefined) {
        return Response.json(
          { code: "NOT_FOUND", error: `the stand-in serves no ${request.method} ${pathname}` },
          { status: 404 }
        );
      }
      return Response.json(least.body, { status: least.status });
    }),
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, sent };
}

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly sent: readonly Sent[];
  readonly trades: readonly URLSearchParams[];
  readonly tradeTokens: readonly string[];
  readonly stateKept: boolean;
}

async function run(
  argv: readonly string[],
  extra: Readonly<Record<string, string | undefined>> = {},
  answers: Readonly<Record<string, (body: string, url: URL) => Response>> = {}
): Promise<Ran> {
  forgetBrokerClients();
  resetAdviceMemory();
  forgetShownPictures(SESSION);
  const broker = stubDeviceLoginBroker();
  servers.push(broker);
  const dispatch = stubDispatch(answers);
  const home = tempDir();
  const stateDir = join(home, "state");
  await writeDeviceLoginFile(join(home, ".config", "legion", "device-login.json"), broker.url);
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: home,
      AGENT_SECRETS_URL: broker.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      DISPATCH_URL: dispatch.url,
      DISPATCH_SESSION_ID: SESSION,
      DISPATCH_STATE_DIR: stateDir,
      ...extra,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => "",
      cwd: home,
    }
  );
  return {
    code,
    stdout: stdout.replaceAll(dispatch.url, "<dispatch>"),
    stderr,
    sent: [...dispatch.sent],
    trades: broker.trades.map((trade) => trade.form),
    tradeTokens: [...broker.tradeTokens],
    stateKept: existsSync(stateDir),
  };
}

const UPLOAD_ARGV = [
  "artifact",
  "--issue",
  "DSP-1",
  "--name",
  "fresh.md",
  "--content",
  "# Fresh\n",
];
const EDIT_ARGV = [
  "doc-edit",
  "--issue",
  "DSP-1",
  "--artifact",
  "spec-md",
  "--ops-json",
  JSON.stringify([{ op: "replace", find: "natively", with: "in place" }]),
];

const COMMANDS: { readonly name: string; readonly argv: readonly string[] }[] = [
  { name: "read", argv: ["read", "--issue", "DSP-1"] },
  { name: "search", argv: ["search", "--query", "astrolabe"] },
  { name: "artifact", argv: UPLOAD_ARGV },
  { name: "doc-edit", argv: EDIT_ARGV },
  { name: "whoami", argv: ["whoami"] },
];

function expectTradedLogin(ran: Ran): void {
  expect(ran.sent.length, ran.stdout).toBeGreaterThan(0);
  expect(ran.tradeTokens.length).toBeGreaterThan(0);
  for (const request of ran.sent) {
    expect(ran.tradeTokens.map((token) => `DPoP ${token}`)).toContain(request.authorization);
  }
  for (const trade of ran.trades) {
    expect(trade.get("session")).toBe(SESSION);
    expect(trade.get("subject_token_type")).toBe("urn:ietf:params:oauth:token-type:access_token");
  }
}

describe("with no host, on a device sign-in", () => {
  // If this test fails because it is brittle, delete it.
  test.each(COMMANDS)("dispatch $name runs as it runs under a host", async ({ argv }) => {
    const hosted = await run(argv, { DISPATCH_HOST: "omp" });
    expect(hosted.code, hosted.stdout).toBe(0);
    expectTradedLogin(hosted);

    const hostless = await run(argv);
    expect(hostless.code, hostless.stdout).toBe(0);
    expect(hostless.stdout).toBe(hosted.stdout);
    const routes = (ran: Ran) => ran.sent.map(({ method, path }) => `${method} ${path}`).sort();
    expect(routes(hostless)).toEqual(routes(hosted));
    expectTradedLogin(hostless);
    expect(hosted.stateKept).toBe(true);
    expect(hostless.stateKept).toBe(false);
  });

  test.each([
    { name: "artifact", argv: UPLOAD_ARGV, write: "/api/v2/issues/DSP-1/artifacts" },
    { name: "doc-edit", argv: EDIT_ARGV, write: "/api/v2/artifacts/doc-spec/edits" },
  ])("dispatch $name writes as the timer's session, naming no host", async ({ argv, write }) => {
    const actorOf = (ran: Ran): { id: string; origin: Record<string, unknown> } => {
      const sent = ran.sent.find(({ method, path }) => method === "POST" && path === write);
      if (sent === undefined) throw new Error(`no write to ${write}: ${ran.stdout}`);
      return JSON.parse(sent.body).actor;
    };
    const hosted = actorOf(await run(argv, { DISPATCH_HOST: "omp" }));
    const hostless = actorOf(await run(argv));
    expect(hosted.id).toBe(SESSION);
    expect(hosted.origin["host"]).toBe("omp");
    expect(hostless.id).toBe(SESSION);
    expect(hostless.origin).not.toHaveProperty("host");
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch artifact keeps its refusal of a name its owner holds, and sends no upload", async () => {
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Notes\n"];
    const hosted = await run(argv, { DISPATCH_HOST: "omp" });
    const hostless = await run(argv);
    expect(hostless.code, hostless.stdout).toBe(2);
    expect(hostless.stdout).toContain("- issue DSP-1 already holds notes.md ");
    expect(hostless.stdout).toBe(hosted.stdout);
    expect(hostless.sent.map(({ method, path }) => `${method} ${path}`)).toContain(
      "GET /api/v2/issues/DSP-1/artifacts"
    );
    expect(hostless.sent.filter(({ method }) => method === "POST").map(({ path }) => path)).toEqual(
      ["/api/v2/markdown-round-trips"]
    );
    expectTradedLogin(hostless);
  });

  test("dispatch artifact --dry-run checks the upload as under a host, and writes nothing", async () => {
    const argv = [
      "artifact",
      "--issue",
      "DSP-1",
      "--name",
      "fresh.md",
      "--content",
      "# Fresh\n",
      "--dry-run",
    ];
    const hosted = await run(argv, { DISPATCH_HOST: "omp" });
    const hostless = await run(argv);
    expect(hostless.code, hostless.stdout).toBe(0);
    expect(hostless.stdout).toBe(hosted.stdout);
    expect(JSON.parse(hostless.stdout)).toEqual({
      issue: "DSP-1",
      name: "fresh.md",
      content: "# Fresh\n",
    });
    expect(hostless.sent.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "POST /api/v2/markdown-round-trips",
    ]);
    expectTradedLogin(hostless);
    expect(hostless.stateKept).toBe(false);
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch artifact prints Dispatch's refusal of the text, as under a host, and keeps no ledger line", async () => {
    const refusing = {
      "POST /api/v2/markdown-round-trips": () =>
        Response.json(
          { code: "INVALID_MARKDOWN", error: "the stand-in refuses the text" },
          { status: 422, headers: { [TEXT_REFUSAL_HEADER]: "text" } }
        ),
    };
    for (const argv of [[...UPLOAD_ARGV, "--dry-run"], UPLOAD_ARGV]) {
      const hosted = await run(argv, { DISPATCH_HOST: "omp" }, refusing);
      const hostless = await run(argv, {}, refusing);
      expect(hostless.code, hostless.stdout).toBe(1);
      expect(hostless.stdout).toBe("INVALID_MARKDOWN: the stand-in refuses the text\n");
      expect(hostless.stdout).toBe(hosted.stdout);
      expect(hosted.stateKept, argv.join(" ")).toBe(true);
      expect(hostless.stateKept, argv.join(" ")).toBe(false);
    }
  });

  test("dispatch artifact --dry-run's own refusal keeps its ledger line only where no credential is set", async () => {
    const directory = join(tempDir(), "locked.md");
    mkdirSync(directory);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "locked.md", "--path", directory];
    const credentialed = await run([...argv, "--dry-run"]);
    const uncredentialed = await run([...argv, "--dry-run"], {
      AGENT_SECRETS_URL: undefined,
      AGENT_SECRETS_MACHINE_IDENTITY: undefined,
    });
    for (const ran of [credentialed, uncredentialed]) {
      expect(ran.code, ran.stdout).toBe(1);
      expect(ran.stdout.trim()).not.toBe("");
      expect(ran.sent).toEqual([]);
    }
    expect(uncredentialed.stdout).toBe(credentialed.stdout);
    expect(credentialed.stateKept).toBe(false);
    expect(uncredentialed.stateKept).toBe(true);
  });

  test.each([
    { name: "artifact", argv: UPLOAD_ARGV },
    { name: "doc-edit", argv: EDIT_ARGV },
  ])(
    "dispatch $name refuses to write with no session named, and sends nothing",
    async ({ name, argv }) => {
      for (const call of [argv, [...argv, "--dry-run"]]) {
        for (const session of [undefined, "   "]) {
          const ran = await run(call, { DISPATCH_SESSION_ID: session });
          expect(ran.code, ran.stdout).toBe(2);
          expectRefusalNaming(ran, name, ["DISPATCH_SESSION_ID"]);
          expect(ran.sent).toEqual([]);
          expect(ran.trades).toEqual([]);
        }
      }
    }
  );

  test.each([
    { name: "read", argv: ["read", "--issue", "DSP-1"] },
    { name: "search", argv: ["search", "--query", "astrolabe"] },
  ])("dispatch $name runs with no session named", async ({ argv }) => {
    const ran = await run(argv, { DISPATCH_SESSION_ID: undefined });
    expect(ran.code, ran.stdout).toBe(0);
    expect(ran.sent.length).toBeGreaterThan(0);
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    { name: "read", argv: ["read", "--ref", "dispatch://DSP-1/log", "--artifact", "spec"] },
    { name: "search", argv: ["search", "--query", "astrolabe", "--limit", "0"] },
    {
      name: "doc-edit",
      argv: [
        "doc-edit",
        "--issue",
        "DSP-1",
        "--ops-json",
        JSON.stringify([{ op: "replace", find: "natively" }]),
      ],
    },
  ])(
    "dispatch $name's refused argument leaves the same ledger as its dry run, with a host and without",
    async ({ name, argv }) => {
      for (const extra of [{ DISPATCH_HOST: "omp" }, {}]) {
        const call = await run(argv, extra);
        const dry = await run([...argv, "--dry-run"], extra);
        const label = `${name}, ${extra.DISPATCH_HOST ?? "no host"}`;
        expect(call.code, `${label}: ${call.stdout}`).toBe(2);
        expect(dry.code, `${label}: ${dry.stdout}`).toBe(2);
        expect(dry.stdout, label).toBe(call.stdout);
        expect(dry.stateKept, label).toBe(call.stateKept);
        expect(call.sent, label).toEqual([]);
      }
    }
  );

  // If this test fails because it is brittle, delete it.
  test("dispatch read says a picture it shows is written to no file, and prints the rest as under a host", async () => {
    const argv = ["read", "--message", PICTURED];
    const hosted = await run(argv, { DISPATCH_HOST: "omp" });
    expect(hosted.code, hosted.stdout).toBe(0);
    const pictureLine = /^- picture: \S+ \(image\/png, 16 bytes\)$/;
    const hostedLines = hosted.stdout.split("\n");
    expect(hostedLines.filter((line) => pictureLine.test(line))).toHaveLength(1);

    const hostless = await run(argv);
    expect(hostless.code, hostless.stdout).toBe(0);
    const hostlessLines = hostless.stdout.split("\n");
    const counted = hostlessLines.findIndex((line) => /^dispatch: 1 picture\b/.test(line));
    expect(counted, hostless.stdout).toBeGreaterThan(-1);
    expect(hostlessLines.filter((_, at) => at !== counted)).toEqual(
      hostedLines.filter((line) => !pictureLine.test(line))
    );
    expect(cliRefusals(hostless.stdout)).toEqual([]);
    expect(hostless.stateKept).toBe(false);
  });

  test("a DISPATCH_TOKEN is sent in place of a trade", async () => {
    const token = fixtureSecret("dsp");
    const ran = await run(["read", "--issue", "DSP-1"], {
      AGENT_SECRETS_URL: undefined,
      AGENT_SECRETS_MACHINE_IDENTITY: undefined,
      DISPATCH_TOKEN: token,
    });
    expect(ran.code, ran.stdout).toBe(0);
    expect(ran.trades).toEqual([]);
    expect(new Set(ran.sent.map(({ authorization }) => authorization))).toEqual(
      new Set([`Bearer ${token}`])
    );
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch whoami keeps its refusal of a call that names no session", async () => {
    const ran = await run(["whoami"], { DISPATCH_SESSION_ID: undefined });
    expect(ran.code, ran.stdout).toBe(1);
    expect(ran.stdout).toBe("host session id is required for dispatch whoami\n");
  });

  test("a command that runs only under a host still refuses with no host, and sends nothing", async () => {
    const ran = await run(["comment", "--issue", "DSP-1", "--body", "hi"]);
    expect(ran.code).toBe(2);
    expect(ran.stdout).toBe("");
    expect(ran.stderr).toStartWith("dispatch: DISPATCH_HOST is not set.");
    expect(ran.sent).toEqual([]);
    expect(ran.trades).toEqual([]);
  });
});

describe("control: with no host and no credential", () => {
  test.each(COMMANDS)("dispatch $name refuses, naming the credential", async ({ name, argv }) => {
    for (const unset of [
      { AGENT_SECRETS_URL: undefined, AGENT_SECRETS_MACHINE_IDENTITY: undefined },
      {
        AGENT_SECRETS_URL: undefined,
        AGENT_SECRETS_MACHINE_IDENTITY: undefined,
        DISPATCH_URL: undefined,
      },
    ]) {
      const ran = await run(argv, unset);
      expect(ran.code, ran.stdout).toBe(2);
      expectRefusalNaming(ran, name, CREDENTIAL_VARIABLES);
      expect(ran.stderr).not.toContain("DISPATCH_HOST");
      expect(ran.sent).toEqual([]);
      expect(ran.trades).toEqual([]);
    }
  });
});
