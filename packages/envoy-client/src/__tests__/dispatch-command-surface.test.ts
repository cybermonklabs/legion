import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { checkDispatchCall, executeDispatchTool } from "../dispatch-execute";
import { DISPATCH_WRITE_RETRY, type DispatchWriteRetry } from "../dispatch-http";
import {
  ARTIFACT_ID,
  AT,
  actor,
  architectureSource,
  artifactBody,
  askBody,
  askReadBody,
  checkResultRecordedBody,
  commentBody,
  commentFollowersBody,
  constraintBody,
  coverageBody,
  deployBody,
  findingBody,
  handoffBody,
  ISSUE,
  issueBody,
  issueResultsBody,
  LENS,
  lensBody,
  lensesBody,
  messageBody,
  needsChangeBody,
  nodeStateBody,
  OTHER_UUID,
  planReviewBody,
  plansBody,
  pointerBody,
  premortemReportBody,
  prioritiesBody,
  projectBody,
  proposedBody,
  reviewBody,
  riskBody,
  SESSION,
  specSourceBody,
  stepsBody,
  UUID,
  versionBody,
} from "./dispatch-command-surface-responses";
import { fakeSearchResponse } from "./fake-search-response";

const GOLDEN = path.resolve(import.meta.dir, "fixtures/command-surface.json");
const UPDATE = process.env.UPDATE_COMMAND_SURFACE === "1";

const MACHINE = "test-machine";
const MACHINE_BEFORE = process.env.ENVOY_MACHINE_ID;
beforeAll(() => {
  process.env.ENVOY_MACHINE_ID = MACHINE;
});
afterAll(() => {
  if (MACHINE_BEFORE === undefined) delete process.env.ENVOY_MACHINE_ID;
  else process.env.ENVOY_MACHINE_ID = MACHINE_BEFORE;
});

const config = { url: "http://dispatch.test", credential: bearerCredential("secret") };

const exec: ExecFn = async (file, args) => {
  if (file === "jj" && args.join(" ") === "git remote list") {
    return { stdout: "origin https://github.com/owner/repo.git\n" };
  }
  throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
};

