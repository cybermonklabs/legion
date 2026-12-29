import { describe, expect, test } from "bun:test";
import {
  type Actor,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
} from "@legion/contracts";
import type { z } from "zod";
import { ADDED, captured } from "../../test/approval-readers";
import { keyedLayer } from "../../test/keyed-layer";
import { answerErrors, answersOf, instance, onRoute, routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import {
  DISPATCH_ANSWER_LOST,
  DispatchAnswerMissingError,
  DispatchAnswerNotKeptError,
  DispatchClient,
  type DispatchLandedCode,
  DispatchWriteLandedError,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { rowStores, WRITE_ROWS } from "../dispatch-write-rows";

const actor = { kind: "session", id: "session-rows" } as Actor;
const content = { name: "notes.md", content: "# Notes\n", actor };
const carry = {
  actor,
  check: "probe",
  commit: "c8".repeat(20),
  carried_from: "c9".repeat(20),
  reason: "Only an unrelated guide changed.",
};

interface WriteRowCase {
  readonly method: keyof typeof WRITE_ROWS;
  readonly route: string;
  readonly call: (client: DispatchClient) => Promise<unknown>;
  readonly never?: { readonly status: number; readonly branch: number; readonly why: string };
  readonly noRouteFirst?: string;
  readonly variant?: string;
}

const READS_NOTHING: Partial<Record<WriteRowCase["method"], true>> = {
  deliveryReply: true,
  nameArtifactVersion: true,
  dryRunStatusChange: true,
};

const CASES: readonly WriteRowCase[] = [
  {
    method: "issue",
    route: "POST /api/v1/issues",
    call: (client) => client.issue({ project: "ACME", title: "A title", actor }),
  },
  {
    method: "markdownRoundTrip",
    route: "POST /api/v1/markdown/round-trip",
    call: (client) => client.markdownRoundTrip("# A heading\n"),
  },
  {
    method: "fileRoundTrip",
    route: "POST /api/v1/markdown/file-round-trip",
    call: (client) => client.fileRoundTrip(new TextEncoder().encode("# A heading\n")),
  },
  {
    method: "related",
    route: "POST /api/v1/projects/{key}/related",
    call: (client) => client.related("ACME", { title: "A title" }),
  },
  {
    method: "dryRunResult",
    route: "POST /api/v1/issues/{key}/results/dry-run",
    call: (client) =>
      client.dryRunResult("ACME-1", {
        check: "k1",
        role: "implementer",
        verdict: "pass",
        commit: "1".repeat(40),
        actor,
      }),
  },
  {
    method: "dryRunCarryResult",
    route: "POST /api/v1/issues/{key}/result-carries/dry-run",
    call: (client) => client.dryRunCarryResult("ACME-1", carry),
  },
  {
    method: "updateIssue",
    route: "PATCH /api/v1/issues/{key}",
    call: (client) => client.updateIssue("ACME-1", { status: "todo", actor }),
  },
  {
    method: "updateIssueComponents",
    route: "PATCH /api/v1/issues/{key}",
    variant: "writing components",
    call: (client) =>
      client.updateIssue("ACME-1", { components: { mode: "explicit", ids: ["web"] }, actor }),
  },
  {
    method: "changeIssueStatus",
    route: "POST /api/v1/issues/{key}/status-change",
    call: (client) => client.changeIssueStatus("ACME-1", { status: "in_progress", actor }),
  },
  {
    method: "dryRunStatusChange",
    route: "POST /api/v1/issues/{key}/status-change",
    call: (client) =>
      client.dryRunStatusChange("ACME-1", { status: "done", include_children: true, actor }),
  },
  {
    method: "claimIssue",
    route: "POST /api/v1/issues/{key}/claim",
    call: (client) => client.claimIssue("ACME-1", { actor }),
  },
  {
    method: "ask",
    route: "POST /api/v1/issues/{key}/asks",
    call: (client) => client.ask("ACME-1", { question: "Which?", actor }),
  },
  {
    method: "createProject",
    route: "POST /api/v1/projects",
    call: (client) => client.createProject({ key: "ACME", name: "Acme" }),
  },
  {
    method: "syncArchitectureSources",
    route: "POST /api/v1/projects/{key}/architecture-sources/sync",
    call: (client) => client.syncArchitectureSources("ACME"),
  },
  {
    method: "syncArchitectureSources",
    route: "POST /api/v1/projects/{key}/architecture-source/sync",
    noRouteFirst: "POST /api/v1/projects/{key}/architecture-sources/sync",
    call: (client) => client.syncArchitectureSources("ACME"),
  },
  {
    method: "syncArchitectureSource",
    route: "POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
    call: (client) => client.syncArchitectureSource("ACME", "acme/arch"),
  },
  {
    method: "resolveAsk",
    route: "POST /api/v1/asks/{id}/resolve",
    call: (client) => client.resolveAsk("ask-1", { kind: "resolved", reason: "done", actor }),
  },
  {
    method: "answerAsk",
    route: "POST /api/v1/asks/{id}/answer",
    call: (client) =>
      client.answerAsk("ask-1", { selected: ["Ship"], expected_edited_at: null, actor }),
  },
  {
    method: "requestApproval",
    route: "POST /api/v1/artifacts/{id}/approval-requests",
    call: (client) => client.requestApproval("doc-1", { actor, summary: "Approve it" }),
  },
  {
    method: "planApprove",
    route: "POST /api/v1/artifacts/{id}/plan-reviews",
    call: (client) => client.planApprove("doc-1", { actor, version: 2 }),
  },
  {
    method: "recordDeploy",
    route: "POST /api/v1/deploys",
    call: (client) =>
      client.recordDeploy({
        repo: "acme/widgets",
        program: "widgets",
        commit: "c8".repeat(20),
        source: "github",
      } as Parameters<DispatchClient["recordDeploy"]>[0]),
  },
  {
    method: "reviewArtifact",
    route: "POST /api/v1/artifacts/{id}/versions/{number}/reviews",
    call: (client) => client.reviewArtifact("doc-1", 2, { state: "approved" }),
  },
  {
    method: "recordResult",
    route: "POST /api/v1/issues/{key}/results",
    call: (client) =>
      client.recordResult("ACME-1", {
        actor,
        check: "probe",
        role: "tester",
        verdict: "pass",
        commit: "c8".repeat(20),
      } as Parameters<DispatchClient["recordResult"]>[1]),
  },
  {
    method: "carryResult",
    route: "POST /api/v1/issues/{key}/result-carries",
    call: (client) => client.carryResult("ACME-1", carry),
  },
  {
    method: "retractResult",
    route: "POST /api/v1/results/{id}/retract",
    call: (client) => client.retractResult("result-1", { actor, reason: "wrong commit" }),
  },
  {
    method: "recordSpecCheckResult",
    route: "POST /api/v1/projects/{key}/results",
    call: (client) =>
      client.recordSpecCheckResult("ACME", {
        commit: "c8".repeat(20),
        check: "probe",
        verdict: "pass",
      }),
  },
  {
    method: "editAsk",
    route: "PATCH /api/v1/asks/{id}",
    call: (client) => client.editAsk("ask-1", { question: "Which one?", actor }),
  },
  {
    method: "comment",
    route: "POST /api/v1/issues/{key}/comments",
    call: (client) => client.comment("ACME-1", { body: "A comment", actor }),
  },
  {
    method: "artifactAsk",
    route: "POST /api/v1/artifacts/{id}/asks",
    call: (client) => client.artifactAsk("doc-1", { question: "Which?", actor }),
  },
  {
    method: "suggest",
    route: "POST /api/v1/issues/{key}/comments",
    call: (client) =>
      client.suggest("ACME-1", {
        anchor: { artifact: "doc-1", quote: "old" },
        replace_with: "new",
        actor,
      }),
  },
  {
    method: "artifactComment",
    route: "POST /api/v1/artifacts/{id}/comments",
    call: (client) => client.artifactComment("doc-1", { body: "A comment", actor }),
  },
  {
    method: "artifactSuggest",
    route: "POST /api/v1/artifacts/{id}/comments",
    call: (client) =>
      client.artifactSuggest("doc-1", {
        anchor: { artifact: "doc-1", quote: "old" },
        replace_with: "new",
        actor,
      }),
  },
  {
    method: "message",
    route: "POST /api/v1/issues/{key}/messages",
    call: (client) => client.message("ACME-1", { body: "A message", actor }),
  },
  {
    method: "agentMessage",
    route: "POST /api/v1/agents/{session_id}/messages",
    call: (client) => client.agentMessage("session-2", { body: "Hello", delivery: "queue" }),
  },
  {
    method: "agentComment",
    route: "POST /api/v1/agents/{session_id}/comments",
    call: (client) => client.agentComment("session-2", { body: "Hello", delivery: "aside" }),
  },
  {
    method: "messageReply",
    route: "POST /api/v1/messages/{id}/reply",
    call: (client) =>
      client.messageReply("message-1", { body: "A reply", attempt: 1, actor }, { followUp: true }),
    never: {
      status: 200,
      branch: 1,
      why: "the delivery attempt is the answer to a reply that names a reason and no body (deliveryReply); messageReply always sends a body",
    },
  },
  {
    method: "editMessage",
    route: "PATCH /api/v1/messages/{id}",
    call: (client) => client.editMessage("message-1", { body: "Corrected.", actor }),
  },
  {
    method: "deliveryReply",
    route: "POST /api/v1/messages/{id}/reply",
    call: (client) =>
      client.deliveryReply("message", "message-1", { reason: "busy", attempt: 1, actor }),
  },
  {
    method: "deliveryReply",
    route: "POST /api/v1/comments/{id}/reply",
    call: (client) =>
      client.deliveryReply("comment", "comment-1", { reason: "busy", attempt: 1, actor }),
  },
  {
    method: "acceptMessageDelivery",
    route: "POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
    call: (client) => client.acceptMessageDelivery("message-1", 1, { actor }),
  },
  {
    method: "docEdit",
    route: "POST /api/v1/artifacts/{id}/edits",
    call: (client) =>
      client.docEdit("doc-1", { ops: [{ op: "insert", markdown: "More.", after: "end" }], actor }),
  },
  {
    method: "nameArtifactVersion",
    route: "POST /api/v1/artifacts/{id}/versions",
    call: (client) => client.nameArtifactVersion("doc-1", { summary: "Named", actor }),
  },
  {
    method: "renameArtifact",
    route: "PATCH /api/v1/artifacts/{id}",
    call: (client) => client.renameArtifact("doc-1", { name: "Notes.md", actor }),
  },
  {
    method: "resolveComment",
    route: "POST /api/v1/comments/{id}/resolve",
    call: (client) => client.resolveComment("comment-1", actor),
  },
  {
    method: "reopenComment",
    route: "POST /api/v1/comments/{id}/reopen",
    call: (client) => client.reopenComment("comment-1", actor),
  },
  {
    method: "acceptSuggestion",
    route: "POST /api/v1/comments/{id}/accept",
    call: (client) => client.acceptSuggestion("comment-1", actor),
  },
  {
    method: "rejectSuggestion",
    route: "POST /api/v1/comments/{id}/reject",
    call: (client) => client.rejectSuggestion("comment-1", actor),
  },
  {
    method: "editComment",
    route: "PATCH /api/v1/comments/{id}",
    call: (client) => client.editComment("comment-1", { body: "Corrected.", actor }),
  },
  {
    method: "directReply",
    route: "POST /api/v1/comments/{id}/direct-replies",
    call: (client) =>
      client.directReply("comment-1", { body: "A reply", attempt: 1, actor }, { followUp: true }),
    never: {
      status: 200,
      branch: 1,
      why: "the delivery attempt is the answer to an answer that names an error and no body (deliveryReply); directReply always sends a body",
    },
  },
  {
    method: "writeHandoff",
    route: "POST /api/v1/issues/{key}/handoffs/{phase}",
    call: (client) => client.writeHandoff("ACME-1", "implement", { actor, body: "{}" }),
  },
  {
    method: "projectArtifact",
    route: "POST /api/v1/projects/{key}/artifacts",
    call: (client) => client.projectArtifact("ACME", content),
  },
  {
    method: "projectArtifact",
    route: "POST /api/v1/projects/{key}/artifacts",
    variant: "a file, as multipart",
    call: (client) =>
      client.projectArtifact("ACME", {
        name: "chart.png",
        file: new Blob([new Uint8Array([1, 2, 3])], { type: "image/png" }),
        actor,
      }),
  },
  {
    method: "agentArtifact",
    route: "POST /api/v1/agents/{session_id}/artifacts",
    call: (client) => client.agentArtifact("session-rows", content),
  },
  {
    method: "artifact",
    route: "POST /api/v1/issues/{key}/artifacts",
    call: (client) => client.artifact("ACME-1", content),
  },
  {
    method: "restoreArtifact",
    route: "POST /api/v1/artifacts/{id}/restores",
    call: (client) => client.restoreArtifact("doc-1", actor),
  },
  {
    method: "invokeLens",
    route: "POST /api/v1/issues/{key}/lenses",
    call: (client) =>
      client.invokeLens("ACME-1", { actor, on: "dispatch://ACME-1/spec", kind: "pre-mortem" }),
  },
  {
    method: "addLensFinding",
    route: "POST /api/v1/issues/{key}/nodes/{id}/findings",
    call: (client) =>
      client.addLensFinding("ACME-1", "lens/00000000-0000-4000-8000-000000000001", {
        actor,
        text: "A finding.",
      }),
  },
  {
    method: "writeRisk",
    route: "POST /api/v1/issues/{key}/risks",
    call: (client) =>
      client.writeRisk("ACME-1", {
        actor,
        lens: "dispatch://lens/00000000-0000-4000-8000-000000000001",
        heading: "Timeout",
        early_warning: "Slow responses",
        prevention: "Bound statements",
      }),
  },
  {
    method: "writeConstraint",
    route: "POST /api/v1/issues/{key}/constraints",
    call: (client) =>
      client.writeConstraint("ACME-1", {
        actor,
        standard: "RFC 9110",
        reference: "section 15",
      }),
  },
  {
    method: "writePointer",
    route: "POST /api/v1/issues/{key}/nodes/{id}/pointers",
    call: (client) =>
      client.writePointer("ACME-1", "risk/00000000-0000-4000-8000-000000000001", {
        actor,
        kind: "prevented_by",
        action: "append",
        to: "dispatch://ACME-1/spec#b-k1",
      }),
  },
  {
    method: "writeNodeState",
    route: "POST /api/v1/issues/{key}/nodes/{id}/state",
    call: (client) =>
      client.writeNodeState("ACME-1", "ACME-1/spec#r1", { actor, state: "proposed" }),
  },
  {
    method: "settleNode",
    route: "POST /api/v1/issues/{key}/nodes/{id}/settle",
    call: (client) => client.settleNode("ACME-1", "ACME-1/spec#r1", { actor }),
  },
  {
    method: "convertPremortem",
    route: "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
    call: (client) =>
      client.convertPremortem("ACME-1", "premortem", {
        actor,
        prevented_by: [],
        dry_run: true,
      }),
  },
];

type Echo = "this" | "none" | "other";

function dispatchAnswering(
  row: WriteRowCase,
  status: number,
  type: string,
  body: string,
  echo: Echo,
  extra: Readonly<Record<string, string>> = {}
) {
  const sent: string[] = [];
  const routed = keyedLayer(
    async (request: Request) => {
      const headers: Record<string, string> = { "Content-Type": type, ...extra };
      if (echo === "other") {
        headers[IDEMPOTENCY_KEY_HEADER] =
          `${request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? ""}-another`;
      }
      return new Response(body, { status, headers });
    },
    echo === "none" ? { namesNoKey: true } : { judged: () => true }
  );
  const fetchImpl = (async (input: Request | string | URL, init?: RequestInit) => {
    const request = new Request(input, init);
    const path = new URL(request.url).pathname;
    sent.push(`${request.method} ${path}`);
    const [, firstPath] = (row.noRouteFirst ?? " ").split(" ");
    if (row.noRouteFirst !== undefined && onRoute(firstPath as string, path)) {
      return Response.json(
        { code: "NOT_FOUND", error: `no route for ${request.method} ${path}` },
        { status: 404 }
      );
    }
    return routed(request);
  }) as typeof fetch;
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
    sleep: async () => undefined,
  });
  return { sent, client };
}

