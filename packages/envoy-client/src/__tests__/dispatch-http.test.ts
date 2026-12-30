import { describe, expect, onTestFinished, setSystemTime, test } from "bun:test";
import { type AddressInfo, createServer, type Socket } from "node:net";
import {
  type ArchitectureSource,
  CHECK_STATES_UNSETTLED,
  DISPATCH_ASKS_HEADER,
  type IssueSummary,
  type ItemBlocks,
  type Sleep,
  sleep,
  TRANSACTION_OUTCOME_UNKNOWN,
  TRANSACTION_TIMEOUT,
} from "@legion/contracts";
import { URL_NOT_PRINTED } from "@legion/contracts/log-text";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { holdDeadlines } from "@legion/test-fixtures/held-deadlines";
import { settled, until } from "@legion/test-fixtures/wait";
import { version as envoyClientVersion } from "../../package.json" with { type: "json" };
import { hang, type KeyedLayerOptions, keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { newProofEachTime, spendsEachProof } from "../../test/spent-proofs";
import { bearerCredential, type RequestCredential } from "../bearer";
import {
  CREDENTIAL_ECHOED,
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchCredentialEchoError,
  DispatchEmptyPathError,
  DispatchGatewayError,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchUnreachableError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  type SearchOptions,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { fakeSearchResponse } from "./fake-search-response";

interface RecordedRequest {
  readonly url: string;
  readonly init: RequestInit;
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function fakeFetch(responses: readonly Response[], layer: KeyedLayerOptions = {}) {
  const requests: RecordedRequest[] = [];
  const fetchImpl = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    requests.push({ url: String(input), init: init ?? {} });
    const response = responses[requests.length - 1];
    if (!response) throw new Error("unexpected request");
    return response;
  };
  return { fetchImpl: keyedLayer(fetchImpl, layer) as typeof fetch, requests };
}

function fakeClock() {
  const state = { at: 0, waits: [] as number[] };
  const writeRetry: DispatchWriteRetry = {
    ...DISPATCH_WRITE_RETRY,
    now: () => state.at,
    pause: async (ms) => {
      state.waits.push(ms);
      state.at += ms;
    },
  };
  return { state, writeRetry };
}

function refusal(status: number, code: string, retryAfter?: string, key?: string): Response {
  return new Response(JSON.stringify({ error: "busy", code }), {
    status,
    headers: {
      "Content-Type": "application/json",
      ...(retryAfter === undefined ? {} : { "Retry-After": retryAfter }),
      ...(key === undefined ? {} : { "Idempotency-Key": key }),
    },
  });
}

const keysOf = (requests: readonly RecordedRequest[]) =>
  requests.map(
    (request) => (request.init.headers as Record<string, string | undefined>)["Idempotency-Key"]
  );

function requestBody(request: RecordedRequest): unknown {
  return JSON.parse(request.init.body as string);
}

const noWait = async (_ms: number): Promise<void> => {};

function noRoutes(answer: Response): Response[] {
  return Array.from({ length: 4 }, () => answer.clone());
}

const actor = {
  kind: "session" as const,
  id: "session-1",
  origin: { host: "omp" as const, cwd: "/workspace", session_title: "Implement" },
};

describe("DispatchClient", () => {
  const issue = (key: string) => ({ key, title: key, status: "todo" }) as unknown as IssueSummary;

  test("returns Dispatch's full receipt for a bound plan role report", async () => {
    const run = "00000000-0000-4000-8000-000000000001";
    const input = {
      launch: 2,
      binding_id: "00000000-0000-4000-8000-000000000002",
      summary: "Checked the integration.",
      verdict: "pass" as const,
      commit: "c".repeat(40),
    };
    const receipt = {
      id: "00000000-0000-4000-8000-000000000003",
      issue: "DSP-1",
      run,
      launch: 2,
      session: "ses_checker",
      summary: "Checked the integration.",
      verdict: "pass",
      commit: "c".repeat(40),
      body: "",
      status: "accepted" as const,
      write_recipients: { known: true, items: [], event_ids: [42] },
    };
    const mismatched = [
      { ...receipt, issue: "DSP-2" },
      { ...receipt, run: "00000000-0000-4000-8000-000000000004" },
      { ...receipt, launch: 3 },
      { ...receipt, status: "applied" },
      { ...receipt, status: "returned" },
    ];
    const { fetchImpl, requests } = fakeFetch([
      ...mismatched.map((answer) => jsonResponse(answer)),
      jsonResponse(receipt),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    const key = "bound-report-attempt";
    const report = () => client.reportWorkflowRun("DSP-1", run, input, undefined, key);

    for (const _answer of mismatched) {
      const error = await report().catch((caught: unknown) => caught);
      expect(error).toMatchObject({ status: 200, code: "ANSWER_INVALID" });
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(messageFor(error)).toContain("Send the same handoff_complete report again");
    }
    const answer = await report();
    expect(requests).toHaveLength(6);
    const sent = requests.at(-1);
    expect(sent?.url).toBe(`http://dispatch.test/api/v2/issues/DSP-1/runs/${run}/reports`);
    expect(sent?.init.method).toBe("PUT");
    expect(keysOf(requests)).toEqual(Array.from({ length: 6 }, () => key));
    expect(requests.map(requestBody)).toEqual(Array.from({ length: 6 }, () => input));
    expect(answer).toEqual(receipt);
  });

  test("only an authenticated exact report read can show a later disposition", async () => {
    const run = "00000000-0000-4000-8000-000000000abc";
    const id = "00000000-0000-4000-8000-000000000def";
    const binding_id = "00000000-0000-4000-8000-000000000002";
    const history = {
      id,
      issue: "DSP-1",
      run,
      launch: 2,
      session: "ses_checker",
      summary: "Checked the integration.",
      body: "",
      status: "historical" as const,
    };
    const returned = {
      ...history,
      status: "returned" as const,
      reason: "Check the new head.",
    };
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse(history),
      jsonResponse(returned),
      jsonResponse(history),
      jsonResponse({ ...history, id: "00000000-0000-4000-8000-000000000003" }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    await expect(
      client.reportWorkflowRun(
        "DSP-1",
        run.toUpperCase(),
        { launch: 2, binding_id, summary: history.summary },
        undefined,
        "bound-report-attempt"
      )
    ).resolves.toEqual(history);
    const read = () =>
      client.readWorkflowRunReportReceipt("DSP-1", run.toUpperCase(), {
        launch: 2,
        binding_id,
        receiptId: id.toUpperCase(),
      });
    await expect(read()).resolves.toEqual(returned);
    await expect(read()).resolves.toEqual(history);
    await expect(read()).rejects.toThrow("Dispatch did not return a receipt for this task report.");
    expect(
      requests.slice(1).map(({ url, init }) => ({
        url,
        method: init.method,
        authorization: new Headers(init.headers).get("Authorization"),
        key: new Headers(init.headers).get("Idempotency-Key"),
        body: init.body,
      }))
    ).toEqual(
      Array.from({ length: 3 }, () => ({
        url: `http://dispatch.test/api/v2/issues/DSP-1/runs/${run}/reports/${id}`,
        method: "GET",
        authorization: "Bearer secret",
        key: null,
        body: undefined,
      }))
    );
  });

  test("keeps Dispatch's pending pull report response typed for the caller's retry", async () => {
    const run = "00000000-0000-4000-8000-000000000131";
    const key = "pending-pull-report";
    const requests: Array<{ method: string; path: string; key: string | null }> = [];
    const pending = {
      code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
      error: "The pull identity is still pending.",
    };
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        requests.push({
          method: request.method,
          path: new URL(request.url).pathname,
          key: request.headers.get("Idempotency-Key"),
        });
        return Response.json(pending, { status: 503 });
      },
    });
    onTestFinished(() => server.stop(true));
    const client = new DispatchClient(server.url.origin, bearerCredential(fixtureSecret("dsp")));
    const response = await client
      .reportWorkflowRun(
        "DSP-1",
        run,
        { launch: 1, binding_id: "00000000-0000-4000-8000-000000000132", summary: "Pending." },
        undefined,
        key
      )
      .catch((error: unknown) => error);
    expect(requests).toEqual([
      { method: "PUT", path: `/api/v2/issues/DSP-1/runs/${run}/reports`, key },
    ]);
    expect(response).toBeInstanceOf(DispatchServiceError);
    expect(response).toMatchObject({ status: 503, fromDispatch: true, code: pending.code });
  });

  test.each(["NO_ROUTE", "NOT_FOUND"])(
    "a report refuses a %s plural route without falling back",
    async (code) => {
      const run = "00000000-0000-4000-8000-000000000001";
      const path = `/api/v2/issues/DSP-1/runs/${run}/reports`;
      const { fetchImpl, requests } = fakeFetch([
        jsonResponse({ code, error: `no route for PUT ${path}` }, 404),
      ]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl,
        {
          retryNoRoute: false,
        }
      );
      await expect(
        client.reportWorkflowRun(
          "DSP-1",
          run,
          { launch: 2, binding_id: "00000000-0000-4000-8000-000000000002", summary: "Checked." },
          undefined,
          "bound-report-attempt"
        )
      ).rejects.toThrow("Dispatch did not confirm its durable report capability.");
      expect(requests.map(({ url, init }) => [init.method, new URL(url).pathname])).toEqual([
        ["PUT", path],
      ]);
    }
  );

  test("a report retries a downlevel route under the existing submission key", async () => {
    const run = "00000000-0000-4000-8000-000000000001";
    const path = `/api/v2/issues/DSP-1/runs/${run}/reports`;
    const key = "saved-pull-report";
    const { fetchImpl, requests } = fakeFetch(
      Array.from({ length: 4 }, () =>
        jsonResponse({ code: "NO_ROUTE", error: `no route for PUT ${path}` }, 404)
      )
    );
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        sleep: async () => {},
      }
    );
    const error = await client
      .reportWorkflowRun(
        "DSP-1",
        run,
        { launch: 2, binding_id: "00000000-0000-4000-8000-000000000002", summary: "Checked." },
        undefined,
        key
      )
      .catch((caught: unknown) => caught);
    expect(requests.map(({ url, init }) => [init.method, new URL(url).pathname])).toEqual([
      ["PUT", path],
      ["PUT", path],
      ["PUT", path],
      ["PUT", path],
    ]);
    expect(keysOf(requests)).toEqual([key, key, key, key]);
    expect(error).toBeInstanceOf(Error);
    expect((error as Error).message).toMatch(/\bmay have reached\b.*\bagain\b/i);
  });

  test("asks for a page of the issue listing with the filters and the updated_since boundary", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ issues: [], total: 0, limit: 5, offset: 10 }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.listIssuePage(
      { project: "DSP", updated_since: "2026-09-10T12:00:00Z" },
      { limit: 5, offset: 10 }
    );

    expect(requests).toHaveLength(1);
    expect(requests[0]?.url).toContain(
      "/api/v1/issues?project=DSP&updated_since=2026-09-10T12%3A00%3A00Z&limit=5&offset=10"
    );
  });

  test("reads a paging Dispatch's page as served", async () => {
    const served = { issues: [issue("DSP-4")], total: 4, limit: 3, offset: 3 };
    const { fetchImpl } = fakeFetch([jsonResponse(served)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(
      client.listIssuePage({ project: "DSP" }, { limit: 3, offset: 3 })
    ).resolves.toEqual(served);
  });

  // If this test fails because it is brittle, delete it.
  test("refuses a bare array answered to a paged request", async () => {
    const { fetchImpl } = fakeFetch([
      jsonResponse(["DSP-1", "DSP-2", "DSP-3", "DSP-4"].map(issue)),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(
      client.listIssuePage({ project: "DSP", status: "todo" }, { limit: 2, offset: 1 })
    ).rejects.toThrow();
  });

  // If this test fails because it is brittle, delete it.
  test("refuses an issue listing answer that is not a page, naming what arrived and whether a retry can help", async () => {
    const { fetchImpl } = fakeFetch([
      jsonResponse({ issues: "DSP-1", total: 1 }),
      jsonResponse(null),
      new Response("<html>bad gateway</html>", { status: 200 }),
      new Response("{truncat", { status: 200, headers: { "Content-Type": "application/json" } }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    const refusal = () =>
      client.listIssuePage({ project: "DSP" }, { limit: 50, offset: 0 }).then(
        () => "",
        (error: Error) => error.message
      );
    const sameAgain =
      ". Retrying will not help: the same request gets the same answer until that Dispatch is " +
      "upgraded or fixed.";
    const maySucceed =
      "which looks like a proxy or gateway page rather than Dispatch's own answer, so a retry may " +
      "succeed.";

    expect(await refusal()).toEndWith(
      `and got an object without an issues array or a numeric limit or a numeric offset${sameAgain}`
    );
    expect(await refusal()).toEndWith(`and got null${sameAgain}`);
    const html = await refusal();
    expect(html).toStartWith(
      'GET http://dispatch.test/api/v1/issues?project=DSP&limit=50&offset=0 answered 200 with a body that is not JSON ("bad gateway")'
    );
    const truncated = await refusal();
    expect(truncated).toStartWith(
      'GET http://dispatch.test/api/v1/issues?project=DSP&limit=50&offset=0 answered 200 with a body that is not JSON ("{truncat")'
    );
    for (const text of [html, truncated]) {
      expect(text).toEndWith(maySucceed);
      expect(text).not.toContain("Retrying will not help");
    }
  });

  // If this test fails because it is brittle, delete it.
  test("refuses a page that does not name its limit and offset", async () => {
    const { fetchImpl } = fakeFetch([
      jsonResponse({ issues: [issue("DSP-2")], total: 5 }),
      jsonResponse({ issues: [issue("DSP-2")], total: 5, limit: 1 }),
      jsonResponse({ issues: [issue("DSP-2")], total: 5, limit: "1", offset: 1 }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    const page = () => client.listIssuePage({ project: "DSP" }, { limit: 1, offset: 1 });
    await expect(page()).rejects.toThrow();
    await expect(page()).rejects.toThrow();
    await expect(page()).rejects.toThrow();
  });

  // If this test fails because it is brittle, delete it.
  test("refuses a page answered to the unpaged request", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ issues: [issue("DSP-1")], total: 251, limit: 50, offset: 0 }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(
      client.listAllIssues({ project: "DSP", status: "needs_review" })
    ).rejects.toThrow();
    expect(requests).toHaveLength(1);
  });

  test("search encodes q, project, limit, and offset and returns the response body", async () => {
    const body = fakeSearchResponse(
      [
        {
          kind: "document" as const,
          owner: { key: "LEGION-2", kind: "issue" as const, title: "Astrolabe", status: "triage" },
          artifact: { slug: "spec", name: "spec.md" },
          id: "artifact-2",
          snippet: "<mark>astrolabe</mark>",
          rank: 1,
          href: "/issues/LEGION-2/spec?q=astrolabe",
        },
      ],
      { total: 1, reachable: 1, limit: 5, offset: 10, took_ms: 12 }
    );
    const { fetchImpl, requests } = fakeFetch([jsonResponse(body)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(
      client.search("astrolabe sextant", { project: "LEGION", limit: 5, offset: 10 })
    ).resolves.toEqual(body);

    expect(requests).toHaveLength(1);
    expect(new URL(requests[0]?.url).pathname + new URL(requests[0]?.url).search).toBe(
      "/api/v1/search?q=astrolabe+sextant&project=LEGION&limit=5&offset=10"
    );
    expect(requests[0]?.init).toMatchObject({
      method: "GET",
      headers: { Authorization: "Bearer secret", Accept: "application/json" },
    });
  });

  test("a search of q alone stays on /api/v1/search", async () => {
    const { fetchImpl, requests } = fakeFetch([jsonResponse(fakeSearchResponse([]))]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.search("astrolabe");

    expect(new URL(requests[0]?.url ?? "").pathname).toBe("/api/v1/search");
  });

  test("a search carrying a member everyBuildReadsSearch drops asks for /api/v1/search/results", async () => {
    const { fetchImpl, requests } = fakeFetch([jsonResponse(fakeSearchResponse([]))]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.search("astrolabe", {
      project: "LEGION",
      status: "in_progress",
    } as SearchOptions);

    const url = new URL(requests[0]?.url ?? "");
    expect(url.pathname + url.search).toBe(
      "/api/v1/search/results?q=astrolabe&project=LEGION&status=in_progress"
    );
  });

  test("a boolean member reaches the URL, so the flag the path was picked for is sent", async () => {
    const { fetchImpl, requests } = fakeFetch([jsonResponse(fakeSearchResponse([]))]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.search("astrolabe", { keywords_only: true } as SearchOptions);

    const url = new URL(requests[0]?.url ?? "");
    expect(url.pathname + url.search).toBe("/api/v1/search/results?q=astrolabe&keywords_only=true");
  });

  test("lists this session's open asks with an optional server baseline", async () => {
    const body = {
      session_id: "session-1",
      as_of: "2026-09-13T00:00:00Z",
      opened_since: false,
      count: 0,
      waiting_on_human: 0,
      waiting_on_agent: 0,
      asks: [],
    };
    const { fetchImpl, requests } = fakeFetch([jsonResponse(body)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(client.openAsks("session-1", "2026-09-12T00:00:00Z")).resolves.toEqual(body);

    expect(requests).toHaveLength(1);
    expect(new URL(requests[0]?.url).pathname + new URL(requests[0]?.url).search).toBe(
      "/api/v1/asks/open?author_session=session-1&since=2026-09-12T00%3A00%3A00Z"
    );
    expect(requests[0]?.init).toMatchObject({
      method: "GET",
      headers: { Authorization: "Bearer secret", Accept: "application/json" },
    });
  });

  test("lists a project's open asks across issues and documents", async () => {
    const body = {
      session_id: "",
      as_of: "2026-09-13T00:00:00Z",
      opened_since: false,
      count: 0,
      waiting_on_human: 0,
      waiting_on_agent: 0,
      asks: [],
    };
    const { fetchImpl, requests } = fakeFetch([jsonResponse(body)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(client.openAsksForProject("CORE")).resolves.toEqual(body);

    expect(requests).toHaveLength(1);
    expect(new URL(requests[0]?.url).pathname + new URL(requests[0]?.url).search).toBe(
      "/api/v1/asks/open?project=CORE"
    );
    expect(requests[0]?.init).toMatchObject({
      method: "GET",
      headers: { Authorization: "Bearer secret", Accept: "application/json" },
    });
  });

  test("reads a session's answers with optional command outcomes, since, max_chars and an abort signal", async () => {
    const body = { session_id: "session-1", since: "2026-10-24T00:00:00Z", total: 0, items: [] };
    const { fetchImpl, requests } = fakeFetch([jsonResponse(body), jsonResponse(body)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    const controller = new AbortController();

    await expect(
      client.sessionAnswers("session-1", {
        since: "2026-10-24T00:00:00Z",
        maxChars: 8000,
        commandOutcomes: true,
        signal: controller.signal,
      })
    ).resolves.toEqual(body);
    await expect(client.sessionAnswers("session-1")).resolves.toEqual(body);

    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual([
      "/api/v1/agents/session-1/answers?since=2026-10-24T00%3A00%3A00Z&max_chars=8000&command_outcomes=true",
      "/api/v1/agents/session-1/answers",
    ]);
    const signal = requests[0]?.init.signal;
    expect(signal?.aborted).toBe(false);
    controller.abort();
    expect(signal?.aborted).toBe(true);
    expect(requests[1]?.init.signal?.aborted).toBe(false);
  });

  // If this test fails because it is brittle, delete it.
  test("asks for the session's targeted comments with `targeted_comments`, beside `command_outcomes`", async () => {
    const body = { session_id: "session-1", since: "2026-10-24T00:00:00Z", total: 0, items: [] };
    const { fetchImpl, requests } = fakeFetch([jsonResponse(body), jsonResponse(body)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.sessionAnswers("session-1", { commandOutcomes: true, targetedComments: true });
    await client.sessionAnswers("session-1", { targetedComments: false });

    expect(requests.map((request) => [...new URL(request.url).searchParams])).toEqual([
      [
        ["command_outcomes", "true"],
        ["targeted_comments", "true"],
      ],
      [["targeted_comments", "false"]],
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("maps project document and reference routes to authenticated API requests", async () => {
    const read = () => jsonResponse({ ok: true });
    const { fetchImpl, requests } = fakeFetch([
      read(),
      jsonResponse(
        routeAnswer("POST /api/v1/projects/{key}/artifacts", {
          artifact: { project: "CORE", name: "runbook.md", slug: "runbook-md" },
        })
      ),
      read(),
      read(),
      jsonResponse(
        routeAnswer("POST /api/v1/artifacts/{id}/asks", {
          artifact_id: "artifact-1",
          question: "The runbook is ready for readers. How should we publish it?",
          urgency: "med",
        })
      ),
      read(),
      jsonResponse(
        routeAnswer("POST /api/v1/artifacts/{id}/comments", {
          artifact_id: "artifact-1",
          body: "Looks good.",
        })
      ),
      jsonResponse(
        routeAnswer("POST /api/v1/artifacts/{id}/comments", { artifact_id: "artifact-1" })
      ),
      ...Array.from({ length: 6 }, read),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.listProjectArtifacts("CORE", true);
    await client.projectArtifact("CORE", { name: "runbook.md", content: "# Runbook", actor });
    await client.getProjectArtifact("CORE", "runbook-md");
    await client.getArtifactAsks("artifact-1");
    await client.artifactAsk("artifact-1", {
      question: "The runbook is ready for readers. How should we publish it?",
      actor,
    });
    await client.getArtifactComments("artifact-1");
    await client.artifactComment("artifact-1", { body: "Looks good.", actor });
    await client.artifactSuggest("artifact-1", {
      anchor: { artifact: "artifact-1", quote: "draft" },
      replace_with: "final",
      actor,
    });
    await client.getArtifactEvents("artifact-1");
    await client.getIssueReferences("CORE-1");
    await client.getArtifactReferences("artifact-1");
    await client.getReferences({ to: "dispatch://CORE-1/ask/ask-1" });
    await client.getReferences({
      from: "dispatch://CORE/artifact/runbook-md",
      kind: ["mentions", "attached_to"],
      since: 918,
    });
    await client.getReferences({ to: "dispatch://CORE-1", kind: [] });

    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual([
      "/api/v1/projects/CORE/artifacts?unlinked=true",
      "/api/v1/projects/CORE/artifacts",
      "/api/v1/projects/CORE/artifacts/runbook-md",
      "/api/v1/artifacts/artifact-1/asks",
      "/api/v1/artifacts/artifact-1/asks",
      "/api/v1/artifacts/artifact-1/comments",
      "/api/v1/artifacts/artifact-1/comments",
      "/api/v1/artifacts/artifact-1/comments",
      "/api/v1/artifacts/artifact-1/events?after=0&limit=200",
      "/api/v1/issues/CORE-1/references?versions=latest",
      "/api/v1/artifacts/artifact-1/references",
      "/api/v1/references?to=dispatch%3A%2F%2FCORE-1%2Fask%2Fask-1",
      "/api/v1/references?from=dispatch%3A%2F%2FCORE%2Fartifact%2Frunbook-md&kind=mentions%2Cattached_to&since=918",
      "/api/v1/references?to=dispatch%3A%2F%2FCORE-1",
    ]);
    expect(requestBody(requests[1] as RecordedRequest)).toEqual({
      name: "runbook.md",
      content: "# Runbook",
      actor,
    });
    expect(requestBody(requests[7] as RecordedRequest)).toEqual({
      anchor: { artifact: "artifact-1", quote: "draft" },
      suggestion: { replace_with: "final" },
      actor,
    });
  });

  test("getReferences writes dependency_kind only when the query names a dependency kind", async () => {
    const { fetchImpl, requests } = fakeFetch(
      Array.from({ length: 3 }, () => jsonResponse({ node: { kind: "component" }, edges: [] }))
    );
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.getReferences({
      from: "dispatch://ACME/component/web",
      kind: ["depends_on"],
      dependencyKind: "runtime",
    });
    await client.getReferences({ to: "dispatch://ACME/component/server", dependencyKind: "build" });
    await client.getReferences({ from: "dispatch://ACME/component/web", kind: ["depends_on"] });

    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual([
      "/api/v1/references?from=dispatch%3A%2F%2FACME%2Fcomponent%2Fweb&kind=depends_on&dependency_kind=runtime",
      "/api/v1/references?to=dispatch%3A%2F%2FACME%2Fcomponent%2Fserver&dependency_kind=build",
      "/api/v1/references?from=dispatch%3A%2F%2FACME%2Fcomponent%2Fweb&kind=depends_on",
    ]);
  });
  // If this test fails because it is brittle, delete it.
  test("reads the live text under Dispatch-Asks and a version without it, and refuses a stored file as a version", async () => {
    const storedFile = '{"markdown":"","number":1,"version":{"number":1},"blocks":[]}';
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ markdown: "", token: "t", version: 2 }),
      jsonResponse({ markdown: "", token: "t", version: 2, blocks: [] }),
      jsonResponse({ number: 2, markdown: "" }),
      new Response(storedFile, {
        headers: {
          "Content-Type": "application/json",
          "Content-Disposition": `attachment; filename="plan-v1.md"; filename*=UTF-8''plan-v1.md`,
        },
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test/",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.docRead("artifact-1");
    await client.docReadWithBlocks("artifact-1");
    const version = await client.docRead("artifact-1", 2);
    const file = await client.docRead("artifact-1", 1).then(
      (answer) => answer,
      (error: unknown) => error
    );

    expect(version.markdown).toBe("");
    expect(file).toBeInstanceOf(Error);
    expect(file).not.toBeInstanceOf(DispatchServiceError);
    expect((file as Error).message).toContain("/api/v1/artifacts/artifact-1/versions/1");
    expect((file as Error).message).toContain("Content-Disposition: attachment");
    expect(
      requests.map((request) => [
        new URL(request.url).pathname + new URL(request.url).search,
        new Headers(request.init.headers).get(DISPATCH_ASKS_HEADER),
      ])
    ).toEqual([
      ["/api/v1/artifacts/artifact-1/text", "1"],
      ["/api/v1/artifacts/artifact-1/text?blocks=true", "1"],
      ["/api/v1/artifacts/artifact-1/versions/2", null],
      ["/api/v1/artifacts/artifact-1/versions/1", null],
    ]);
  });
  test("keeps Dispatch-Asks and reads asks across a waited-out refusal", async () => {
    const asks = [
      { block_id: "q1", state: "answered" as const, answered_by: "alice", answer: "Ship." },
    ];
    const { fetchImpl, requests } = fakeFetch([
      new Response(JSON.stringify({ code: "OVERLOADED", error: "busy" }), {
        status: 429,
        headers: { "Content-Type": "application/json", "Retry-After": "1" },
      }),
      jsonResponse({ markdown: ":::ask{#q1}\nShip?\n:::\n", token: "t", version: 2, asks }),
      new Response(JSON.stringify({ code: "OVERLOADED", error: "busy" }), {
        status: 429,
        headers: { "Content-Type": "application/json", "Retry-After": "1" },
      }),
      jsonResponse({
        markdown: ":::ask{#q1}\nShip?\n:::\n",
        token: "t",
        version: 2,
        blocks: [],
        asks,
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test/",
      bearerCredential("secret"),
      fetchImpl,
      { writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} } }
    );

    const live = await client.docRead("artifact-1");
    const withBlocks = await client.docReadWithBlocks("artifact-1");

    expect("asks" in live ? live.asks : undefined).toEqual(asks);
    expect(withBlocks.asks).toEqual(asks);
    expect(
      requests.map((request) => [
        new URL(request.url).pathname + new URL(request.url).search,
        new Headers(request.init.headers).get(DISPATCH_ASKS_HEADER),
      ])
    ).toEqual([
      ["/api/v1/artifacts/artifact-1/text", "1"],
      ["/api/v1/artifacts/artifact-1/text", "1"],
      ["/api/v1/artifacts/artifact-1/text?blocks=true", "1"],
      ["/api/v1/artifacts/artifact-1/text?blocks=true", "1"],
    ]);
  });
  // If this test fails because it is brittle, delete it.
  test("maps dispatch operations to authenticated JSON and multipart API requests", async () => {
    const read = () => jsonResponse({ ok: true });
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse(routeAnswer("POST /api/v1/issues", { key: "DSP-1", title: "Issue" }, 200)),
      read(),
      read(),
      jsonResponse(
        routeAnswer("POST /api/v1/issues/{key}/asks", {
          issue_key: "DSP-1",
          question: "Choose",
          urgency: "med",
        })
      ),
      jsonResponse(
        routeAnswer("POST /api/v1/issues/{key}/comments", { issue_key: "DSP-1", body: "Review" })
      ),
      jsonResponse(
        routeAnswer("POST /api/v1/issues/{key}/comments", { issue_key: "DSP-1", body: "Use this" })
      ),
      jsonResponse(
        routeAnswer("POST /api/v1/issues/{key}/messages", { issue_key: "DSP-1", body: "Update" })
      ),
      jsonResponse(
        routeAnswer("POST /api/v1/issues/{key}/artifacts", {
          artifact: { issue_key: "DSP-1", name: "spec.md", slug: "spec-md" },
        })
      ),
      read(),
      read(),
      read(),
      jsonResponse(routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 0 })),
      jsonResponse(routeAnswer("POST /api/v1/artifacts/{id}/versions", {})),
      read(),
      read(),
      jsonResponse({ last_seq: 4 }),
      jsonResponse([]),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test/",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.issue({ project: "DSP", title: "Issue", spec: "# Spec", actor });
    await client.getIssue("DSP-1");
    await client.getIssueEvents("DSP-1", 4, 10);
    await client.ask("DSP-1", { question: "Choose", actor });
    await client.comment("DSP-1", { body: "Review", actor });
    await client.suggest("DSP-1", {
      body: "Use this",
      anchor: { artifact: "artifact-1", quote: "before" },
      replace_with: "after",
      actor,
    });
    await client.message("DSP-1", { body: "Update", actor });
    await client.artifact("DSP-1", {
      name: "spec.md",
      file: new Blob(["# Spec"], { type: "text/markdown" }),
      summary: "Initial spec",
      actor,
    });
    await client.getArtifact("artifact-1");
    await client.docRead("artifact-1");
    await client.docRead("artifact-1", 2);
    await client.docEdit("artifact-1", { ops: [], actor });
    await client.nameArtifactVersion("artifact-1", { summary: "Named", actor });
    await client.getAsk("ask-1");
    await client.getComments("DSP-1");
    await client.read("DSP-1");

    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual([
      "/api/v1/issues",
      "/api/v1/issues/DSP-1?referenced_by_count=none",
      "/api/v1/issues/DSP-1/events?after=4&limit=10",
      "/api/v1/issues/DSP-1/asks",
      "/api/v1/issues/DSP-1/comments",
      "/api/v1/issues/DSP-1/comments",
      "/api/v1/issues/DSP-1/messages",
      "/api/v1/issues/DSP-1/artifacts",
      "/api/v1/artifacts/artifact-1",
      "/api/v1/artifacts/artifact-1/text",
      "/api/v1/artifacts/artifact-1/versions/2",
      "/api/v1/artifacts/artifact-1/edits",
      "/api/v1/artifacts/artifact-1/versions",
      "/api/v1/asks/ask-1",
      "/api/v1/issues/DSP-1/comments",
      "/api/v1/issues/DSP-1?referenced_by_count=none",
      "/api/v1/issues/DSP-1/events?after=0&limit=10",
    ]);
    expect(requests.map((request) => request.init.method)).toEqual([
      "POST",
      "GET",
      "GET",
      "POST",
      "POST",
      "POST",
      "POST",
      "POST",
      "GET",
      "GET",
      "GET",
      "POST",
      "POST",
      "GET",
      "GET",
      "GET",
      "GET",
    ]);

    for (const request of requests) {
      const headers = request.init.headers as Record<string, string>;
      expect(headers.Authorization).toBe("Bearer secret");
      expect(headers.Accept).toBe("application/json");
      if (request.init.method === "GET") expect(headers["Idempotency-Key"]).toBeUndefined();
      else expect(headers["Idempotency-Key"]).toBeString();
    }
    const writeKeys = requests
      .filter((request) => request.init.method !== "GET")
      .map((request) => (request.init.headers as Record<string, string>)["Idempotency-Key"]);
    expect(new Set(writeKeys).size).toBe(writeKeys.length);
    expect(requestBody(requests[0] as RecordedRequest)).toEqual({
      project: "DSP",
      title: "Issue",
      spec: "# Spec",
      actor,
    });
    expect(requestBody(requests[3] as RecordedRequest)).toEqual({ question: "Choose", actor });
    expect(requestBody(requests[4] as RecordedRequest)).toEqual({ body: "Review", actor });
    expect(requestBody(requests[5] as RecordedRequest)).toEqual({
      body: "Use this",
      anchor: { artifact: "artifact-1", quote: "before" },
      suggestion: { replace_with: "after" },
      actor,
    });
    expect(requestBody(requests[6] as RecordedRequest)).toEqual({ body: "Update", actor });
    expect(requestBody(requests[11] as RecordedRequest)).toEqual({ ops: [], actor });
    expect(requestBody(requests[12] as RecordedRequest)).toEqual({ summary: "Named", actor });

    const upload = requests[7] as RecordedRequest;
    const artifactBody = await new Response(upload.init.body, {
      headers: {
        "Content-Type": (upload.init.headers as Record<string, string>)["Content-Type"] as string,
      },
    }).formData();
    expect(artifactBody.get("name")).toBe("spec.md");
    expect(artifactBody.get("primary")).toBeNull();
    expect(artifactBody.get("summary")).toBe("Initial spec");
    expect(artifactBody.get("actor")).toBe(JSON.stringify(actor));
    expect((artifactBody.get("file") as Blob).type).toBe("text/markdown");
  });

  test("maps a structured conflict response into DispatchServiceError candidates", async () => {
    const candidates = [{ from: 12, to: 18, context: "duplicated text" }];
    const { fetchImpl } = fakeFetch([
      jsonResponse({ error: "quote is ambiguous", code: "TARGET_AMBIGUOUS", candidates }, 409),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    const error = await client
      .docEdit("artifact-1", { ops: [{ op: "delete", find: "same" }], actor })
      .catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({
      attempts: 1,
      last: { name: "DispatchServiceError", code: "TARGET_AMBIGUOUS", status: 409, candidates },
    });
  });

  test("preserves a document precondition conflict's current tokens", async () => {
    const current = {
      document: "sha256:current-document",
      blocks: [{ id: "block-1", token: "sha256:current-block" }],
    };
    const mismatches = [
      {
        scope: "block",
        block_id: "block-1",
        expected: "sha256:stale-block",
        current: "sha256:current-block",
      },
    ];
    const { fetchImpl } = fakeFetch([
      jsonResponse(
        {
          error: 'document edit precondition failed: block "block-1" changed',
          code: "PRECONDITION_FAILED",
          current,
          mismatches,
        },
        409
      ),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    const error = await client
      .docEdit("artifact-1", {
        ops: [{ op: "delete", find: "same" }],
        precondition: { blocks: [{ id: "block-1", token: "sha256:stale-block" }] },
        actor,
      })
      .catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({
      attempts: 1,
      last: {
        name: "DispatchServiceError",
        code: "PRECONDITION_FAILED",
        status: 409,
        current,
        mismatches,
      },
    });
  });

  // If this test fails because it is brittle, delete it.
  test("classifies non-Dispatch read answers by status without treating them as Dispatch refusals", async () => {
    const nginx =
      "<html>\r\n<head><title>502 Bad Gateway</title></head>\r\n<body>\r\n<center><h1>502 Bad Gateway</h1>" +
      "</center>\r\n<hr><center>nginx/1.25.3</center>\r\n</body>\r\n</html>\r\n";
    const cloudflare =
      "<html><head><style>body{margin:0}</style><script>var x=1;</script></head><body>" +
      "<h1>Error 522</h1><p>Connection timed out</p></body></html>";
    const { fetchImpl } = fakeFetch([
      new Response(nginx, {
        status: 502,
        statusText: "Bad Gateway",
        headers: { "Content-Type": "text/html" },
      }),
      new Response(cloudflare, { status: 522, headers: { "Content-Type": "text/html" } }),
      new Response(null, { status: 503, statusText: "Service Unavailable" }),
      new Response("x".repeat(500), { status: 429, headers: { "Content-Type": "text/plain" } }),
      new Response(JSON.stringify({ message: "upstream timed out" }), {
        status: 504,
        statusText: "Gateway Timeout",
        headers: { "Content-Type": "application/json" },
      }),
      new Response("<html><body><h1>404 Not Found</h1></body></html>", {
        status: 404,
        statusText: "Not Found",
        headers: { "Content-Type": "text/html" },
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    const refusal = () =>
      client.getIssueEvents("DSP-1", 4, 10).then(
        () => {
          throw new Error("expected a refusal");
        },
        (error: Error) => error
      );

    const badGateway = await refusal();
    expect(badGateway).toBeInstanceOf(DispatchGatewayError);
    expect(badGateway).toEqual(
      expect.objectContaining({
        name: "DispatchServiceError",
        code: "HTTP_502",
        status: 502,
        transient: true,
      })
    );
    for (const status of [522, 503, 429, 504, 404]) {
      const error = await refusal();
      expect(error).toBeInstanceOf(DispatchGatewayError);
      expect(error).toMatchObject({
        code: `HTTP_${status}`,
        status,
        transient: status !== 404,
      });
    }
  });

  test("a read a redirect answers names the origin the redirect points at, and does not follow it", async () => {
    const { fetchImpl, requests } = fakeFetch([
      new Response("<html><body>Moved</body></html>", {
        status: 302,
        statusText: "Found",
        headers: {
          "Content-Type": "text/html",
          Location: "https://user:secret@elsewhere.test:8443/login?token=abc",
        },
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    const error = await client.getIssueEvents("DSP-1", 4, 10).then(
      () => {
        throw new Error("expected a refusal");
      },
      (caught: Error) => caught
    );

    expect(requests).toHaveLength(1);
    expect(requests[0]?.init.redirect).toBe("manual");
    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error.message).toContain("https://elsewhere.test:8443");
    expect(error.message).not.toContain("user:");
    expect(error.message).not.toContain("token=abc");
    expect(error.message).not.toContain("/login");
  });

  test("a read a redirect to another origin answers is not followed there, so its credential's proof never leaves", async () => {
    const elsewhere: string[] = [];
    const other = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch(request) {
        elsewhere.push(`${request.method} ${request.headers.get("DPoP") ?? "no proof"}`);
        return jsonResponse({ key: "DSP-1", title: "Elsewhere", status: "todo" });
      },
    });
    const dispatch = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: () =>
        new Response(null, {
          status: 302,
          headers: { Location: `http://127.0.0.1:${other.port}/api/v1/issues/DSP-1` },
        }),
    });
    const credential: RequestCredential = {
      ...bearerCredential("secret"),
      headers: async () => ({ Authorization: "DPoP secret", DPoP: "PROOF" }),
    };
    try {
      const client = new DispatchClient(`http://127.0.0.1:${dispatch.port}`, credential, fetch);
      const refusal = await client.getIssue("DSP-1").then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal).toBeInstanceOf(DispatchGatewayError);
      expect((refusal as DispatchGatewayError).status).toBe(302);
      expect(elsewhere).toEqual([]);
    } finally {
      dispatch.stop(true);
      other.stop(true);
    }
  });

  test("a refused redirect names the origin it points at, and nothing else of its target", async () => {
    const hidden = crypto.randomUUID();
    const withUser = new URL("https://dispatch.example.com/api/v1/issues/DSP-1");
    withUser.username = "user";
    withUser.password = hidden;
    for (const [location, origin] of [
      [
        "https://sso.example.com:8443/start?session=s3cr3t-query#frag",
        "https://sso.example.com:8443",
      ],
      [withUser.href, "https://dispatch.example.com"],
      ["/login?next=%2Fapi", "http://dispatch.test"],
    ] as const) {
      const fetchImpl = (async (_input: RequestInfo | URL, _init?: RequestInit) =>
        new Response(null, { status: 302, headers: { Location: location } })) as typeof fetch;
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl,
        {
          sleep: async () => undefined,
        }
      );
      for (const call of [
        () => client.getIssue("DSP-1"),
        () => client.comment("DSP-1", { body: "Review", actor }),
      ]) {
        const refusal = await call().then(
          () => undefined,
          (error: unknown) => error
        );
        const message = refusal instanceof Error ? refusal.message : String(refusal);
        expect(message, location).toContain(origin);
        for (const part of ["/start", "s3cr3t-query", "frag", hidden, "user:", "next="]) {
          expect(message, location).not.toContain(part);
        }
      }
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a read's 2xx that is not JSON is a gateway error a retry may clear; any JSON type and a 204 are read", async () => {
    const { fetchImpl } = fakeFetch([
      new Response("<html><title>Sign in to the network</title></html>", {
        status: 200,
        headers: { "Content-Type": "text/html" },
      }),
      new Response(JSON.stringify([{ id: 5 }]), {
        status: 200,
        headers: { "Content-Type": "Application/JSON; charset=utf-8" },
      }),
      new Response(JSON.stringify([{ id: 6 }]), {
        status: 200,
        headers: { "Content-Type": "application/vnd.dispatch+json" },
      }),
      new Response(null, { status: 204 }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    const error = await client.getIssueEvents("DSP-1", 4, 10).then(
      () => {
        throw new Error("expected a refusal");
      },
      (caught: unknown) => caught
    );
    expect(error).toBeInstanceOf(DispatchGatewayError);
    const gateway = error as DispatchGatewayError;
    expect(gateway.status).toBe(200);
    expect(gateway.transient).toBe(true);
    expect(gateway.mayHaveReachedDispatch).toBe(false);

    const read = async (): Promise<unknown> => await client.getIssueEvents("DSP-1", 4, 10);
    expect(await read()).toEqual([{ id: 5 }]);
    expect(await read()).toEqual([{ id: 6 }]);
    expect(await read()).toBe("");
  });

  // If this test fails because it is brittle, delete it.
  test("tells a write a gateway answered whether it may have reached Dispatch", async () => {
    const page = (status: number, statusText: string) =>
      new Response(`<html><body><h1>${status} ${statusText}</h1></body></html>`, {
        status,
        statusText,
        headers: { "Content-Type": "text/html" },
      });
    const { fetchImpl } = fakeFetch([
      page(502, "Bad Gateway"),
      page(408, "Request Timeout"),
      page(429, "Too Many Requests"),
      page(404, "Not Found"),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [], withinMs: 0 } }
    );
    const refusal = () =>
      client.message("DSP-1", { body: "Shipped.", actor }).then(
        () => {
          throw new Error("expected a refusal");
        },
        (error: Error) => error
      );

    for (const status of [502, 408, 429, 404]) {
      const error = await refusal();
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({
        status,
        code: `HTTP_${status}`,
        attempts: 1,
        last: { status, fromDispatch: false },
      });
      expect(error.message).toContain(
        `POST http://dispatch.test/api/v1/issues/DSP-1/messages answered ${status}`
      );
      expect(error.message).not.toContain("<html>");
      expect(writeOutcomeUnknown(error)).toBe(true);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("readRoute and sendRoute give every 2xx but Dispatch's JSON back as its bytes, an attachment unparsed, and still refuse a page", async () => {
    const png = Uint8Array.of(0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0xfe);
    const stored = '{"id":12345678901234567890,"ratio":1.10}';
    const typed = (disposition: string): Response =>
      new Response(stored, {
        headers: {
          "Content-Type": "application/json; charset=utf-8",
          "Content-Disposition": disposition,
        },
      });
    const { fetchImpl } = fakeFetch([
      new Response(png, { status: 200, headers: { "Content-Type": "image/png" } }),
      new Response("accepted", { status: 201 }),
      new Response('{"cut', { status: 200, headers: { "Content-Type": "application/json" } }),
      jsonResponse({ id: 7 }),
      new Response(null, { status: 204 }),
      typed(`attachment; filename="data.json"; filename*=UTF-8''data.json`),
      typed("ATTACHMENT"),
      typed(' Attachment ;filename="data.json"'),
      typed('inline; filename="data.json"'),
      new Response("<html>502 Bad Gateway</html>", {
        status: 502,
        headers: { "Content-Type": "text/html" },
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    const path = "/api/v1/artifacts/a1/versions/1";

    expect(await client.readRoute(path)).toEqual({ status: 200, body: png, type: "image/png" });
    const accepted = await client.sendRoute("POST", "/api/v1/accepted", "{}");
    expect(accepted).toEqual({
      status: 201,
      body: new TextEncoder().encode("accepted"),
      type: undefined,
    });
    expect(await client.sendRoute("PATCH", path, "{}")).toEqual({
      status: 200,
      body: new TextEncoder().encode('{"cut'),
      type: "application/json",
    });
    expect(await client.readRoute(path)).toEqual({ status: 200, payload: { id: 7 } });
    expect(await client.readRoute(path)).toEqual({
      status: 204,
      body: new Uint8Array(),
      type: undefined,
    });
    for (let attachment = 0; attachment < 3; attachment++) {
      expect(await client.readRoute(`${path}?download=true`)).toEqual({
        status: 200,
        body: new TextEncoder().encode(stored),
        type: "application/json; charset=utf-8",
      });
    }
    expect(await client.readRoute(path)).toEqual({ status: 200, payload: JSON.parse(stored) });
    const page = await client.readRoute(path).then(
      () => {
        throw new Error("expected a refusal");
      },
      (error: unknown) => error
    );
    expect(page).toBeInstanceOf(DispatchGatewayError);
    expect(page).toEqual(expect.objectContaining({ status: 502 }));
  });

  test("readRoute and sendRoute refuse a 2xx whose body holds the token or the DPoP proof the request presented", async () => {
    const tokens = [fixtureSecret("old"), fixtureSecret("live")];
    const proofs = [fixtureSecret("proofa"), fixtureSecret("proofb")];
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        const at = Math.min(presented++, 1);
        return { Authorization: `DPoP ${tokens[at]}`, DPoP: proofs[at] ?? "" };
      },
      secret: () => tokens[1] ?? "",
    };
    const live = tokens[1] ?? "";
    const proof = proofs[1] ?? "";
    const escapedProof = `\\u0070${proof.slice(1)}`;
    const { fetchImpl } = fakeFetch([
      new Response("{}", { headers: { "Content-Type": "application/json" } }),
      new Response(`you sent Authorization: DPoP ${live}`, { status: 200 }),
      new Response(`{"headers":{"Dpop":["${escapedProof}"]}}`, {
        status: 201,
        headers: { "Content-Type": "application/json" },
      }),
      new Response(`an echo of ${tokens[0]}`, { status: 200 }),
      new Response(
        Buffer.concat([
          Buffer.from([0x89, 0x50, 0xff, 0xfe]),
          Buffer.from(live),
          Buffer.from([0xff]),
        ]),
        { headers: { "Content-Type": "image/png", "Content-Disposition": "attachment" } }
      ),
    ]);
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);
    expect(await client.readRoute("/api/v1/whoami")).toEqual({ status: 200, payload: {} });
    const refusals = [
      await client.readRoute("/api/v1/echo").catch((error: unknown) => error),
      await client.sendRoute("POST", "/api/v1/echo", "{}").catch((error: unknown) => error),
      await client.sendRoute("DELETE", "/api/v1/echo").catch((error: unknown) => error),
      await client.readRoute("/api/v1/artifacts/a1/versions/1").catch((error: unknown) => error),
    ];
    const statuses = [200, 201, 200, 200];
    refusals.forEach((refusal, index) => {
      expect(refusal).toBeInstanceOf(DispatchCredentialEchoError);
      expect(refusal).toEqual(
        expect.objectContaining({
          code: CREDENTIAL_ECHOED,
          status: statuses[index],
          fromDispatch: false,
        })
      );
    });
  });

  test("readRoute refuses a 2xx that echoes the proof of the stale attempt of the same call", async () => {
    const oldProof = fixtureSecret("proofa");
    const liveProof = fixtureSecret("proofb");
    const oldToken = fixtureSecret("old");
    const liveToken = fixtureSecret("live");
    let renewed = false;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => ({
        Authorization: `DPoP ${renewed ? liveToken : oldToken}`,
        DPoP: renewed ? liveProof : oldProof,
      }),
      secret: () => (renewed ? liveToken : oldToken),
      stale: () => {
        renewed = true;
      },
    };
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ code: "BROKER_TOKEN_NOT_ACTIVE", error: "not live" }, 401),
      new Response(`echoed proof: ${oldProof}`, { status: 206 }),
    ]);
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);

    await expect(client.readRoute("/api/v1/echo")).rejects.toMatchObject({
      code: CREDENTIAL_ECHOED,
      status: 206,
    });
    expect(requests.map(({ init }) => new Headers(init.headers).get("DPoP"))).toEqual([
      oldProof,
      liveProof,
    ]);
  });

  test("readRoute refuses a 2xx that echoes the proof of a send the same call waited out", async () => {
    const token = fixtureSecret("live");
    const proofs = [fixtureSecret("proofa"), fixtureSecret("proofb")];
    let presentations = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => ({ Authorization: `DPoP ${token}`, DPoP: proofs[presentations++] ?? "" }),
      secret: () => token,
    };
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "OVERLOADED", "1"),
      jsonResponse({ echoed: proofs[0] }),
    ]);
    const { state, writeRetry } = fakeClock();
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl, {
      writeRetry,
    });

    await expect(client.readRoute("/api/v1/echo")).rejects.toBeInstanceOf(
      DispatchCredentialEchoError
    );
    expect(requests.map(({ init }) => new Headers(init.headers).get("DPoP"))).toEqual(proofs);
    expect(state.waits).toHaveLength(1);
  });

  // If this test fails because it is brittle, delete it.
  test("redacts the bearer and an Authorization or Bearer value from the excerpt and the reason phrase", async () => {
    const token = fixtureSecret("dsp");
    const echo =
      `<html><body><h1>401 Unauthorized</h1><pre>token=${token}\r\n` +
      "Authorization: Basic dXNlcjpwYXNz\r\nX-Forwarded: Bearer other.jwt-value</pre></body></html>";
    const { fetchImpl } = fakeFetch([
      new Response(echo, {
        status: 401,
        statusText: "Unauthorized",
        headers: { "Content-Type": "text/html" },
      }),
      new Response(JSON.stringify({ headers: { authorization: `Bearer ${token}` } }), {
        status: 502,
        headers: { "Content-Type": "application/json" },
      }),
      new Response(null, { status: 502, statusText: `Denied for ${token} ${"x".repeat(200)}` }),
      new Response(`<p>token=${token}</p>`, { status: 401, statusText: "Unauthorized" }),
    ]);
    const client = new DispatchClient("http://dispatch.test", bearerCredential(token), fetchImpl);
    const refusal = (from: DispatchClient) =>
      from.getIssue("DSP-1").then(
        () => "",
        (error: Error) => error.message
      );
    const request =
      "GET http://dispatch.test/api/v1/issues/DSP-1?referenced_by_count=none answered ";
    const gateway = ", which looks like a proxy or gateway page rather than Dispatch's own answer";

    const unauthorized = await refusal(client);
    expect(unauthorized).toBe(
      `${request}401 Unauthorized with a body that is not Dispatch's error JSON ("401 Unauthorized ` +
        'token=[redacted] Authorization: Basic [redacted] X-Forwarded: Bearer [redacted]")' +
        `${gateway}, so a retry gets the same answer until the Dispatch URL, or whatever answers ` +
        "in its place, is fixed."
    );
    const echoedJson = await refusal(client);
    expect(echoedJson).toContain(
      JSON.stringify('{"headers":{"authorization":"Bearer [redacted]"}}')
    );
    const reasonPhrase = await refusal(client);
    expect(reasonPhrase).toBe(
      `${request}502 Denied for [redacted] ${"x".repeat(98)}… with an empty body${gateway}, so a ` +
        "retry may succeed."
    );
    const untrimmed = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(` ${token}\n`),
      fetchImpl
    );
    const echoedTrimmed = await refusal(untrimmed);
    expect(echoedTrimmed).toContain('("token=[redacted]")');
    for (const message of [unauthorized, echoedJson, reasonPhrase, echoedTrimmed]) {
      expect(message).not.toContain(token);
      expect(message).not.toContain("dXNlcjpwYXNz");
      expect(message).not.toContain("other.jwt-value");
    }
  });

  test("redacts a DPoP value and the token a request was sent with, after the credential renewed", async () => {
    const sent = fixtureSecret("sent");
    const renewed = fixtureSecret("renewed");
    let presentations = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presentations += 1;
        return { Authorization: `DPoP ${sent}`, DPoP: "proof" };
      },
      secret: () => (presentations === 0 ? sent : renewed),
    };
    const echo =
      `<html><body><h1>502 Bad Gateway</h1><pre>Authorization: DPoP ${sent}\r\n` +
      `X-Echo: DPoP ${sent.slice(2)}\r\nX-Raw: ${sent}</pre></body></html>`;
    const { fetchImpl } = fakeFetch([
      new Response(echo, {
        status: 502,
        statusText: "Bad Gateway",
        headers: { "Content-Type": "text/html" },
      }),
    ]);
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl, {
      retryNoRoute: false,
    });

    const message = await client.getIssue("DSP-1").then(
      () => "",
      (error: Error) => error.message
    );

    expect(message).toContain(
      '("502 Bad Gateway Authorization: DPoP [redacted] X-Echo: DPoP [redacted] X-Raw: [redacted]")'
    );
    expect(message).not.toContain(sent.slice(-12));
  });

  // If this test fails because it is brittle, delete it.
  test("names a Dispatch URL with user info by its fixed phrase in every refusal that names it", async () => {
    const user = "user-7f2a";
    const secret = "pw-4c7e19";
    const configured = `https://${user}:${secret}@host.example`;
    const { fetchImpl, requests } = fakeFetch(
      [
        new Response("<html><body><h1>502 Bad Gateway</h1></body></html>", {
          status: 502,
          statusText: "Bad Gateway",
          headers: { "Content-Type": "text/html" },
        }),
        jsonResponse([]),
        jsonResponse({ issues: [], total: 0, limit: 2, offset: 0 }),
        jsonResponse({ code: "KEY_COMMITTED", error: "the write was made" }, 409),
        jsonResponse(
          {
            code: "NOT_FOUND",
            error: "no route for POST /api/v1/artifacts/a-1/versions/2/reviews",
          },
          404
        ),
      ],
      { judged: (response) => response.ok || response.status === 409 }
    );
    const client = new DispatchClient(configured, bearerCredential("bearer-1"), fetchImpl, {
      writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [], withinMs: 0 },
      retryNoRoute: false,
    });
    const silent = (async (_input: RequestInfo | URL, init?: RequestInit) =>
      hang(init?.signal)) as typeof fetch;
    const unanswered = new DispatchClient(configured, bearerCredential("bearer-1"), silent, {
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        pausesMs: [],
        withinMs: 0,
        inFlightWithinMs: 0,
        runWithinMs: 0,
        silenceMs: 20,
      },
    });
    const refusal = (call: Promise<unknown>) =>
      call.then(
        () => {
          throw new Error("expected a refusal");
        },
        (error: Error) => error.message
      );

    const messages = [
      await refusal(client.getIssue("DSP-1")),
      await refusal(client.listIssuePage({}, { limit: 2, offset: 0 })),
      await refusal(client.listAllIssues({})),
      await refusal(client.message("DSP-1", { body: "Shipped.", actor })),
      await refusal(client.reviewArtifact("a-1", 2, { state: "approved" })),
      await refusal(unanswered.message("DSP-1", { body: "Shipped.", actor })),
    ];

    expect(requests.map((request) => request.url)).toEqual([
      `${configured}/api/v1/issues/DSP-1?referenced_by_count=none`,
      `${configured}/api/v1/issues?limit=2&offset=0`,
      `${configured}/api/v1/issues`,
      `${configured}/api/v1/issues/DSP-1/messages`,
      `${configured}/api/v1/artifacts/a-1/versions/2/reviews`,
    ]);
    const shown = `the configured Dispatch URL ${URL_NOT_PRINTED}`;
    expect(messages[0]).toStartWith(`GET ${shown} answered 502 Bad Gateway with a body`);
    expect(messages[1]).toStartWith(`GET ${shown} asked for a page`);
    expect(messages[2]).toBe(
      `GET ${shown} asked for the unpaged listing and got a page, so ` +
        "this Dispatch pages a request that carries no limit and no offset."
    );
    expect(messages[3]).toContain("HTTP 409 KEY_COMMITTED");
    expect(messages[3]).toContain("may or may not have taken effect");
    expect(messages[4]).toContain(
      `Dispatch at ${shown} gave a no-route answer for ` +
        "POST /api/v1/artifacts/a-1/versions/2/reviews"
    );
    expect(messages[4]).toContain("GET /healthz on that server names the commit");
    expect(messages[5]).toBe(
      `POST ${shown} made no progress for 0.02 s, so it ` +
        "was cut off (its only attempt), and an attempt of the write may have reached Dispatch, " +
        "so it may or may not have taken effect. Dispatch finishes an attempt it received " +
        "whatever this command does, so read the write back before you send it again: a new " +
        "command sends it under a new key."
    );
    for (const message of messages) {
      expect(message).not.toContain(user);
      expect(message).not.toContain(secret);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("builds the excerpt of a megabyte of unclosed tags in bounded time", async () => {
    const megabyte = 1 << 20;
    for (const unit of [
      "<",
      "<script",
      "<script x",
      "<a <b",
      "</script>",
      "<script></script ",
      "secret",
      "<script>secret",
      "secre",
    ]) {
      const hostile = unit.repeat(Math.ceil(megabyte / unit.length));
      const { fetchImpl } = fakeFetch([
        new Response(hostile, { status: 502, headers: { "Content-Type": "text/html" } }),
      ]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl
      );
      const message = await client.getIssue("DSP-1").then(
        () => "",
        (error: Error) => error.message
      );

      expect(message).toStartWith(
        "GET http://dispatch.test/api/v1/issues/DSP-1?referenced_by_count=none answered 502 with "
      );
    }
  }, 5_000);

  test("scans at most the first 64 KiB of a body, however often it holds the bearer", async () => {
    const limit = 64 * 1024;
    const bearer = `dsp_${"Zq9x".repeat(10)}`;
    const styled = `<style>${bearer.repeat(Math.floor((limit - 80) / bearer.length))}</style>`;
    const shortOfLimit = limit - styled.length;
    const pastLimit = `${styled}${"p".repeat(shortOfLimit)} ${bearer} after the limit`;
    const acrossLimit = `${styled}${"q".repeat(shortOfLimit - 5)}${bearer} after the limit`;
    const { fetchImpl } = fakeFetch(
      [pastLimit, acrossLimit].map(
        (body) => new Response(body, { status: 502, headers: { "Content-Type": "text/html" } })
      )
    );
    const client = new DispatchClient("http://dispatch.test", bearerCredential(bearer), fetchImpl);
    const refusal = () =>
      client.getIssue("DSP-1").then(
        () => "",
        (error: Error) => error.message
      );

    const past = await refusal();
    expect(past).toContain(`("${"p".repeat(shortOfLimit)}")`);
    const across = await refusal();
    expect(across).toContain(`("${"q".repeat(shortOfLimit - 5)}[redacted]")`);
    for (const message of [past, across]) {
      expect(message).not.toContain("after the limit");
      expect(message).not.toContain(bearer.slice(0, 8));
    }
  });

  const pieceBearer = "dsp_Q7vK2mXr9LtW4nBz8YcH1jPe5sAf3gUo6iNq0wEbTds";
  const bearerPieces = (text: string) =>
    Array.from({ length: pieceBearer.length - 7 }, (_, at) => pieceBearer.slice(at, at + 8)).filter(
      (piece) => text.includes(piece)
    );
  test.each([
    [
      "cut short by its last character",
      `<p>echo=${pieceBearer.slice(0, -1)} end</p>`,
      "echo=[redacted] end",
    ],
    [
      "cut short by its last 10 characters",
      `<p>echo=${pieceBearer.slice(0, -10)} end</p>`,
      "echo=[redacted] end",
    ],
    [
      "followed by a copy that starts inside its last characters",
      `<p>echo=${pieceBearer}${pieceBearer.slice(2)} end</p>`,
      "echo=[redacted] end",
    ],
    [
      "split by a tag",
      `<p>echo=${pieceBearer.slice(0, 20)}<wbr>${pieceBearer.slice(20)} end</p>`,
      "echo=[redacted] [redacted] end",
    ],
    [
      "cut short, across the scan limit",
      `<style>${"s".repeat(64 * 1024 - 75)}</style>${"q".repeat(40)}${pieceBearer.slice(0, -10)} after the limit`,
      `${"q".repeat(40)}[redacted]`,
    ],
  ] as const)("redacts a piece of the bearer %s", async (_copy, body, quoted) => {
    const { fetchImpl } = fakeFetch([
      new Response(body, { status: 502, headers: { "Content-Type": "text/html" } }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(pieceBearer),
      fetchImpl
    );

    const message = await client.getIssue("DSP-1").then(
      () => "",
      (error: Error) => error.message
    );

    expect(bearerPieces(body)).not.toEqual([]);
    expect(bearerPieces(message)).toEqual([]);
    expect(message).toContain(`(${JSON.stringify(quoted)})`);
    expect(message).not.toContain("after the limit");
  });

  // If this test fails because it is brittle, delete it.
  test("redacts a bearer of one character repeated from a 64 KiB body in bounded time", async () => {
    const { fetchImpl } = fakeFetch([
      new Response("x".repeat(64 * 1024), {
        status: 502,
        headers: { "Content-Type": "text/html" },
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("x".repeat(2048)),
      fetchImpl
    );

    const message = await client.getIssue("DSP-1").then(
      () => "",
      (error: Error) => error.message
    );

    expect(message).toContain('("[redacted]")');
    expect(message).not.toContain("xxxxxxxx");
  }, 2_000);

  test("classifies a server refusal by its code, falling back to its HTTP status when absent", async () => {
    const { fetchImpl } = fakeFetch([
      jsonResponse({ code: "ISSUE_CLOSED", error: "issue is closed" }, 409),
      jsonResponse({ error: "no route for GET /api/v1/issues/DSP-1" }, 404),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(client.getIssue("DSP-1")).rejects.toEqual(
      expect.objectContaining({ code: "ISSUE_CLOSED", status: 409 })
    );
    await expect(client.getIssue("DSP-1")).rejects.toEqual(
      expect.objectContaining({
        code: "HTTP_404",
        status: 404,
      })
    );
  });

  test("resolves an external issue reference once before native-key routes", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ key: "DSP-42" }),
      jsonResponse({ key: "DSP-42", last_seq: 3 }),
      jsonResponse([]),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.read("owner/repo#42");

    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual([
      "/api/v1/issues/resolve?ref=owner%2Frepo%2342",
      "/api/v1/issues/DSP-42?referenced_by_count=none",
      "/api/v1/issues/DSP-42/events?after=0&limit=10",
    ]);
  });

  test("read refuses a full page that does not move past its cursor only when it must read on", async () => {
    const page = (from: number, to: number) =>
      jsonResponse(Array.from({ length: to - from + 1 }, (_, index) => ({ seq: from + index })));
    const stuck = fakeFetch([
      jsonResponse({ key: "DSP-1", last_seq: 450 }),
      page(1, 200),
      page(1, 200),
    ]);
    await expect(
      new DispatchClient("http://dispatch.test", bearerCredential("secret"), stuck.fetchImpl).read(
        "DSP-1",
        {
          events: "all",
        }
      )
    ).rejects.toThrow();
    expect(stuck.requests.map((request) => new URL(request.url).search)).toEqual([
      "?referenced_by_count=none",
      "?after=0&limit=200",
      "?after=200&limit=200",
    ]);

    const last = fakeFetch([jsonResponse({ key: "DSP-1", last_seq: 50 }), page(1, 10)]);
    const read = await new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      last.fetchImpl
    ).read("DSP-1");
    expect(read.events.map((event) => event.seq)).toEqual(
      Array.from({ length: 10 }, (_, index) => index + 1)
    );
    expect(last.requests.map((request) => new URL(request.url).search)).toEqual([
      "?referenced_by_count=none",
      "?after=40&limit=10",
    ]);
  });
  test("maps comment reply-chain reads to the API", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({
        comment: {
          id: "comment-1",
          issue_key: "DSP-1",
          author: actor,
          body: "Root comment",
          anchor: null,
          reply_to: null,
          resolved: false,
          suggestion: null,
          created_at: "2026-09-09T00:00:00Z",
        },
        replies: [
          {
            id: "comment-2",
            issue_key: "DSP-1",
            author: actor,
            body: "Reply",
            anchor: null,
            reply_to: "comment-1",
            resolved: false,
            suggestion: null,
            created_at: "2026-09-09T00:01:00Z",
          },
        ],
      }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.getComment("comment-1");
    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual(["/api/v1/comments/comment-1"]);
  });

  // If this test fails because it is brittle, delete it.
  test("maps a comment's and a message's blocks reads to the API", async () => {
    const blocks: ItemBlocks = {
      item: {
        kind: "comment",
        id: "comment-1",
        made_by: null,
        made_at: null,
        changed_by: null,
        changed_at: null,
        parent: null,
        parent_version: null,
        state: "live",
        visibility: "project",
      },
      revision: 1,
      indexed: true,
      blocks: [{ id: "b1", type: "paragraph", text: "Alpha.", from: 0, to: 6, embedding: "none" }],
    };
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse(blocks),
      jsonResponse({ ...blocks, item: { kind: "message", id: "message-1" } }),
      jsonResponse({ ...blocks, item: { kind: "message", id: "message-2" } }),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    expect(await client.commentBlocks("comment-1")).toEqual(blocks);
    await client.messageBlocks("message-1");
    await client.messageBlocks("message-2", "s1");
    expect(
      requests.map((request) => new URL(request.url).pathname + new URL(request.url).search)
    ).toEqual([
      "/api/v1/comments/comment-1/blocks",
      "/api/v1/messages/message-1/blocks",
      "/api/v1/messages/message-2/blocks?session=s1",
    ]);
  });
});

// If this test fails because it is brittle, delete it.
test("maps an ask resolution to the authenticated API", async () => {
  const { fetchImpl, requests } = fakeFetch([
    jsonResponse({
      id: "ask-1",
      issue_key: "DSP-1",
      state: "resolved",
      resolution: {
        actor,
        at: "2026-09-10T00:00:00Z",
        kind: "retracted",
        reason: "A newer question supersedes this one.",
      },
    }),
  ]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);
  const resolveAsk = Reflect.get(client, "resolveAsk");

  expect(typeof resolveAsk).toBe("function");
  if (typeof resolveAsk !== "function") throw new Error("DispatchClient.resolveAsk is missing");
  await resolveAsk.call(client, "ask-1", {
    actor,
    kind: "retracted",
    reason: "A newer question supersedes this one.",
  });

  expect(requests.map((request) => [request.init.method, new URL(request.url).pathname])).toEqual([
    ["POST", "/api/v1/asks/ask-1/resolve"],
  ]);
  expect(requestBody(requests[0] as RecordedRequest)).toEqual({
    actor,
    kind: "retracted",
    reason: "A newer question supersedes this one.",
  });
});

test("createProject posts the key, name and actor and answers the created project", async () => {
  const project = {
    key: "CORE",
    name: "Core",
    open_asks: 0,
    default_assignee: "alice@example.com",
    created_at: "2026-10-11T00:00:00Z",
    gated_steps: [],
    proven_sessions: false,
  };
  const { fetchImpl, requests } = fakeFetch([jsonResponse(project, 201)]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);

  expect(await client.createProject({ key: "CORE", name: "Core", actor })).toEqual(project);
  expect(requests.map((request) => [request.init.method, new URL(request.url).pathname])).toEqual([
    ["POST", "/api/v1/projects"],
  ]);
  expect(requestBody(requests[0] as RecordedRequest)).toEqual({ key: "CORE", name: "Core", actor });
});

test("createProject surfaces PROJECT_EXISTS as the refusal's code", async () => {
  const { fetchImpl } = fakeFetch([
    jsonResponse({ code: "PROJECT_EXISTS", error: "a project with this key already exists" }, 409),
  ]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);

  const error = await client
    .createProject({ key: "CORE", name: "Core", actor })
    .catch((caught: unknown) => caught);
  expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
  expect(error).toMatchObject({
    code: "PROJECT_EXISTS",
    status: 409,
    attempts: 1,
    last: { code: "PROJECT_EXISTS", fromDispatch: true },
  });
});

// If this test fails because it is brittle, delete it.
test("takes a direct post's attempt with a PUT of the state accepted, sent again past no route", async () => {
  const taken = {
    comment_id: "comment-1",
    attempt: 1,
    body: "Ship it.",
    delivery: "steer",
    accepted_as: "user_turn",
  };
  const { fetchImpl, requests } = fakeFetch([
    jsonResponse(
      {
        code: "NO_ROUTE",
        error: "no route for PUT /api/v2/comments/comment-1/deliveries/1/state",
        hint: "GET /api/v2 lists every route",
      },
      404
    ),
    jsonResponse(taken),
  ]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
    sleep: noWait,
  });
  const timing = {
    envoy_stored_at: "2026-12-03T04:05:06.123456789Z",
    plugin_receipt_to_accept_ms: 7,
  };

  expect(await client.acceptCommentDelivery("comment-1", 1, { actor }, undefined, timing)).toEqual(
    taken as never
  );
  const path = "/api/v2/comments/comment-1/deliveries/1/state";
  expect(requests.map((request) => [request.init.method, new URL(request.url).pathname])).toEqual([
    ["PUT", path],
    ["PUT", path],
  ]);
  for (const request of requests) {
    expect(requestBody(request)).toEqual({ state: "accepted", actor, ...timing });
  }
  const [key] = keysOf(requests);
  expect(key).toEqual(expect.any(String));
  expect(keysOf(requests)).toEqual([key, key]);
});

// If this test fails because it is brittle, delete it.
test("a take with a first-handling proof sends its token at /api/v2, under its key on every send", async () => {
  const { fetchImpl, requests } = fakeFetch([
    jsonResponse(
      {
        code: "NO_ROUTE",
        error: "no route for PUT /api/v2/comments/comment-1/deliveries/1/state",
        hint: "GET /api/v2 lists every route",
      },
      404
    ),
    jsonResponse({ comment_id: "comment-1", body: "Ship it.", delivery: "steer", attempt: 1 }),
  ]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
    sleep: noWait,
  });
  const firstHandling = { token: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", key: crypto.randomUUID() };

  await client.acceptCommentDelivery("comment-1", 1, { actor, firstHandling });

  const path = "/api/v2/comments/comment-1/deliveries/1/state";
  expect(requests.map((request) => [request.init.method, new URL(request.url).pathname])).toEqual([
    ["PUT", path],
    ["PUT", path],
  ]);
  expect(keysOf(requests)).toEqual([firstHandling.key, firstHandling.key]);
  for (const request of requests) {
    expect(requestBody(request)).toEqual({
      state: "accepted",
      actor,
      first_handling: firstHandling.token,
    });
  }
});

// If this test fails because it is brittle, delete it.
test("a take whose check before its first send throws sends nothing", async () => {
  const { fetchImpl, requests } = fakeFetch([]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);

  await expect(
    client.acceptCommentDelivery("comment-1", 1, { actor }, () => {
      throw new Error("the recipient moved");
    })
  ).rejects.toThrow("the recipient moved");
  expect(requests).toEqual([]);
});

for (const [name, noRoute, noRouteCode, answered, take] of [
  [
    "a direct message's take",
    "no route for POST /api/v1/messages/post-1/deliveries/1/accept",
    "NOT_FOUND",
    { message_id: "post-1", body: "Ship it.", delivery: "steer" },
    (client: DispatchClient, check: () => void) =>
      client.acceptMessageDelivery("post-1", 1, { actor }, check),
  ],
  [
    "a direct post's take",
    "no route for PUT /api/v2/comments/post-1/deliveries/1/state",
    "NO_ROUTE",
    { comment_id: "post-1", body: "Ship it.", delivery: "steer" },
    (client: DispatchClient, check: () => void) =>
      client.acceptCommentDelivery("post-1", 1, { actor }, check),
  ],
] as const) {
  const overloaded = () => refusal(429, "OVERLOADED", "1");
  const downlevel = () => jsonResponse({ code: noRouteCode, error: noRoute }, 404);
  const closing = (...answers: (() => Response)[]) => {
    let open = true;
    let checks = 0;
    const keys: (string | null)[] = [];
    const close = async (): Promise<void> => {
      open = false;
    };
    const fetchImpl = keyedLayer(async (_input: RequestInfo | URL, init?: RequestInit) => {
      const answer = answers[keys.length];
      keys.push(new Headers(init?.headers).get("Idempotency-Key"));
      return answer === undefined ? jsonResponse(answered) : answer();
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: close, writeRetry: { ...DISPATCH_WRITE_RETRY, pause: close } }
    );
    const taking = take(client, () => {
      checks += 1;
      if (!open) throw new Error("the session closed");
    });
    return { taking, keys, checks: () => checks };
  };

  // If this test fails because it is brittle, delete it.
  test(`${name} checks its recipient again after a no-route wait`, async () => {
    const { taking, keys, checks } = closing(downlevel);
    const error = await taking.catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ status: 404, code: noRouteCode, attempts: 1, key: keys[0] });
    expect(keys).toHaveLength(1);
    expect(keys[0]).toBeString();
    expect(checks()).toBe(2);
  });

  // If this test fails because it is brittle, delete it.
  test(`${name} that may be stored is sent to its end, so a session that closed meanwhile learns it took the post`, async () => {
    for (const history of [
      [
        () => {
          throw new TypeError("The socket connection was closed unexpectedly");
        },
      ],
      [overloaded],
      [overloaded, downlevel],
    ]) {
      const { taking, keys, checks } = closing(...history);
      expect<unknown>(await taking).toEqual(answered);
      expect(keys).toHaveLength(history.length + 1);
      expect(keys[0]).toBeString();
      expect(new Set(keys).size).toBe(1);
      expect(checks()).toBe(1);
    }
  });
}

// If this test fails because it is brittle, delete it.
test("maps handoff writes and reads to the handoff routes, the body sent as its own text", async () => {
  const summary = {
    id: "0b7c2c5e-8f6d-4b8a-9a43-5d2e8c1f0a11",
    issue_key: "DSP-1",
    phase: "implement",
    version: 2,
    author: actor,
    created_at: "2026-10-26T00:00:00Z",
  };
  const body = '{ "schemaVersion": 1,\n  "b": 2, "a": 1 }\n';
  const { fetchImpl, requests } = fakeFetch([
    jsonResponse(summary, 201),
    jsonResponse([summary]),
    jsonResponse({ ...summary, body }),
    jsonResponse({ ...summary, body }),
  ]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);

  expect(await client.writeHandoff("DSP-1", "implement", { actor, body })).toEqual(summary);
  expect(await client.listHandoffs("DSP-1")).toEqual([summary]);
  expect((await client.latestHandoff("DSP-1", "implement")).body).toBe(body);
  expect((await client.handoff(summary.id)).body).toBe(body);
  expect(requests.map((request) => [request.init.method, new URL(request.url).pathname])).toEqual([
    ["POST", "/api/v1/issues/DSP-1/handoffs/implement"],
    ["GET", "/api/v1/issues/DSP-1/handoffs"],
    ["GET", "/api/v1/issues/DSP-1/handoffs/implement/latest"],
    ["GET", `/api/v1/handoffs/${summary.id}`],
  ]);
  expect(requestBody(requests[0] as RecordedRequest)).toEqual({ actor, body });
});

// If this test fails because it is brittle, delete it.
test("syncArchitectureSource refuses a repository with an empty owner or name without a request", async () => {
  const { fetchImpl, requests } = fakeFetch([]);
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);

  for (const repo of ["acme/", "/infra"]) {
    await expect(client.syncArchitectureSource("CORE", repo)).rejects.toThrow();
  }
  expect(requests).toEqual([]);
});

describe("listArchitectureSources against a server older than the list route", () => {
  const noRoute = jsonResponse(
    {
      code: "NOT_FOUND",
      error: "no route for GET /api/v1/projects/CORE/architecture-sources",
      hint: "GET /api/v1 lists every route",
    },
    404
  );
  const source: ArchitectureSource = {
    project: "CORE",
    repo: "legion/arch",
    branch: "main",
    enabled: true,
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-09-23T00:00:00Z",
    last_sync_at: null,
    last_commit: null,
    last_error: null,
    components: 2,
  };

  test.each([
    ["200 null as no source", jsonResponse(null), []],
    [
      "a pre-#1522 404 SOURCE_NOT_FOUND as no source",
      jsonResponse({ code: "SOURCE_NOT_FOUND", error: "no architecture source configured" }, 404),
      [],
    ],
    ["a row as that one source", jsonResponse(source), [source]],
  ])("reads the singular route's %s", async (_answer, singular, want) => {
    const { fetchImpl, requests } = fakeFetch([...noRoutes(noRoute), singular]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: noWait }
    );

    expect(await client.listArchitectureSources("CORE")).toEqual(want);
    expect(requests.map((request) => new URL(request.url).pathname)).toEqual([
      ...Array.from({ length: 4 }, () => "/api/v1/projects/CORE/architecture-sources"),
      "/api/v1/projects/CORE/architecture-source",
    ]);
  });

  test("throws any other answer to the singular read", async () => {
    const { fetchImpl } = fakeFetch([
      ...noRoutes(noRoute),
      jsonResponse({ code: "NOT_FOUND", error: "not found" }, 404),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: noWait }
    );

    await expect(client.listArchitectureSources("CORE")).rejects.toMatchObject({
      code: "NOT_FOUND",
      status: 404,
    });
  });

  test("throws a current server's 404 for a project it does not know without the singular read", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ code: "NOT_FOUND", error: "not found" }, 404),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(client.listArchitectureSources("CORE")).rejects.toMatchObject({
      code: "NOT_FOUND",
      status: 404,
    });
    expect(requests).toHaveLength(1);
  });
});

describe("syncArchitectureSources against a server older than the every-source sync route", () => {
  const noRoute = jsonResponse(
    {
      code: "NOT_FOUND",
      error: "no route for POST /api/v1/projects/CORE/architecture-sources/sync",
      hint: "GET /api/v1 lists every route",
    },
    404
  );
  const source: ArchitectureSource = {
    project: "CORE",
    repo: "legion/arch",
    branch: "main",
    enabled: true,
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-09-23T00:00:00Z",
    last_sync_at: "2026-09-24T00:00:00Z",
    last_commit: "abc123",
    last_error: null,
    components: 2,
  };

  test("retries only the same keyed plural sync and leaves the singular route available to raw callers", async () => {
    const { fetchImpl, requests } = fakeFetch([...noRoutes(noRoute), jsonResponse(source)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: noWait }
    );

    await expect(client.syncArchitectureSources("CORE")).rejects.toMatchObject({
      status: 404,
      code: "NOT_FOUND",
    });
    expect(requests.map(({ init, url }) => `${init.method} ${new URL(url).pathname}`)).toEqual(
      Array(4).fill("POST /api/v1/projects/CORE/architecture-sources/sync")
    );
    const keys = requests.map(({ init }) => new Headers(init.headers).get("Idempotency-Key"));
    expect(keys[0]).toBeTruthy();
    expect(keys).toEqual(Array(4).fill(keys[0]));
    const singular = "/api/v1/projects/CORE/architecture-source/sync";
    expect(await client.sendRoute("POST", singular)).toEqual({ status: 200, payload: source });
    expect(requests).toHaveLength(5);
    const raw = requests[4];
    if (raw === undefined) throw new Error("no raw sync request");
    expect(new URL(raw.url).pathname).toBe(singular);
    expect(new Headers(raw.init.headers).get("Idempotency-Key")).toBeNull();
  });

  test("keeps the plural route's 404 after one attempt when retrying no-route is disabled", async () => {
    const { fetchImpl, requests } = fakeFetch([
      noRoute.clone(),
      jsonResponse({ code: "SOURCE_NOT_FOUND", error: "no architecture source configured" }, 404),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { retryNoRoute: false }
    );

    const error = await client.syncArchitectureSources("CORE").catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ code: "NOT_FOUND", status: 404 });
    expect(requests.map(({ init, url }) => `${init.method} ${new URL(url).pathname}`)).toEqual([
      "POST /api/v1/projects/CORE/architecture-sources/sync",
    ]);
  });

  test("throws a current server's 404 for a project it does not know without the singular sync", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse({ code: "NOT_FOUND", error: "not found" }, 404),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(client.syncArchitectureSources("CORE")).rejects.toMatchObject({
      code: "NOT_FOUND",
      status: 404,
    });
    expect(requests).toHaveLength(1);
  });
});

describe("DispatchClient waits out Retry-After", () => {
  function retryClient(
    fetchImpl: typeof fetch,
    writeRetry: DispatchWriteRetry,
    deadlineMs?: number
  ): DispatchClient {
    return new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
      writeRetry,
      deadlineMs,
    });
  }

  const posted = { id: "message-1", issue_key: "DSP-1" };

  const created = (): Response => jsonResponse(posted, 201);

  function reset(): Response {
    throw Object.assign(new TypeError("The socket connection was closed"), {
      code: "ECONNRESET",
    });
  }

  function keyedDispatch(
    answers: readonly ((
      key: string,
      signal: AbortSignal | null | undefined
    ) => Response | Promise<Response>)[]
  ) {
    const requests: RecordedRequest[] = [];
    const probes: string[] = [];
    const fetchImpl = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      if (String(input).endsWith("/healthz")) {
        probes.push(String(input));
        return jsonResponse({ idempotency_keys: false });
      }
      requests.push({ url: String(input), init: init ?? {} });
      const answer = answers[requests.length - 1];
      if (answer === undefined) throw new Error("unexpected request");
      return answer(
        (init?.headers as Record<string, string> | undefined)?.["Idempotency-Key"] ?? "",
        init?.signal
      );
    };
    return { fetchImpl: keyedLayer(fetchImpl) as typeof fetch, requests, probes };
  }

  async function unsettled(call: Promise<unknown>): Promise<DispatchWriteUnsettledError> {
    const error = await call.then(
      () => undefined,
      (caught: unknown) => caught
    );
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    return error as DispatchWriteUnsettledError;
  }

  test.each([
    ["PUT", "OVERLOADED"],
    ["PUT", "EDIT_QUEUE_FULL"],
    ["DELETE", "OVERLOADED"],
    ["DELETE", "EDIT_QUEUE_FULL"],
  ] as const)(
    "an unkeyed %s reports uncertainty on 429 %s without retrying",
    async (method, code) => {
      const { fetchImpl, requests } = fakeFetch([
        refusal(429, code, "2"),
        new Response(null, { status: 204 }),
      ]);
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      const error = await (method === "PUT"
        ? client.followAsk("ask-1", "session-1", actor)
        : client.unfollowAsk("ask-1", "session-1", actor)
      ).catch((caught: unknown) => caught);

      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status: 429, code, attempts: 1, key: undefined });
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(requests.map((request) => request.init.method)).toEqual([method]);
      expect(keysOf(requests)).toEqual([undefined]);
      expect(state.waits).toEqual([]);
    }
  );

  test.each([
    ["PUT", "DATABASE_BUSY"],
    ["DELETE", "REQUEST_TIMEOUT"],
  ] as const)("a %s answered 503 %s is not sent again and ends unsettled", async (method, code) => {
    const { fetchImpl, requests } = fakeFetch([refusal(503, code, "1")]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry);

    const error = await unsettled(
      method === "PUT"
        ? client.followAsk("ask-1", "session-1", actor)
        : client.unfollowAsk("ask-1", "session-1", actor)
    );
    expect(error.attempts).toBe(1);
    expect(error.key).toBeUndefined();
    expect(error.last).toBeInstanceOf(DispatchServiceError);
    expect(error.last).toMatchObject({ code, status: 503 });
    expect(requests).toHaveLength(1);
    expect(state.waits).toEqual([]);
  });

  test("a task report answered 429 is sent again under its key after its Retry-After", async () => {
    const run = "00000000-0000-4000-8000-000000000abc";
    const input = {
      launch: 2,
      binding_id: "00000000-0000-4000-8000-000000000002",
      summary: "Checked the integration.",
    };
    const receipt = {
      id: "00000000-0000-4000-8000-000000000def",
      issue: "DSP-1",
      run,
      launch: 2,
      session: "ses_checker",
      summary: input.summary,
      body: "",
      status: "accepted" as const,
    };
    const key = "bound-report-attempt";
    const accepted = jsonResponse(receipt);
    accepted.headers.set("Idempotency-Key", key);
    const { fetchImpl, requests } = fakeFetch([refusal(429, "OVERLOADED", "2"), accepted]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry);

    await expect(client.reportWorkflowRun("DSP-1", run, input, undefined, key)).resolves.toEqual(
      receipt
    );

    expect(state.waits).toHaveLength(1);
    expect(requests.map((request) => request.init.method)).toEqual(["PUT", "PUT"]);
    expect(keysOf(requests)).toEqual([key, key]);
    expect(requests.map(requestBody)).toEqual([input, input]);
  });

  test("a direct task report retains uncertainty for a substitutable 400", async () => {
    const input = {
      launch: 2,
      binding_id: "00000000-0000-4000-8000-000000000002",
      summary: "Checked the integration.",
    };
    const { fetchImpl } = fakeFetch([
      jsonResponse({ code: "RUN_REPORT_INPUT", error: "Correct the report." }, 400),
    ]);
    const error = await new DispatchClient(
      "http://d.test",
      bearerCredential(fixtureSecret("dsp")),
      fetchImpl
    )
      .reportWorkflowRun(
        "DSP-1",
        "00000000-0000-4000-8000-000000000abc",
        input,
        undefined,
        "bound-report"
      )
      .catch((cause: unknown) => cause);
    expect(error).toMatchObject({ status: 400, code: "RUN_REPORT_INPUT" });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test.each(["ACME/Kit.GIT", "ACME / Kit.GIT", "ACME/Kİt.GIT"])(
    "a task report matches Go’s normalized repository for %s",
    async (repository) => {
      const run = "00000000-0000-4000-8000-000000000abc";
      const key = "repo-report";
      const input = {
        launch: 2,
        binding_id: "00000000-0000-4000-8000-000000000002",
        summary: "Checked the integration.",
        pull_request: { repository, number: 47 },
      };
      const receipt = {
        id: "00000000-0000-4000-8000-000000000fed",
        issue: "DSP-1",
        run,
        launch: 2,
        session: "ses_checker",
        summary: input.summary,
        body: "",
        status: "accepted" as const,
        pull_request: { repository: "acme/kit", number: 47 },
      };
      const answer = jsonResponse(receipt);
      answer.headers.set("Idempotency-Key", key);
      const { fetchImpl, requests } = fakeFetch([answer]);
      const client = new DispatchClient(
        "http://d.test",
        bearerCredential(fixtureSecret("dsp")),
        fetchImpl
      );
      await expect(client.reportWorkflowRun("DSP-1", run, input, undefined, key)).resolves.toEqual(
        receipt
      );
      expect(requests.map(requestBody)).toEqual([input]);
    }
  );

  test.each([
    "predecessor",
    "compact predecessor",
    "changed summary",
    "changed body",
    "rounded launch",
    "different key",
    "missing key",
    "correction",
    "quoted echo",
  ] as const)("a task report correction answered 429 receives a %s on retry", async (reply) => {
    const run = "00000000-0000-4000-8000-000000000abc";
    const predecessor = "00000000-0000-4000-8000-000000000def";
    const input = {
      launch: 2,
      binding_id: "00000000-0000-4000-8000-000000000002",
      after_receipt:
        reply === "compact predecessor"
          ? predecessor.replaceAll("-", "")
          : predecessor.toUpperCase(),
      summary: "Checked the integration.",
      body: '{"note":"Validated the current head."}',
    };
    const correctionId = "00000000-0000-4000-8000-000000000fed";
    const body = JSON.stringify({
      id: reply === "predecessor" || reply === "compact predecessor" ? predecessor : correctionId,
      issue: "DSP-1",
      run,
      launch: input.launch,
      session: "ses_checker",
      summary: reply === "changed summary" ? "Checked another release." : input.summary,
      body: reply === "changed body" ? '{"note":"Validated an older head."}' : input.body,
      status: "accepted",
    });
    const response = new Response(
      reply === "rounded launch" ? body.replace('"launch":2', '"launch":2.0000000000000001') : body,
      { headers: { "Content-Type": "application/json" } }
    );
    const key = "correct-report";
    const quotedKey = `"${key}"`;
    if (reply !== "missing key") {
      const echo =
        reply === "different key" ? "another-report" : reply === "quoted echo" ? quotedKey : key;
      response.headers.set("Idempotency-Key", echo);
    }
    const { fetchImpl, requests } = fakeFetch([refusal(429, "UPSTREAM_QUOTA", "2"), response], {
      namesNoKey: true,
    });
    const { state, writeRetry } = fakeClock();
    const report = retryClient(fetchImpl, writeRetry).reportWorkflowRun(
      "DSP-1",
      run,
      input,
      undefined,
      quotedKey,
      reply === "quoted echo"
        ? { body: JSON.stringify(input), session: "ses_checker", recovering: false }
        : undefined
    );

    if (reply === "correction" || reply === "quoted echo") {
      await expect(report).resolves.toMatchObject({ id: correctionId });
    } else {
      const error = await report.catch((caught: unknown) => caught);
      expect(error).toBeInstanceOf(DispatchGatewayError);
      expect(error).toMatchObject({ status: 429, code: "UPSTREAM_QUOTA" });
      expect(writeOutcomeUnknown(error)).toBe(true);
    }
    expect(state.waits).toHaveLength(1);
    expect(keysOf(requests)).toEqual([quotedKey, quotedKey]);
    expect(requests.map(({ init }) => init.body)).toEqual([
      JSON.stringify(input),
      JSON.stringify(input),
    ]);
  });

  test.each([
    ["the last retry", [429, 429, 429]],
    ["a later refusal", [429, 401]],
  ] as const)("a task report keeps its uncertain 429 after %s", async (_name, statuses) => {
    const run = "00000000-0000-4000-8000-000000000abc";
    const binding = "00000000-0000-4000-8000-000000000002";
    const token = fixtureSecret("report");
    const input = { launch: 2, binding_id: binding, summary: "Checked the integration." };
    const requests: RecordedRequest[] = [];
    const fetchImpl = (async (url: RequestInfo | URL, init?: RequestInit) => {
      const status = statuses[requests.length];
      requests.push({ url: String(url), init: init ?? {} });
      if (status === undefined) throw new Error("unexpected report retry");
      return jsonResponse(
        status === 429
          ? { code: `QUOTA_${binding}_${token}`, error: `Wait before sending ${binding}.` }
          : { code: "UNAUTHORIZED", error: "Wrong sign-in." },
        status
      );
    }) as typeof fetch;
    const { state, writeRetry } = fakeClock();
    const client = new DispatchClient("http://dispatch.test", bearerCredential(token), fetchImpl, {
      writeRetry,
    });

    const key = "bound-report-attempt";
    const error = await client
      .reportWorkflowRun("DSP-1", run, input, undefined, key)
      .catch((caught: unknown) => caught);

    expect(keysOf(requests)).toEqual(statuses.map(() => key));
    expect(requests.map(({ init }) => init.body)).toEqual(
      statuses.map(() => JSON.stringify(input))
    );
    expect(state.waits).toHaveLength(statuses.length - 1);
    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error).toMatchObject({ status: 429, code: "HTTP_429" });
    expect(writeOutcomeUnknown(error)).toBe(true);
    const diagnostic = messageFor(error);
    expect(diagnostic).toMatch(/report may have reached Dispatch/i);
    expect(diagnostic).toMatch(/same handoff_complete/i);
    for (const secret of [binding, token]) {
      expect(diagnostic).not.toContain(secret);
      expect(JSON.stringify(error)).not.toContain(secret);
    }
  });

  test.each(["HTML", "interrupted JSON", "mismatched receipt"] as const)(
    "a task report keeps an unresolved 429 after a successful status with %s",
    async (body) => {
      const run = "00000000-0000-4000-8000-000000000abc";
      const input = {
        launch: 2,
        binding_id: "00000000-0000-4000-8000-000000000002",
        summary: "Checked the integration.",
      };
      const key = "report-attempt";
      const unconfirmed =
        body === "HTML"
          ? new Response("<h1>Gateway page</h1>", { headers: { "Content-Type": "text/html" } })
          : body === "interrupted JSON"
            ? new Response(
                new ReadableStream({
                  pull(controller) {
                    controller.error(new Error("response body interrupted"));
                  },
                }),
                { headers: { "Content-Type": "application/json" } }
              )
            : jsonResponse({
                id: "00000000-0000-4000-8000-000000000def",
                issue: "DSP-9",
                run,
                launch: input.launch,
                session: "ses_checker",
                summary: input.summary,
                body: "",
                status: "accepted",
              });
      unconfirmed.headers.set("Idempotency-Key", key);
      const { fetchImpl, requests } = fakeFetch([refusal(429, "UPSTREAM_QUOTA", "2"), unconfirmed]);
      const { state, writeRetry } = fakeClock();
      const error = await retryClient(fetchImpl, writeRetry)
        .reportWorkflowRun("DSP-1", run, input, undefined, key)
        .catch((caught: unknown) => caught);

      expect(keysOf(requests)).toEqual([key, key]);
      expect(requests.map(({ init }) => init.body)).toEqual([
        JSON.stringify(input),
        JSON.stringify(input),
      ]);
      expect(state.waits).toHaveLength(1);
      expect(error).toBeInstanceOf(DispatchGatewayError);
      expect(error).toMatchObject({ status: 429, code: "UPSTREAM_QUOTA" });
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(messageFor(error)).toMatch(/same handoff_complete/i);
    }
  );

  test.each(["refusal", "receipt"] as const)(
    "a saved report paces a duplicate-member 429 before a %s",
    async (next) => {
      const run = "00000000-0000-4000-8000-000000000abc";
      const input = {
        launch: 2,
        binding_id: "00000000-0000-4000-8000-000000000002",
        summary: "Checked the integration.",
      };
      const body = JSON.stringify(input);
      const key = "saved-report-key";
      const session = "ses_checker";
      const receipt = {
        id: "00000000-0000-4000-8000-000000000def",
        issue: "DSP-1",
        run,
        launch: input.launch,
        session,
        summary: input.summary,
        body: "",
        status: "accepted" as const,
      };
      const quota = new Response(
        '{"error":"Try again later","code":"FIRST_QUOTA","code":"BROKER_TOKEN_RATE_LIMITED"}',
        { status: 429, headers: { "Content-Type": "application/json", "Retry-After": "2" } }
      );
      const answer =
        next === "receipt"
          ? Response.json(receipt, { headers: { "Idempotency-Key": key } })
          : refusal(401, "UNAUTHORIZED");
      const { fetchImpl, requests } = fakeFetch([quota, answer]);
      const { state, writeRetry } = fakeClock();
      const report = retryClient(fetchImpl, writeRetry).reportWorkflowRun(
        "DSP-1",
        run,
        input,
        undefined,
        key,
        { body, session, recovering: true }
      );

      if (next === "receipt") {
        await expect(report).resolves.toEqual(receipt);
      } else {
        const error = await report.catch((caught: unknown) => caught);
        expect(error).toMatchObject({ status: 429, code: "HTTP_429" });
        expect(writeOutcomeUnknown(error)).toBe(true);
      }
      expect(state.waits).toHaveLength(1);
      expect(state.waits[0]).toBeGreaterThanOrEqual(2_000);
      expect(keysOf(requests)).toEqual([key, key]);
      expect(requests.map(({ url, init }) => [url, init.method, init.body])).toEqual(
        Array.from({ length: 2 }, () => [
          `http://dispatch.test/api/v2/issues/DSP-1/runs/${run}/reports`,
          "PUT",
          body,
        ])
      );
    }
  );

  test("a task report keeps the first 429 code after a later 429 body breaks", async () => {
    const run = "00000000-0000-4000-8000-000000000abc";
    const input = {
      launch: 2,
      binding_id: "00000000-0000-4000-8000-000000000002",
      summary: "Checked the integration.",
    };
    const truncated = new Response(
      new ReadableStream({
        pull(controller) {
          controller.error(new Error("response body interrupted"));
        },
      }),
      { status: 429, headers: { "Content-Type": "application/json", "Retry-After": "3" } }
    );
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "UPSTREAM_QUOTA", "2"),
      truncated,
      refusal(401, "UNAUTHORIZED"),
    ]);
    const { state, writeRetry } = fakeClock();
    const key = "report-attempt";
    const error = await retryClient(fetchImpl, writeRetry)
      .reportWorkflowRun("DSP-1", run, input, undefined, key)
      .catch((caught: unknown) => caught);

    expect(keysOf(requests)).toEqual([key, key, key]);
    expect(new Set(requests.map(({ init }) => init.body))).toEqual(
      new Set([JSON.stringify(input)])
    );
    expect(state.waits).toHaveLength(2);
    expect(state.waits[0]).toBeGreaterThanOrEqual(2_000);
    expect(state.waits[1]).toBeGreaterThanOrEqual(3_000);
    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error).toMatchObject({ status: 429, code: "UPSTREAM_QUOTA" });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("a task report uses a safe 429 code when the response reflects its binding", async () => {
    const run = "00000000-0000-4000-8000-000000000abc";
    const binding = crypto.randomUUID();
    const input = { launch: 2, binding_id: binding, summary: "Checked the integration." };
    const code = `${"Q".repeat(104)}:${binding}`;
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, code, "2"),
      refusal(401, "UNAUTHORIZED"),
    ]);
    const { writeRetry } = fakeClock();
    const error = await retryClient(fetchImpl, writeRetry)
      .reportWorkflowRun("DSP-1", run, input, undefined, "report-attempt")
      .catch((caught: unknown) => caught);

    expect(requests).toHaveLength(2);
    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error).toMatchObject({ status: 429, code: "HTTP_429" });
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect(JSON.stringify(error)).not.toContain(binding.slice(0, 12));
    expect(messageFor(error)).not.toContain(binding.slice(0, 12));
  });

  test.each(["raw", "keyed"] as const)(
    "a %s write keeps status 429 if the response stream ends early",
    async (kind) => {
      const requests: RecordedRequest[] = [];
      const fetchImpl = (async (url: RequestInfo | URL, init?: RequestInit) => {
        requests.push({ url: String(url), init: init ?? {} });
        return new Response(
          new ReadableStream({
            pull(controller) {
              controller.error(new Error("response body interrupted"));
            },
          }),
          { status: 429, headers: { "Content-Type": "application/json" } }
        );
      }) as typeof fetch;
      const { writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);
      const call =
        kind === "raw"
          ? client.sendRoute("POST", "/api/v1/issues", '{"title":"A fixture"}')
          : client.message("DSP-1", { actor, body: "A fixture" });
      const error = await unsettled(call);

      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(error).toMatchObject({ status: 429, code: "HTTP_429" });
      expect(requests).toHaveLength(kind === "raw" ? 1 : 5);
      if (kind === "keyed") {
        const keys = keysOf(requests);
        expect(keys[0]).toBeTruthy();
        expect(new Set(keys).size).toBe(1);
      }
    }
  );

  test.each(["OVERLOADED", "EDIT_QUEUE_FULL"])(
    "a POST answered 429 %s is sent again under its key after its Retry-After",
    async (code) => {
      const { fetchImpl, requests } = fakeFetch([refusal(429, code, "3"), jsonResponse(posted)]);
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      await expect(client.message("DSP-1", { body: "Shipped.", actor })).resolves.toMatchObject(
        posted
      );

      expect(requests.map((request) => request.init.method)).toEqual(["POST", "POST"]);
      expect(requests.map(requestBody)).toEqual([
        { body: "Shipped.", actor },
        { body: "Shipped.", actor },
      ]);
      const keys = keysOf(requests);
      expect(keys[0]).toBeString();
      expect(keys).toEqual([keys[0], keys[0]]);
      expect(state.waits).toEqual([3_000]);
    }
  );

  test("repeats a write under the key its caller named", async () => {
    const uploaded = routeAnswer("POST /api/v1/projects/{key}/artifacts", {
      artifact: { id: "doc-1" },
    });
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "EDIT_QUEUE_FULL", "1"),
      jsonResponse(uploaded),
    ]);
    const { writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry);
    const callerKey = "caller-doc.3f7a91";

    await expect(
      client.projectArtifact("DSP", { name: "choices.md", content: "# Choices", actor }, callerKey)
    ).resolves.toMatchObject(uploaded);

    expect(keysOf(requests)).toEqual([callerKey, callerKey]);
  });

  test.each([
    [429, "OVERLOADED", false, "nothing-sent"],
    [429, "OVERLOADED", false, "may-have-landed"],
    [429, "EDIT_QUEUE_FULL", true, "nothing-sent"],
    [429, "EDIT_QUEUE_FULL", true, "may-have-landed"],
    [503, "DATABASE_BUSY", true, "nothing-sent"],
    [503, "DATABASE_BUSY", true, "may-have-landed"],
    [503, "DATABASE_BUSY", false, "nothing-sent"],
    [503, "DATABASE_BUSY", false, "may-have-landed"],
    [503, "REQUEST_TIMEOUT", true, "nothing-sent"],
    [503, "REQUEST_TIMEOUT", true, "may-have-landed"],
  ] as const)(
    "a POST answered %d %s (key back: %p) from %s is asked again under its key and returns the 2xx",
    async (status, code, echoed, from) => {
      const { fetchImpl, requests, probes } = keyedDispatch([
        ...(from === "may-have-landed" ? [reset] : []),
        (key) => refusal(status, code, "5", echoed ? key : undefined),
        created,
      ]);
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      await expect(client.message("DSP-1", { body: "Shipped.", actor })).resolves.toMatchObject(
        posted
      );

      const keys = keysOf(requests);
      expect(keys).toHaveLength(from === "nothing-sent" ? 2 : 3);
      expect(keys[0]).toBeString();
      expect(new Set(keys).size).toBe(1);
      expect(probes).toEqual([]);
      expect(state.waits.at(-1)).toBe(5_000);
    }
  );

  test.each(["DATABASE_BUSY", "REQUEST_TIMEOUT"])(
    "a POST answered 503 %s is asked again under its first send's key with no /healthz read, then ends unsettled",
    async (code) => {
      const { fetchImpl, requests, probes } = keyedDispatch(
        Array.from({ length: 5 }, () => () => refusal(503, code, "1"))
      );
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      const error = await unsettled(client.message("DSP-1", { body: "Shipped.", actor }));

      const keys = keysOf(requests);
      expect(keys).toHaveLength(5);
      expect(keys[0]).toBeString();
      expect(keys).toEqual(Array.from({ length: 5 }, () => keys[0]));
      expect(probes).toEqual([]);
      expect(error.key).toBe(keys[0] ?? "");
      expect(error.attempts).toBe(5);
      expect(error.last).toMatchObject({ name: "DispatchServiceError", code, status: 503 });
      expect(state.waits).toEqual([1_000, 2_000, 4_000, 8_000]);
    }
  );

  test("a POST answered 500 COMMIT_OUTCOME_UNKNOWN is never asked again as if nothing ran", async () => {
    const unknown = (key?: string) => refusal(500, "COMMIT_OUTCOME_UNKNOWN", undefined, key);

    for (const echoed of [false, true]) {
      const keyed = keyedDispatch(
        Array.from({ length: 5 }, () => (key: string) => unknown(echoed ? key : undefined))
      );
      const keyedClock = fakeClock();
      const keyedEnd = await unsettled(
        retryClient(keyed.fetchImpl, keyedClock.writeRetry).message("DSP-1", {
          body: "Shipped.",
          actor,
        })
      );
      const keys = keysOf(keyed.requests);
      expect(keys).toHaveLength(5);
      expect(keys[0]).toBeString();
      expect(keys).toEqual(Array.from({ length: 5 }, () => keys[0]));
      expect(keyed.probes).toEqual([]);
      expect(keyedEnd.key).toBe(keys[0] ?? "");
      expect(keyedEnd.attempts).toBe(5);
      expect(keyedEnd.last).toMatchObject({ code: "COMMIT_OUTCOME_UNKNOWN", status: 500 });
      expect(keyedClock.state.waits).toEqual([1_000, 2_000, 4_000, 8_000]);
    }
  });

  test("answers any other refusal at once", async () => {
    const page = new Response("<html><body>429 Too Many Requests</body></html>", {
      status: 429,
      headers: { "Content-Type": "text/html", "Retry-After": "1" },
    });
    for (const answer of [
      refusal(429, "RATE_LIMITED", "1"),
      refusal(503, "SERVICE_UNAVAILABLE", "1"),
      page,
    ]) {
      const { fetchImpl, requests } = fakeFetch([answer]);
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      await expect(client.getIssue("DSP-1")).rejects.toMatchObject({ status: answer.status });
      expect(requests).toHaveLength(1);
      expect(state.waits).toEqual([]);
    }
  });

  test("starts no retry whose wait would pass the deadline", async () => {
    const late = fakeFetch([refusal(503, "DATABASE_BUSY", "1")]);
    const lateClock = fakeClock();
    const lateClient = retryClient(late.fetchImpl, lateClock.writeRetry, 1_000);

    await expect(lateClient.getIssue("DSP-1")).rejects.toMatchObject({
      code: "DATABASE_BUSY",
      status: 503,
    });
    expect(late.requests).toHaveLength(1);
    expect(lateClock.state.waits).toEqual([]);

    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "OVERLOADED", "1"),
      refusal(429, "OVERLOADED", "30"),
    ]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry, 10_000);

    await expect(client.getIssue("DSP-1")).rejects.toMatchObject({
      code: "OVERLOADED",
      status: 429,
    });
    expect(requests).toHaveLength(2);
    expect(state.waits).toHaveLength(1);
  });

  test("starts no retry whose wait would leave the send after it less than 1 s", async () => {
    const { fetchImpl, requests } = fakeFetch([refusal(503, "DATABASE_BUSY", "1")]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry, 2_000);

    const error = await client.getIssue("DSP-1").catch((caught: unknown) => caught);

    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({
      code: "DATABASE_BUSY",
      status: 503,
    });
    expect(requests).toHaveLength(1);
    expect(state.waits).toEqual([]);
  });

  test.each([
    ["no Retry-After", undefined],
    ["a Retry-After of 0", "0"],
    ["an unreadable Retry-After", "soon"],
  ])("the advice at the deadline after %s names no Retry-After", async (_, retryAfter) => {
    const { fetchImpl, requests } = fakeFetch([refusal(503, "DATABASE_BUSY", retryAfter)]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry, 1_000);

    const error = await client.getIssue("DSP-1").catch((caught: unknown) => caught);

    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({
      code: "DATABASE_BUSY",
      status: 503,
      retryAfterMs: null,
    });
    expect(requests).toHaveLength(1);
    expect(state.waits).toEqual([]);
  });

  test("a wait the maker's timed signal ends is the refusal in hand; a stop that is no timeout is the stop", async () => {
    async function waitEndedBy(reason: DOMException) {
      const controller = new AbortController();
      const waiting = Promise.withResolvers<void>();
      const pauses: number[] = [];
      const { fetchImpl, requests } = fakeFetch([refusal(429, "OVERLOADED", "2")]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl,
        {
          signal: controller.signal,
          writeRetry: {
            ...DISPATCH_WRITE_RETRY,
            pause: (ms, signal) => {
              pauses.push(ms);
              waiting.resolve();
              return hang<void>(signal);
            },
          },
        }
      );
      const call = client.getIssue("DSP-1").catch((caught: unknown) => caught);
      await settled("the dispatch retry pause to start", waiting.promise);
      controller.abort(reason);
      return { error: await call, requests, pauses };
    }

    const timedOut = await waitEndedBy(
      new DOMException("The operation timed out.", "TimeoutError")
    );
    expect(timedOut.pauses).toHaveLength(1);
    expect(timedOut.error).toBeInstanceOf(DispatchServiceError);
    expect(timedOut.error).toMatchObject({
      code: "OVERLOADED",
      status: 429,
      retryAfterMs: 2_000,
    });
    expect(timedOut.requests).toHaveLength(1);

    const abort = new DOMException("The operation was aborted.", "AbortError");
    const stopped = await waitEndedBy(abort);
    expect(stopped.pauses).toHaveLength(1);
    expect(stopped.error).not.toBeInstanceOf(DispatchServiceError);
    expect(stopped.error).toBe(abort);
    expect(stopped.requests).toHaveLength(1);
  });

  test("a keyed write starts no retry past its own bound and preserves 429 uncertainty", async () => {
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "OVERLOADED", "30"),
      refusal(429, "OVERLOADED", "30"),
    ]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry);

    await expect(client.message("DSP-1", { body: "Shipped.", actor })).rejects.toMatchObject({
      name: "DispatchWriteUnsettledError",
      last: { code: "OVERLOADED", status: 429 },
    });
    expect(requests).toHaveLength(2);
    expect(state.waits).toEqual([30_000]);
  });

  test("ends an overloaded read with its refusal after exhausting its retry budget", async () => {
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "OVERLOADED"),
      refusal(429, "OVERLOADED", "soon"),
      refusal(429, "OVERLOADED"),
    ]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry);

    await expect(client.getIssue("DSP-1")).rejects.toMatchObject({
      name: "DispatchServiceError",
      code: "OVERLOADED",
      status: 429,
    });
    expect(requests).toHaveLength(3);
    expect(state.waits).toHaveLength(2);
    for (const wait of state.waits) {
      expect(wait).toBeGreaterThanOrEqual(1_000);
      expect(wait).toBeLessThanOrEqual(1_250);
    }
  });

  test.each([
    ["comment", "OVERLOADED", [1_000, 2_000, 4_000, 8_000]],
    ["document edit", "EDIT_QUEUE_FULL", [1_000, 2_000, 4_000, 8_000, 8_000, 8_000, 8_000, 8_000]],
  ] as const)(
    "a %s given %s with no usable Retry-After waits %j under one key and stays uncertain",
    async (operation, code, waits) => {
      const { fetchImpl, requests } = fakeFetch(
        Array.from({ length: waits.length + 1 }, (_, attempt) =>
          refusal(429, code, attempt % 2 === 0 ? undefined : "soon")
        )
      );
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      const call =
        operation === "comment"
          ? client.comment("DSP-1", { body: "Shipped.", actor })
          : client.docEdit("artifact-1", {
              ops: [{ op: "delete", find: "same" }],
              precondition: { document: "sha256:base" },
              actor,
            });
      const error = await unsettled(call);
      expect(error.last).toMatchObject({ code, status: 429 });
      const keys = keysOf(requests);
      expect(keys).toHaveLength(waits.length + 1);
      expect(keys[0]).toBeString();
      expect(new Set(keys).size).toBe(1);
      expect(state.waits).toEqual([...waits]);
    }
  );

  test("repeats a write cut off for silence under the key its first attempt carried", async () => {
    const { fetchImpl, requests, probes } = keyedDispatch([
      (_key: string, signal: AbortSignal | null | undefined) => hang(signal),
      () => refusal(429, "OVERLOADED", "1"),
      created,
    ]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, {
      ...writeRetry,
      pausesMs: [1_000],
      withinMs: 30_000,
      silenceMs: 20,
    });

    await expect(client.message("DSP-1", { body: "Shipped.", actor })).resolves.toMatchObject(
      posted
    );

    const keys = keysOf(requests);
    expect(keys).toHaveLength(3);
    expect(keys[0]).toBeString();
    expect(keys).toEqual([keys[0], keys[0], keys[0]]);
    expect(probes).toEqual([]);
    expect(state.waits).toEqual([1_000, 3_000]);
  });

  test.each([
    [429, "OVERLOADED"],
    [429, "EDIT_QUEUE_FULL"],
    [503, "DATABASE_BUSY"],
    [503, "REQUEST_TIMEOUT"],
  ] as const)("a GET answered %d %s gets its answer on the second send", async (status, code) => {
    const issue = { key: "DSP-1", title: "Issue" };
    for (const read of [
      (client: DispatchClient) => client.getIssue("DSP-1"),
      async (client: DispatchClient) => {
        const answer = await client.readRoute("/api/v1/issues/DSP-1");
        return "payload" in answer ? answer.payload : answer;
      },
    ]) {
      const { fetchImpl, requests } = fakeFetch([refusal(status, code, "2"), jsonResponse(issue)]);
      const { state, writeRetry } = fakeClock();

      await expect(read(retryClient(fetchImpl, writeRetry))).resolves.toEqual(issue);

      expect(
        requests.map((request) => [request.init.method, new URL(request.url).pathname])
      ).toEqual([
        ["GET", "/api/v1/issues/DSP-1"],
        ["GET", "/api/v1/issues/DSP-1"],
      ]);
      expect(state.waits).toHaveLength(1);
      expect(state.waits[0]).toBeGreaterThanOrEqual(2_000);
      expect(state.waits[0]).toBeLessThanOrEqual(2_250);
    }
  });

  test.each([
    ["POST", "OVERLOADED"],
    ["POST", "EDIT_QUEUE_FULL"],
    ["PATCH", "OVERLOADED"],
    ["PATCH", "EDIT_QUEUE_FULL"],
  ] as const)(
    "sendRoute's unkeyed %s reports 429 %s as uncertain without resending the body",
    async (method, code) => {
      const written = { id: "comment-1", body: "Shipped." };
      const body = JSON.stringify({ body: "Shipped.", actor });
      const { fetchImpl, requests } = fakeFetch([
        refusal(429, code, "2"),
        jsonResponse(written, 201),
      ]);
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      const error = await unsettled(client.sendRoute(method, "/api/v1/comments/comment-1", body));
      expect(error).toMatchObject({ status: 429, code, attempts: 1, key: undefined });
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(requests.map((request) => request.init.method)).toEqual([method]);
      expect(requests.map((request) => request.init.body)).toEqual([body]);
      expect(keysOf(requests)).toEqual([undefined]);
      expect(state.waits).toEqual([]);
    }
  );

  test.each(["POST", "PATCH"] as const)(
    "sendRoute's %s answered 503 DATABASE_BUSY is not sent again and ends unsettled",
    async (method) => {
      const { fetchImpl, requests } = fakeFetch([refusal(503, "DATABASE_BUSY", "1")]);
      const { state, writeRetry } = fakeClock();
      const client = retryClient(fetchImpl, writeRetry);

      const error = await unsettled(
        client.sendRoute(method, "/api/v1/comments/comment-1", JSON.stringify({ actor }))
      );
      expect(error.attempts).toBe(1);
      expect(error.key).toBeUndefined();
      expect(error.last).toMatchObject({ code: "DATABASE_BUSY", status: 503 });
      expect(requests).toHaveLength(1);
      expect(keysOf(requests)).toEqual([undefined]);
      expect(state.waits).toEqual([]);
    }
  );

  test("sendRoute's POST answered 503 CHECK_STATES_UNSETTLED sends once and ends unconfirmed", async () => {
    const { fetchImpl, requests } = fakeFetch([refusal(503, CHECK_STATES_UNSETTLED)]);
    const { state, writeRetry } = fakeClock();
    const client = retryClient(fetchImpl, writeRetry);

    const error = await unsettled(
      client.sendRoute(
        "POST",
        "/api/v1/issues/DSP-1/handoffs/test",
        JSON.stringify({ actor, body: "{}" })
      )
    );
    expect(error).toMatchObject({
      code: CHECK_STATES_UNSETTLED,
      status: 503,
      attempts: 1,
      last: { fromDispatch: true },
    });
    expect(requests).toHaveLength(1);
    expect(keysOf(requests)).toEqual([undefined]);
    expect(state.waits).toEqual([]);
  });

  test.each([TRANSACTION_TIMEOUT, TRANSACTION_OUTCOME_UNKNOWN, "DATABASE_BUSY"])(
    "a keyed POST whose every attempt Dispatch answered 503 $code",
    async (code) => {
      const keyed = keyedDispatch(
        Array.from({ length: 5 }, () => (key: string) => refusal(503, code, undefined, key))
      );
      const { state, writeRetry } = fakeClock();

      const error = await unsettled(
        retryClient(keyed.fetchImpl, writeRetry).restoreArtifact("doc-1", actor)
      );

      const keys = keysOf(keyed.requests);
      expect(keys).toEqual(Array.from({ length: 5 }, () => keys[0]));
      expect(error.key).toBe(keys[0] ?? "");
      expect(error.attempts).toBe(5);
      expect(error.last).toMatchObject({ code, status: 503 });
      expect(state.waits).toEqual([1_000, 2_000, 4_000, 8_000]);
      expect(error.message).toContain("may or may not have taken effect");
      expect(error.message).toContain("read the write back before you send it again");
      expect(error.message).not.toMatch(/wrote nothing|is safe/i);
    }
  );

  test.each([
    {
      code: TRANSACTION_TIMEOUT,
      says: ["may or may not have taken effect"],
      saysNot: ["wrote nothing", "is safe"],
    },
    {
      code: TRANSACTION_OUTCOME_UNKNOWN,
      says: ["may or may not have taken effect"],
      saysNot: ["is safe", "Idempotency-Key"],
    },
    { code: "DATABASE_BUSY", says: ["may or may not have taken effect"], saysNot: ["is safe"] },
  ])(
    "a DELETE answered 503 $code is sent once and ends unsettled",
    async ({ code, says, saysNot }) => {
      const { fetchImpl, requests } = fakeFetch([refusal(503, code)]);
      const { state, writeRetry } = fakeClock();

      const error = await unsettled(
        retryClient(fetchImpl, writeRetry).deleteArtifact("doc-1", actor)
      );

      expect(error.attempts).toBe(1);
      expect(error.key).toBeUndefined();
      expect(error.last).toMatchObject({ code, status: 503 });
      expect(requests).toHaveLength(1);
      expect(state.waits).toEqual([]);
      for (const words of says) expect(error.message).toContain(words);
      for (const words of saysNot) expect(error.message).not.toContain(words);
    }
  );

  test.each([
    ["a PUT", (client: DispatchClient) => client.followAsk("ask-1", "session-1", actor)],
    [
      "sendRoute's POST",
      (client: DispatchClient) =>
        client.sendRoute("POST", "/api/v1/comments/comment-1", JSON.stringify({ actor })),
    ],
  ] as const)("%s reports the first 429 without waiting for a second response", async (_, call) => {
    const { fetchImpl, requests } = fakeFetch([
      refusal(429, "OVERLOADED", "1"),
      refusal(503, "DATABASE_BUSY", "1"),
    ]);
    const { state, writeRetry } = fakeClock();

    const error = await unsettled(call(retryClient(fetchImpl, writeRetry)));
    expect(error).toMatchObject({ code: "OVERLOADED", status: 429, attempts: 1, key: undefined });
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect(requests).toHaveLength(1);
    expect(keysOf(requests)).toEqual([undefined]);
    expect(state.waits).toEqual([]);
  });

  test.each([
    ["a future HTTP date", 429, "OVERLOADED", "Thu, 01 Jan 1970 00:00:05 GMT", 4_500],
    ["zero seconds", 503, "DATABASE_BUSY", "0", 1_000],
    ["a past HTTP date", 503, "DATABASE_BUSY", "Thu, 01 Jan 1970 00:00:00 GMT", 1_000],
  ] as const)(
    "uses the expected Retry-After delay for %s",
    async (_, status, code, header, wait) => {
      setSystemTime(new Date(500));
      try {
        const issue = { key: "DSP-1", title: "Issue" };
        const { fetchImpl, requests } = fakeFetch([
          refusal(status, code, header),
          jsonResponse(issue),
        ]);
        const { state, writeRetry } = fakeClock();

        await expect(retryClient(fetchImpl, writeRetry).getIssue("DSP-1")).resolves.toMatchObject(
          issue
        );

        expect(requests).toHaveLength(2);
        expect(state.waits).toHaveLength(1);
        expect(state.waits[0]).toBeGreaterThanOrEqual(wait);
        expect(state.waits[0]).toBeLessThanOrEqual(wait + 250);
      } finally {
        setSystemTime();
      }
    }
  );

  test.each([
    ["2", 2_000],
    [undefined, null],
  ] as const)(
    "the refusal thrown after the third carries the third's code, status and Retry-After (%p)",
    async (retryAfter, retryAfterMs) => {
      const { fetchImpl, requests } = fakeFetch([
        refusal(503, "DATABASE_BUSY", "1"),
        refusal(429, "OVERLOADED", "1"),
        refusal(429, "EDIT_QUEUE_FULL", retryAfter),
      ]);
      const { state, writeRetry } = fakeClock();

      const error = await retryClient(fetchImpl, writeRetry)
        .getIssue("DSP-1")
        .catch((caught: unknown) => caught);

      expect(error).toBeInstanceOf(DispatchServiceError);
      expect(error).toMatchObject({
        code: "EDIT_QUEUE_FULL",
        status: 429,
        fromDispatch: true,
        retryAfterMs,
      });
      expect(requests).toHaveLength(3);
      expect(state.waits).toHaveLength(2);
    }
  );

  test("the advice after the third names a wait under a second as 1 s, never 0 s", async () => {
    const at = Date.UTC(2026, 10, 29, 12, 0, 1);
    setSystemTime(new Date(at - 300));
    try {
      const { fetchImpl, requests } = fakeFetch([
        refusal(429, "OVERLOADED", "1"),
        refusal(429, "OVERLOADED", "1"),
        refusal(429, "OVERLOADED", new Date(at).toUTCString()),
      ]);
      const { writeRetry } = fakeClock();

      await expect(retryClient(fetchImpl, writeRetry).getIssue("DSP-1")).rejects.toMatchObject({
        code: "OVERLOADED",
        status: 429,
        retryAfterMs: 300,
      });
      expect(requests).toHaveLength(3);
    } finally {
      setSystemTime();
    }
  });
});

