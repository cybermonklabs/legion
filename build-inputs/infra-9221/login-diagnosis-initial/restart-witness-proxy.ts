import type { DispatchProcess } from "./harness-processes";
import { relayHttp } from "./http-relay";

type Mode = "hold" | "commit" | "forward";
export interface CommentAttempt {
  method: string;
  path: string;
  upstream: DispatchProcess;
  key: string | null;
  body: string;
  status: number | null;
  mode: Mode;
  arrivedAt: number;
  clientClosed: boolean;
}

let witness: {
  path: string;
  modes: Record<DispatchProcess, Mode>;
  attempts: CommentAttempt[];
  holds: Array<() => void>;
} | undefined;

function release() {
  for (const finish of witness?.holds.splice(0) ?? []) finish();
}

export async function restartWitnessControl(request: Request): Promise<Response> {
  if (request.method === "GET") {
    return witness === undefined ? new Response(null, { status: 404 }) : Response.json(witness.attempts);
  }
  if (request.method !== "POST") return new Response(null, { status: 405 });
  const input = await request.json() as { path?: string; a?: Mode; b?: Mode; finish?: boolean };
  if (input.finish) {
    release();
    witness = undefined;
    return new Response(null, { status: 204 });
  }
  if (input.path !== undefined) {
    if (!/^\/api\/v1\/issues\/[A-Z]+-[0-9]+\/comments$/.test(input.path)) {
      return new Response("Unexpected witness path", { status: 400 });
    }
    release();
    witness = { path: input.path, modes: { a: "hold", b: "hold" }, attempts: [], holds: [] };
  }
  if (witness === undefined) return new Response(null, { status: 409 });
  if (input.a !== undefined) witness.modes.a = input.a;
  if (input.b !== undefined) witness.modes.b = input.b;
  return new Response(null, { status: 204 });
}

export async function restartWitnessComment(
  request: Request, target: DispatchProcess, url: URL, headers: Headers, body: ArrayBuffer | undefined,
): Promise<Response | undefined> {
  const active = witness;
  if (active === undefined || request.method !== "POST" || url.pathname !== active.path) return;
  const mode = active.modes[target];
  const attempt: CommentAttempt = {
    mode, upstream: target, method: request.method, path: url.pathname + url.search,
    key: headers.get("idempotency-key"), body: new TextDecoder().decode(body), status: null,
    arrivedAt: Date.now(), clientClosed: request.signal.aborted,
  };
  active.attempts.push(attempt);
  request.signal.addEventListener("abort", () => { attempt.clientClosed = true; }, { once: true });
  console.log("witness-arrived", JSON.stringify(attempt));
  const hold = Promise.withResolvers<void>();
  if (mode !== "forward") active.holds.push(hold.resolve);
  if (mode !== "hold") {
    const response = await relayHttp(request, url, headers, body, null);
    attempt.status = response.status;
    console.log("witness-server-response", JSON.stringify(attempt));
    if (mode === "forward") {
      if (!response.ok) {
        void response.clone().text().then((responseBody) => {
          console.log("witness-refusal-body", JSON.stringify({ key: attempt.key, status: attempt.status, responseBody }));
        });
      }
      return response;
    }
    await response.body?.cancel();
  }
  await hold.promise;
  return Response.json({ error: "Test proxy withheld comment response" }, { status: 503 });
}
