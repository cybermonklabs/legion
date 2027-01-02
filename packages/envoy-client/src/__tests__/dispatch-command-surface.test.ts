import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { partsAskedIn } from "../../test/issue-answers";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { executeDispatchTool } from "../dispatch-execute";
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
  checksPageBody,
  commentBody,
  commentFollowersBody,
  coverageBody,
  deployBody,
  finishedIssueBody,
  handoffBody,
  ISSUE,
  issueBody,
  issueReadBody,
  issueResultsBody,
  messageBody,
  needsChangeBody,
  OTHER_UUID,
  planReviewBody,
  prioritiesBody,
  projectBody,
  reviewBody,
  SESSION,
  specSourceBody,
  stepsBody,
  UUID,
  versionBody,
} from "./dispatch-command-surface-responses";
import { fakeSearchPage } from "./fake-search-response";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const GOLDEN = path.resolve(import.meta.dir, "fixtures/command-surface.json");
const UPDATE = process.env["UPDATE_COMMAND_SURFACE"] === "1";

const MACHINE = "test-machine";
const MACHINE_BEFORE = process.env["ENVOY_MACHINE_ID"];
beforeAll(() => {
  process.env["ENVOY_MACHINE_ID"] = MACHINE;
});
afterAll(() => {
  if (MACHINE_BEFORE === undefined) delete process.env["ENVOY_MACHINE_ID"];
  else process.env["ENVOY_MACHINE_ID"] = MACHINE_BEFORE;
});

const config = { url: "http://dispatch.test", credential: bearerCredential("secret") };
const formDirectory = temporaryDirectories("command-surface");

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