describe("a request a Dispatch process answers with no route", () => {
  const noRoute = (method: string, path: string) =>
    jsonResponse(
      {
        code: "NOT_FOUND",
        error: `no route for ${method} ${path}`,
        hint: "GET /api/v1 lists every route",
      },
      404
    );
  const recordedSleep = () => {
    const waits: number[] = [];
    return {
      sleep: async (ms: number) => {
        waits.push(ms);
      },
      waits,
    };
  };

  test("is sent again, and the next answer resolves it", async () => {
    const { fetchImpl, requests } = fakeFetch([
      noRoute("GET", "/api/v1/projects"),
      jsonResponse([{ key: "CORE", name: "Core" }]),
    ]);
    const wait = recordedSleep();
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: wait.sleep }
    );

    expect(await client.listProjects()).toEqual([{ key: "CORE", name: "Core" }] as never);
    expect(requests).toHaveLength(2);
    expect(wait.waits).toHaveLength(1);
    expect(wait.waits[0]).toBeGreaterThanOrEqual(750);
    expect(wait.waits[0]).toBeLessThanOrEqual(1_250);
  });

  // If this test fails because it is brittle, delete it.
  test.each(["application/json", "application/problem+json"])(
    "is sent again when its answer is an /api/v2 path's 404 NO_ROUTE under %s",
    async (contentType) => {
      const refusal = {
        code: "NO_ROUTE",
        error: "no route for GET /api/v2/projects",
        hint: "GET /api/v2 lists every route",
      };
      const body =
        contentType === "application/problem+json"
          ? {
              type: "https://cybermonklabs.github.io/legion/dispatch/reference/problems/#no_route",
              title: "Not Found",
              status: 404,
              detail: refusal.error,
              ...refusal,
            }
          : refusal;
      const { fetchImpl, requests } = fakeFetch([
        new Response(`${JSON.stringify(body)}\n`, {
          status: 404,
          headers: { "Content-Type": contentType },
        }),
        jsonResponse([{ key: "CORE", name: "Core" }]),
      ]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl,
        { sleep: noWait }
      );

      expect(await client.listProjects()).toEqual([{ key: "CORE", name: "Core" }] as never);
      expect(requests).toHaveLength(2);
    }
  );

  test("ends a no-route retry sequence with DispatchNoRouteError", async () => {
    const { fetchImpl, requests } = fakeFetch(
      Array.from({ length: 4 }, () => noRoute("GET", "/api/v1/projects"))
    );
    const wait = recordedSleep();
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: wait.sleep }
    );

    const error = await client.listProjects().catch((thrown: unknown) => thrown);
    expect(error).toBeInstanceOf(DispatchNoRouteError);
    expect(error).toMatchObject({
      code: "NOT_FOUND",
      status: 404,
    });
    expect(requests).toHaveLength(4);
    expect(wait.waits).toHaveLength(3);
    for (const [index, base] of [1_000, 2_000, 4_000].entries()) {
      expect(wait.waits[index]).toBeGreaterThanOrEqual(base * 0.75);
      expect(wait.waits[index]).toBeLessThanOrEqual(base * 1.25);
    }
  });

  test("sends a POST again with the same body", async () => {
    const { fetchImpl, requests } = fakeFetch([
      noRoute("POST", "/api/v1/projects"),
      jsonResponse(routeAnswer("POST /api/v1/projects", { key: "CORE", name: "Core" }), 201),
    ]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: noWait }
    );

    await client.createProject({ key: "CORE", name: "Core" });
    expect(requests).toHaveLength(2);
    expect(requests.map((request) => request.init.method)).toEqual(["POST", "POST"]);
    expect(requestBody(requests[1] as RecordedRequest)).toEqual({ key: "CORE", name: "Core" });
    expect(requests[1]?.init.body).toBe(requests[0]?.init.body);
  });

  test("rejects at once with the abort, and is not sent again, when aborted during the wait", async () => {
    const { fetchImpl, requests } = fakeFetch([
      noRoute("GET", "/api/v1/projects"),
      jsonResponse([{ key: "CORE", name: "Core" }]),
    ]);
    const controller = new AbortController();
    const reason = new Error("a newer read replaced this one");
    const wait: Sleep = (ms, signal) => {
      const waiting = sleep(ms, signal);
      controller.abort(reason);
      return waiting;
    };
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { signal: controller.signal, sleep: wait }
    );

    await expect(client.listProjects()).rejects.toBe(reason);
    expect(requests).toHaveLength(1);
  });
});

