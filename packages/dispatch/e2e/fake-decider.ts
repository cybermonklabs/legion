import { mkdirSync, rmSync, writeFileSync } from "node:fs";

import { fakeDeciderFiles } from "./harness-decisions";
import { harnessPorts } from "./harness-ports";
import { throwawayCertificate } from "./throwaway-certificate";

export interface FakeDecisions {
  readonly yes: readonly string[];
  readonly picks: Readonly<Record<string, string>>;
  readonly lateMs?: number;
}

export interface FakeDecisionRequests {
  readonly count: number;
}

interface WireQuestion {
  readonly type?: string;
  readonly criteria?: Readonly<Record<string, unknown>>;
}

interface WireRequest {
  readonly model?: string;
  readonly questions?: Readonly<Record<string, WireQuestion>>;
}

const usual = ["unchanged", "open", "any", "none", "same"];

const LINE_NOULS: Readonly<Record<string, readonly string[]>> = {
  acts: ["do", "file"],
  finds: ["search"],
};

function lineWanted(): string {
  const picked = decisions.picks.wants;
  if (picked !== undefined) return picked;
  const writes = decisions.yes.filter((id) => id.startsWith("op:"));
  if (writes.length > 0) return writes.every((id) => id === "op:create") ? "file" : "do";
  return decisions.yes.includes("asks") ? "ask" : "search";
}

const nothingDecided: FakeDecisions = { picks: {}, yes: [] };

let decisions = nothingDecided;

let received = 0;

function decide(id: string, question: WireQuestion): Record<string, unknown> {
  if (question.type === "noul") {
    const yes =
      decisions.yes.includes(id) ||
      id.startsWith("fits:") ||
      (LINE_NOULS[id]?.includes(lineWanted()) ?? false);
    return { confidence: 1, noul: yes ? 1 : 0, type: "noul" };
  }
  const options = Object.keys(question.criteria ?? {}).sort();
  const picked =
    id === "wants"
      ? lineWanted()
      : (decisions.picks[id] ??
        decisions.picks[`${id.split(":")[0]}:*`] ??
        (id === "written" ? (lineWanted() === "search" ? "name" : "asks") : undefined));
  const choice =
    picked !== undefined && options.includes(picked)
      ? picked
      : (usual.find((option) => options.includes(option)) ?? options[0] ?? "");
  return {
    choice,
    confidence: 1,
    probabilities: { [choice]: 1 },
    type: question.type ?? "choice",
  };
}

async function answer(incoming: Request): Promise<Response> {
  received++;
  const late = decisions.lateMs;
  if (late !== undefined) await Bun.sleep(late);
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
  const { lateMs, picks, yes } = value as Record<string, unknown>;
  return (
    Array.isArray(yes) &&
    yes.every((id) => typeof id === "string") &&
    typeof picks === "object" &&
    picks !== null &&
    Object.values(picks).every((pick) => typeof pick === "string") &&
    (lateMs === undefined || (typeof lateMs === "number" && lateMs >= 0))
  );
}

const certificate = throwawayCertificate(["127.0.0.1"]);

const server = Bun.serve({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: harnessPorts().fakeDecider.port,
  tls: certificate,
  async fetch(request) {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname === "/v1/systemone") {
      return answer(request);
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/decisions") {
      const asked: unknown = await request.json();
      if (!isDecisions(asked)) {
        return Response.json(
          {
            message:
              "the decisions are {yes: [question id], picks: {question id: option}, lateMs?: milliseconds}",
          },
          { status: 400 }
        );
      }
      decisions = asked;
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/reset") {
      decisions = nothingDecided;
      received = 0;
      return Response.json({ ok: true });
    }
    if (request.method === "GET" && url.pathname === "/__fixture/requests") {
      return Response.json({ count: received } satisfies FakeDecisionRequests);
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
mkdirSync(files.dir, { recursive: true });
writeFileSync(files.cert, certificate.cert);
writeFileSync(files.token, "stand-in\n");
process.on("exit", () => rmSync(files.dir, { force: true, recursive: true }));
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => process.exit(0));
}

console.log(`fake decider listener on 127.0.0.1:${port}`);
