import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { bearerCredential } from "../bearer";
import { specCheckResultCommand } from "../dispatch-commands/spec-check-results";
import { DispatchClient, DispatchWriteUnsettledError } from "../dispatch-http";

const capture = JSON.parse(
  readFileSync(
    new URL("../../test/fixtures/ci-target-report/old-main-router-not-found.json", import.meta.url),
    "utf8"
  )
) as { status: number; headers: Record<string, string>; body: string };
const payload = readFileSync(
  new URL("../../test/fixtures/ci-target-report/request.json", import.meta.url),
  "utf8"
);

for (const kind of ["ci-targets", "ci-selections"] as const) {
  for (const prefix of ["", "/wrong-base"]) {
    test(`the captured old-main router answer skips ${kind} at base ${prefix || "/"} only after its authenticated POST`, async () => {
      const requests: { method: string; path: string; authenticated: boolean }[] = [];
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        fetch(request) {
          requests.push({
            method: request.method,
            path: new URL(request.url).pathname,
            authenticated: request.headers.has("authorization"),
          });
          return new Response(capture.body, { status: capture.status, headers: capture.headers });
        },
      });
      try {
        const client = new DispatchClient(
          server.url.origin + prefix,
          bearerCredential(fixtureSecret("cireport")),
          fetch,
          { retryNoRoute: false }
        );
        const answer = await specCheckResultCommand(client, {
          project: "ACME",
          [kind === "ci-targets" ? "bazel_targets" : "bazel_selection"]: payload,
        });
        const skipped = {
          skipped_missing_route: `POST ${prefix}/api/v1/projects/ACME/${kind}`,
          status: 404,
          code: "NOT_FOUND",
        };
        expect(JSON.parse(answer.text)).toEqual(skipped);
        expect(answer.details).toEqual({ project: "ACME", ...skipped });
        expect(answer.text).not.toContain(server.url.origin);
        expect(requests).toEqual([
          { method: "POST", path: `${prefix}/api/v1/projects/ACME/${kind}`, authenticated: true },
        ]);
      } finally {
        server.stop(true);
      }
    });
  }
}

for (const row of [
  {
    name: "unknown report project",
    status: 404,
    code: "CI_REPORT_PROJECT_NOT_FOUND",
    error: "the report project is not known",
  },
  { name: "ordinary resource not found", status: 404, code: "NOT_FOUND", error: "not found" },
  {
    name: "authentication refused",
    status: 401,
    code: "AUTH_REQUIRED",
    error: "authenticate this request",
  },
  {
    name: "scope refused",
    status: 403,
    code: "RESULTS_ONLY_TOKEN",
    error: "this route does not accept the credential",
  },
  {
    name: "proxy refused",
    status: 403,
    code: "REQUEST_NOT_ALLOWED",
    error: "the proxy refused the request",
    proxy: true,
  },
  {
    name: "proxy router-shaped refusal",
    status: 404,
    code: "NOT_FOUND",
    error: "no route for POST /api/v1/projects/ACME/ci-targets",
    proxy: true,
  },
  {
    name: "router-shaped error with another status",
    status: 400,
    code: "NOT_FOUND",
    error: "no route for POST /api/v1/projects/ACME/ci-targets",
  },
]) {
  test(`a ${row.name} is an error, never a missing-route skip`, async () => {
    const methods: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        methods.push(request.method);
        return Response.json(
          { code: row.code, error: row.error },
          {
            status: row.status,
            headers: row.proxy
              ? { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": row.code }
              : {},
          }
        );
      },
    });
    try {
      const client = new DispatchClient(
        server.url.origin,
        bearerCredential(fixtureSecret("cireport")),
        fetch,
        { retryNoRoute: false }
      );
      await expect(
        specCheckResultCommand(client, { project: "ACME", bazel_targets: payload })
      ).rejects.toThrow();
      expect(methods).toEqual(["POST"]);
    } finally {
      server.stop(true);
    }
  });
}

test("a report whose successful answer names no write key remains an unknown-outcome error", async () => {
  const methods: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      methods.push(request.method);
      return Response.json({ id: "not-an-acknowledged-report" }, { status: 201 });
    },
  });
  try {
    const client = new DispatchClient(
      server.url.origin,
      bearerCredential(fixtureSecret("cireport")),
      fetch,
      { retryNoRoute: false }
    );
    await expect(
      specCheckResultCommand(client, { project: "ACME", bazel_targets: payload })
    ).rejects.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(methods).toEqual(["POST"]);
  } finally {
    server.stop(true);
  }
});
