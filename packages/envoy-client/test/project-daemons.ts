import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";

export interface ProjectDaemons {
  readonly env: Readonly<Record<string, string>>;
  request(
    server: string,
    project: string,
    method: string,
    route: string,
    body: unknown
  ): Promise<void>;
  stop(): Promise<void>;
}

async function thumbprintedKey() {
  const key = await newDpopKey();
  const { crv, kty, x, y } = key.publicJwk;
  const thumbprint = createHash("sha256")
    .update(JSON.stringify({ crv, kty, x, y }))
    .digest("base64url");
  return { key, thumbprint };
}

export async function projectDaemons(work: string): Promise<ProjectDaemons> {
  const { key, thumbprint } = await thumbprintedKey();
  const account = fixtureSecret("dispatch-account");
  const accountFile = path.join(work, "broker-account-token");
  writeFileSync(accountFile, `${account}\n`, { mode: 0o600 });
  const projectOf = new Map<string, string>();
  const tokenOf = new Map<string, string>();
  const broker = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      if (
        new URL(request.url).pathname !== "/v1/oauth/introspect" ||
        request.headers.get("Authorization") !== `Bearer ${account}`
      ) {
        return new Response("unexpected broker request", { status: 400 });
      }
      const project = projectOf.get(new URLSearchParams(await request.text()).get("token") ?? "");
      if (project === undefined) return Response.json({ active: false });
      return Response.json({
        active: true,
        session: `legion-daemon:${project}`,
        person: "operator@example.test",
        project_scope: "named",
        projects: [project],
        scope: "legion-status",
        client_id: "dispatch-token-exchange",
        jkt: thumbprint,
        exp: Math.floor(Date.now() / 1000) + 3600,
        valid_for: 8,
      });
    },
  });
  return {
    env: {
      DISPATCH_AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
      DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: accountFile,
    },
    async request(server, project, method, route, body) {
      const token = tokenOf.get(project) ?? fixtureSecret("daemon");
      tokenOf.set(project, token);
      projectOf.set(token, project);
      const url = `${server}${route}`;
      const response = await fetch(url, {
        method,
        headers: {
          "Content-Type": "application/json",
          Authorization: `DPoP ${token}`,
          DPoP: await key.proof({ method, url, accessToken: token }),
        },
        body: JSON.stringify(body),
      });
      if (!response.ok) {
        throw new Error(
          `${method} ${route} as the daemon of ${project}: ${response.status} ${await response.text()}`
        );
      }
    },
    stop: () => broker.stop(true),
  };
}