function response(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function writeRetry(): DispatchWriteRetry {
  let clock = 0;
  return {
    ...DISPATCH_WRITE_RETRY,
    pause: async (ms) => {
      clock += ms;
    },
    now: () => clock,
  };
}

const PROJECT_DOCUMENT_ID = "bbbbbbbb-0000-4000-8000-000000000002";
const requirementRef = `dispatch://requirement/${UUID}`;
const checkRef = `dispatch://check/${OTHER_UUID}`;
function projectDocumentBody(project = "DSP", name = "guide.md") {
  return {
    ...artifactBody(name),
    id: PROJECT_DOCUMENT_ID,
    issue_key: null,
    project,
    slug: name.replace(/\.[^.]+$/, ""),
  };
}

function answerFor(
  method: string,
  pathname: string,
  body?: unknown,
  query = new URLSearchParams()
): Response {
  const route = `${method} ${pathname}`;
  const segments = pathname.split("/").filter((segment) => segment !== "");
  const rest = segments.slice(4).join("/");
  switch (route) {
    case "POST /api/v1/markdown/round-trip": {
      const sent = typeof body === "string" ? (JSON.parse(body) as { markdown?: unknown }) : {};
      return response({ markdown: typeof sent.markdown === "string" ? sent.markdown : "" });
    }
    case "GET /api/v1/issues/resolve":
      return response({ key: ISSUE });
    case "POST /api/v1/issues":
      return response({ ...issueBody("DSP-216"), created: true }, 201);
    case "GET /api/v1/issues":
      return query.has("limit")
        ? response({ issues: [issueBody()], total: 1, limit: 250, offset: 250 })
        : response([{ ...issueBody(`${query.get("project") ?? "DSP"}-1`), open_asks: 0 }]);
    case "POST /api/v1/delivery-rank":
      return response({
        order: [
          {
            issue: "CORE-1",
            inherits: false,
            rank_chain: [],
            rank_inputs: [],
            done_boundary: [],
          },
        ],
        stack_lending: [],
        read_at: AT,
      });
    case "GET /api/v1/projects":
      return response([{ key: "DSP", name: "Dispatch", created_at: AT }]);
    case "POST /api/v1/projects":
      return response({ key: "CORE", name: "Core", created_at: AT }, 201);
    case "POST /api/v1/priorities":
      return response({ id: "priority", title: "A priority" }, 201);
    case "GET /api/v1/priorities":
      return response(prioritiesBody());
    case "GET /api/v1/search":
      return response(fakeSearchResponse([]));
    case "GET /api/v1/whoami":
      return response({ kind: "agent", owner: "person@example.com", session: SESSION });
    case "GET /api/v1/agents":
      return response([]);
    case "POST /api/v1/deploys":
      return response({ deploy: deployBody() }, 201);
    case "GET /api/v1/deploys":
      return response({ repo: "acme/widgets", deploys: [deployBody()] });
    case "GET /api/v2/merge-bot/staging":
      return response({ stagings: [] });
    case "GET /api/v2/merge-bot/shadow":
      return response({
        groups: [],
        queue_reads: [],
        outcomes: [],
        runs: [],
        bot_runs: [],
        failures: [],
        diagnostics: [],
      });
    case "GET /api/v1/limits":
      return response({
        block_units: 32000,
        item_blocks: 32768,
        ask_options: 8,
        ask_units: 32000,
        ask_question_units: 1000,
        approval_summary_units: 1000,
        event_body_units: 32000,
        request_bytes: 1048576,
        document_bytes: 1048576,
        handoff_bytes: 262144,
      });
    case "GET /api/v1/references":
      if ([requirementRef, checkRef].includes(query.get("to") ?? "")) {
        const address = query.get("to");
        const kind = address === requirementRef ? "requirement" : "check";
        return response({
          node: {
            id: kind === "requirement" ? UUID : OTHER_UUID,
            kind,
            state: "proposed",
            issue_key: ISSUE,
            revision: UUID,
            text: "Watch the rows.\nState: settled",
          },
          edges: [],
        });
      }
      return response({ node: { kind: "issue", id: ISSUE }, edges: [] });
    case "GET /api/v1/lenses":
      return response(lensesBody());
    case "GET /api/v2/me/inbox":
      return response({
        items: [],
        counts: { asks_waiting: 0, threads_unread: 0, needs_you: 0, by_type: {} },
        total: 0,
      });
    case "GET /api/v1/credential-requests":
      return response({ pending: [] });
    case "GET /api/v1/asks/open":
      return response({
        session_id: SESSION,
        as_of: AT,
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      });
  }
  if (
    method === "POST" &&
    segments[1] === "v2" &&
    segments[2] === "issues" &&
    rest === "node-operations"
  ) {
    const payload = typeof body === "string" ? JSON.parse(body) : undefined;
    const operations = payload?.ops;
    if (!Array.isArray(operations) || operations.length === 0)
      throw new Error("expected a conversation operation");
    return response({
      nodes: operations.map((operation) => ({
        address: operation.node ?? (operation.kind === "requirement" ? requirementRef : checkRef),
        state: operation.op === "delete" ? "gone" : "proposed",
        revision: UUID,
      })),
    });
  }
  if (segments[2] === "results" && rest === "retract") {
    return response({ result_id: UUID, reason: "Superseded.", created_at: AT, actor }, 201);
  }
  if (segments[2] === "agents" && segments.length >= 4) {
    if (rest === "open-asks") {
      return response({
        session_id: SESSION,
        as_of: AT,
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      });
    }
    if (rest === "answers") {
      return response({ session_id: SESSION, since: AT, total: 0, items: [] });
    }
    if (rest === "messages" && method === "POST") {
      return response(
        { ...messageBody(), issue_key: null, deliveries: [{ delivery: "aside", state: "sent" }] },
        201
      );
    }
  }
  if (segments[2] === "issues" && segments.length >= 4) {
    if (segments[1] === "v2" && rest === "parent-approvals" && method === "POST") {
      return response(
        { reviews: [{ id: "parent-review", version: 2, artifact_id: artifactBody().id }] },
        201
      );
    }
    if (rest === "" && method === "PATCH") {
      const sent: { needs_add?: string[]; needs_remove?: string[] } =
        typeof body === "string" ? JSON.parse(body) : {};
      if (sent.needs_add !== undefined || sent.needs_remove !== undefined) {
        return response(needsChangeBody(segments[3] ?? ISSUE, sent));
      }
    }
    if (rest === "" && (method === "GET" || method === "PATCH")) {
      return response(issueBody(segments[3]));
    }
    if (rest === "status-change" && method === "POST") {
      const sent = JSON.parse(String(body)) as { status: string };
      return response({
        changed: [{ key: segments[3], status: sent.status, parent: null }],
        issue: { ...issueBody(segments[3]), status: sent.status },
      });
    }
    if (rest === "claim") {
      return response({
        ...issueBody(segments[3]),
        claim: { actor, at: AT },
        legion_managed_status: false,
      });
    }
    if (rest === "events") return response([]);
    if (rest === "asks" && method === "POST") return response(askBody(), 201);
    if (rest === "asks") return response([]);
    if (rest === "comments" && method === "POST") return response(commentBody(), 201);
    if (rest === "comments") return response([]);
    if (rest === "messages" && method === "POST") return response(messageBody(), 201);
    if (rest === "artifacts" && method === "POST") {
      return response({ artifact: artifactBody(), version: versionBody() }, 201);
    }
    if (rest === "artifacts" && query.get("include_deleted") === "true") {
      return response([
        artifactBody("spec.md"),
        { ...artifactBody("design.md"), id: OTHER_UUID, deleted_at: AT, deleted_by: actor },
      ]);
    }
    if (rest === "artifacts") return response([artifactBody("spec.md")]);
    if (rest === "references") return response({ members: [], truncated: false });
    if (rest === "results" && method === "POST") return response(checkResultRecordedBody(), 201);
    if (rest === "results") return response(issueResultsBody());
    if (rest === "coverage") return response(coverageBody());
    if (rest === "handoffs") return response([]);
    if (segments[4] === "handoffs" && method === "POST") return response(handoffBody(), 201);
    if (segments[4] === "handoffs") return response(handoffBody());
    if (rest === "lenses" && method === "POST") return response(lensBody(), 201);
    if (rest === "risks" && method === "POST") return response(riskBody(), 201);
    if (rest === "constraints" && method === "POST") return response(constraintBody(), 201);
    if (rest === "constraints") return response({ issue: ISSUE, constraints: [constraintBody()] });
    if (segments[4] === "nodes" && segments[6] === "findings") {
      return response(findingBody("The cache doubles the write path's cost."), 201);
    }
    if (segments[4] === "nodes" && segments[6] === "pointers") return response(pointerBody());
    if (segments[4] === "nodes" && segments[6] === "state") {
      return response(nodeStateBody("live", "proposed"));
    }
    if (segments[4] === "nodes" && segments[6] === "settle") {
      return response(nodeStateBody("proposed", "settled"));
    }
    if (rest === "proposed") return response(proposedBody());
    if (segments[4] === "artifacts" && segments[6] === "premortem-convert") {
      return response(premortemReportBody());
    }
    if (rest === "steps") return response(stepsBody());
  }
  if (segments[2] === "artifacts" && segments.length >= 4) {
    if (rest === "" && method === "GET")
      return response(
        segments[3] === PROJECT_DOCUMENT_ID ? projectDocumentBody() : artifactBody("spec.md")
      );
    if (rest === "" && method === "DELETE") return new Response(null, { status: 204 });
    if (rest === "restores") return response({ ...artifactBody("design.md"), id: OTHER_UUID });
    if (rest === "" && method === "PATCH") {
      const sent = typeof body === "string" ? (JSON.parse(body) as { name?: unknown }) : {};
      return response({
        ...artifactBody("plan.md"),
        id: segments[3],
        name: typeof sent.name === "string" ? sent.name : "",
      });
    }
    if (rest === "text") return response({ markdown: "# Spec\n", version: 1 });
    if (rest === "blocks") return response([]);
    if (rest === "edits") return response({ applied: 1, version: versionBody(), changed: true });
    if (rest === "spec-form") {
      return response({
        artifact_id: ARTIFACT_ID,
        name: "spec.md",
        version: 1,
        in_scope: true,
        scope: "covered",
        plays: "spec",
        root: "DSP-100",
        texts: {
          statement: 2,
          claim: 0,
          procedure: 0,
          failing_example: 0,
          name: 0,
          purpose: 1,
          definition: 0,
        },
        findings: [],
        findings_total: 0,
        finding_lines: [],
        terms: [],
        refuses_approval: false,
      });
    }
    if (rest === "comments" && method === "POST")
      return response({ ...commentBody(), issue_key: null, artifact_id: PROJECT_DOCUMENT_ID }, 201);
    if (rest === "asks" && method === "POST")
      return response({ ...askBody(), issue_key: null, artifact_id: PROJECT_DOCUMENT_ID }, 201);
    if (rest === "plan-reviews") return response(planReviewBody(), 201);
    if (rest === "versions/2/reviews" && method === "POST") return response(reviewBody(), 201);
    if (rest === "suggestions") {
      return response({ ...commentBody(), artifact_id: ARTIFACT_ID }, 201);
    }
    if (rest === "approval-requests") {
      return response(
        {
          ask: askBody(),
          artifact_id: ARTIFACT_ID,
          version: 1,
          approval: { state: "awaiting", latest_version: 1, version: 1, carries_version: null },
        },
        201
      );
    }
    if (rest === "comments" || rest === "asks" || rest === "events") return response([]);
    if (rest === "references") return response({ artifact_id: ARTIFACT_ID, items: [] });
  }
  if (segments[2] === "asks" && segments.length >= 4) {
    if (rest === "") return response(method === "GET" ? askReadBody() : askBody());
    if (rest === "resolve") {
      return response({
        ...askBody(),
        state: "resolved",
        resolution: { kind: "retracted", reason: "A newer question supersedes this one.", actor },
      });
    }
    if (rest === "answer") {
      return response({
        ...askBody(),
        state: "answered",
        answer: { user: "alice@example.com", selected: ["Ship"], text: null, at: AT },
      });
    }
    if (rest.startsWith("followers")) return new Response(null, { status: 204 });
  }
  if (segments[2] === "comments" && segments.length >= 4) {
    if (rest === "" || rest === "resolve" || rest === "reopen" || rest === "reject") {
      return response(commentBody());
    }
    if (rest === "accept") return response({ ...commentBody(), lost: false });
    if (rest === "followers" && method === "GET") return response(commentFollowersBody());
    if (rest.startsWith("followers")) return new Response(null, { status: 204 });
  }
  if (segments[2] === "messages" && segments.length >= 4) {
    if (rest === "reply" && method === "POST") {
      const sent = JSON.parse(String(body)) as { body: string };
      return response(
        { ...messageBody(), issue_key: null, in_reply_to: UUID, body: sent.body },
        201
      );
    }
    if (rest === "") return response(messageBody());
  }
  if (segments[2] === "projects" && segments.length >= 4) {
    if (rest === "artifacts/guide") return response(projectDocumentBody(segments[3]));
    if (rest === "artifacts" && method === "POST")
      return response(
        { artifact: projectDocumentBody(segments[3], "new-guide.md"), version: versionBody() },
        201
      );
    if (rest === "results" && method === "POST")
      return response(
        { id: UUID, seq: 1, attestation: { predicate: { check: "ci/one", verdict: "pass" } } },
        201
      );
    if (rest === "related") {
      return response({ outcome: "none", search: "meaning_and_keywords", related: [] });
    }
    if (rest === "legion/daemon")
      return response({ project: segments[3], state_url: "https://daemon.internal.example" });
    if (rest === "architecture-sources") return response([architectureSource()]);
    if (rest === "spec-sources") return response([specSourceBody(segments[3], "acme/app", "main")]);
    if (rest === "architecture-sources/sync" && method === "POST")
      return response([architectureSource()]);
    if (rest.startsWith("architecture-sources/") && method === "DELETE")
      return new Response(null, { status: 204 });
    if (rest.startsWith("architecture-sources/")) return response(architectureSource());
    if (rest.startsWith("spec-sources/") && method === "PUT") {
      const sent = typeof body === "string" ? (JSON.parse(body) as { branch?: unknown }) : {};
      return response(
        specSourceBody(
          segments[3],
          segments.slice(5).join("/"),
          typeof sent.branch === "string" ? sent.branch : ""
        )
      );
    }
    if (rest.startsWith("spec-sources/") && method === "DELETE")
      return new Response(null, { status: 204 });
    if (rest === "artifacts") return response([]);
    if (rest === "plans") return response(plansBody());
    if (rest === "proven-sessions") return response(projectBody(method === "PUT"));
  }
  throw new Error(`unexpected request: ${route}`);
}

interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly headers: Record<string, string>;
  readonly body: unknown;
}

