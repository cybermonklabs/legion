import { onTestFinished } from "bun:test";
import { once } from "node:events";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import type { RequestCredential } from "../src/bearer";

interface Taken {
  readonly request: string;
  readonly proof: string;
  readonly key: string | undefined;
  readonly outcome: "answered" | "cut" | "refused";
}

export async function spendsEachProof(cut: number, answer: unknown) {
  const taken: Taken[] = [];
  const spent = new Set<string>();
  const server = createServer((request, response) => {
    const proof = String(request.headers["dpop"]);
    const header = request.headers[IDEMPOTENCY_KEY_HEADER.toLowerCase()];
    const key = typeof header === "string" ? header : undefined;
    const outcome = spent.has(proof) ? "refused" : taken.length + 1 === cut ? "cut" : "answered";
    spent.add(proof);
    taken.push({ request: `${request.method} ${request.url}`, proof, key, outcome });
    request.resume().once("end", () => {
      if (outcome === "cut") {
        request.socket.destroy();
        return;
      }
      if (outcome === "refused") {
        response.writeHead(401, { "Content-Type": "application/json" });
        response.end(
          JSON.stringify({ code: "BROKER_TOKEN_PROOF_INVALID", error: "the proof was used before" })
        );
        return;
      }
      response.writeHead(200, {
        "Content-Type": "application/json",
        ...(key === undefined ? {} : { [IDEMPOTENCY_KEY_HEADER]: key }),
      });
      response.end(JSON.stringify(answer));
    });
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  onTestFinished(() => {
    server.close();
    server.closeAllConnections();
  });
  return { url: `http://127.0.0.1:${(server.address() as AddressInfo).port}`, taken };
}

export function newProofEachTime(): RequestCredential {
  let made = 0;
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: "DPoP secret", DPoP: `proof-${++made}` }),
    secret: () => "secret",
  };
}
