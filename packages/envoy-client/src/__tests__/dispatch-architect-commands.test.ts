import { afterEach, describe, expect, test } from "bun:test";
import { createHash, createPublicKey, generateKeyPairSync, verify } from "node:crypto";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runArchitectCommand } from "../dispatch-architect-commands";
import { runDispatchCli } from "../dispatch-cli";

const DOCUMENT = "0b9a6a0e-6c5b-4b6b-9a51-2f6f0b6f7d11";
const NONCE = "nonce-of-this-daemon";

const dirs: string[] = [];
const servers: { stop(force?: boolean): unknown }[] = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
  for (const dir of dirs.splice(0)) rmSync(dir, { recursive: true, force: true });
});

interface Received {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
  readonly signedBy: string;
  readonly proof: Record<string, unknown>;
  readonly authorization: string | null;
}

interface PublicKey {
  readonly crv?: string | undefined;
  readonly kty?: string | undefined;
  readonly x?: string | undefined;
  readonly y?: string | undefined;
}

/** The thumbprint of a key as RFC 7638 computes it. */
function thumbprint({ crv, kty, x, y }: PublicKey): string {
  return createHash("sha256").update(JSON.stringify({ crv, kty, x, y })).digest("base64url");
}

function openProof(header: string | null): Pick<Received, "signedBy" | "proof"> {
  const [head = "", claims = "", signature = ""] = (header ?? "").split(".");
  const { typ, alg, jwk } = JSON.parse(Buffer.from(head, "base64url").toString());
  expect({ typ, alg }).toEqual({ typ: "dpop+jwt", alg: "ES256" });
  const signed = verify(
    "sha256",
    Buffer.from(`${head}.${claims}`),
    { key: createPublicKey({ key: jwk, format: "jwk" }), dsaEncoding: "ieee-p1363" },
    Buffer.from(signature, "base64url")
  );
  expect(signed).toBe(true);
  return {
    signedBy: thumbprint(jwk),
    proof: JSON.parse(Buffer.from(claims, "base64url").toString()),
  };
}

function daemon(answer: (received: Received) => Response): { url: string; received: Received[] } {
  const received: Received[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const text = await request.text();
      const call = {
        method: request.method,
        path: new URL(request.url).pathname,
        body: text === "" ? undefined : JSON.parse(text),
        authorization: request.headers.get("authorization"),
        ...openProof(request.headers.get("dpop")),
      };
      received.push(call);
      if (call.proof["nonce"] !== NONCE) {
        return Response.json(
          { code: "USE_DPOP_NONCE", error: "sign the request again with the nonce" },
          { status: 401, headers: { "DPoP-Nonce": NONCE } }
        );
      }
      return answer(call);
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, received };
}

function launcherKey(): { dir: string; holder: string } {
  const dir = mkdtempSync(join(tmpdir(), "architect-command-"));
  dirs.push(dir);
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  writeFileSync(join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
  return { dir, holder: thumbprint(publicKey.export({ format: "jwk" })) };
}

async function run(
  argv: readonly string[],
  env: Record<string, string>
): Promise<{ code: number; out: string; err: string }> {
  let out = "";
  let err = "";
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      out += text;
    },
    stderr: (text) => {
      err += text;
    },
    readText: () => "",
    cwd: tmpdir(),
  });
  return { code, out, err };
}

const WRITES = [
  {
    argv: ["plan-register", "--issue", "ACME-1", "--document", DOCUMENT, "--version", "3"],
    path: "/legion/v1/plans/register",
    body: { issue: "ACME-1", artifactId: DOCUMENT, version: 3 },
    answer: { plan: { version: 3, tasks: [{ id: "build", role: "implementer", steps: [] }] } },
    says: "Version 3 of the plan of ACME-1 is registered.",
  },
  {
    argv: ["task", "take", "--issue", "ACME-2", "--task", "@plan"],
    path: "/legion/v1/tasks/take",
    body: { issue: "ACME-2", task: "@plan" },
    answer: { issue: "ACME-2", task: "plan", attempt: "attempt-7" },
    says: "Your team has the task plan of ACME-2 now, in attempt attempt-7.",
  },
  {
    argv: ["request-close", "--issue", "ACME-1", "--reason", "All its work is merged."],
    path: "/legion/v1/roots/close",
    body: { issue: "ACME-1", reason: "All its work is merged." },
    answer: {},
    says: "The request to close ACME-1 is saved.",
  },
];