function page(...items: readonly unknown[]): Response {
  return response({ items, total: items.length, limit: 200, offset: 0 });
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
    case "POST /api/v2/markdown-round-trips": {
      const sent = typeof body === "string" ? (JSON.parse(body) as { markdown?: unknown }) : {};
      return response({ markdown: typeof sent.markdown === "string" ? sent.markdown : "" });
    }
    case "POST /api/v2/issues":
      return response({ ...issueBody("DSP-216"), created: true }, 201);
    case "GET /api/v2/issues":
      if (query.get("status") === "todo") {
        return response({
          items: [{ key: "CORE-1", eligible: true, blocked_by: [], open_asks: 0 }],
          total: 1,
        });
      }
      return query.get("offset") === "250"
        ? response({ items: [issueBody()], total: 1, limit: 250, offset: 250 })
        : response({
            items: [{ ...issueBody(`${query.get("project") ?? "DSP"}-1`), open_asks: 0 }],
            total: 1,
          });
    case "POST /api/v2/delivery-rank":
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
    case "GET /api/v2/projects":
      return page({ key: "DSP", name: "Dispatch", created_at: AT });
    case "POST /api/v2/projects":
      return response({ key: "CORE", name: "Core", created_at: AT }, 201);
    case "POST /api/v2/priorities":
      return response({ id: "priority", title: "A priority" }, 201);
    case "GET /api/v2/priorities":
      return response(prioritiesBody());
    case "GET /api/v2/search-results":
      return response(fakeSearchPage([]));
    case "GET /api/v2/me":
      return response({ ...WHOAMI_NO_CUT, session: SESSION });
    case "GET /api/v2/agents/states":
      return page();
    case "POST /api/v2/deploys":
      return response(deployBody(), 201);
    case "GET /api/v2/deploys":
      return response({ items: [deployBody()], total: 1, limit: 200, offset: 0 });
    case "GET /api/v2/merge-bot/staging":
      return response({ stagings: [] });
    case "GET /api/internal/merge-bot/shadow":
      return response({
        groups: [],
        queue_reads: [],
        outcomes: [],
        runs: [],
        bot_runs: [],
        failures: [],
        diagnostics: [],
      });
    case "GET /api/v2/schema":
      return response(
        routeAnswer("GET /api/v2/schema", {
          limits: {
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
          },
        })
      );
    case "GET /api/v2/references":
      return response({ node: { kind: "issue", id: ISSUE }, items: [], total: 0 });
    case "GET /api/v2/me/inbox":
      return response({
        items: [],
        counts: { asks_waiting: 0, threads_unread: 0, needs_you: 0, by_type: {} },
        total: 0,
      });
    case "GET /api/v2/credential-requests":
      return page();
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
    segments[1] === "v2" &&
    segments[2] === "issues" &&
    rest === "" &&
    method === "PATCH" &&
    "milestones" in JSON.parse(String(body))
  ) {
    const milestone = {
      id: "first-eval",
      name: "First evaluation available",
      order: 0,
      tasks: [],
      missing_tasks: [],
      done_at: null,
      due_date: null,
      due_date_by: null,
      due_date_set_at: null,
      expected_at: "2030-04-05T12:00:00Z",
      expected_first_at: "2030-04-05T12:00:00Z",
      expected_set_at: AT,
      expected_set_by: actor,
      updated_at: AT,
      updated_by: actor,
    };
    return response({
      key: ISSUE,
      milestones: [milestone],
      milestones_change: { [milestone.id]: { ...milestone, created: true } },
    });
  }
  if (segments[2] === "results" && rest === "state") {
    return response({ id: UUID, retracted: { reason: "Superseded.", created_at: AT, actor } });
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
    if (segments[1] === "v2" && rest === "messages" && method === "POST") {
      return response(
        { ...messageBody(), issue_key: null, deliveries: [{ delivery: "aside", state: "sent" }] },
        201
      );
    }
  }
  if (segments[1] === "v2" && segments[2] === "issues" && rest === "check-in/report-form") {
    return response({
      check_in_id: OTHER_UUID,
      title: "A title",
      person: "alice",
      session_id: SESSION,
      state: "active",
      issue_open: true,
      due_at: AT,
      report_id: null,
      tasks: [
        {
          task: "t1",
          name: "The first task",
          state_from: {
            role: "implement",
            attempt: 1,
            started_at: AT,
            ended_at: null,
            result: null,
            session_id: SESSION,
            agent: "legion-implementer",
          },
        },
      ],
      thread_url: `dispatch://${segments[3]}/comment/${OTHER_UUID}`,
      questions: [
        {
          id: OTHER_UUID,
          url: `dispatch://${segments[3]}/comment/${OTHER_UUID}`,
          text: "Does the first task ship today?",
        },
      ],
    });
  }
  if (
    segments[1] === "v2" &&
    segments[2] === "issues" &&
    rest === "check-in/reports" &&
    method === "POST"
  ) {
    const sent = JSON.parse(String(body)) as { check_in_id: string; fields: unknown };
    return response(
      {
        ...commentBody(),
        reply_to: OTHER_UUID,
        check_in_report: { check_in_id: sent.check_in_id, due_at: AT, fields: sent.fields },
        advice: { check_in_report: [] },
      },
      201
    );
  }
  if (
    segments[1] === "v2" &&
    segments[2] === "issues" &&
    rest === "node-operations" &&
    method === "POST"
  ) {
    const sent = JSON.parse(String(body)) as {
      ops: { op: string; kind?: string; node?: string }[];
    };
    return response({
      nodes: sent.ops.map((operation, index) => ({
        address: operation.node ?? `dispatch://${operation.kind}/${UUID}`,
        state: operation.op === "delete" ? "gone" : "proposed",
        revision: String(41 + index),
      })),
    });
  }
  if (segments[2] === "issues" && segments.length >= 4) {
    if (segments[1] === "v2" && rest === "parent-approvals" && method === "POST") {
      return response(
        { reviews: [{ id: "parent-review", version: 2, artifact_id: artifactBody().id }] },
        201
      );
    }
    if (rest === "" && method === "PATCH") {
      const sent: {
        status?: string;
        include_children?: true;
        unlink_children?: true;
        needs_add?: string[];
        needs_remove?: string[];
      } = typeof body === "string" ? JSON.parse(body) : {};
      if (sent.include_children === true || sent.unlink_children === true) {
        return response({
          changed: [{ key: segments[3], status: sent.status, parent: null }],
          issue: { ...issueBody(segments[3]), status: sent.status },
        });
      }
      if (sent.needs_add !== undefined || sent.needs_remove !== undefined) {
        return response(needsChangeBody(segments[3] ?? ISSUE, sent));
      }
    }
    if (rest === "" && method === "PATCH") return response(issueBody(segments[3]));
    if (segments[1] === "v2" && rest === "" && method === "GET") {
      return response(issueReadBody(segments[3], partsAskedIn(query)));
    }
    if (rest === "claim") {
      return response({
        ...issueBody(segments[3]),
        claim: { actor, at: AT },
        legion_managed_status: false,
      });
    }
    if (segments[1] === "v2" && rest === "events") return page();
    if (rest === "asks" && query.has("dry_run")) return response({ id: UUID, outcome: "passed" });
    if (rest === "asks" && method === "POST") return response(askBody(), 201);
    if (rest === "asks") return response([]);
    if (segments[1] === "v2" && rest === "comments" && method === "POST") {
      return response(commentBody(), 201);
    }
    if (rest === "comments") return response([]);
    if (segments[1] === "v2" && rest === "messages" && method === "POST") {
      return response(messageBody(), 201);
    }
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
    if (rest === "reference-summary") {
      const none = { deliberate: [], mentions: { items: [], total: 0, limit: 50, offset: 0 } };
      return response({ links: none, linked_from: none });
    }
    if (rest === "results" && method === "POST") return response(checkResultRecordedBody(), 201);
    if (rest === "checks") return response(checksPageBody(issueResultsBody()));
    if (rest === "coverage") return response(coverageBody());
    if (rest === "handoffs" && method === "POST") return response(handoffBody(), 201);
    if (rest === "handoffs" && query.has("phase")) {
      return response({ items: [handoffBody()], total: 1, limit: 1, offset: 0 });
    }
    if (rest === "handoffs") return response({ items: [], total: 0, limit: 200, offset: 0 });
    if (rest === "step-tasks") {
      const items = stepsBody().tasks;
      return response({ items, limit: 200, offset: 0, total: items.length });
    }
  }
  if (segments[2] === "artifacts" && segments.length >= 4) {
    if (segments[1] === "v2" && rest === "" && method === "GET")
      return response({ ...artifactBody("spec.md"), blocks: [] });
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
    if (rest === "reviews" && method === "POST") return response(reviewBody(), 201);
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
    if (segments[1] === "v2" && rest === "events") return page();
    if (rest === "comments" || rest === "asks") return response([]);
  }
  if (segments[2] === "asks" && segments.length >= 4) {
    if (rest === "") return response(method === "GET" ? askReadBody() : askBody());
    if (rest === "state") {
      const { state } = JSON.parse(String(body)) as { state: string };
      return response(
        state === "answered"
          ? {
              ...askBody(),
              state,
              answer: { user: "alice@example.com", selected: ["Ship"], text: null, at: AT },
            }
          : {
              ...askBody(),
              state: "resolved",
              resolution: { kind: state, reason: "A newer question supersedes this one.", actor },
            }
      );
    }
    if (rest.startsWith("followers")) {
      return method === "PUT"
        ? response({ session_id: SESSION, since: AT })
        : new Response(null, { status: 204 });
    }
  }
  if (segments[2] === "comments" && segments.length >= 4) {
    if (rest === "") return response(commentBody());
    if (rest === "state" && method === "PUT") {
      const { state } = JSON.parse(String(body)) as { state: string };
      const accepted = {
        lost: false,
        sentence: "The deploy runs on Monday.",
        before_version: { number: 2, exact: true },
      };
      return response({ ...commentBody(), ...(state === "accepted" ? accepted : {}) });
    }
    if (rest === "followers" && method === "GET") return response(commentFollowersBody());
    if (rest.startsWith("followers")) {
      return method === "PUT"
        ? response({ session_id: SESSION, how: "explicit" })
        : new Response(null, { status: 204 });
    }
  }
  if (segments[2] === "messages" && segments.length >= 4) {
    if (rest === "reply" && method === "POST") {
      const sent = JSON.parse(String(body)) as { body: string };
      return response(
        { ...messageBody(), issue_key: null, in_reply_to: UUID, body: sent.body },
        201
      );
    }
    if (rest === "") {
      return response(method === "GET" ? { message: messageBody(), replies: [] } : messageBody());
    }
  }
  if (segments[2] === "projects" && segments.length >= 4) {
    if (segments[1] === "v2" && rest === "artifacts" && method === "GET") {
      return response({ items: [], limit: 200, offset: 0, total: 0 });
    }
    if (rest === "artifacts/guide") return response(projectDocumentBody(segments[3]));
    if (rest === "artifacts" && method === "POST")
      return response(
        { artifact: projectDocumentBody(segments[3], "new-guide.md"), version: versionBody() },
        201
      );
    if (rest === "spec-check-results" && method === "POST")
      return response(
        { id: UUID, seq: 1, attestation: { predicate: { check: "ci/one", verdict: "pass" } } },
        201
      );
    if (rest === "related-searches") {
      return response({ outcome: "none", search: "meaning_and_keywords", related: [] });
    }
    if (rest === "legion/daemon")
      return response({ project: segments[3], state_url: "https://daemon.internal.example" });
    if (segments[1] === "v2" && rest === "architecture-sources") return page(architectureSource());
    if (segments[1] === "v2" && rest === "spec-sources")
      return page(specSourceBody(segments[3], "acme/app", "main"));
    if (segments[1] === "v2" && rest === "architecture-syncs" && method === "POST")
      return page(architectureSource());
    if (rest.startsWith("architecture-sources/") && method === "DELETE")
      return new Response(null, { status: 204 });
    if (rest.startsWith("architecture-sources/")) return response(architectureSource());
    if (segments[1] === "v2" && rest.startsWith("spec-sources/") && method === "PUT") {
      const sent = typeof body === "string" ? (JSON.parse(body) as { branch?: unknown }) : {};
      return response(
        specSourceBody(
          segments[3],
          segments.slice(5).join("/"),
          typeof sent.branch === "string" ? sent.branch : ""
        )
      );
    }
    if (segments[1] === "v2" && rest.startsWith("spec-sources/") && method === "DELETE")
      return new Response(null, { status: 204 });
    if (rest === "artifacts") return response([]);
    if (segments[1] === "v2" && rest === "plans") return page(finishedIssueBody());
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
  "dispatch_milestone",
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
  "dispatch_check_in",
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
  "dispatch_requirement",
  "dispatch_check",
  "dispatch_api",
] as const;

