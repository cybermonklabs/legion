import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { startFakeDispatch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { specCheckResultCommand } from "../dispatch-commands/spec-check-results";
import {
  DispatchClient,
  DispatchServiceError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";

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

function reportServer(response: () => Response, prefix = "") {
  const requests: { method: string; path: string; authenticated: boolean }[] = [];
  const server = startFakeDispatch({
    handler(call) {
      requests.push({
        method: call.method,
        path: call.url.pathname,
        authenticated: call.headers.has("authorization"),
      });
      return response();
    },
  });
  const client = new DispatchClient(
    server.url + prefix,
    bearerCredential(fixtureSecret("cireport")),
    fetch,
    { retryNoRoute: false }
  );
  return { server, client, requests };
}

for (const kind of ["ci-targets", "ci-selections"] as const) {
  for (const prefix of ["", "/wrong-base"]) {
    test(`the captured old-main router answer fails ${kind} at base ${prefix || "/"} after its authenticated POST`, async () => {
      const { server, client, requests } = reportServer(
        () => new Response(capture.body, { status: capture.status, headers: capture.headers }),
        prefix
      );
      try {
        const error = await specCheckResultCommand(client, {
          project: "ACME",
          [kind === "ci-targets" ? "bazel_targets" : "bazel_selection"]: payload,
        }).catch((thrown: unknown) => thrown);
        expect(error).toBeInstanceOf(DispatchServiceError);
        expect(error).toMatchObject({ status: 404, code: "NOT_FOUND" });
        expect(requests).toEqual([
          { method: "POST", path: `${prefix}/api/v1/projects/ACME/${kind}`, authenticated: true },
        ]);
      } finally {
        server.stop();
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
]) {
  test(`a ${row.name} is an error`, async () => {
    const { server, client, requests } = reportServer(() =>
      Response.json(
        { code: row.code, error: row.error },
        {
          status: row.status,
          headers: row.proxy
            ? { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": row.code }
            : {},
        }
      )
    );
    try {
      await expect(
        specCheckResultCommand(client, { project: "ACME", bazel_targets: payload })
      ).rejects.toThrow();
      expect(requests.map((request) => request.method)).toEqual(["POST"]);
    } finally {
      server.stop();
    }
  });
}

test("a report whose successful answer names no write key remains an unknown-outcome error", async () => {
  const { server, client, requests } = reportServer(() =>
    Response.json({ id: "not-an-acknowledged-report" }, { status: 201 })
  );
  try {
    await expect(
      specCheckResultCommand(client, { project: "ACME", bazel_targets: payload })
    ).rejects.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(requests.map((request) => request.method)).toEqual(["POST"]);
  } finally {
    server.stop();
  }
});