describe("an /api/v2 refusal typed application/problem+json", () => {
  const route = "/api/v2/merge-bot/shadow";
  const problemOf = (
    members: { readonly code: string; readonly error: string },
    status: number,
    title: string
  ) => ({
    type: `https://cybermonklabs.github.io/legion/dispatch/reference/problems/#${members.code.toLowerCase()}`,
    title,
    status,
    detail: members.error,
    ...members,
  });
  const answer = (type: string, body: unknown, status: number) =>
    new Response(`${JSON.stringify(body)}\n`, { status, headers: { "Content-Type": type } });
  const invalidDay = {
    code: "INVALID_QUERY",
    error: 'day must be a UTC date, YYYY-MM-DD (got "20-12-2026")',
  };

  test.each([
    ["application/problem+json", problemOf(invalidDay, 400, "Bad Request")],
    ["application/json", invalidDay],
  ])("is Dispatch's refusal under %s, with its code and error", async (type, body) => {
    const { fetchImpl, requests } = fakeFetch([answer(type, body, 400)]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    const error = await client
      .mergeBotShadow("acme/web", "20-12-2026")
      .catch((thrown: unknown) => thrown);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({
      fromDispatch: true,
      status: 400,
      code: invalidDay.code,
      message: invalidDay.error,
    });
    expect(requests.map((request) => new URL(request.url).pathname)).toEqual([route]);
  });
});

describe("a broker token Dispatch says is not live", () => {
  const notLive = () =>
    jsonResponse(
      {
        code: "BROKER_TOKEN_NOT_ACTIVE",
        error: "the secrets broker does not hold this access token as live",
      },
      401
    );

  const artifact = "11111111-2222-4333-8444-555555555555";
  const editInput = { ops: [{ op: "delete" as const, find: "old text" }], actor };
  const edit = (client: DispatchClient) => client.docEdit(artifact, editInput);
  const edited = () =>
    jsonResponse(routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 1 }));

  function brokered(tokens: readonly string[], refusal?: Error) {
    const stales: (string | undefined)[] = [];
    const told: (Readonly<Record<string, string>> | undefined)[] = [];
    const answered: Readonly<Record<string, string>>[] = [];
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        if (refusal !== undefined && stales.length > 0) throw refusal;
        const headers = { Authorization: `DPoP ${tokens[stales.length]}`, DPoP: "proof" };
        answered.push(headers);
        return headers;
      },
      stale: (session, presented) => {
        stales.push(session);
        told.push(presented);
      },
      identity: () => "fixture-session",
      secret: () => tokens[stales.length] ?? "",
    };
    return { credential, stales, told, answered };
  }

  const presented = (requests: readonly RecordedRequest[]) =>
    requests.map((request) => (request.init.headers as Record<string, string>).Authorization);

  test("a read is sent once more with a fresh token", async () => {
    const listed = [{ key: "DSP-1", title: "DSP-1", status: "todo" }];
    const { fetchImpl, requests } = fakeFetch([notLive(), jsonResponse(listed)]);
    const { credential, stales, told, answered } = brokered(["dead", "fresh"]);
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);

    expect(await client.listAllIssues({})).toEqual(listed as unknown as IssueSummary[]);
    expect(stales).toEqual([undefined]);
    expect(told).toHaveLength(1);
    expect(told[0]).toBe(answered[0] as Readonly<Record<string, string>>);
    expect(presented(requests)).toEqual(["DPoP dead", "DPoP fresh"]);
  });

  test("a write is sent once more with a fresh token, under the same Idempotency-Key", async () => {
    const { fetchImpl, requests } = fakeFetch([notLive(), edited()]);
    const { credential, stales, told, answered } = brokered(["dead", "fresh"]);
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);

    await edit(client);
    expect(stales).toEqual([undefined]);
    expect(told).toHaveLength(1);
    expect(told[0]).toBe(answered[0] as Readonly<Record<string, string>>);
    expect(presented(requests)).toEqual(["DPoP dead", "DPoP fresh"]);
    const keys = requests.map(
      (request) => (request.init.headers as Record<string, string>)["Idempotency-Key"]
    );
    expect(keys[0]).toBeString();
    expect(keys[1]).toBe(keys[0] as string);
    expect(requests.map(requestBody)).toEqual([editInput, editInput]);
    expect(requests.map(({ url }) => new URL(url).pathname)).toEqual([
      `/api/v1/artifacts/${artifact}/edits`,
      `/api/v1/artifacts/${artifact}/edits`,
    ]);
  });

  test("a second such answer is the call's: no third send", async () => {
    for (const call of [(client: DispatchClient) => client.listAllIssues({}), edit]) {
      const { fetchImpl, requests } = fakeFetch([notLive(), notLive()]);
      const { credential, stales } = brokered(["dead", "also-dead"]);
      const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);

      await expect(call(client)).rejects.toMatchObject({
        status: 401,
        code: "BROKER_TOKEN_NOT_ACTIVE",
      });
      expect(stales).toHaveLength(1);
      expect(requests).toHaveLength(2);
    }
  });

  test("a 401 with another code is not sent again", async () => {
    const { fetchImpl, requests } = fakeFetch([
      jsonResponse(
        {
          code: "BROKER_TOKEN_PROOF_INVALID",
          error: "the DPoP proof does not meet RFC 9449",
        },
        401
      ),
    ]);
    const { credential, stales } = brokered(["live", "unused"]);
    const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);

    await expect(client.listAllIssues({})).rejects.toMatchObject({
      status: 401,
      code: "BROKER_TOKEN_PROOF_INVALID",
    });
    expect(stales).toEqual([]);
    expect(requests).toHaveLength(1);
  });

  test("a bearer, which has no other token to present, is not sent again", async () => {
    const { fetchImpl, requests } = fakeFetch([notLive()]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await expect(client.listAllIssues({})).rejects.toMatchObject({
      status: 401,
      code: "BROKER_TOKEN_NOT_ACTIVE",
    });
    expect(requests).toHaveLength(1);
  });

  test("a credential refusal prevents a second request after a stale token", async () => {
    const refusal = new Error(
      "the secrets broker refused ada@example.com's sign-in on this machine: HTTP 400 invalid_grant: ada@example.com revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`."
    );
    const read = (client: DispatchClient) => client.listAllIssues({});
    for (const call of [read, edit]) {
      const { fetchImpl, requests } = fakeFetch([notLive()]);
      const { credential, stales } = brokered(["dead"], refusal);
      const client = new DispatchClient("http://dispatch.test", credential, fetchImpl);

      const error = await call(client).catch((caught: unknown) => caught);
      if (call === read) {
        expect(error).toBe(refusal);
      } else {
        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect(error).toMatchObject({ status: 401, code: "BROKER_TOKEN_NOT_ACTIVE", attempts: 1 });
      }
      expect(stales).toHaveLength(1);
      expect(requests).toHaveLength(1);
    }
  });

  test("a write that meets a dead token and an overload keeps one Idempotency-Key", async () => {
    const { state, writeRetry } = fakeClock();

    const sent = fakeFetch([notLive(), refusal(429, "OVERLOADED", "1"), edited()]);
    const traded = brokered(["dead", "fresh"]);
    await edit(
      new DispatchClient("http://dispatch.test", traded.credential, sent.fetchImpl, { writeRetry })
    );
    expect(traded.stales).toEqual([undefined]);
    expect(presented(sent.requests)).toEqual(["DPoP dead", "DPoP fresh", "DPoP fresh"]);
    const keys = keysOf(sent.requests);
    expect(keys[0]).toBeString();
    expect(keys).toEqual([keys[0], keys[0], keys[0]]);
    expect(sent.requests.map(requestBody)).toEqual([editInput, editInput, editInput]);
    expect(state.waits).toHaveLength(1);

    const refused = fakeFetch([refusal(429, "OVERLOADED", "1"), notLive(), notLive()]);
    const dead = brokered(["dead", "also-dead"]);
    await expect(
      edit(
        new DispatchClient("http://dispatch.test", dead.credential, refused.fetchImpl, {
          writeRetry,
        })
      )
    ).rejects.toMatchObject({
      name: "DispatchWriteUnsettledError",
      attempts: 3,
      last: { status: 429, code: "OVERLOADED" },
    });
    expect(dead.stales).toHaveLength(1);
    expect(presented(refused.requests)).toEqual(["DPoP dead", "DPoP dead", "DPoP also-dead"]);
    const refusedKeys = keysOf(refused.requests);
    expect(refusedKeys[0]).toBeString();
    expect(refusedKeys).toEqual([refusedKeys[0], refusedKeys[0], refusedKeys[0]]);
    expect(refused.requests.map(requestBody)).toEqual([editInput, editInput, editInput]);
  });

  test("a write whose dead token is answered after its last-ask moment is not sent again", async () => {
    const { state, writeRetry } = fakeClock();
    const sent = fakeFetch([notLive(), edited()]);
    const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const answer = await sent.fetchImpl(input, init);
      state.at = writeRetry.inFlightWithinMs + 1;
      return answer;
    }) as typeof fetch;
    const traded = brokered(["dead", "fresh"]);

    await expect(
      edit(new DispatchClient("http://dispatch.test", traded.credential, fetchImpl, { writeRetry }))
    ).rejects.toMatchObject({ status: 401, code: "BROKER_TOKEN_NOT_ACTIVE", attempts: 1 });
    expect(presented(sent.requests)).toEqual(["DPoP dead"]);
  });

  test("a read that meets a dead token and an overload tells the credential once", async () => {
    const { state, writeRetry } = fakeClock();
    const issue = { key: "DSP-1", title: "Issue" };

    const sent = fakeFetch([notLive(), refusal(429, "OVERLOADED", "1"), jsonResponse(issue)]);
    const traded = brokered(["dead", "fresh"]);
    await expect(
      new DispatchClient("http://dispatch.test", traded.credential, sent.fetchImpl, {
        writeRetry,
      }).getIssue("DSP-1")
    ).resolves.toMatchObject(issue);
    expect(traded.stales).toEqual([undefined]);
    expect(presented(sent.requests)).toEqual(["DPoP dead", "DPoP fresh", "DPoP fresh"]);
    expect(state.waits).toHaveLength(1);

    const refused = fakeFetch([refusal(429, "OVERLOADED", "1"), notLive(), notLive()]);
    const dead = brokered(["dead", "also-dead"]);
    await expect(
      new DispatchClient("http://dispatch.test", dead.credential, refused.fetchImpl, {
        writeRetry,
      }).getIssue("DSP-1")
    ).rejects.toMatchObject({ status: 401, code: "BROKER_TOKEN_NOT_ACTIVE" });
    expect(dead.stales).toHaveLength(1);
    expect(presented(refused.requests)).toEqual(["DPoP dead", "DPoP dead", "DPoP also-dead"]);
    expect(state.waits).toHaveLength(2);
  });
});