interface RecordedRun {
  readonly tool: string;
  readonly call: string;
  readonly args: unknown;
  readonly requests: readonly RecordedRequest[];
  readonly outcome: "result" | "error";
  readonly text: readonly string[];
}

const UUID_PATTERN = /[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}/g;
const TIME_PATTERN = /\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})/g;

function normalize(value: unknown): unknown {
  if (typeof value === "string") {
    return value.replace(UUID_PATTERN, "<id>").replace(TIME_PATTERN, "<time>");
  }
  if (Array.isArray(value)) return value.map(normalize);
  if (typeof value === "object" && value !== null) {
    return Object.fromEntries(
      Object.entries(value as Record<string, unknown>)
        .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
        .map(([key, entry]) => [key, normalize(entry)])
    );
  }
  return value;
}

function recordRequest(url: string, init: RequestInit | undefined): RecordedRequest {
  const target = new URL(url);
  const query = [...target.searchParams.entries()].sort(([left], [right]) =>
    left < right ? -1 : left > right ? 1 : 0
  );
  const search = query.map(([key, value]) => `${key}=${value}`).join("&");
  const headers = Object.entries((init?.headers ?? {}) as Record<string, string>)
    .filter(([key]) => key.toLowerCase() !== "idempotency-key")
    .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0));
  const raw = init?.body;
  const text = typeof raw === "string" ? raw : raw === undefined ? undefined : "<stream>";
  let body: unknown;
  if (text === undefined) {
    body = null;
  } else {
    try {
      body = normalize(JSON.parse(text));
    } catch {
      body = normalize(text);
    }
  }
  return {
    method: init?.method ?? "GET",
    path: search === "" ? target.pathname : `${target.pathname}?${search}`,
    headers: Object.fromEntries(headers),
    body,
  };
}

