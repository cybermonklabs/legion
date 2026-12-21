import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { EXCHANGE_CLIENT_ID, FORM_SESSION, TOKEN_PATH } from "@legion/cipher-client/wire";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";

interface SessionGrant {
  readonly person: string;
  readonly project_scope: string;
  readonly projects?: readonly string[];
  readonly scope: string;
}

// Only the broker is a stand-in. Dispatch verifies the proof against the key carried by its token.
export function startDispatchSessionBroker(
  projectedToken: string,
  accountToken: string,
  grants: Readonly<Record<string, SessionGrant>>
): Bun.Server<undefined> {
  const tokens = new Map<string, { jkt: string; session: string; grant: SessionGrant }>();
  return Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      if (request.method !== "POST") return new Response(null, { status: 405 });
      const path = new URL(request.url).pathname;
      const form = new URLSearchParams(await request.text());
      if (path === TOKEN_PATH) {
        const session = form.get(FORM_SESSION);
        const header = request.headers.get("DPoP")?.split(".")[0];
        if (
          form.get("subject_token") !== projectedToken ||
          session === null ||
          !header ||
          !Object.hasOwn(grants, session)
        ) {
          return new Response(null, { status: 400 });
        }
        const grant = grants[session];
        if (!grant) return new Response(null, { status: 400 });
        const { jwk } = JSON.parse(Buffer.from(header, "base64url").toString("utf8"));
        const token = fixtureSecret("broker");
        tokens.set(token, { session, jkt: await thumbprintOf(jwk), grant });
        return Response.json({
          access_token: token,
          token_type: "DPoP",
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          expires_in: 300,
        });
      }
      if (path === "/v1/oauth/introspect") {
        if (request.headers.get("Authorization") !== `Bearer ${accountToken}`) {
          return new Response(null, { status: 401 });
        }
        const token = tokens.get(form.get("token") ?? "");
        if (token === undefined) return Response.json({ active: false });
        return Response.json({
          active: true,
          session: token.session,
          jkt: token.jkt,
          ...token.grant,
          client_id: EXCHANGE_CLIENT_ID,
          exp: Math.floor(Date.now() / 1000) + 300,
        });
      }
      return new Response(null, { status: 404 });
    },
  });
}