describe("the User-Agent", () => {
  const userAgentOf = (request: RecordedRequest) =>
    new Headers(request.init.headers).get("user-agent");

  test("every request names the program the client was made for, over any the credential presents", async () => {
    const credential: RequestCredential = {
      scheme: "Bearer",
      headers: () => ({
        Authorization: "Bearer secret",
        "User-Agent": "credential/1",
        "user-agent": "credential/2",
      }),
      secret: () => "secret",
    };
    const requests: RecordedRequest[] = [];
    let posts = 0;
    const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
      requests.push({ url: String(input), init: init ?? {} });
      if (init?.method !== "POST") return jsonResponse([]);
      posts += 1;
      if (posts === 1) throw new TypeError("fetch failed");
      const answer = jsonResponse({ id: "message-1" }, 201);
      answer.headers.set("Idempotency-Key", new Headers(init.headers).get("idempotency-key") ?? "");
      return answer;
    }) as typeof fetch;
    const client = new DispatchClient("http://user-agent.test", credential, fetchImpl, {
      writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} },
      userAgent: "example-program/1.2.3",
    });

    await client.listAllIssues({});
    await client.message("DSP-1", { body: "Shipped.", actor });

    expect(
      requests.map((request) => [new URL(request.url).pathname, userAgentOf(request)])
    ).toEqual([
      ["/api/v1/issues", "example-program/1.2.3"],
      ["/api/v1/issues/DSP-1/messages", "example-program/1.2.3"],
      ["/api/v1/issues/DSP-1/messages", "example-program/1.2.3"],
    ]);
    expect(
      requests.map((request) => new Headers(request.init.headers).get("authorization"))
    ).toEqual(["Bearer secret", "Bearer secret", "Bearer secret"]);
  });

  // If this test fails because it is brittle, delete it.
  test("a client made with no program named sends dispatch-client and envoy-client's version", async () => {
    const { fetchImpl, requests } = fakeFetch([jsonResponse([])]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );

    await client.listAllIssues({});

    expect(requests.map(userAgentOf)).toEqual([`dispatch-client/${envoyClientVersion}`]);
  });
});