const writeCommands = [
  "dispatch_issue",
  "dispatch_issue_update",
  "dispatch_issue_blocker_add",
  "dispatch_issue_blocker_remove",
  "dispatch_claim",
  "dispatch_project",
  "dispatch_architecture_sync",
  "dispatch_config",
  "dispatch_ask",
  "dispatch_edit_ask",
  "dispatch_resolve_ask",
  "dispatch_answer",
  "dispatch_follow",
  "dispatch_unfollow",
  "dispatch_comment",
  "dispatch_suggest",
  "dispatch_resolve_comment",
  "dispatch_reopen_comment",
  "dispatch_accept_suggestion",
  "dispatch_reject_suggestion",
  "dispatch_edit_comment",
  "dispatch_delete_comment",
  "dispatch_edit_message",
  "dispatch_delete_message",
  "dispatch_message",
  "dispatch_send_to_agent",
  "dispatch_doc_edit",
  "dispatch_request_approval",
  "dispatch_plan_approve",
  "dispatch_parent_approve",
  "dispatch_review",
  "dispatch_result",
  "dispatch_deploy",
  "dispatch_artifact",
  "dispatch_artifact_delete",
  "dispatch_artifact_restore",
  "dispatch_artifact_rename",
  "dispatch_handoff_write",
  "dispatch_lens",
  "dispatch_finding",
  "dispatch_risk",
  "dispatch_requirement",
  "dispatch_check",
  "dispatch_constraint",
  "dispatch_pointer",
  "dispatch_state",
  "dispatch_settle",
  "dispatch_premortem_convert",
  "dispatch_api",
] as const;