async function outcome(
  row: WriteRowCase,
  status: number,
  type: string,
  body: string,
  echo: Echo,
  extra: Readonly<Record<string, string>> = {}
) {
  const { sent, client } = dispatchAnswering(row, status, type, body, echo, extra);
  try {
    return { sent, answered: await row.call(client) };
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) return { sent, landed: error.code };
    if (error instanceof DispatchAnswerMissingError) return { sent, missing: error.code };
    if (error instanceof DispatchAnswerNotKeptError) return { sent, notKept: error.code };
    if (writeOutcomeUnknown(error)) return { sent, unknown: true };
    return {
      sent,
      thrown: error instanceof Error ? `${error.name}: ${error.message}` : String(error),
    };
  }
}

function noAnswer(
  row: WriteRowCase,
  echo: Echo
): { landed?: DispatchLandedCode; unknown?: boolean; missing?: string } {
  if (!rowStores(WRITE_ROWS[row.method])) return { missing: DISPATCH_ANSWER_LOST };
  return echo === "this" ? { landed: DISPATCH_ANSWER_LOST } : { unknown: true };
}

function strictPaths(schema: z.core.$ZodType, at: string): string[] {
  const def = (schema as z.core.$ZodTypes)._zod.def;
  switch (def.type) {
    case "object":
      return [
        ...(def.catchall?._zod.def.type === "never" ? [at] : []),
        ...Object.entries(def.shape).flatMap(([name, member]) =>
          strictPaths(member, `${at}.${name}`)
        ),
      ];
    case "array":
      return strictPaths(def.element, `${at}[]`);
    case "union":
      return def.options.flatMap((option) => strictPaths(option, at));
    case "intersection":
      return [...strictPaths(def.left, at), ...strictPaths(def.right, at)];
    case "record":
      return strictPaths(def.valueType, `${at}{}`);
    case "pipe":
      return [...strictPaths(def.in, at), ...strictPaths(def.out, at)];
    case "optional":
    case "nullable":
    case "readonly":
    case "nonoptional":
    case "default":
    case "prefault":
    case "catch":
      return strictPaths(def.innerType, at);
    case "string":
    case "number":
    case "boolean":
    case "bigint":
    case "null":
    case "undefined":
    case "unknown":
    case "any":
    case "enum":
    case "literal":
    case "date":
      return [];
    default:
      throw new Error(`strictPaths opens no ${def.type} schema (${at})`);
  }
}