describe("a path value that is empty", () => {
  test("is refused before any request, naming its place in the route", async () => {
    const asked: string[] = [];
    const fetchImpl = (async (input: RequestInfo | URL) => {
      asked.push(String(input));
      return jsonResponse({});
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    for (const [call, place] of [
      [() => client.resolveComment("", actor), "/api/v1/comments/{empty}/resolve"],
      [
        () => client.retractResult("", { actor, reason: "Wrong commit." }),
        "/api/v1/results/{empty}/retract",
      ],
    ] as const) {
      const refusal = await call().then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal, place).toBeInstanceOf(DispatchEmptyPathError);
      expect((refusal as Error).message, place).toContain(place);
    }
    expect(asked).toEqual([]);
  });

  test("a value of only white space, . or .. is refused the same way", async () => {
    const asked: string[] = [];
    const fetchImpl = (async (input: RequestInfo | URL) => {
      asked.push(String(input));
      return jsonResponse({});
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    for (const [call, place] of [
      [() => client.resolveComment(".", actor), '/api/v1/comments/{"."}/resolve'],
      [
        () => client.retractResult("..", { actor, reason: "Wrong commit." }),
        '/api/v1/results/{".."}/retract',
      ],
      [() => client.sessionAnswers(" \t"), '/api/v1/agents/{" \\t"}/answers'],
    ] as const) {
      const refusal = await call().then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal, place).toBeInstanceOf(DispatchEmptyPathError);
      expect((refusal as Error).message, place).toContain(place);
    }
    expect(asked).toEqual([]);
  });

  test("a value of only dots and slashes, or of Go's white space, is refused the same way", async () => {
    const asked: string[] = [];
    const fetchImpl = (async (input: RequestInfo | URL) => {
      asked.push(String(input));
      return jsonResponse({});
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    for (const [call, place] of [
      [() => client.resolveComment("./", actor), '/api/v1/comments/{"./"}/resolve'],
      [
        () => client.retractResult("../", { actor, reason: "Wrong commit." }),
        '/api/v1/results/{"../"}/retract',
      ],
      [() => client.sessionAnswers(".//"), '/api/v1/agents/{".//"}/answers'],
      [() => client.sessionAnswers("\u0085"), '/api/v1/agents/{"\u0085"}/answers'],
    ] as const) {
      const refusal = await call().then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal, place).toBeInstanceOf(DispatchEmptyPathError);
      expect((refusal as Error).message, place).toContain(place);
    }
    expect(asked).toEqual([]);
  });
});

describe("write recipients negotiation", () => {
  test("array writes accept both the negotiated wrapper and an older server's array", async () => {
    for (const negotiated of [false, true]) {
      const payload = negotiated
        ? { value: [], write_recipients: { known: true, items: [], event_ids: [] } }
        : [];
      const { fetchImpl, requests } = fakeFetch([jsonResponse(payload)]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl
      );
      expect(await client.syncArchitectureSources("CORE")).toEqual(payload);
      expect(new Headers(requests[0]?.init.headers).get("Prefer")).toBe(
        'return=representation; include="dispatch-recipients"'
      );
    }
  });

  test("bodiless writes accept a new representation and an older server's 204", async () => {
    for (const negotiated of [false, true]) {
      const payload = { value: null, write_recipients: { known: true, items: [], event_ids: [] } };
      const { fetchImpl, requests } = fakeFetch([
        negotiated ? jsonResponse(payload) : new Response(null, { status: 204 }),
      ]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl
      );
      const answer = await client.followAsk("ask-1", "session-1", actor);
      expect(answer).toEqual(negotiated ? payload : undefined);
      expect(new Headers(requests[0]?.init.headers).get("Prefer")).toBe(
        'return=representation; include="dispatch-recipients"'
      );
    }
  });
});

interface SilentAsk {
  readonly socket: Socket;
  readonly credential: string;
  closed: boolean;
}

async function heldDispatch(
  options: { readonly credential?: RequestCredential; readonly deadlineMs?: number } = {}
) {
  const asks: SilentAsk[] = [];
  const sockets = new Set<Socket>();
  const server = createServer((socket) => {
    sockets.add(socket);
    let head = "";
    socket.on("error", () => {});
    socket.on("close", () => {
      sockets.delete(socket);
      for (const ask of asks) if (ask.socket === socket) ask.closed = true;
    });
    socket.on("data", (data) => {
      head += data.toString("latin1");
      const end = head.indexOf("\r\n\r\n");
      const length = Number(/^content-length: (.*)\r$/im.exec(head)?.[1] ?? 0);
      if (end === -1 || head.length < end + 4 + length) return;
      const credential = /^authorization: (.*)\r$/im.exec(head)?.[1] ?? "";
      head = "";
      asks.push({ socket, credential, closed: false });
    });
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address() as AddressInfo;
  const timers: { readonly ms: number; readonly fire: () => void; disarmed: boolean }[] = [];
  const stop = new AbortController();
  const client = new DispatchClient(
    `http://127.0.0.1:${port}`,
    options.credential ?? bearerCredential("secret"),
    fetch,
    {
      deadlineMs: options.deadlineMs,
      signal: stop.signal,
      sleep: async () => {},
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        pause: async () => {},
        armSilence: (ms, fire) => {
          const timer = { ms, fire, disarmed: false };
          timers.push(timer);
          return () => {
            timer.disarmed = true;
          };
        },
      },
    }
  );
  onTestFinished(() => {
    for (const socket of sockets) socket.destroy();
    server.close();
  });
  const armed = () => timers.filter((timer) => !timer.disarmed);
  return {
    asks,
    client,
    stop,
    armed,
    asked: (count: number) => until(`${count} requests at Dispatch`, () => asks.length === count),
    progressed: (times: number) =>
      until(`${times} signs of progress`, () => timers.length === times + 1),
    silence: () => {
      expect(armed().map((timer) => timer.ms)).toEqual([10_000]);
      armed()[0]?.fire();
    },
  };
}

function answerHead(length: number, status = "200 OK"): string {
  return `HTTP/1.1 ${status}\r\nContent-Type: application/json\r\nContent-Length: ${length}\r\n\r\n`;
}

function answerWith(ask: SilentAsk | undefined, answer: unknown, status = "200 OK"): void {
  const text = JSON.stringify(answer);
  ask?.socket.write(answerHead(text.length, status) + text);
}

describe("a read that gets no answer is asked once more", () => {
  const FIRST = [{ key: "FIRST" }];
  const SECOND = [{ key: "SECOND" }];
  const BUSY = { code: "DATABASE_BUSY", error: "busy" };
  const firstText = JSON.stringify(FIRST);

  test("after 10 s without a first byte", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    answerWith(dispatch.asks[1], SECOND);
    expect(await settled("the read", read)).toEqual(SECOND as never);
    expect(dispatch.asks).toHaveLength(2);
    expect(dispatch.armed()).toEqual([]);
    await until("the end of the first request", () => dispatch.asks[0]?.closed);
  });

  test("after 10 s without the rest of a body", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    dispatch.asks[0]?.socket.write(answerHead(firstText.length) + firstText.slice(0, 5));
    await dispatch.progressed(2);
    dispatch.silence();
    await dispatch.asked(2);
    answerWith(dispatch.asks[1], SECOND);
    expect(await settled("the read", read)).toEqual(SECOND as never);
    expect(dispatch.asks).toHaveLength(2);
  });

  for (const [when, sent] of [
    ["before the answer", ""],
    ["in the middle of the body", answerHead(firstText.length) + firstText.slice(0, 5)],
  ] as const) {
    test(`at once when its connection breaks ${when}`, async () => {
      const dispatch = await heldDispatch();
      const read = dispatch.client.listProjects();
      await dispatch.asked(1);
      dispatch.asks[0]?.socket.end(sent);
      await dispatch.asked(2);
      answerWith(dispatch.asks[1], SECOND);
      expect(await settled("the read", read)).toEqual(SECOND as never);
      expect(dispatch.asks).toHaveLength(2);
    });
  }

  test("but not while its body keeps coming", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    const socket = dispatch.asks[0]?.socket;
    socket?.write(answerHead(firstText.length));
    for (const [index, byte] of [...firstText].entries()) {
      await dispatch.progressed(index + 1);
      expect(dispatch.armed().map((timer) => timer.ms)).toEqual([10_000]);
      socket?.write(byte);
    }
    expect(await settled("the read", read)).toEqual(FIRST as never);
    expect(dispatch.asks).toHaveLength(1);
    expect(dispatch.armed()).toEqual([]);
  });

  test("and takes the first answer when that one is whole first", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    dispatch.asks[1]?.socket.write(answerHead(firstText.length) + firstText.slice(0, 5));
    answerWith(dispatch.asks[0], FIRST);
    expect(await settled("the read", read)).toEqual(FIRST as never);
    await until("the end of the second request", () => dispatch.asks[1]?.closed);
    expect(dispatch.asks).toHaveLength(2);
  });

  test("and waits for the first when the second one's connection breaks", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    dispatch.asks[1]?.socket.destroy();
    await until("the end of the second request", () => dispatch.asks[1]?.closed);
    answerWith(dispatch.asks[0], FIRST);
    expect(await settled("the read", read)).toEqual(FIRST as never);
    expect(dispatch.asks).toHaveLength(2);
  });

  test.each(["408 Request Timeout", "429 Too Many Requests", "503 Service Unavailable"])(
    "and waits for the first when the second one is refused with %s",
    async (status) => {
      const dispatch = await heldDispatch();
      const read = dispatch.client.listProjects();
      await dispatch.asked(1);
      dispatch.silence();
      await dispatch.asked(2);
      dispatch.asks[1]?.socket.end(`${answerHead(2, status)}{}`);
      await until("the end of the second request", () => dispatch.asks[1]?.closed);
      answerWith(dispatch.asks[0], FIRST);
      expect(await settled("the read", read)).toEqual(FIRST as never);
      expect(dispatch.asks).toHaveLength(2);
    }
  );

  test("and takes the second's 404 while the first is still silent", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    const missing = { code: "PROJECT_NOT_FOUND", error: "no such project" };
    answerWith(dispatch.asks[1], missing, "404 Not Found");
    expect(await settled("the read", read)).toMatchObject({ code: missing.code, status: 404 });
    expect(dispatch.asks).toHaveLength(2);
  });

  test("and waits for the second when the first one is refused", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    dispatch.asks[0]?.socket.end(`${answerHead(2, "503 Service Unavailable")}{}`);
    await until("the end of the first request", () => dispatch.asks[0]?.closed);
    answerWith(dispatch.asks[1], SECOND);
    expect(await settled("the read", read)).toEqual(SECOND as never);
    expect(dispatch.asks).toHaveLength(2);
  });

  test("but not when it is refused", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    const missing = { code: "PROJECT_NOT_FOUND", error: "no such project" };
    answerWith(dispatch.asks[0], missing, "404 Not Found");
    expect(await settled("the read", read)).toMatchObject({ code: missing.code, status: 404 });
    expect(dispatch.asks).toHaveLength(1);
  });

  test.each([
    ["a refusal to connect", "ECONNREFUSED"],
    ["a tunnel refusal reported by the fetch override", "ERR_PROXY_TUNNEL"],
  ])("but not after %s", async (_when, code) => {
    let sent = 0;
    const refused = async () => {
      sent += 1;
      throw Object.assign(new Error("Unable to connect"), { code });
    };
    const client = new DispatchClient(
      "http://127.0.0.1",
      bearerCredential("secret"),
      refused as unknown as typeof fetch
    );
    const read = client.listProjects().catch((error: unknown) => error);
    const error = await settled("the read", read);
    expect(error).toBeInstanceOf(DispatchUnreachableError);
    expect(error).toMatchObject({ code, reachedNothing: true });
    expect(sent).toBe(1);
  });

  test("and not again when it is sent again after a refusal", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.asks[0]?.socket.destroy();
    await dispatch.asked(2);
    answerWith(dispatch.asks[1], BUSY, "503 Service Unavailable");
    await dispatch.asked(3);
    dispatch.asks[2]?.socket.destroy();
    expect(await settled("the read", read)).toBeInstanceOf(DispatchUnreachableError);
    expect(dispatch.asks).toHaveLength(3);
  });

  test("and not again when it is sent again after an answer of no route", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.asks[0]?.socket.destroy();
    await dispatch.asked(2);
    const missing = { code: "NO_ROUTE", error: "no route for GET /api/v1/projects" };
    answerWith(dispatch.asks[1], missing, "404 Not Found");
    await dispatch.asked(3);
    dispatch.asks[2]?.socket.destroy();
    expect(await settled("the read", read)).toBeInstanceOf(DispatchUnreachableError);
    expect(dispatch.asks).toHaveLength(3);
  });

  test("also where it is a POST that only computes", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.deliveryRank("CORE", { items: [] } as never);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    answerWith(dispatch.asks[1], SECOND);
    expect(await settled("the read", read)).toEqual(SECOND as never);
    expect(dispatch.asks).toHaveLength(2);
  });

  test("also where it is a stored file, whose bytes come back as they are", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.fileVersion("artifact-1", 1);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    const bytes = Uint8Array.from({ length: 256 }, (_, index) => index);
    dispatch.asks[1]?.socket.write(
      `HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: ${bytes.length}\r\n\r\n`
    );
    dispatch.asks[1]?.socket.write(bytes);
    expect(await settled("the read", read)).toEqual({ mime: "image/png", bytes });
    expect(dispatch.asks).toHaveLength(2);
  });

  test("but never where the POST reserves a session's move", async () => {
    const deadlines = holdDeadlines(DISPATCH_TOOL_DEADLINE_MS);
    onTestFinished(deadlines.restore);
    const dispatch = await heldDispatch();
    const move = dispatch.client
      .sendRoute("POST", "/api/v2/session-moves", "{}")
      .catch((error: unknown) => error);
    await dispatch.asked(1);
    expect(dispatch.armed()).toEqual([]);
    deadlines.end();
    const error = await settled("the move", move);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ attempts: 1, key: undefined, status: undefined });
    expect(messageFor(error)).toContain("Dispatch session move reservation got no HTTP response");
    expect(messageFor(error)).toContain("check whether it did before retrying it");
    expect(dispatch.asks).toHaveLength(1);
  });

  test("and fails when the second one's connection breaks too", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    for (const count of [1, 2]) {
      await dispatch.asked(count);
      dispatch.asks[count - 1]?.socket.destroy();
    }
    expect(await settled("the read", read)).toBeInstanceOf(DispatchUnreachableError);
    expect(dispatch.asks).toHaveLength(2);
  });

  test("and fails at the client's limit when neither answers", async () => {
    const deadlines = holdDeadlines(DISPATCH_TOOL_DEADLINE_MS);
    onTestFinished(deadlines.restore);
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    expect(dispatch.armed()).toEqual([]);
    deadlines.end();
    expect(await settled("the read", read)).toHaveProperty("name", "TimeoutError");
    expect(dispatch.asks).toHaveLength(2);
  });

  test("and ends both when the caller stops", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    const stopped = new Error("the caller stopped");
    dispatch.stop.abort(stopped);
    expect(await settled("the read", read)).toBe(stopped);
    await until("the end of both requests", () => dispatch.asks.every((ask) => ask.closed));
    expect(dispatch.asks).toHaveLength(2);
  });

  test("and gets the caller's reason when he stops after one request was refused", async () => {
    const dispatch = await heldDispatch();
    const read = dispatch.client.listProjects().catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    dispatch.asks[1]?.socket.end(`${answerHead(2, "500 Internal Server Error")}{}`);
    await until("the end of the second request", () => dispatch.asks[1]?.closed);
    const stopped = new Error("the caller stopped");
    dispatch.stop.abort(stopped);
    expect(await settled("the read", read)).toBe(stopped);
  });

  test("only when its connection breaks where the read may take no more than 10 s", async () => {
    const dispatch = await heldDispatch({ deadlineMs: 10_000 });
    const read = dispatch.client.listProjects();
    await dispatch.asked(1);
    expect(dispatch.armed()).toEqual([]);
    dispatch.asks[0]?.socket.destroy();
    await dispatch.asked(2);
    answerWith(dispatch.asks[1], SECOND);
    expect(await settled("the read", read)).toEqual(SECOND as never);
    expect(dispatch.asks).toHaveLength(2);
  });

  for (const [how, cut] of [
    ["closes", (socket?: Socket) => socket?.destroy()],
    ["resets", (socket?: Socket) => socket?.resetAndDestroy()],
  ] as const) {
    test(`with a connection and a credential of its own, also when Dispatch ${how} a kept connection`, async () => {
      let made = 0;
      const dispatch = await heldDispatch({
        credential: {
          scheme: "DPoP",
          headers: () => ({ Authorization: `DPoP proof-${++made}` }),
          secret: () => "secret",
        },
      });
      const earlier = dispatch.client.listProjects();
      await dispatch.asked(1);
      answerWith(dispatch.asks[0], FIRST);
      await settled("the read before", earlier);
      const read = dispatch.client.listProjects();
      await dispatch.asked(2);
      cut(dispatch.asks[1]?.socket);
      await dispatch.asked(3);
      answerWith(dispatch.asks[2], SECOND);
      expect(await settled("the read", read)).toEqual(SECOND as never);
      expect(dispatch.asks.map((ask) => ask.credential)).toEqual([
        "DPoP proof-1",
        "DPoP proof-2",
        "DPoP proof-3",
      ]);
      expect(new Set(dispatch.asks.map((ask) => ask.socket)).size).toBe(3);
    });
  }

  test("and an echo of either request's proof is withheld", async () => {
    let made = 0;
    const dispatch = await heldDispatch({
      credential: {
        scheme: "DPoP",
        headers: () => ({ Authorization: "DPoP token", DPoP: `single-use-proof-${++made}` }),
        secret: () => "secret",
      },
    });
    const read = dispatch.client.readRoute("/api/v1/projects").catch((error: unknown) => error);
    await dispatch.asked(1);
    dispatch.silence();
    await dispatch.asked(2);
    answerWith(dispatch.asks[1], { echoed: "single-use-proof-1" });
    expect(await settled("the read", read)).toBeInstanceOf(DispatchCredentialEchoError);
  });

  async function driveFiveSends(
    dispatch: {
      readonly asks: readonly SilentAsk[];
      asked(count: number): Promise<unknown>;
    },
    before = 0
  ): Promise<void> {
    await dispatch.asked(before + 1);
    dispatch.asks[before]?.socket.destroy();
    await dispatch.asked(before + 2);
    const dead = { code: "BROKER_TOKEN_NOT_ACTIVE", error: "not active" };
    answerWith(dispatch.asks[before + 1], dead, "401 Unauthorized");
    for (const count of [3, 4]) {
      await dispatch.asked(before + count);
      answerWith(dispatch.asks[before + count - 1], BUSY, "503 Service Unavailable");
    }
    await dispatch.asked(before + 5);
  }

  test.each([
    ["its five tokens", false],
    ["every token from listProjects after NO_ROUTE", true],
  ] as const)("and an error that echoes %s shows none of them", async (_read, typed) => {
    const tokens = Array.from({ length: typed ? 6 : 5 }, (_, index) => fixtureSecret(`t${index}`));
    let made = 0;
    const dispatch = await heldDispatch({
      credential: {
        scheme: "Bearer",
        headers: () => ({ Authorization: `Bearer ${tokens[made++]}` }),
        secret: () => "secret",
        stale: () => {},
      },
    });
    const read = (
      typed ? dispatch.client.listProjects() : dispatch.client.readRoute("/api/v1/projects")
    ).catch((error: unknown) => error);
    if (typed) {
      await dispatch.asked(1);
      const missing = { code: "NO_ROUTE", error: "no route for GET /api/v1/projects" };
      answerWith(dispatch.asks[0], missing, "404 Not Found");
    }
    await driveFiveSends(dispatch, typed ? 1 : 0);
    answerWith(dispatch.asks[tokens.length - 1], { echoed: tokens }, "502 Bad Gateway");
    const failure = await settled("the read", read);
    expect(failure).toBeInstanceOf(DispatchGatewayError);
    expect(dispatch.asks.map((ask) => ask.credential)).toEqual(
      tokens.map((token) => `Bearer ${token}`)
    );
    const message = (failure as Error).message;
    expect(message).toContain("echoed");
    expect(message).toContain("[redacted]");
    for (const token of tokens) {
      expect(message).not.toContain(token);
      expect(message).not.toContain(token.slice(-12));
    }
  });

  test("and an echo of the first of its five tokens is withheld", async () => {
    let made = 0;
    const dispatch = await heldDispatch({
      credential: {
        scheme: "Bearer",
        headers: () => ({ Authorization: `Bearer sent-token-${++made}` }),
        secret: () => "secret",
        stale: () => {},
      },
    });
    const read = dispatch.client.readRoute("/api/v1/projects").catch((error: unknown) => error);
    await driveFiveSends(dispatch);
    answerWith(dispatch.asks[4], { echoed: "sent-token-1" });
    expect(await settled("the read", read)).toBeInstanceOf(DispatchCredentialEchoError);
  });
});