const requirementRef = `dispatch://requirement/${UUID}`;
const checkRef = `dispatch://check/${OTHER_UUID}`;
const askSource = `dispatch://${ISSUE}/ask/${UUID}`;

const conversationEdits = [
  {
    tool: "dispatch_requirement",
    args: { issue: ISSUE, node: requirementRef, revision: "41", text: "Keep each row." },
  },
  { tool: "dispatch_requirement", args: { issue: ISSUE, node: requirementRef, under: askSource } },
  { tool: "dispatch_requirement", args: { issue: ISSUE, node: requirementRef, delete: true } },
  {
    tool: "dispatch_check",
    args: {
      issue: ISSUE,
      node: checkRef,
      revision: "41",
      serves: [requirementRef],
      under: requirementRef,
      when: "after_merge",
      text: "Count the rows after the merge.",
    },
  },
  { tool: "dispatch_check", args: { issue: ISSUE, node: checkRef, delete: true } },
];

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
  {
    tool: "dispatch_check_in",
    args: {
      issue: ISSUE,
      form: `# Check-in for ${ISSUE}\n# Due at: ${AT}\nOverall: On time.\nFinished: nothing\nDoing: The tests.\nBlocked: nothing\nFrom you: nothing\nTask t1: Its tests pass.\n`,
    },
  },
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
  {
    tool: "dispatch_review",
    args: { project: "DSP", artifact: "guide", version: 2, verdict: "approved" },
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
  {
    tool: "dispatch_api",
    args: {
      path: "/api/v2/priorities",
      method: "POST",
      body: JSON.stringify({ title: "A priority" }),
    },
  },
  ...conversationEdits,
];