const writeVariants = [
  { tool: "dispatch_claim", args: { issue: ISSUE, release: true } },
  { tool: "dispatch_architecture_sync", args: { project: "CORE" } },
  {
    tool: "dispatch_config",
    args: {
      action: "set",
      setting: "architecture-sources/acme/infra",
      value: "main",
      project: "CORE",
    },
  },
  {
    tool: "dispatch_config",
    args: { action: "unset", setting: "architecture-sources/acme/infra", project: "CORE" },
  },
  { tool: "dispatch_follow", args: { comment: UUID } },
  { tool: "dispatch_unfollow", args: { ask: UUID } },
  { tool: "dispatch_message", args: { in_reply_to: UUID, body: "A direct reply." } },
  { tool: "dispatch_comment", args: { issue: ISSUE, reply_to: UUID, body: "A thread reply." } },
  { tool: "dispatch_comment", args: { issue: ISSUE, reply_to_ask: UUID, body: "An ask reply." } },
  {
    tool: "dispatch_comment",
    args: { project: "DSP", artifact: "guide", body: "Document feedback.", quote: "Spec" },
  },
  {
    tool: "dispatch_ask",
    args: {
      project: "DSP",
      artifact: "guide",
      question: "Which guide section should change?",
      anchor: { artifact: "guide", quote: "Spec" },
    },
  },
  {
    tool: "dispatch_artifact",
    args: { project: "DSP", name: "new-guide.md", content: "# Guide\n" },
  },
  {
    tool: "dispatch_doc_edit",
    args: {
      project: "DSP",
      artifact: "guide",
      ops: [{ op: "replace", find: "Spec", with: "Guide" }],
    },
  },
  { tool: "dispatch_result", args: { retract: UUID, reason: "Superseded." } },
  {
    tool: "dispatch_result",
    args: { project: "DSP", check: "ci/one", verdict: "pass", commit: "a".repeat(40) },
  },
  {
    tool: "dispatch_issue_update",
    args: { issue: ISSUE, status: "in_progress", unlink_children: true },
  },
  ...(["requirement", "check"] as const).flatMap((kind) => {
    const node = kind === "requirement" ? requirementRef : checkRef;
    return [
      { tool: `dispatch_${kind}`, args: { issue: ISSUE, node, text: "Change the text." } },
      {
        tool: `dispatch_${kind}`,
        args: { issue: ISSUE, node, under: `dispatch://${ISSUE}/ask/${UUID}` },
      },
      { tool: `dispatch_${kind}`, args: { issue: ISSUE, node, serves: [requirementRef] } },
      { tool: `dispatch_${kind}`, args: { issue: ISSUE, node, delete: true } },
    ];
  }),
  {
    tool: "dispatch_api",
    args: {
      path: "/api/v1/priorities",
      method: "POST",
      body: JSON.stringify({ kind: "company", title: "A priority" }),
    },
  },
];

// If this test fails because it is brittle, delete it.
test("every write reports recipients", async () => {
  const recorded = new Set<string>();
  const calls = [
    ...dispatchToolSpecs.map((spec) => ({ tool: spec.name, args: { ...spec.example } })),
    ...writeVariants,
  ];
  for (const call of calls) {
    const conversation = call.tool === "dispatch_requirement" || call.tool === "dispatch_check";
    const modes = conversation
      ? ([true, false, undefined, "named"] as const)
      : ([true, false, undefined] as const);
    for (const mode of modes) {
      const known = mode === "named" ? true : mode;
      const items =
        mode === "named"
          ? [{ kind: "session", id: "reader\nFORGED_LINE", state: "subscribed" }]
          : [];
      const eventIds = mode === "named" ? [32] : [];
      let storesWork = false;
      const fetchImpl = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        const target = new URL(String(url));
        const pathname = target.pathname;
        const answer = answerFor(method, pathname, init?.body, target.searchParams);
        const records =
          method !== "GET" &&
          !pathname.includes("/markdown/") &&
          !pathname.endsWith("/related") &&
          !pathname.endsWith("/delivery-rank") &&
          !pathname.endsWith("/dry-run");
        if (!records) return answer;
        storesWork = true;
        recorded.add(call.tool);
        if (known === undefined) return answer;
        const recipients = { known, items, event_ids: eventIds };
        if (answer.status === 204) return response({ value: null, write_recipients: recipients });
        const body = await answer.json();
        return response(
          Array.isArray(body)
            ? { value: body, write_recipients: recipients }
            : { ...body, write_recipients: recipients },
          answer.status
        );
      });
      const result = await executeDispatchTool({
        tool: call.tool,
        args: call.args,
        cwd: "/workspace",
        host: "omp",
        sessionId: SESSION,
        config,
        env: {},
        exec,
        fetchImpl: fetchImpl as typeof fetch,
        writeRetry: writeRetry(),
      });
      if (!storesWork) continue;
      expect(result.refused, call.tool).not.toBe(true);
      if (known === undefined) {
        expect(result.text, call.tool).not.toContain("Recipients:");
        expect(result.details, call.tool).not.toHaveProperty("write_recipients");
      } else {
        if (mode === "named") {
          expect(result.details, call.tool).toHaveProperty("write_recipients", {
            known: true,
            items,
            event_ids: eventIds,
          });
          expect(result.text.split("\n").at(-1), call.tool).toBe(
            "Recipients: session:reader\\nFORGED_LINE (subscribed)."
          );
          continue;
        }
        expect(result.details, call.tool).toHaveProperty("write_recipients.known", known);
        if (
          call.tool === "dispatch_api" ||
          call.tool === "dispatch_config" ||
          (call.tool === "dispatch_result" && "project" in call.args)
        ) {
          expect(JSON.parse(result.text), call.tool).toHaveProperty(
            "write_recipients.known",
            known
          );
        } else
          expect(result.text, call.tool).toContain(
            known ? "Recipients: nobody." : "Recipients: unknown"
          );
      }
    }
  }
  expect([...recorded].sort()).toEqual([...writeCommands].sort());
});

