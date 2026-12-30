import { mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { fakeDeciderFiles } from "./harness-decisions";
import { harnessPorts } from "./harness-ports";

export interface FakeDecisions {
  readonly yes: readonly string[];
  readonly picks: Readonly<Record<string, string>>;
}

interface WireQuestion {
  readonly type?: string;
  readonly criteria?: Readonly<Record<string, unknown>>;
}

interface WireRequest {
  readonly model?: string;
  readonly questions?: Readonly<Record<string, WireQuestion>>;
}

const usual = ["unchanged", "open", "any", "none"];

const nothingDecided: FakeDecisions = { picks: {}, yes: [] };

let decisions = nothingDecided;

function plannedWrite(): string | undefined {
  if (decisions.picks.writes !== undefined) return undefined;
  const operations = decisions.yes.filter((id) => id.startsWith("op:"));
  if (decisions.yes.includes("beyond") || operations.some((id) => id !== "op:create")) {
    return "other";
  }
  return operations.includes("op:create") ? "new_issues" : undefined;
}

function decide(id: string, question: WireQuestion): Record<string, unknown> {
  const planned = plannedWrite();
  if (question.type === "noul") {
    const yes = decisions.yes.includes(id) || (id === "instructs" && planned !== undefined);
    return { confidence: 1, noul: yes ? 1 : 0, type: "noul" };
  }
  const options = Object.keys(question.criteria ?? {}).sort();
  const picked =
    decisions.picks[id] ??
    decisions.picks[`${id.split(":")[0]}:*`] ??
    (id === "writes" ? planned : undefined);
  const choice =
    picked !== undefined && options.includes(picked)
      ? picked
      : (usual.find((option) => options.includes(option)) ?? options[0] ?? "");
  return { choice, confidence: 1, type: question.type ?? "choice" };
}

async function answer(incoming: Request): Promise<Response> {
  let asked: WireRequest;
  try {
    asked = (await incoming.json()) as WireRequest;
  } catch (error) {
    return Response.json(
      { message: `the request is no JSON object: ${String(error)}` },
      { status: 400 }
    );
  }
  const answers = Object.fromEntries(
    Object.entries(asked.questions ?? {}).map(([id, question]) => [id, decide(id, question)])
  );
  return Response.json({
    answers,
    model: asked.model ?? "",
    usage: { input_tokens: 1, output_tokens: 1 },
  });
}

function isDecisions(value: unknown): value is FakeDecisions {
  if (typeof value !== "object" || value === null) return false;
  const { picks, yes } = value as Record<string, unknown>;
  return (
    Array.isArray(yes) &&
    yes.every((id) => typeof id === "string") &&
    typeof picks === "object" &&
    picks !== null &&
    Object.values(picks).every((pick) => typeof pick === "string")
  );
}

const made = mkdtempSync(join(tmpdir(), "dispatch-e2e-decider-"));
const keyFile = join(made, "key.pem");
const certFile = join(made, "cert.pem");
const openssl = Bun.spawnSync(
  [
    "openssl",
    "req",
    "-x509",
    "-newkey",
    "ec",
    "-pkeyopt",
    "ec_paramgen_curve:P-256",
    "-nodes",
    "-days",
    "2",
    "-subj",
    "/CN=127.0.0.1",
    "-addext",
    "subjectAltName=IP:127.0.0.1",
    "-keyout",
    keyFile,
    "-out",
    certFile,
  ],
  { stderr: "pipe", stdout: "ignore" }
);
if (openssl.exitCode !== 0) {
  rmSync(made, { force: true, recursive: true });
  throw new Error(`openssl made no certificate: ${openssl.stderr.toString()}`);
}
writeFileSync(join(made, "token"), "stand-in\n");

const server = Bun.serve({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: harnessPorts().fakeDecider.port,
  tls: { cert: readFileSync(certFile, "utf8"), key: readFileSync(keyFile, "utf8") },
  async fetch(request) {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname === "/v1/systemone") {
      return answer(request);
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/decisions") {
      const asked: unknown = await request.json();
      if (!isDecisions(asked)) {
        return Response.json(
          { message: "the decisions are {yes: [question id], picks: {question id: option}}" },
          { status: 400 }
        );
      }
      decisions = asked;
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/reset") {
      decisions = nothingDecided;
      return Response.json({ ok: true });
    }
    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return Response.json({ message: "not found" }, { status: 404 });
  },
});

const port = server.port;
if (port === undefined) {
  throw new Error("the stand-in decision model listens on no port");
}
const files = fakeDeciderFiles(port);
rmSync(files.dir, { force: true, recursive: true });
renameSync(made, files.dir);
process.on("exit", () => rmSync(files.dir, { force: true, recursive: true }));
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => process.exit(0));
}

console.log(`fake decider listener on 127.0.0.1:${port}`);