// If this test fails because it is brittle, delete it.
test("every write reports recipients", async () => {
  const recorded = new Set<string>();
  const calls = [
    ...dispatchToolSpecs.map((spec) => ({ tool: spec.name, args: { ...spec.example } })),
    ...writeVariants,
  ];
  for (const call of calls) {
    for (const known of [true, false, undefined]) {
      let storesWork = false;
      const fetchImpl = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        const target = new URL(String(url));
        const pathname = target.pathname;
        const answer = answerFor(method, pathname, init?.body, target.searchParams);
        const records =
          method !== "GET" &&
          !pathname.includes("/markdown-") &&
          !pathname.endsWith("/related-searches") &&
          !pathname.endsWith("/delivery-rank") &&
          !pathname.endsWith("/dry-run");
        if (!records) return answer;
        storesWork = true;
        recorded.add(call.tool);
        if (known === undefined) return answer;
        const recipients = { known, items: [], event_ids: [] };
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
        env: { TMPDIR: formDirectory() },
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
  const temporary = formDirectory();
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
    env: { TMPDIR: temporary },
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
    text: run.text
      .replaceAll(temporary, "$TMPDIR")
      .replace(/dispatch-check-in-\w{6}/g, "dispatch-check-in-XXXXXX")
      .split("\n"),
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
  {
    tool: "dispatch_requirement",
    call: "create with no source",
    args: { issue: ISSUE, text: "Keep each row." },
  },
  {
    tool: "dispatch_requirement",
    call: "source that is no exchange of the issue",
    args: { issue: ISSUE, under: `dispatch://${ISSUE}/spec#b-r1`, text: "Keep each row." },
  },
  {
    tool: "dispatch_requirement",
    call: "revision with no node",
    args: { issue: ISSUE, under: askSource, text: "Keep each row.", revision: "41" },
  },
  {
    tool: "dispatch_requirement",
    call: "node that is a check",
    args: { issue: ISSUE, node: checkRef, text: "Keep each row." },
  },
  {
    tool: "dispatch_requirement",
    call: "node with no edit",
    args: { issue: ISSUE, node: requirementRef },
  },
  {
    tool: "dispatch_requirement",
    call: "delete beside an edit",
    args: { issue: ISSUE, node: requirementRef, delete: true, text: "Keep each row." },
  },
  {
    tool: "dispatch_check",
    call: "before_merge with no negative control",
    args: { issue: ISSUE, serves: [requirementRef], text: "Count the rows." },
  },
  {
    tool: "dispatch_check",
    call: "create with no served requirement",
    args: {
      issue: ISSUE,
      under: askSource,
      text: "Count the rows.",
      negative_control: "Drop one.",
    },
  },
  {
    tool: "dispatch_check",
    call: "served address that is no requirement",
    args: {
      issue: ISSUE,
      serves: [checkRef],
      text: "Count the rows.",
      negative_control: "Drop one.",
    },
  },
  {
    tool: "dispatch_check",
    call: "under a requirement it does not serve",
    args: {
      issue: ISSUE,
      serves: [requirementRef],
      under: `dispatch://requirement/${OTHER_UUID}`,
      text: "Count the rows.",
      negative_control: "Drop one.",
    },
  },
  {
    tool: "dispatch_check",
    call: "a requirement served twice",
    args: {
      issue: ISSUE,
      serves: [requirementRef, requirementRef],
      text: "Count the rows.",
      negative_control: "Drop one.",
    },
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
    tool: "dispatch_comment",
    call: "reply_to that is no whole id, and no issue",
    args: { reply_to: "01234567", body: "Looks good." },
  },
  {
    tool: "dispatch_comment",
    call: "whole reply_to beside a document's quote, and no issue",
    args: { reply_to: UUID, body: "Looks good.", artifact: "spec", quote: "old wording" },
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
    call: "comment that is no whole comment id",
    args: { comment: "01234567" },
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
    tool: "dispatch_review",
    call: "project with no artifact",
    args: { project: "CORE", version: 2, verdict: "approved" },
  },
  {
    tool: "dispatch_issues",
    call: "all beside limit and offset",
    args: { project: "PROJ", all: true, limit: 50, offset: 100 },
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
    for (const edit of conversationEdits) {
      const changes = Object.keys(edit.args).filter((name) => name !== "issue" && name !== "node");
      runs.push(await runCommand(edit.tool, `edit: ${changes.join(" ")}`, edit.args));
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
});