async function runCommand(tool: string, call: string, args: Record<string, unknown>) {
  const requests: RecordedRequest[] = [];
  const fetchImpl = keyedLayer(
    async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const target = new URL(String(url));
      requests.push(recordRequest(String(url), init));
      return answerFor(init?.method ?? "GET", target.pathname, init?.body, target.searchParams);
    }
  );
  const run = await executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: SESSION,
    sessionTitle: "Record the command surface",
    config,
    env: {},
    exec,
    fetchImpl: fetchImpl as typeof fetch,
    writeRetry: writeRetry(),
  }).then(
    (result) => ({ outcome: "result" as const, text: result.text }),
    (error: Error) => ({ outcome: "error" as const, text: error.message })
  );
  const recorded: RecordedRun = {
    tool,
    call,
    args: normalize(args),
    requests,
    outcome: run.outcome,
    text: run.text.split("\n"),
  };
  return recorded;
}

interface RefusalCase {
  readonly tool: string;
  readonly call: string;
  readonly args: Record<string, unknown>;
}

const documentItemRef = `dispatch://${ISSUE}/artifact/spec/ask/${UUID}`;
const versionRef = `dispatch://${ISSUE}/artifact/spec@v2`;
const askRef = `dispatch://${ISSUE}/ask/${UUID}`;
const commentRef = `dispatch://${ISSUE}/comment/${UUID}`;