describe("a write that Dispatch made just before its kept connection broke", () => {
  const WARMED = { request: "DELETE /api/v1/comments/c-1", proof: "proof-1", outcome: "answered" };
  const TAKEN = {
    comment_id: "c-2",
    attempt: 1,
    body: "hello",
    delivery: "steer",
    session_id: null,
  };

  async function warmed() {
    const dispatch = await spendsEachProof(2, TAKEN);
    const client = new DispatchClient(dispatch.url, newProofEachTime(), fetch, {
      writeRetry: { ...DISPATCH_WRITE_RETRY, pause: noWait },
    });
    await client.deleteComment("c-1", actor);
    return { client, taken: dispatch.taken };
  }

  test.each([
    ["DELETE /api/v1/comments/c-2", (client: DispatchClient) => client.deleteComment("c-2", actor)],
    [
      "PUT /api/v1/asks/ask-1/followers/session-1",
      (client: DispatchClient) => client.followAsk("ask-1", "session-1", actor),
    ],
  ] as const)(
    "goes out once without a key, and its outcome is unknown: %s",
    async (request, send) => {
      const { client, taken } = await warmed();
      const failure = await send(client).then(
        () => undefined,
        (error: unknown) => error
      );
      expect({ told: (failure as Error).message, taken }).toMatchObject({
        told: expect.stringContaining(
          "so it may or may not have taken effect: check whether it did before retrying it."
        ),
        taken: [WARMED, { request, proof: "proof-2", outcome: "cut" }],
      });
      expect(failure).toBeInstanceOf(DispatchWriteUnsettledError);
    }
  );

  test("goes out again under its key with a new proof, and gets Dispatch's answer", async () => {
    const { client, taken } = await warmed();
    const request = "PUT /api/v2/comments/c-2/deliveries/1/state";
    const answer = await client
      .acceptCommentDelivery("c-2", 1, { actor }, undefined, undefined, "key-1")
      .catch((error: unknown) => error);
    expect(answer).toEqual(TAKEN);
    expect(taken).toMatchObject([
      WARMED,
      { request, proof: "proof-2", key: "key-1", outcome: "cut" },
      { request, proof: "proof-3", key: "key-1", outcome: "answered" },
    ]);
  });
});
