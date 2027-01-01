import { expect, test } from "bun:test";

import { mintAndRevoke } from "./acceptance/outside-agent-probe";

const minted = { status: 201, body: { id: "token-1" } };

function server(
  mint: { status: number; body: unknown },
  revoke: () => Promise<{ status: number; body: unknown }>
) {
  const asked: string[] = [];
  const ask = (method: string, path: string) => {
    asked.push(`${method} ${path}`);
    return method === "POST" ? Promise.resolve(mint) : revoke();
  };
  return { ask, asked };
}

test("the probe revokes the token it made at /api/v2/tokens/{id}, and prints the revoke's status", async () => {
  const { ask, asked } = server(minted, async () => ({ status: 204, body: "" }));
  expect(await mintAndRevoke(ask)).toEqual({ status: 201, code: null, detail: null, revoked: 204 });
  expect(asked).toEqual(["POST /api/v2/me/agent-tokens", "DELETE /api/v2/tokens/token-1"]);
});

test("the probe prints the status of a refused revoke", async () => {
  const { ask } = server(minted, async () => ({
    status: 404,
    body: { code: "AGENT_TOKEN_NOT_FOUND" },
  }));
  expect(await mintAndRevoke(ask)).toMatchObject({ status: 201, revoked: 404 });
});

test("the probe prints no status for a revoke that got no answer", async () => {
  const { ask } = server(minted, () => Promise.reject(new Error("no answer")));
  expect(await mintAndRevoke(ask)).toMatchObject({ status: 201, revoked: null });
});

test("the probe revokes nothing when the mint is refused", async () => {
  const { ask, asked } = server(
    { status: 403, body: { code: "OAUTH_SCOPE_REQUIRED", error: "no" } },
    async () => ({ status: 204, body: "" })
  );
  expect(await mintAndRevoke(ask)).toEqual({
    status: 403,
    code: "OAUTH_SCOPE_REQUIRED",
    detail: "no",
  });
  expect(asked).toEqual(["POST /api/v2/me/agent-tokens"]);
});