const refusals: readonly RefusalCase[] = [
  ...(["requirement", "check"] as const).flatMap((kind) => {
    const tool = `dispatch_${kind}`;
    const node = kind === "requirement" ? requirementRef : checkRef;
    const base = {
      issue: ISSUE,
      ...(kind === "check" ? { serves: [requirementRef], negative_control: "Add one." } : {}),
    };
    return [
      { tool, call: "create without text", args: { ...base, under: askRef } },
      { tool, call: "create with blank text", args: { ...base, under: askRef, text: " \n" } },
      { tool, call: "create without a source", args: { issue: ISSUE, text: "Keep the rows." } },
      {
        tool,
        call: "create with a malformed source",
        args: { ...base, under: "not an address", text: "Keep the rows." },
      },
      { tool, call: "delete without a node", args: { issue: ISSUE, delete: true } },
      {
        tool,
        call: "delete with an edit",
        args: { issue: ISSUE, node, delete: true, text: "No." },
      },
      {
        tool,
        call: "delete with a malformed node",
        args: { issue: ISSUE, node: `dispatch://${kind}/no-id`, delete: true },
      },
      {
        tool,
        call: "edit with a malformed revision",
        args: { issue: ISSUE, node, revision: "not-a-revision", text: "Keep the rows." },
      },
      { tool, call: "edit with no change", args: { issue: ISSUE, node } },
    ];
  }),
  {
    tool: "dispatch_check",
    call: "create before merge without a negative control",
    args: { issue: ISSUE, serves: [requirementRef], text: "Keep the rows." },
  },
  {
    tool: "dispatch_ask",
    call: "artifact with no anchor",
    args: { issue: ISSUE, question: "Which way should the release go?", artifact: "spec" },
  },
  {
    tool: "dispatch_ask",
    call: "artifact beside another anchor artifact",
    args: {
      issue: ISSUE,
      question: "Which way should the release go?",
      artifact: "spec",
      anchor: { artifact: "plan.md", quote: "old wording" },
    },
  },
  {
    tool: "dispatch_edit_ask",
    call: "ask named through its document",
    args: { ask: documentItemRef, question: "Which way should the release go?" },
  },
  {
    tool: "dispatch_edit_ask",
    call: "ask that is not an ask reference",
    args: { ask: commentRef, question: "Which way should the release go?" },
  },
  {
    tool: "dispatch_resolve_ask",
    call: "ask that is not an ask reference",
    args: { ask: commentRef, kind: "retracted", reason: "A newer question supersedes this one." },
  },
  {
    tool: "dispatch_answer",
    call: "ask that is not an ask reference",
    args: { ask: commentRef, options: ["Ship"], edited_at: "null" },
  },
  {
    tool: "dispatch_answer",
    call: "ask that is no whole id",
    args: { ask: "01234567", options: ["Ship"], edited_at: "null" },
  },
  {
    tool: "dispatch_follow",
    call: "ask that is not an ask reference",
    args: { ask: commentRef },
  },
  {
    tool: "dispatch_follow",
    call: "both an ask and a comment",
    args: { ask: UUID, comment: OTHER_UUID },
  },
  {
    tool: "dispatch_follow",
    call: "neither an ask nor a comment",
    args: {},
  },
  {
    tool: "dispatch_unfollow",
    call: "comment that is not a comment reference",
    args: { comment: askRef },
  },
  {
    tool: "dispatch_unfollow",
    call: "both an ask and a comment",
    args: { ask: UUID, comment: OTHER_UUID },
  },
  {
    tool: "dispatch_unfollow",
    call: "neither an ask nor a comment",
    args: {},
  },
  {
    tool: "dispatch_followers",
    call: "comment that is not a comment reference",
    args: { comment: askRef },
  },
  {
    tool: "dispatch_followers",
    call: "both a comment and an issue",
    args: { comment: UUID, issue: ISSUE },
  },
  {
    tool: "dispatch_followers",
    call: "neither a comment nor an issue",
    args: {},
  },
  {
    tool: "dispatch_resolve_comment",
    call: "comment that is not a comment reference",
    args: { comment: askRef },
  },
  {
    tool: "dispatch_resolve_comment",
    call: "comment named at a document version",
    args: { comment: `dispatch://DSP/artifact/plan-md@v2/comment/${UUID}` },
  },
  {
    tool: "dispatch_reopen_comment",
    call: "comment that is not a comment reference",
    args: { comment: askRef },
  },
  {
    tool: "dispatch_accept_suggestion",
    call: "comment that is not a comment reference",
    args: { comment: askRef },
  },
  {
    tool: "dispatch_reject_suggestion",
    call: "comment that is not a comment reference",
    args: { comment: askRef },
  },
  {
    tool: "dispatch_comment",
    call: "quote with no artifact",
    args: { issue: ISSUE, body: "Looks good.", quote: "old wording" },
  },
  {
    tool: "dispatch_comment",
    call: "reply_to beside reply_to_ask",
    args: { issue: ISSUE, body: "Looks good.", reply_to: UUID, reply_to_ask: OTHER_UUID },
  },
  {
    tool: "dispatch_comment",
    call: "reply_to naming a block of an ask",
    args: { issue: ISSUE, body: "Looks good.", reply_to: `${askRef}#b-p-1` },
  },
  {
    tool: "dispatch_comment",
    call: "reply_to_ask naming a block of a comment",
    args: { issue: ISSUE, body: "Looks good.", reply_to_ask: `${commentRef}#b-p-1` },
  },
  {
    tool: "dispatch_comment",
    call: "artifact with no quote",
    args: { issue: ISSUE, body: "Looks good.", artifact: "spec" },
  },
  {
    tool: "dispatch_comment",
    call: "issue beside a ref on another issue",
    args: { issue: "DSP-2", ref: `dispatch://${ISSUE}`, body: "Looks good." },
  },
  {
    tool: "dispatch_comment",
    call: "version ref on a live document",
    args: { ref: versionRef, body: "Looks good.", quote: "old wording" },
  },
  {
    tool: "dispatch_message",
    call: "in_reply_to that is no message id",
    args: { issue: ISSUE, body: "Implementation started.", in_reply_to: "not-a-message" },
  },
  {
    tool: "dispatch_message",
    call: "in_reply_to naming a block of an ask",
    args: { issue: ISSUE, body: "Implementation started.", in_reply_to: `${askRef}#b-p-1` },
  },
  {
    tool: "dispatch_read",
    call: "message that is no message id",
    args: { message: "not-a-message" },
  },
  {
    tool: "dispatch_read",
    call: "events beside all_events",
    args: { issue: ISSUE, events: 5, all_events: true },
  },
  {
    tool: "dispatch_read",
    call: "events on a read that lists none",
    args: { ref: askRef, events: 5 },
  },
  {
    tool: "dispatch_read",
    call: "artifact beside a ref that names no document",
    args: { ref: askRef, artifact: "spec" },
  },
  {
    tool: "dispatch_read",
    call: "version ref on a summary read",
    args: { ref: versionRef },
  },
  {
    tool: "dispatch_read",
    call: "project beside an issue ref",
    args: { ref: `dispatch://${ISSUE}`, project: "CORE" },
  },
  {
    tool: "dispatch_suggest",
    call: "version ref on a live document",
    args: { ref: versionRef, quote: "old wording", replace_with: "new wording" },
  },
  {
    tool: "dispatch_doc_edit",
    call: "version ref on a live document",
    args: { ref: versionRef, ops: [{ op: "delete_column", block: "table-123", index: 1 }] },
  },
  {
    tool: "dispatch_doc_edit",
    call: "artifact beside a ref naming another document",
    args: {
      ref: `dispatch://${ISSUE}/artifact/spec`,
      artifact: "plan.md",
      ops: [{ op: "delete_column", block: "table-123", index: 1 }],
    },
  },
  {
    tool: "dispatch_doc_read",
    call: "blocks beside a version",
    args: { issue: ISSUE, blocks: true, version: 2 },
  },
  {
    tool: "dispatch_doc_read",
    call: "version beside a ref naming another version",
    args: { ref: versionRef, version: 3 },
  },
  {
    tool: "dispatch_issues",
    call: "all beside limit and offset",
    args: { project: "PROJ", all: true, limit: 50, offset: 100 },
  },
  {
    tool: "dispatch_pointer",
    call: "retarget with no from",
    args: { issue: ISSUE, node: LENS, kind: "has_kind", action: "retarget", to: "botec" },
  },
  {
    tool: "dispatch_pointer",
    call: "from beside an append",
    args: {
      issue: ISSUE,
      node: LENS,
      kind: "has_kind",
      action: "append",
      from: "trade-off",
      to: "botec",
    },
  },
];

function compare(left: RecordedRun, right: RecordedRun): number {
  const key = (run: RecordedRun) => `${run.tool}\u0000${run.call}`;
  return key(left) < key(right) ? -1 : key(left) > key(right) ? 1 : 0;
}

