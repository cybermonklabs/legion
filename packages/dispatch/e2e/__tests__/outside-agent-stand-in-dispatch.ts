import { appendFileSync, existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";

interface Settings {
  readonly nonce: string;
  readonly state: string;
  readonly commit: string;
  readonly fullLogin: string;
  readonly fullToken: string;
  readonly linkToken: string;
  readonly proxyRepository: string;
}

const settings = JSON.parse(process.env.OUTSIDE_STAND_IN_DISPATCH ?? "{}") as Settings;
const seen = join(settings.state, "dispatch-seen");
const listFile = join(settings.state, "listed");
const browserGate = existsSync(join(settings.state, "browser"));
const people = (): string[] =>
  browserGate
    ? readFileSync(listFile, "utf8")
        .split("\n")
        .filter((line) => line !== "")
    : ["outside-e2e@example.com"];

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const path = url.pathname;
    if (path === "/_ready") return new Response(settings.nonce);
    appendFileSync(seen, `${request.method} ${path}\n`);
    if (path === "/healthz") {
      return Response.json({
        ok: true,
        commit: settings.commit,
        fleet_commit: settings.commit,
      });
    }
    const proxyRuns = `GET /api/github/rest/repos/${settings.proxyRepository}/actions/runs`;
    if (request.headers.get("authorization") === `Bearer ${settings.fullToken}`) {
      const route = `${request.method} ${path}`;
      if (route === "GET /api/v1/whoami") {
        return Response.json({ kind: "user", login: settings.fullLogin, scopes: ["person"] });
      }
      if (route === "GET /api/v1/credential-grants" && url.searchParams.get("approver") === "me") {
        return new Response(readFileSync(join(settings.state, "full-grants.json")), {
          headers: { "Content-Type": "application/json" },
        });
      }
      if (route === proxyRuns) {
        return Response.json({ total_count: 0, workflow_runs: [] });
      }
      return Response.json({ code: "UNAUTHENTICATED" }, { status: 401 });
    }
    if (request.headers.get("cookie") !== "session=full") {
      return Response.json({ code: "UNAUTHENTICATED" }, { status: 401 });
    }
    if (request.method !== "GET" && request.headers.get("origin") !== url.origin) {
      return Response.json(
        { code: "ORIGIN_REFUSED", error: "invalid request origin" },
        { status: 403 }
      );
    }
    const body = (await request.json().catch(() => ({}))) as Record<string, unknown>;
    const code = typeof body.code === "string" ? body.code : "";
    const route = `${request.method} ${path}`;
    if (route === "GET /api/v1/whoami") {
      return Response.json({
        kind: "user",
        login: settings.fullLogin,
        scopes: ["person", "approve"],
      });
    }
    if (route === "GET /api/v1/projects/EXAMPLE/access") {
      return Response.json({ people: people() });
    }
    const person = /^\/api\/v1\/projects\/EXAMPLE\/access\/people\/([^/]+)(\/invitations)?$/.exec(
      path
    );
    if (browserGate && person !== null) {
      const address = decodeURIComponent(person[1] ?? "");
      const named = people().includes(address);
      if (person[2] !== undefined && request.method === "POST") {
        if (!named) return Response.json({ code: "PERSON_NOT_LISTED" }, { status: 409 });
        const link = `https://dispatch.edge.example/enroll#${settings.linkToken}-${crypto.randomUUID()}`;
        appendFileSync(join(settings.state, "links"), `${link}\n`);
        return Response.json(
          { url: link, made_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-02T00:00:00Z" },
          { status: 201 }
        );
      }
      if (person[2] === undefined && request.method === "PUT") {
        if (!named) appendFileSync(listFile, `${address}\n`);
        return Response.json({ people: people() });
      }
      if (person[2] === undefined && request.method === "DELETE") {
        const kept = people().filter((each) => each !== address);
        writeFileSync(listFile, kept.map((each) => `${each}\n`).join(""));
        writeFileSync(join(settings.state, "removed"), "");
        return Response.json({ people: kept });
      }
    }
    if (route === "POST /api/v1/me/agent-tokens") {
      return Response.json(
        { id: "token-1", name: body.name, token: "dsp_plaintext" },
        { status: 201 }
      );
    }
    if (route === "DELETE /api/v1/me/agent-tokens/token-1")
      return new Response(null, { status: 204 });
    if (route === "POST /api/v1/credential-requests/machine-lookup") {
      return Response.json({ record_id: `record-${code}` });
    }
    if (route === `POST /api/v1/credential-requests/record-${code}/approve`) {
      writeFileSync(join(settings.state, `approved-${code}`), "");
      return Response.json({ credential_id: `cred-${code.toLowerCase()}` });
    }
    if (route.startsWith("POST /api/v1/machine-logins/cred-")) return Response.json({});
    if (route === proxyRuns) {
      return Response.json({ total_count: 0, workflow_runs: [] });
    }
    return Response.json({ code: "NOT_FOUND" }, { status: 404 });
  },
});
writeFileSync(join(settings.state, "dispatch-port.writing"), String(server.port));
renameSync(join(settings.state, "dispatch-port.writing"), join(settings.state, "dispatch-port"));