describe("the architect's commands at the Legion daemon", () => {
  test("an agent of a pane signs with the key file that its launcher names", async () => {
    const key = launcherKey();
    const { url, received } = daemon(() => Response.json({}));
    const ran = await run(["request-close", "--issue", "ACME-1", "--reason", "moot"], {
      LEGION_DAEMON_URL: url,
      LEGION_PROCESS_KEY_FILE: join(key.dir, "key.pem"),
    });
    expect(ran).toMatchObject({ code: 0, err: "" });
    expect(received.at(-1)?.signedBy).toBe(key.holder);
  });

  test("a key file that is not there is named, and no request is sent", async () => {
    const { url, received } = daemon(() => Response.json({}));
    const ran = await run(["request-close", "--issue", "ACME-1", "--reason", "moot"], {
      LEGION_DAEMON_URL: url,
      LEGION_PROCESS_KEY_FILE: join(launcherKey().dir, "gone.pem"),
    });
    expect(ran.code).toBe(1);
    expect(ran.err).toContain("the key file that LEGION_PROCESS_KEY_FILE names: ENOENT");
    expect(received).toEqual([]);
  });

  for (const { argv, path, body, answer, says } of WRITES) {
    test(`${argv[0]} signs its request with the key of its process and the daemon's nonce`, async () => {
      const key = launcherKey();
      const { url, received } = daemon(() => Response.json(answer));
      const ran = await run(argv, { LEGION_DAEMON_URL: url, AGENT_SECRETS_KEY_DIR: key.dir });
      expect(ran).toMatchObject({ code: 0, err: "" });
      expect(ran.out).toContain(says);
      expect(received).toHaveLength(2);
      for (const call of received) {
        expect(call).toMatchObject({ method: "POST", path, body, signedBy: key.holder });
        expect(call.proof).toMatchObject({ htm: "POST", htu: `${url}${path}` });
        expect(call.authorization).toBeNull();
      }
      expect(received.map(({ proof }) => proof["nonce"])).toEqual([undefined, NONCE]);
      expect(received[0]?.proof["jti"]).not.toBe(received[1]?.proof["jti"]);
    });

    test(`${argv[0]} repeats the daemon's refusal and its code`, async () => {
      const { url, received } = daemon(() =>
        Response.json(
          { code: "ARCHITECT_REQUIRED", error: "this agent is the tester" },
          { status: 403 }
        )
      );
      const ran = await run(argv, {
        LEGION_DAEMON_URL: url,
        AGENT_SECRETS_KEY_DIR: launcherKey().dir,
      });
      expect(ran).toMatchObject({ code: 1, out: "" });
      expect(ran.err).toContain("this agent is the tester (ARCHITECT_REQUIRED)");
      expect(received).toHaveLength(2);
    });

    test(`${argv[0]} asks nobody in a dry run, in its help, or without a daemon or a key`, async () => {
      const { url, received } = daemon(() => Response.json(answer));
      const dir = launcherKey().dir;
      const dry = await run([...argv, "--dry-run"], {});
      expect(dry.code).toBe(0);
      expect(JSON.parse(dry.out)).toEqual({ method: "POST", path, body });
      expect((await run([...argv, "--help"], {})).out).toContain("LEGION_DAEMON_URL");
      const noDaemon = await run(argv, { AGENT_SECRETS_KEY_DIR: dir });
      expect(noDaemon.code).toBe(1);
      expect(noDaemon.err).toContain("LEGION_DAEMON_URL is not set");
      const noKey = await run(argv, { LEGION_DAEMON_URL: url });
      expect(noKey.code).toBe(1);
      expect(noKey.err).toContain(
        "neither LEGION_PROCESS_KEY_FILE nor AGENT_SECRETS_KEY_DIR is set"
      );
      expect(received).toEqual([]);
    });
  }

  test("plan-register sends the stopped, moved and archived tasks, and refuses a list of another form", async () => {
    const { url, received } = daemon(() => Response.json({ plan: { version: 4, tasks: [] } }));
    const env = { LEGION_DAEMON_URL: url, AGENT_SECRETS_KEY_DIR: launcherKey().dir };
    const argv = ["plan-register", "--issue", "ACME-1", "--document", DOCUMENT, "--version", "4"];
    const cancellations = [{ task: "probe", reason: "The plan no longer needs it." }];
    const ran = await run([...argv, `--cancellations=${JSON.stringify(cancellations)}`], env);
    expect(ran.code).toBe(0);
    expect(received.at(-1)?.body).toEqual({
      issue: "ACME-1",
      artifactId: DOCUMENT,
      version: 4,
      cancellations,
    });
    received.length = 0;
    for (const bad of [
      ["--cancellations", '[{"task":"probe"}]'],
      ["--transfers", "not JSON"],
      ["--archives", '{"task":"probe"}'],
      ["--version", "5"],
      ["--archives", "--dry-run"],
      ["--force"],
    ]) {
      const refused = await run([...argv, ...bad], env);
      expect(refused.code).toBe(2);
      expect(refused.err).toContain(bad[0] ?? "");
    }
    expect(received).toEqual([]);
  });

  test("plan-register registers the document that a slug names on the issue", async () => {
    const { url, received } = daemon(() => Response.json({}));
    const asked: string[][] = [];
    const code = await runArchitectCommand(
      "plan-register",
      ["plan-register", "--issue", "ACME-1", "--document", "plan-md", "--version", "2"],
      { LEGION_DAEMON_URL: url, AGENT_SECRETS_KEY_DIR: launcherKey().dir },
      {
        stdout: () => {},
        stderr: () => {},
        documentId: async (...names) => {
          asked.push(names);
          return DOCUMENT;
        },
      }
    );
    expect(code).toBe(0);
    expect(asked).toEqual([["ACME-1", "plan-md"]]);
    expect(received.at(-1)?.body).toEqual({ issue: "ACME-1", artifactId: DOCUMENT, version: 2 });
  });

  test("a write whose answer is lost says that the daemon may have done it, and is not sent again", async () => {
    const { url, received } = daemon(() => {
      for (const server of servers) server.stop(true);
      return new Response(null, { status: 500 });
    });
    const ran = await run(WRITES[1]?.argv ?? [], {
      LEGION_DAEMON_URL: url,
      AGENT_SECRETS_KEY_DIR: launcherKey().dir,
    });
    expect(ran.code).toBe(1);
    expect(ran.err).toContain("It may have done it. Read ACME-2 in Dispatch");
    expect(received).toHaveLength(2);
  });

  test("a flag without its value takes no other flag for it, and text that begins with dashes needs the equals sign", async () => {
    const { url, received } = daemon(() => Response.json({}));
    const env = { LEGION_DAEMON_URL: url, AGENT_SECRETS_KEY_DIR: launcherKey().dir };
    for (const rest of [["--reason", "--dry-ruun"], ["--reason", "--help=1"], ["--reason"]]) {
      const refused = await run(["request-close", "--issue", "ACME-1", ...rest], env);
      expect(refused).toMatchObject({ code: 2, out: "" });
      expect(refused.err).toContain("--reason needs a value");
    }
    expect(received).toEqual([]);
    expect((await run(["request-close", "--issue", "ACME-1", "--reason=--done"], env)).code).toBe(
      0
    );
    expect(received.at(-1)?.body).toEqual({ issue: "ACME-1", reason: "--done" });
  });

  const refusedConnection = () =>
    Object.assign(new Error("Unable to connect"), { code: "ConnectionRefused" });
  const challenge = (nonce: string) =>
    Response.json(
      { code: "USE_DPOP_NONCE", error: "sign the request again" },
      { status: 401, headers: { "DPoP-Nonce": nonce } }
    );
  /** Closes ACME-1 at a daemon that gives `answers` in turn. Time passes while the command sleeps, and by what an answer takes. */
  async function close(answers: readonly ((takes: (ms: number) => void) => Response)[]) {
    let at = 0;
    let err = "";
    let out = "";
    const sent: { at: number; nonce: unknown }[] = [];
    const code = await runArchitectCommand(
      "request-close",
      ["request-close", "--issue", "ACME-1", "--reason", "moot"],
      { LEGION_DAEMON_URL: "http://daemon.test", AGENT_SECRETS_KEY_DIR: launcherKey().dir },
      {
        stdout: (text) => {
          out += text;
        },
        stderr: (text) => {
          err += text;
        },
        documentId: async () => DOCUMENT,
        now: () => at,
        sleep: async (ms) => {
          at += ms;
        },
        fetchImpl: async (_url, init) => {
          const { proof } = openProof(new Headers(init?.headers).get("DPoP"));
          sent.push({ at, nonce: proof["nonce"] });
          const answer = answers[Math.min(sent.length, answers.length) - 1];
          if (answer === undefined) throw new Error("no answer is left");
          return answer((ms) => {
            at += ms;
          });
        },
      }
    );
    return { code, out, err, sent };
  }

  test("a daemon that takes no connection is asked for 50 seconds and not after them", async () => {
    const { code, err, sent } = await close([
      () => {
        throw refusedConnection();
      },
    ]);
    expect(code).toBe(1);
    expect(err).toContain("Nothing was done. Run the command again later.");
    expect(sent.length).toBeGreaterThan(10);
    expect(Math.max(...sent.map(({ at }) => at))).toBeLessThan(50_000);
  });

  for (const [answered, requests] of [
    [49_999, 2],
    [50_000, 1],
    [50_001, 1],
  ] as const) {
    test(`a challenge that comes after ${answered} ms is answered: ${requests === 2}`, async () => {
      const { code, err, sent } = await close([
        (takes) => {
          takes(answered);
          return challenge("n-1");
        },
        () => Response.json({}),
      ]);
      expect(sent).toHaveLength(requests);
      expect(code).toBe(requests === 2 ? 0 : 1);
      if (requests === 1) expect(err).toContain("Nothing was done. Run the command again later.");
    });
  }

  test("a connection refused after the daemon's challenge sends the same nonce again", async () => {
    const { code, sent } = await close([
      () => challenge("n-1"),
      () => {
        throw refusedConnection();
      },
      () => Response.json({}),
    ]);
    expect(code).toBe(0);
    expect(sent.map(({ nonce }) => nonce)).toEqual([undefined, "n-1", "n-1"]);
  });

  test("a second challenge ends the command, and says that nothing was done", async () => {
    const { code, err, sent } = await close([() => challenge("n-1"), () => challenge("n-2")]);
    expect(code).toBe(1);
    expect(err).toContain("Nothing was done. Run the command again.");
    expect(sent).toHaveLength(2);
  });

  test("an answer that breaks off after its headers, or is not the daemon's, is never called done", async () => {
    const broken = Response.json({});
    broken.text = async () => {
      throw Object.assign(new Error("reset"), { code: "ECONNREFUSED" });
    };
    for (const answer of [broken, new Response("<html>"), Response.json([])]) {
      const { code, out, err, sent } = await close([() => answer]);
      expect({ code, out }).toEqual({ code: 1, out: "" });
      expect(err).toContain("Read ACME-1 in Dispatch before you run the command again");
      expect(sent).toHaveLength(1);
    }
  });

  test("start-state reads why an issue does not start, and names one that Legion does not know", async () => {
    const { url, received } = daemon(() =>
      Response.json({
        issues: {
          "ACME-3": {
            phase: "admitted",
            status: "todo",
            why: { state: "blocked", reason: "ACME-2 blocks it" },
          },
          "ACME-4": { phase: "implementing", status: "in_progress" },
        },
      })
    );
    const env = { LEGION_DAEMON_URL: url, AGENT_SECRETS_KEY_DIR: launcherKey().dir };
    const read = async (issue: string) => await run(["start-state", "--issue", issue], env);
    expect(await read("ACME-3")).toEqual({
      code: 0,
      out: "ACME-3 (phase admitted, status todo): blocked: ACME-2 blocks it\n",
      err: "",
    });
    expect((await read("ACME-4")).out).toContain("Legion records nothing that holds it back");
    expect((await read("ACME-9")).out).toContain("Legion has no record of ACME-9");
    expect(
      received.every(({ method, path }) => `${method} ${path}` === "GET /legion/v1/state")
    ).toBe(true);
  });
});