describe("the Dispatch command surface", () => {
  // If this test fails because it is brittle, delete it.
  test("records every spec command and every refusal it can give", async () => {
    const runs: RecordedRun[] = [];
    for (const spec of dispatchToolSpecs) {
      runs.push(await runCommand(spec.name, "valid", { ...spec.example }));
    }
    for (const refusal of refusals) {
      runs.push(await runCommand(refusal.tool, `refusal: ${refusal.call}`, refusal.args));
    }
    for (const variant of writeVariants.filter(
      ({ tool }) => tool === "dispatch_requirement" || tool === "dispatch_check"
    )) {
      const { args, tool } = variant;
      const operation =
        "delete" in args
          ? "delete"
          : "under" in args
            ? "move"
            : "serves" in args
              ? "set serves"
              : "text edit";
      runs.push(await runCommand(tool, operation, args));
    }
    for (const ref of [requirementRef, checkRef]) {
      const kind = ref === requirementRef ? "requirement" : "check";
      runs.push(
        await runCommand("dispatch_read", `read native ${kind} from a newline-terminated input`, {
          ref: `${ref}\n`,
        })
      );
    }
    runs.sort(compare);
    const record = { runs };
    const text = `${JSON.stringify(record, null, 2)}\n`;
    if (UPDATE) {
      writeFileSync(GOLDEN, text);
      return;
    }
    expect(text).toBe(readFileSync(GOLDEN, "utf8"));
  });

  // If this test fails because it is brittle, delete it.
  test("refuses each refusal run before any request, naming one problem", () => {
    const golden = JSON.parse(readFileSync(GOLDEN, "utf8")) as {
      runs: RecordedRun[];
    };
    const refused = golden.runs.filter((run) => run.call.startsWith("refusal: "));
    for (const run of refused) {
      expect(run.outcome, run.call).toBe("error");
      expect(run.requests, run.call).toEqual([]);
      expect(run.text[0], run.call).toEndWith("1 problem");
    }
  });

  test("the checked and live requirement operations preserve supported plan-task addresses", async () => {
    for (const task of [
      "block/DSP-9/spec#task-1",
      "dispatch://block/DSP-9/spec#task-1",
      "dispatch://DSP-9/spec#b-task-1",
      "dispatch://DSP-9/artifact/plan#b-task-1",
    ]) {
      const tool = "dispatch_requirement";
      const text = "Keep the rows.";
      const args = { issue: ISSUE, under: task, serves: [task], text };
      const expected = [
        { op: "create" as const, kind: "requirement", under: task, serves: [task], text },
      ];
      const checked = await checkDispatchCall({ tool, args, cwd: "/workspace", serverUrls: [] });
      expect(checked.problems, task).toEqual([]);
      expect(checked.conversation, task).toEqual(expected);
      const live = await runCommand(tool, "live plan-task alias", args);
      expect(live.outcome, task).toBe("result");
      expect(live.requests, task).toHaveLength(1);
      expect(live.requests[0]?.body, task).toMatchObject({ ops: expected });
    }
  });

  test("canonicalizes encoded source items while retaining the issue qualifier", async () => {
    for (const kind of ["ask", "comment", "message"]) {
      const source = `dispatch://DSP-9/${kind}/${UUID}`;
      const args = {
        issue: ISSUE,
        under: source.replace(`/${UUID}`, `/%30${UUID.slice(1)}`),
        text: "Keep rows.",
      };
      const expected = [
        { op: "create" as const, kind: "requirement", under: source, text: args.text },
      ];
      const tool = "dispatch_requirement";
      const checked = await checkDispatchCall({ tool, args, cwd: "/workspace", serverUrls: [] });
      expect(checked.problems).toEqual([]);
      expect(checked.conversation).toEqual(expected);
      const live = await runCommand(tool, `live encoded ${kind}`, args);
      expect(live.outcome).toBe("result");
      expect(live.requests).toHaveLength(1);
      expect(live.requests[0]?.body).toMatchObject({ ops: normalize(expected) });
    }
  });

  test("both command modes reject invalid choices and relationships before any request", async () => {
    const task = "dispatch://DSP-9/spec#b-task-1";
    const create = {
      issue: ISSUE,
      serves: [requirementRef],
      text: "Count the rows.",
      negative_control: "Add one.",
    };
    const variants = [
      ...["when", "surface", "subject", "procedure"].flatMap((field) =>
        ["", "invalid-choice"].flatMap((value) => [
          {
            tool: "dispatch_check",
            args: { ...create, [field]: value },
            problem: `--${field} must be one of`,
          },
          {
            tool: "dispatch_check",
            args: { issue: ISSUE, node: checkRef, [field]: value },
            problem: `--${field} must be one of`,
          },
        ])
      ),
      {
        tool: "dispatch_check",
        args: { ...create, under: task },
        problem: "--under must name a valid source",
      },
      {
        tool: "dispatch_requirement",
        args: {
          issue: ISSUE,
          under: task,
          serves: [task, "dispatch://DSP-9/artifact/spec#b-task-1"],
          text: "Keep rows.",
        },
        problem: "--serves must name at most 100 distinct requirements",
      },
      {
        tool: "dispatch_requirement",
        args: {
          issue: ISSUE,
          under: task,
          serves: [task, "dispatch://block/DSP-9/spec#task-1"],
          text: "Keep rows.",
        },
        problem: "--serves must name at most 100 distinct requirements",
      },
      {
        tool: "dispatch_check",
        args: { ...create, under: `dispatch://requirement/${OTHER_UUID}` },
        problem: "--serves must include the parent named by --under",
      },
    ];
    for (const { tool, args, problem } of variants) {
      const checked = await checkDispatchCall({ tool, args, cwd: "/workspace", serverUrls: [] });
      expect(checked.problems).toHaveLength(1);
      expect(checked.problems[0]).toStartWith(problem);
      const live = await runCommand(tool, "refusal before write", args);
      expect(live.outcome).toBe("error");
      expect(live.requests).toEqual([]);
      expect(live.text.some((line) => line.includes(problem))).toBe(true);
    }
  });
});