test("accept sends optional timing as flat fields on the existing v1 request", async () => {
  const route = "POST /api/v1/messages/{id}/deliveries/{attempt}/accept";
  const sent: unknown[] = [];
  const fetchImpl = keyedLayer(async (input: Request | string | URL, init?: RequestInit) => {
    const request = new Request(input, init);
    expect(request.method).toBe("POST");
    expect(new URL(request.url).pathname).toBe("/api/v1/messages/message-1/deliveries/1/accept");
    sent.push(await request.json());
    return Response.json(
      routeAnswer(route, { message_id: "message-1", body: "Ship it.", delivery: "steer" })
    );
  }) as typeof fetch;
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);
  const timing = {
    envoy_stored_at: "2026-12-03T04:05:06.123456789Z",
    plugin_receipt_to_accept_ms: 0,
  };

  await client.acceptMessageDelivery("message-1", 1, { actor }, undefined, timing);
  await client.acceptMessageDelivery("message-1", 1, { actor });

  expect(sent).toEqual([{ actor, ...timing }, { actor }]);
});

test("a direct post's take promises a write receipt only when asked, and the take and the written receipt read the receipt Dispatch declares", async () => {
  const route = "PUT /api/v1/comments/{id}/deliveries/{attempt}/state";
  const sent: unknown[] = [];
  const fetchImpl = keyedLayer(async (input: Request | string | URL, init?: RequestInit) => {
    const request = new Request(input, init);
    expect(request.method).toBe("PUT");
    expect(new URL(request.url).pathname).toBe("/api/v2/comments/comment-1/deliveries/1/state");
    const body = (await request.json()) as Record<string, unknown>;
    sent.push(body);
    const receipt =
      body.state === "written"
        ? { write_receipt: "written", write_receipt_at: "2026-12-03T04:05:07Z" }
        : body.write_receipt === undefined
          ? {}
          : { write_receipt: "pending", write_receipt_at: "2026-12-03T04:05:06Z" };
    return Response.json(
      routeAnswer(route, {
        comment_id: "comment-1",
        attempt: 1,
        body: "Ship it.",
        delivery: "steer",
        ...receipt,
      })
    );
  }) as typeof fetch;
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);

  const promised = await client.acceptCommentDelivery("comment-1", 1, {
    actor,
    writeReceipt: "required",
  });
  const unpromised = await client.acceptCommentDelivery("comment-1", 1, { actor });
  const written = await client.recordCommentWritten("comment-1", 1, { actor });

  expect(sent).toEqual([
    { state: "accepted", actor, write_receipt: "required" },
    { state: "accepted", actor },
    { state: "written", actor },
  ]);
  expect([promised, unpromised, written].map((answer) => answer.write_receipt ?? null)).toEqual([
    "pending",
    null,
    "written",
  ]);
});

describe("every keyed write reads Dispatch's declared answer as its row, by the key it names back", () => {
  // If this test fails because it is brittle, delete it.
  test("no row refuses a member it does not name, at any depth", () => {
    const strict = Object.entries(WRITE_ROWS).flatMap(([method, row]) => strictPaths(row, method));
    expect(strict).toEqual([]);
  });

  test("each message row and the accept row read an answer whose delivery carries withdrawn_at", async () => {
    const methods: Partial<Record<WriteRowCase["method"], true>> = {
      message: true,
      agentMessage: true,
      messageReply: true,
      editMessage: true,
      acceptMessageDelivery: true,
    };
    const withdrawnAt = "2026-12-01T00:00:01Z";
    const rows = CASES.filter((row) => methods[row.method]);
    expect(rows).toHaveLength(Object.keys(methods).length);
    for (const row of rows) {
      const [answer] = answersOf(row.route);
      if (answer === undefined) throw new Error(`${row.route} declares no 2xx`);
      const original = instance(answer.schema, "most") as Record<string, unknown>;
      let body: Record<string, unknown>;
      if (row.method === "acceptMessageDelivery") {
        body = { ...original, withdrawn_at: withdrawnAt };
      } else {
        const [delivery] = original.deliveries as Record<string, unknown>[];
        expect(delivery).toBeDefined();
        body = { ...original, deliveries: [{ ...delivery, withdrawn_at: withdrawnAt }] };
      }
      const read = await outcome(
        row,
        answer.status,
        "application/json",
        JSON.stringify(body),
        "this"
      );
      expect(read.answered, row.method).toEqual(body);
    }
  });

  test("an issue update whose advance and link carry a member the row does not name is its answer", async () => {
    const [patched] = answersOf("PATCH /api/v1/issues/{key}");
    if (patched === undefined) throw new Error("PATCH /api/v1/issues/{key} declares no 2xx");
    const answered = {
      ...(instance(patched.schema, "most") as Record<string, unknown>),
      advances: [{ id: "ship-the-daemon", inherited: false, title: "Ship the daemon" }],
      external_links: [{ url: "https://example.com/pr/1", kind: "pr", title: "The pull request" }],
    };
    const updateIssue = CASES.find((row) => row.method === "updateIssue");
    if (updateIssue === undefined) throw new Error("the table drives no updateIssue");
    const got = await outcome(
      updateIssue,
      patched.status,
      "application/json",
      JSON.stringify(answered),
      "this"
    );
    expect({ answered: "answered" in got, landed: got.landed, thrown: got.thrown }).toEqual({
      answered: true,
      landed: undefined,
      thrown: undefined,
    });
  });

  test("review and approval answers retain unknown additive members", async () => {
    const answers = captured("write-answers.json") as Record<string, Record<string, unknown>>;
    for (const { method, answer, status } of [
      { method: "reviewArtifact", answer: "v1_version_reviews", status: 201 },
      { method: "planApprove", answer: "v1_plan_reviews", status: 201 },
      { method: "requestApproval", answer: "v1_approval_requests_open", status: 201 },
      { method: "requestApproval", answer: "v1_approval_requests_standing", status: 200 },
    ] as const) {
      const row = CASES.find((written) => written.method === method);
      const body = answers[answer];
      if (row === undefined || body === undefined) {
        throw new Error(`the table drives no ${method}, or no ${answer} was captured`);
      }
      const approval = body.approval as Record<string, unknown> | undefined;
      const withAdded = {
        ...body,
        ...ADDED,
        ...(approval === undefined ? {} : { approval: { ...approval, ...ADDED } }),
      };
      for (const answered of [body, withAdded]) {
        const text = JSON.stringify(answered);
        const read = await outcome(row, status, "application/json", text, "this");
        const expected =
          method === "requestApproval" ? { ...answered, recorded: status === 201 } : answered;
        expect(read.answered, `${method} ${answer}`).toEqual(expected);
      }
    }
  });

  test("an issue create and an issue update answered with a due date, with null and without due_date are the call's answer", async () => {
    for (const method of ["issue", "updateIssue"] as const) {
      const row = CASES.find((written) => written.method === method);
      const [answer] = row === undefined ? [] : answersOf(row.route);
      if (row === undefined || answer === undefined) {
        throw new Error(`the table drives no ${method}`);
      }
      const { due_date: _, ...withoutDueDate } = instance(answer.schema, "least") as Record<
        string,
        unknown
      >;
      const day = "2026-12-03";
      for (const [reading, body, expected] of [
        ["a day", { ...withoutDueDate, due_date: day }, { answered: true, due_date: day }],
        ["null", { ...withoutDueDate, due_date: null }, { answered: true, due_date: null }],
        [
          "no due_date, as a Dispatch older than due dates answers",
          withoutDueDate,
          { answered: true },
        ],
        [
          "a number",
          { ...withoutDueDate, due_date: 20261203 },
          { answered: false, landed: DISPATCH_ANSWER_LOST },
        ],
      ] as const) {
        const got = await outcome(
          row,
          answer.status,
          "application/json",
          JSON.stringify(body),
          "this"
        );
        const answered = got.answered as Record<string, unknown> | undefined;
        expect(
          {
            answered: answered !== undefined,
            ...(answered !== undefined && "due_date" in answered
              ? { due_date: answered.due_date }
              : {}),
            ...(got.landed === undefined ? {} : { landed: got.landed }),
            ...(got.thrown === undefined ? {} : { thrown: got.thrown }),
          },
          `${method}, answered with ${reading}`
        ).toEqual(expected);
      }
    }
  });

  for (const row of CASES) {
    const label = `${row.method} (${row.route}${row.variant === undefined ? "" : `, ${row.variant}`})`;
    const [verb, template] = row.route.split(" ") as [string, string];
    const answers = answersOf(row.route).filter(
      (answer) => !(row.never?.status === answer.status && row.never.branch === answer.branch)
    );
    for (const answer of answers) {
      for (const extent of ["least", "most"] as const) {
        const which = `${extent} ${answer.status} answer${answer.branch === 0 ? "" : ` (branch ${answer.branch})`}`;
        test(`${label}: the ${which} is the call's answer`, async () => {
          const answered = instance(answer.schema, extent);
          expect(answerErrors(row.route, answer.status, answered)).toEqual([]);
          const body = JSON.stringify(answered);
          const got = await outcome(row, answer.status, "application/json", body, "this");
          expect({
            answered: "answered" in got,
            landed: got.landed,
            unknown: got.unknown,
            missing: got.missing,
            thrown: got.thrown,
          }).toEqual({
            answered: true,
            landed: undefined,
            unknown: undefined,
            missing: undefined,
            thrown: undefined,
          });
          const last = got.sent.at(-1)?.split(" ") ?? [];
          expect(last[0] === verb && onRoute(template, last[1] ?? "")).toBe(true);
        });
      }
    }
    const first = answers[0];
    if (first === undefined) throw new Error(`${row.route} declares no 2xx answer`);
    const status = first.status;
    const least = instance(first.schema, "least");
    test(`${label}: the least ${status} answer naming no key back is not the call's answer`, async () => {
      const got = await outcome(row, status, "application/json", JSON.stringify(least), "none");
      expect({ landed: got.landed, unknown: got.unknown, missing: got.missing }).toEqual({
        landed: undefined,
        unknown: undefined,
        missing: undefined,
        ...noAnswer(row, "none"),
      });
    });
    test(`${label}: the least ${status} answer naming another key back is not this call's`, async () => {
      const got = await outcome(row, status, "application/json", JSON.stringify(least), "other");
      expect({ landed: got.landed, unknown: got.unknown, missing: got.missing }).toEqual({
        landed: undefined,
        unknown: undefined,
        missing: undefined,
        ...noAnswer(row, "other"),
      });
    });
    const notKept: { landed?: DispatchLandedCode; notKept?: string } = rowStores(
      WRITE_ROWS[row.method]
    )
      ? { landed: IDEMPOTENCY_ANSWER_NOT_KEPT }
      : { notKept: IDEMPOTENCY_ANSWER_NOT_KEPT };
    test(`${label}: a replayed ${status} reading ANSWER_NOT_KEPT, naming its key back, is ${"landed" in notKept ? "a landing" : "asked again under a new key, then not kept"}`, async () => {
      const body = JSON.stringify({ code: IDEMPOTENCY_ANSWER_NOT_KEPT, error: "not kept" });
      const got = await outcome(row, status, "application/json", body, "this", {
        "Idempotency-Replayed": "?1",
      });
      expect({
        landed: got.landed,
        unknown: got.unknown,
        missing: got.missing,
        notKept: got.notKept,
      }).toEqual({
        landed: undefined,
        unknown: undefined,
        missing: undefined,
        notKept: undefined,
        ...notKept,
      });
    });
    const committed: { landed?: DispatchLandedCode; missing?: string } = rowStores(
      WRITE_ROWS[row.method]
    )
      ? { landed: IDEMPOTENCY_KEY_COMMITTED }
      : { missing: DISPATCH_ANSWER_LOST };
    test(`${label}: a 409 KEY_COMMITTED naming its key back is ${"landed" in committed ? "KEY_COMMITTED" : "no answer"}`, async () => {
      const body = JSON.stringify({ code: IDEMPOTENCY_KEY_COMMITTED, error: "committed" });
      const got = await outcome(row, 409, "application/json", body, "this");
      expect({ landed: got.landed, unknown: got.unknown, missing: got.missing }).toEqual({
        landed: undefined,
        unknown: undefined,
        missing: undefined,
        ...committed,
      });
    });
    for (const echo of ["this", "none"] as const) {
      const named = echo === "this" ? "naming its key back" : "naming no key back";
      for (const [name, type, body] of [
        ["an HTML page", "text/html", "<html><body>not json</body></html>"],
        ["an empty body", "application/json", ""],
        ["JSON null", "application/json", "null"],
        ...(READS_NOTHING[row.method] && echo === "this"
          ? []
          : [["the JSON {}", "application/json", "{}"]]),
      ] as const) {
        const expected =
          body === "" || type !== "application/json" ? noAnswer(row, "none") : noAnswer(row, echo);
        const reads =
          "landed" in expected ? "ANSWER_LOST" : "missing" in expected ? "no answer" : "unknown";
        test(`${label}: a ${status} with ${name}, ${named}, is ${reads}`, async () => {
          const got = await outcome(row, status, type, body, echo);
          expect({ landed: got.landed, unknown: got.unknown, missing: got.missing }).toEqual({
            landed: undefined,
            unknown: undefined,
            missing: undefined,
            ...expected,
          });
        });
      }
    }
  }
});
