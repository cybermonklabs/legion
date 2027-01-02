import { beforeEach, describe, expect, test } from "bun:test";
import type {
  DecisionBlockCheck,
  DocumentWriteAdvice,
  MovedApprovalRequest,
  RelatedCheckInput,
  SearchAsk,
  Suggestions,
  SupersededApprovalGate,
  WriteAdvice,
  WriteSuggestion,
} from "@legion/contracts";
import { SESSION_WRITES_SINCE_HUMAN_MAX } from "@legion/contracts";
import { holdDeadlines } from "@legion/test-fixtures/held-deadlines";
import { until } from "@legion/test-fixtures/wait";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { executeDispatchTool, resetAdviceMemory } from "../dispatch-execute";

type AdviceFixture = WriteAdvice | DocumentWriteAdvice;

const decisionSupportLine =
  "Before asking a person, run skill://dispatch-decision-support; post none of its list, nor a summary, in an ask, reply, comment, message or document.";

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};
const issueSuffix =
  "(not subscribed to DSP-42; envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.> for every event on it)";

function response(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function repoExec(): ExecFn {
  return async (file, args) => {
    if (file === "jj" && args.join(" ") === "git remote list") {
      return { stdout: "origin https://github.com/owner/repo.git\n" };
    }
    throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
  };
}

function withAdvice<T extends Record<string, unknown>>(
  body: T,
  advice: AdviceFixture | undefined
): T & { advice?: AdviceFixture } {
  return advice === undefined ? body : { ...body, advice };
}

interface ChainIssue {
  project: string;
  labels: string[];
  parent: string | null;
}

function textRead(target: URL, method: string): Response | undefined {
  return method === "GET" && /^\/api\/v1\/artifacts\/[^/]+\/text$/.test(target.pathname)
    ? response({ markdown: "", version: 1, token: "sha256:live" })
    : undefined;
}

const earlierAnswers: Record<
  string,
  { user: string; selected: string[]; text: string; at: string }
> = {
  a3: { user: "sami", selected: [], text: "Retry twice, then stop.", at: "2026-09-03T00:00:00Z" },
  a5: {
    user: "alice",
    selected: ["Exponential", "Capped"],
    text: "Back off.\nCap at an hour.",
    at: "2026-09-05T00:00:00Z",
  },
  a7: { user: "sami", selected: [], text: "Page the owner.", at: "2026-09-07T00:00:00Z" },
  a9: { user: "sami", selected: [], text: "Back off exponentially.", at: "2026-09-09T00:00:00Z" },
};

interface RelatedStandIn {
  readonly asked: RelatedCheckInput[];
  readonly answer: (
    body: RelatedCheckInput,
    signal: AbortSignal | undefined
  ) => Response | Promise<Response>;
  readonly onWritten?: (line: string) => void;
}

async function executeWrite(
  tool: string,
  args: Record<string, unknown>,
  advice?: AdviceFixture,
  requestPaths?: string[],
  chain: Record<string, ChainIssue | "refused"> = {},
  check?: RelatedStandIn
) {
  const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const target = new URL(String(url));
    requestPaths?.push(target.pathname);
    const method = init?.method ?? "GET";
    const body = init?.body === undefined ? {} : JSON.parse(String(init.body));
    if (
      check !== undefined &&
      `${target.pathname}${target.search}` ===
        "/api/v2/projects/DSP/related-searches?include=other_projects" &&
      method === "POST"
    ) {
      check.asked.push(body);
      return check.answer(body, init?.signal ?? undefined);
    }
    const text = textRead(target, method);
    if (text !== undefined) return text;

    const issueRead =
      method === "GET" ? /^\/api\/v2\/issues\/([^/]+)$/.exec(target.pathname)?.[1] : undefined;
    const chained = issueRead === undefined ? undefined : chain[issueRead];
    if (chained === "refused") {
      return response({ code: "FORBIDDEN", message: "not this credential's project" }, 403);
    }
    if (chained !== undefined) {
      return response({
        key: issueRead,
        title: "Chained issue",
        status: "in_progress",
        route: null,
        external_links: [],
        ...chained,
      });
    }

    if (target.pathname === "/api/v2/issues" && method === "POST") {
      return response(
        withAdvice(
          {
            key: "DSP-42",
            title: "Created issue",
            project: "DSP",
            components: {
              mode: "inherit",
              ids: [],
              unknown: [],
              reason: null,
              inherited_from: null,
            },
          },
          advice
        ),
        201
      );
    }
    if (target.pathname === "/api/v2/projects/DSP/architecture-sources" && method === "GET") {
      return response({ items: [], total: 0, limit: 200, offset: 0 });
    }
    if (target.pathname === "/api/v1/issues/DSP-42/artifacts" && method === "GET") {
      return response([]);
    }
    if (target.pathname === "/api/v2/markdown-round-trips" && method === "POST") {
      return response({ markdown: body.markdown });
    }
    if (target.pathname === "/api/v2/issues/DSP-42/artifacts" && method === "POST") {
      return response(
        withAdvice(
          {
            artifact: {
              id: "artifact-42",
              issue_key: "DSP-42",
              project: "DSP",
              name: String(body.name),
              slug: body.name === "verification.md" ? "verification-md" : "spec",
              kind: "doc",
              primary: body.name === "spec.md",
              ...(body.name === "verification.md" ? { role: "verification" } : {}),
            },
            version: { number: 1 },
          },
          advice
        )
      );
    }
    if (target.pathname === "/api/v2/issues/DSP-42/messages" && method === "POST") {
      return response(withAdvice({ id: "message-1", issue_key: "DSP-42" }, advice));
    }
    if (target.pathname === "/api/v1/issues/DSP-42/comments" && method === "POST") {
      return response(
        withAdvice(
          {
            id: "comment-1",
            issue_key: "DSP-42",
            ask_id: body.ask_id ?? null,
            reply_to: null,
            turn: body.ask_id === undefined ? null : "human",
            ask_waiting_on: body.ask_id === undefined ? undefined : "human",
          },
          advice
        )
      );
    }
    if (target.pathname === "/api/v2/projects/DSP/artifacts" && method === "POST") {
      return response(
        withAdvice(
          {
            artifact: {
              id: "artifact-42",
              issue_key: null,
              project: "DSP",
              name: String(body.name),
              slug: "spec",
              primary: body.name === "spec.md",
            },
            version: { number: 1 },
          },
          advice
        )
      );
    }
    if (target.pathname === "/api/v2/projects/DSP/artifacts" && method === "GET")
      return response({ items: [], limit: 200, offset: 0, total: 0 });
    if (target.pathname === "/api/v1/projects/DSP/artifacts/spec" && method === "GET") {
      return response({
        id: "artifact-42",
        issue_key: null,
        project: "DSP",
        ref_key: "DSP/spec",
        slug: "spec",
        name: "spec.md",
        kind: "doc",
        primary: true,
        created_by: { kind: "session", id: "session-1" },
        created_at: "2026-09-20T00:00:00Z",
        versions: [],
      });
    }
    if (target.pathname === "/api/v2/artifacts/artifact-42/comments" && method === "POST") {
      return response(
        withAdvice(
          {
            id: "comment-1",
            issue_key: null,
            ask_id: body.ask_id ?? null,
            reply_to: null,
            turn: body.ask_id === undefined ? null : "human",
          },
          advice
        )
      );
    }
    if (target.searchParams.has("dry_run")) {
      return response({ id: body.comparison, outcome: "passed" });
    }
    if (target.pathname === "/api/v2/issues/DSP-42/asks" && method === "POST") {
      return response(
        withAdvice(
          {
            id: "ask-new",
            issue_key: "DSP-42",
            question: body.question,
            urgency: body.urgency ?? "med",
          },
          advice
        )
      );
    }
    if (target.pathname === "/api/v2/artifacts/artifact-42/asks" && method === "POST") {
      return response(
        withAdvice(
          {
            id: "ask-new",
            issue_key: null,
            artifact_id: "artifact-42",
            question: body.question,
            urgency: body.urgency ?? "med",
          },
          advice
        )
      );
    }
    if (target.pathname === "/api/v2/issues/DSP-42" && method === "GET") {
      return response({
        key: "DSP-42",
        title: "Original title",
        status: "in_progress",
        labels: [],
        route: null,
        parent: null,
        external_links: [],
        primary_artifact_id: "artifact-42",
        artifacts: [
          {
            id: "artifact-42",
            issue_key: "DSP-42",
            project: "DSP",
            name: "spec.md",
            slug: "spec",
            primary: true,
          },
        ],
      });
    }
    if (target.pathname === "/api/v2/artifacts/artifact-42/edits" && method === "POST") {
      return response(withAdvice({ applied: 1, version: null, token: "sha256:edited" }, advice));
    }
    if (target.pathname === "/api/v2/issues/DSP-42" && method === "PATCH") {
      return response(
        withAdvice(
          {
            key: "DSP-42",
            title: body.title ?? "Original title",
            status: body.status ?? "in_progress",
            labels: [],
            route: null,
            parent: null,
            external_links: [],
          },
          advice
        )
      );
    }
    const askRead =
      method === "GET" ? /^\/api\/v1\/asks\/([^/]+)$/.exec(target.pathname)?.[1] : undefined;
    if (askRead !== undefined) {
      const answer = earlierAnswers[askRead];
      if (answer === undefined) {
        return response({ code: "FORBIDDEN", message: "not this credential's project" }, 403);
      }
      return response({
        ask: {
          id: askRead,
          issue_key: "OPS-9",
          question: "Should webhook deliveries back off?",
          state: "answered",
          urgency: "med",
          kind: "ask",
          answer,
          multiple: false,
          options: null,
          revision: 1,
          referenced_by_count: 0,
          created_at: "2026-09-01T00:00:00Z",
          author: { kind: "session", id: "session-1" },
        },
        replies: [],
        edits: [],
        answers: [answer],
        followers: [],
        claimant: null,
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
      });
    }
    throw new Error(`unexpected request: ${method} ${target.pathname}`);
  };

  return executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config,
    env: {},
    exec: repoExec(),
    fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
    subscriptions: async () => [],
    ...(check?.onWritten === undefined ? {} : { onWritten: check.onWritten }),
  });
}

function advice(overrides: Partial<WriteAdvice> = {}): WriteAdvice {
  return {
    decision_blocks: 0,
    decision_blocks_added: 0,
    issue_status: "in_progress",
    session_writes_since_human: 0,
    your_open_asks: [],
    ...overrides,
  };
}

beforeEach(() => resetAdviceMemory());

describe("Dispatch write advice", () => {
  const zeroBlocks =
    "This spec holds no ask blocks. A person does not watch your chat. They see that you need them only through an open ask or a spec that waits for their approval. If the design needs a person's choice, add an ask block. If it does not, request approval with `dispatch request-approval`.";

  test.each([
    ["dispatch_issue", { project: "DSP", title: "Created issue", spec: "# Spec\n" }],
    ["dispatch_artifact", { issue: "DSP-42", name: "spec.md", content: "# Spec\n" }],
  ])("%s renders the decision-block pointer for a primary spec", async (tool, args) => {
    const rawAdvice = advice({ decision_blocks: 0 });
    const result = await executeWrite(tool, args, rawAdvice);

    expect(result.text).toEndWith(zeroBlocks);
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  test("renders only decision-block advice for a project document", async () => {
    const rawAdvice: DocumentWriteAdvice = { decision_blocks: 0, decision_blocks_added: 0 };
    const result = await executeWrite(
      "dispatch_artifact",
      { project: "DSP", name: "spec.md", content: "# Spec\n" },
      rawAdvice
    );

    expect(result.text).toEndWith(zeroBlocks);
    expect(result.text).not.toContain("messages on DSP");
    expect(result.text).not.toContain("still in triage");
    expect(result.text).not.toContain("still have an open ask");
    expect(result.details["advice"]).toEqual(rawAdvice);
  });
  test.each([
    [
      "a populated issue spec",
      "dispatch_issue",
      { project: "DSP", title: "Created issue", spec: "# Spec\n" },
      advice({ decision_blocks: 1 }),
    ],
    [
      "a non-primary artifact",
      "dispatch_artifact",
      { issue: "DSP-42", name: "notes.md", content: "# Notes\n" },
      advice({ decision_blocks: 0 }),
    ],
  ])("does not render decision-block advice for %s", async (_case, tool, args, rawAdvice) => {
    const result = await executeWrite(tool, args, rawAdvice);

    expect(result.text).not.toContain("holds no ask blocks");
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    [
      "a primary spec",
      "dispatch_issue",
      { project: "DSP", title: "Created issue", spec: "# Spec\n" },
      true,
    ],
    [
      "a non-primary artifact",
      "dispatch_artifact",
      { issue: "DSP-42", name: "notes.md", content: "# Notes\n" },
      false,
    ],
  ])("names typed-block openings stored as text in %s", async (_case, tool, args, primary) => {
    const rawAdvice = advice({
      decision_blocks: 0,
      unparsed_openers: {
        count: 4,
        examples: ['Intro 27::::ask{urgency="med"}', '…unmeasured. 57::::ask{urgency="low"}'],
      },
    });
    const result = await executeWrite(tool, args, rawAdvice);

    const openers =
      '4 typed-block openings in this document are text, not blocks: "Intro 27::::ask{urgency=\\"med\\"}", "…unmeasured. 57::::ask{urgency=\\"low\\"}". An opening like `:::ask{…}` makes a block only as a line of its own, also after a list, quote or footnote marker, so as text it asks nobody. Mentioning the syntax on purpose? Put it in code. Run `dispatch doc-edit --help` for how to write one.';
    expect(result.text).toContain(openers);
    if (primary) {
      expect(result.text).toEndWith(`${openers}\n${zeroBlocks}`);
    } else {
      expect(result.text).toEndWith(openers);
    }
    expect(result.details["advice"]).toEqual(rawAdvice);
  });
  test("handles decision-only advice on a project-document ask reply", async () => {
    const ask = "01234567-0000-4000-8000-000000000042";
    const rawAdvice: DocumentWriteAdvice = { decision_blocks: 0, decision_blocks_added: 0 };
    const result = await executeWrite(
      "dispatch_comment",
      {
        project: "DSP",
        artifact: "spec",
        body: "Use JSON.",
        reply_to_ask: ask,
      },
      rawAdvice
    );

    expect(result.text).toContain(`Replied on ask ${ask}`);
    expect(result.text).not.toContain("messages on DSP");
    expect(result.text).not.toContain("still in triage");
    expect(result.text).not.toContain("still have an open ask");
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    ["dispatch_message", { issue: "DSP-42", body: "Progress" }],
    ["dispatch_comment", { issue: "DSP-42", body: "Progress" }],
    ["dispatch_ask", { issue: "DSP-42", question: "What should we do?" }],
  ])("%s renders the cadence pointer after three session writes", async (tool, args) => {
    const rawAdvice = advice({ session_writes_since_human: 3 });
    const result = await executeWrite(tool, args, rawAdvice);

    expect(result.text).toEndWith(
      "Posted. You've sent 3 messages on DSP-42 with no human response. Progress ledger or scratchpad? If so, stop. See the `using-dispatch` skill."
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  // If this test fails because it is brittle, delete it.
  test("escalates the cadence wording at six writes", async () => {
    const rawAdvice = advice({ session_writes_since_human: 6 });
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      rawAdvice
    );

    expect(result.text).toEndWith(
      "Posted. You've sent 6 messages on DSP-42 with no human response. Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back. See the `using-dispatch` skill."
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  test.each([
    [SESSION_WRITES_SINCE_HUMAN_MAX - 1, `${SESSION_WRITES_SINCE_HUMAN_MAX - 1} messages`],
    [SESSION_WRITES_SINCE_HUMAN_MAX, `${SESSION_WRITES_SINCE_HUMAN_MAX} or more messages`],
    [SESSION_WRITES_SINCE_HUMAN_MAX + 918, `${SESSION_WRITES_SINCE_HUMAN_MAX + 918} messages`],
  ])("says how many writes at %i as Dispatch counted them", async (count, sent) => {
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      advice({ session_writes_since_human: count })
    );

    expect(result.text).toEndWith(
      `Posted. You've sent ${sent} on DSP-42 with no human response. Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back. See the \`using-dispatch\` skill.`
    );
  });

  const legionChain: Record<string, ChainIssue> = {
    "DSP-42": { project: "DSP", labels: [], parent: "DSP-7" },
    "DSP-7": { project: "DSP", labels: ["Legion"], parent: null },
  };
  const cadenceTools = [
    ["dispatch_message", { issue: "DSP-42", body: "Progress" }],
    ["dispatch_comment", { issue: "DSP-42", body: "Progress" }],
    ["dispatch_ask", { issue: "DSP-42", question: "What should we do?" }],
  ] as const;

  test.each(cadenceTools)(
    "%s prints no cadence line at six writes on an issue Legion runs",
    async (tool, args) => {
      const rawAdvice = advice({ session_writes_since_human: 6 });
      const result = await executeWrite(tool, args, rawAdvice, undefined, legionChain);

      expect(result.text).not.toContain("no human response");
      expect(result.details["advice"]).toEqual(rawAdvice);
    }
  );

  test.each(cadenceTools)(
    "%s still prints the cadence line at six writes on an issue Legion does not run",
    async (tool, args) => {
      const result = await executeWrite(
        tool,
        args,
        advice({ session_writes_since_human: 6 }),
        undefined,
        {
          "DSP-42": { project: "DSP", labels: ["bug"], parent: "DSP-7" },
          "DSP-7": { project: "DSP", labels: ["legion-ops"], parent: null },
        }
      );

      expect(result.text).toContain(
        "Posted. You've sent 6 messages on DSP-42 with no human response."
      );
    }
  );

  test("prints the cadence line when the legion label is on a parent in another project", async () => {
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      advice({ session_writes_since_human: 6 }),
      undefined,
      {
        "DSP-42": { project: "DSP", labels: [], parent: "OPS-3" },
        "OPS-3": { project: "OPS", labels: ["legion"], parent: null },
      }
    );

    expect(result.text).toContain("no human response");
  });

  test("prints the cadence line when the read of an issue above is refused", async () => {
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      advice({ session_writes_since_human: 6 }),
      undefined,
      { "DSP-42": { project: "DSP", labels: [], parent: "DSP-7" }, "DSP-7": "refused" }
    );

    expect(result.text).toStartWith("Posted message message-1");
    expect(result.text).toContain("no human response");
  });

  test("reads no issue for a post that prints no cadence line", async () => {
    const requestPaths: string[] = [];
    await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      advice({ session_writes_since_human: 2 }),
      requestPaths,
      legionChain
    );

    expect(requestPaths).not.toContain("/api/v2/issues/DSP-42");
  });

  test("takes Dispatch's legion_managed_status in place of reading the chain", async () => {
    const requestPaths: string[] = [];
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      advice({
        issue_status: "triage",
        legion_managed_status: true,
        session_writes_since_human: 6,
      }),
      requestPaths
    );

    expect(result.text).not.toContain("no human response");
    expect(requestPaths).not.toContain("/api/v2/issues/DSP-42");
  });

  test("renders the triage pointer once per issue per process", async () => {
    const rawAdvice = advice({ issue_status: "triage" });
    const first = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "First" },
      rawAdvice
    );
    const second = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Second" },
      rawAdvice
    );
    const line =
      "DSP-42 is still in triage — nobody can see its development status. See the `using-dispatch` skill.";

    expect(first.text).toEndWith(line);
    expect(second.text).toBe(
      `Posted message message-1 (dispatch://DSP-42/message/message-1) ${issueSuffix}`
    );
    expect(first.details["advice"]).toEqual(rawAdvice);
    expect(second.details["advice"]).toEqual(rawAdvice);
  });

  test("drops the triage pointer when Legion owns the issue's status", async () => {
    const rawAdvice = advice({ issue_status: "triage", legion_managed_status: true });
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "First" },
      rawAdvice
    );

    expect(result.text).toBe(
      `Posted message message-1 (dispatch://DSP-42/message/message-1) ${issueSuffix}`
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
    const later = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Second" },
      advice({ issue_status: "triage" })
    );
    expect(later.text).toContain("is still in triage");
  });

  test("renders the triage pointer when legion_managed_status is false", async () => {
    const rawAdvice = advice({ issue_status: "triage", legion_managed_status: false });
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "First" },
      rawAdvice
    );

    expect(result.text).toEndWith(
      "DSP-42 is still in triage — nobody can see its development status. See the `using-dispatch` skill."
    );
  });

  test("caps open-ask pointers at two and truncates questions to 80 characters", async () => {
    const rawAdvice = advice({
      your_open_asks: [
        { id: "ask-1", question: "A".repeat(81) },
        { id: "ask-2", question: "Second question" },
        { id: "ask-3", question: "Third question" },
      ],
    });
    const result = await executeWrite(
      "dispatch_message",
      { issue: "DSP-42", body: "Update" },
      rawAdvice
    );

    expect(result.text).toBe(
      [
        `Posted message message-1 (dispatch://DSP-42/message/message-1) ${issueSuffix}`,
        `You still have an open ask on DSP-42: "${"A".repeat(80)}" (ask-1). Still needed? See the \`using-dispatch\` skill.`,
        'You still have an open ask on DSP-42: "Second question" (ask-2). Still needed? See the `using-dispatch` skill.',
      ].join("\n")
    );
    expect(result.text).not.toContain("ask-3");
    expect(result.details["advice"]).toEqual(rawAdvice);
  });
  test.each([
    ["dispatch_comment", { issue: "DSP-42", body: "Update" }],
    [
      "dispatch_doc_edit",
      {
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: "draft", with: "final" }],
      },
    ],
    ["dispatch_issue_update", { issue: "DSP-42", title: "Renamed" }],
  ])("%s renders an open-ask pointer", async (tool, args) => {
    const rawAdvice = advice({
      your_open_asks: [{ id: "ask-1", question: "Choose the format?" }],
    });
    const result = await executeWrite(tool, args, rawAdvice);

    expect(result.text).toEndWith(
      'You still have an open ask on DSP-42: "Choose the format?" (ask-1). Still needed? See the `using-dispatch` skill.'
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  test("a reply to another ask still renders the caller's open ask", async () => {
    const replyTarget = "01234567-0000-4000-8000-000000000042";
    const rawAdvice = advice({
      your_open_asks: [
        { id: "aaaaaaaa-0000-4000-8000-000000000042", question: "Choose the format?" },
      ],
    });
    const result = await executeWrite(
      "dispatch_comment",
      { issue: "DSP-42", body: "JSON.", reply_to_ask: replyTarget },
      rawAdvice
    );

    expect(result.text).toEndWith(
      'You still have an open ask on DSP-42: "Choose the format?" (aaaaaaaa-0000-4000-8000-000000000042). Still needed? See the `using-dispatch` skill.'
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  // If this test fails because it is brittle, delete it.
  test("an ask reply is exempt from cadence and its own open-ask pointer", async () => {
    const ownAsk = "01234567-0000-4000-8000-000000000042";
    const rawAdvice = advice({
      session_writes_since_human: 3,
      your_open_asks: [{ id: ownAsk, question: "Choose the format?" }],
    });
    const result = await executeWrite(
      "dispatch_comment",
      { issue: "DSP-42", body: "JSON.", reply_to_ask: ownAsk },
      rawAdvice
    );

    expect(result.text).toBe(
      `Replied on ask ${ownAsk} (comment comment-1; ask now waiting on human). ` +
        "You follow this ask: its answer and replies reach you directly. " +
        "For every event on DSP-42: envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.>"
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  test("a status-setting issue update is exempt from the triage pointer", async () => {
    const rawAdvice = advice({ issue_status: "triage" });
    const result = await executeWrite(
      "dispatch_issue_update",
      { issue: "DSP-42", status: "testing" },
      rawAdvice
    );

    expect(result.text).toBe(`DSP-42: status in_progress -> testing ${issueSuffix}`);
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  test("a non-status issue update renders the triage pointer", async () => {
    const rawAdvice = advice({ issue_status: "triage" });
    const result = await executeWrite(
      "dispatch_issue_update",
      { issue: "DSP-42", title: "Renamed" },
      rawAdvice
    );

    expect(result.text).toEndWith(
      "DSP-42 is still in triage — nobody can see its development status. See the `using-dispatch` skill."
    );
    expect(result.details["advice"]).toEqual(rawAdvice);
  });

  test.each([
    [
      "dispatch_issue",
      { project: "DSP", title: "Created issue" },
      `Created DSP-42: Created issue → http://dispatch.test/issues/DSP-42 ${issueSuffix}\n` +
        "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'Created issue'\n" +
        decisionSupportLine,
      { issue: "DSP-42" },
    ],
    [
      "dispatch_artifact",
      { issue: "DSP-42", name: "spec.md", content: "# Spec\n" },
      `Uploaded spec.md as version 1, a document (kind doc; artifact slug spec; dispatch://DSP-42/artifact/spec) ${issueSuffix}`,
      { issue: "DSP-42", artifact: "artifact-42", version: 1 },
    ],
    [
      "dispatch_message",
      { issue: "DSP-42", body: "Progress" },
      `Posted message message-1 (dispatch://DSP-42/message/message-1) ${issueSuffix}`,
      { issue: "DSP-42", message: "message-1" },
    ],

    [
      "dispatch_comment",
      { issue: "DSP-42", body: "Progress" },
      `Posted comment comment-1 ${issueSuffix}`,
      { issue: "DSP-42", comment: "comment-1" },
    ],
    [
      "dispatch_ask",
      { issue: "DSP-42", question: "What should we do?" },
      "Asked ask-new on DSP-42 (urgency med): What should we do?\n" +
        "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'What should'\n" +
        decisionSupportLine +
        "\n" +
        "You follow this ask: its answer and replies reach you directly. " +
        "For every event on DSP-42: envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.>",
      { issue: "DSP-42", ask: "ask-new", follows: { ask: "ask-new" } },
    ],
    [
      "dispatch_doc_edit",
      {
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: "draft", with: "final" }],
      },
      `Applied 1 ops (no new version) ${issueSuffix}\nDocument token: sha256:edited`,
      { issue: "DSP-42", applied: 1, token: "sha256:edited" },
    ],
    [
      "dispatch_issue_update",
      { issue: "DSP-42", title: "Renamed" },
      `DSP-42: title "Renamed" ${issueSuffix}`,
      { issue: "DSP-42", status: "in_progress", external_links: [] },
    ],
  ])("%s renders its result when advice is absent", async (tool, args, text, details) => {
    const result = await executeWrite(tool, args);

    expect(result.text).toBe(text);
    expect(result.details).toEqual(details);
    expect(result.details).not.toHaveProperty("advice");
  });
});

const createdLine = `Created DSP-42: Created issue → http://dispatch.test/issues/DSP-42 ${issueSuffix}`;
const askedLine = "Asked ask-new on DSP-42 (urgency med): Should the billing service retry?";
const followsLine =
  "You follow this ask: its answer and replies reach you directly. " +
  "For every event on DSP-42: envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.>";

function issueItem(key: string, title: string, status = "backlog"): WriteSuggestion {
  return {
    kind: "issue",
    owner: { kind: "issue", key, title, status },
    id: key,
    snippet: title,
    href: `/issues/${key}`,
  };
}

function askItem(key: string, id: string, ask?: SearchAsk): WriteSuggestion {
  return {
    kind: "ask",
    owner: { kind: "issue", key, title: "Billing retries", status: "in_progress" },
    id,
    snippet: "Should billing retry?",
    href: `/issues/${key}#ask-${id}`,
    ...(ask === undefined ? {} : { ask }),
  };
}

function otherProjectAsk(key: string, id: string, project: string): WriteSuggestion {
  return {
    kind: "ask",
    owner: { kind: "issue", key, title: "Webhook retries", status: "done", project },
    id,
    snippet: "Should webhook deliveries back off?",
    href: `/issues/${key}#ask-${id}`,
    ask: { state: "answered" },
  };
}

async function createIssue(suggestions: Suggestions | undefined, extra: Partial<WriteAdvice> = {}) {
  return executeWrite(
    "dispatch_issue",
    { project: "DSP", title: "Created issue" },
    advice({ ...(suggestions === undefined ? {} : { suggestions }), ...extra })
  );
}

describe("the related-item check", () => {
  test("created asks and issues point to decision support without server advice", async () => {
    for (const [tool, args] of [
      ["dispatch_issue", { project: "DSP", title: "Created issue" }],
      ["dispatch_ask", { issue: "DSP-42", question: "Should the billing service retry?" }],
    ] as const) {
      for (const serverAdvice of [
        undefined,
        advice({ suggestions: { outcome: "none", related: [] } }),
      ]) {
        const result = await executeWrite(tool, args, serverAdvice);
        expect(result.text.split("\n").filter((line) => line === decisionSupportLine)).toHaveLength(
          1
        );
      }
    }
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_issue lists what it found, and how it searched, right under the created line", async () => {
    const suggestions: Suggestions = {
      outcome: "found",
      search: "meaning_and_keywords",
      related: [issueItem("DSP-7", "Existing issue", "triage")],
    };
    const result = await createIssue(suggestions);

    expect(result.text).toBe(
      [
        createdLine,
        "Related items (searched by meaning and keywords):",
        "- DSP-7 [triage] Existing issue → http://dispatch.test/issues/DSP-7",
        decisionSupportLine,
      ].join("\n")
    );
    expect(result.details["advice"]).toEqual(advice({ suggestions }));
  });

  test("a keywords-only search names why in its header", async () => {
    const result = await createIssue({
      outcome: "found",
      search: "keywords_only",
      search_note: "meaning search is off on this server",
      related: [issueItem("DSP-7", "Existing issue")],
    });

    expect(result.text.split("\n")[1]).toBe(
      "Related items (searched by keywords only: meaning search is off on this server):"
    );
  });

  test.each([
    [
      { search: "meaning_and_keywords" } as const,
      "Related-item check searched (meaning and keywords) and found nothing.",
    ],
    [
      { search: "keywords_only", search_note: "meaning search is off on this server" } as const,
      "Related-item check searched (keywords only: meaning search is off on this server) and found nothing.",
    ],
  ])("a search that found nothing says so: %p", async (mode, line) => {
    const result = await createIssue({ outcome: "none", related: [], ...mode });

    expect(result.text).toBe([createdLine, line, decisionSupportLine].join("\n"));
  });

  test("a check not made says why and names the search to run, quoting the server's words for a shell", async () => {
    const result = await createIssue({
      outcome: "not_made",
      related: [],
      missing: "the search behind it did not answer within 5s",
      search_query: "carrier's webhook retries",
    });

    expect(result.text).toBe(
      [
        createdLine,
        "No related-item check was made: the search behind it did not answer within 5s. Search before you rely on this being new: dispatch search --project DSP --query 'carrier'\\''s webhook retries'",
        decisionSupportLine,
      ].join("\n")
    );
  });

  test.each([
    [
      "no check result",
      undefined,
      "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'Created issue'",
    ],
    [
      "a missing reason",
      { related: [], missing: "the search behind it did not answer within 300ms" },
      "No related-item check was made: the search behind it did not answer within 300ms. Search before you rely on this being new: dispatch search --project DSP --query 'Created issue'",
    ],
    [
      "items and no outcome",
      { related: [issueItem("DSP-7", "Existing issue")] },
      "Related items:\n- DSP-7 [backlog] Existing issue → http://dispatch.test/issues/DSP-7",
    ],
    [
      "no items and no outcome",
      { related: [] },
      "No related-item check was made: the server did not say whether it searched. Search before you rely on this being new: dispatch search --project DSP --query 'Created issue'",
    ],
  ] as const)(
    "an older server's %s reads as one of the forms",
    async (_shape, suggestions, form) => {
      const result = await createIssue(suggestions as Suggestions | undefined);

      expect(result.text).toBe([createdLine, form, decisionSupportLine].join("\n"));
    }
  );

  // If this test fails because it is brittle, delete it.
  test.each([
    ["ada@example.com", "; assigned to ada@example.com"],
    [null, "; unassigned"],
  ] as const)(
    "an external issue Dispatch already holds (assignee %p) says nothing was created and prints no related-item check",
    async (assignee, said) => {
      const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
        const target = new URL(String(url));
        const method = init?.method ?? "GET";
        if (target.pathname === "/api/v2/issues" && method === "POST") {
          return response({
            key: "DSP-42",
            title: "External issue",
            project: "DSP",
            assignee,
            components: {
              mode: "inherit",
              ids: [],
              unknown: [],
              reason: null,
              inherited_from: null,
            },
            advice: advice({
              suggestions: {
                outcome: "not_made",
                related: [],
                missing: "Dispatch already holds this issue; nothing was created",
              },
            }),
          });
        }
        if (target.pathname === "/api/v2/projects/DSP/architecture-sources" && method === "GET") {
          return response({ items: [], total: 0, limit: 200, offset: 0 });
        }
        throw new Error(`unexpected request: ${method} ${target.pathname}`);
      };

      const result = await executeDispatchTool({
        tool: "dispatch_issue",
        args: { project: "DSP", title: "External issue", external: "owner/repo#7" },
        cwd: "/workspace",
        host: "omp",
        sessionId: "session-1",
        config,
        env: {},
        exec: repoExec(),
        fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
        subscriptions: async () => [],
      });

      expect(result.text).toBe(
        `Dispatch already holds DSP-42: External issue → http://dispatch.test/issues/DSP-42; nothing was created${said} ${issueSuffix}`
      );
    }
  );

  // If this test fails because it is brittle, delete it.
  test("an ask item says where the ask stands", async () => {
    const answer = (selected: string[], text: string | null) => ({
      user: "alice",
      selected,
      text,
      at: "2026-09-12T13:20:00Z",
    });
    const resolution = {
      kind: "retracted" as const,
      reason: "Superseded.",
      actor: { kind: "user" as const, id: "bob" },
      at: "2026-09-13T08:00:00Z",
    };
    const result = await createIssue({
      outcome: "found",
      search: "meaning_and_keywords",
      related: [
        askItem("DSP-1", "a1", { state: "open" }),
        askItem("DSP-2", "a2", {
          state: "answered",
          answer: answer(["Exponential", "Capped"], "Back off.\nCap at an hour."),
        }),
        askItem("DSP-4", "a4", { state: "resolved", resolution }),
        askItem("DSP-6", "a6"),
      ],
    });

    expect(result.text).toBe(
      [
        createdLine,
        "Related items (searched by meaning and keywords):",
        "- DSP-1 [in_progress] Billing retries → http://dispatch.test/issues/DSP-1#ask-a1",
        "  Open: no answer yet.",
        "- DSP-2 [in_progress] Billing retries → http://dispatch.test/issues/DSP-2#ask-a2",
        "  Answered. Open the link to read the answer.",
        "- DSP-4 [in_progress] Billing retries → http://dispatch.test/issues/DSP-4#ask-a4",
        "  Closed. Open the link to read the ask.",
        "- DSP-6 [in_progress] Billing retries → http://dispatch.test/issues/DSP-6#ask-a6",
        "  Answer state not reported. Open the link to read the ask.",
        decisionSupportLine,
      ].join("\n")
    );
  });

  test("dispatch_ask prints the answer of each answered ask it can read, and the link of one it cannot", async () => {
    const requestPaths: string[] = [];
    const result = await executeWrite(
      "dispatch_ask",
      { issue: "DSP-42", question: "Should the billing service retry?" },
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [
            askItem("DSP-5", "a5", { state: "answered" }),
            askItem("DSP-6", "a6", { state: "open" }),
            askItem("DSP-8", "a8", { state: "answered" }),
          ],
        },
      }),
      requestPaths
    );

    expect(result.text).toBe(
      [
        askedLine,
        "Related items (searched by meaning and keywords):",
        "- DSP-5 [in_progress] Billing retries → http://dispatch.test/issues/DSP-5#ask-a5",
        "  Answered by alice at 2026-09-05T00:00:00Z · options chosen: Exponential, Capped",
        "  Answer text: Back off.",
        "    Cap at an hour.",
        "- DSP-6 [in_progress] Billing retries → http://dispatch.test/issues/DSP-6#ask-a6",
        "  Open: no answer yet.",
        "- DSP-8 [in_progress] Billing retries → http://dispatch.test/issues/DSP-8#ask-a8",
        "  Answered. Open the link to read the answer.",
        decisionSupportLine,
        followsLine,
      ].join("\n")
    );
    expect(requestPaths.filter((path) => path.startsWith("/api/v1/asks/")).sort()).toEqual([
      "/api/v1/asks/a5",
      "/api/v1/asks/a8",
    ]);
  });

  test("dispatch_ask reports the written ask when the check result holds an item it cannot read", async () => {
    const result = await executeWrite(
      "dispatch_ask",
      { issue: "DSP-42", question: "Should the billing service retry?" },
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [
            null as unknown as WriteSuggestion,
            askItem("DSP-5", "a5", { state: "answered" }),
          ],
        },
      })
    );

    expect(result.text).toStartWith(`${askedLine}\n`);
    expect(result.text).toContain(
      "- DSP-5 [in_progress] Billing retries → http://dispatch.test/issues/DSP-5#ask-a5\n" +
        "  Answered. Open the link to read the answer."
    );
  });

  test("a forced create names the titles it went past after the form", async () => {
    const result = await createIssue({
      outcome: "not_made",
      related: [],
      missing: "the search behind it failed",
      title_matches: [
        {
          key: "DSP-3",
          title: "Created issue",
          status: "todo",
          snippet: "Created issue",
          shared_terms: 2,
          href: "/issues/DSP-3",
        },
      ],
    });

    expect(result.text).toBe(
      [
        createdLine,
        "No related-item check was made: the search behind it failed. Search before you rely on this being new: dispatch search --project DSP --query 'Created issue'",
        "Near copy you forced past: DSP-3 [todo] Created issue → http://dispatch.test/issues/DSP-3",
        decisionSupportLine,
      ].join("\n")
    );
  });

  test("a link that does not parse prints as the server sent it", async () => {
    const result = await createIssue({
      outcome: "found",
      search: "meaning_and_keywords",
      related: [{ ...issueItem("DSP-7", "Existing issue"), href: "http://[" }],
    });

    expect(result.text.split("\n")[2]).toBe("- DSP-7 [backlog] Existing issue → http://[");
  });

  test("advice that cannot be shown leaves the created line and the form, and says so", async () => {
    const result = await createIssue(
      { outcome: "none", search: "meaning_and_keywords", related: [] },
      { unparsed_openers: { count: 2, examples: "two" as unknown as string[] } }
    );
    const lines = result.text.split("\n");

    expect(lines.slice(0, 2)).toEqual([
      createdLine,
      "Related-item check searched (meaning and keywords) and found nothing.",
    ]);
    expect(lines[2]).toBe(decisionSupportLine);
    expect(lines[3]).toStartWith("Other advice could not be shown: ");
    expect(lines).toHaveLength(4);
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_ask prints the form between the asked line and the follow line", async () => {
    const result = await executeWrite(
      "dispatch_ask",
      { issue: "DSP-42", question: "Should the billing service retry?" },
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [issueItem("DSP-9", "Billing retries", "in_progress")],
        },
      })
    );

    expect(result.text).toBe(
      [
        askedLine,
        "Related items (searched by meaning and keywords):",
        "- DSP-9 [in_progress] Billing retries → http://dispatch.test/issues/DSP-9",
        decisionSupportLine,
        followsLine,
      ].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_ask still ends with the cadence line", async () => {
    const result = await executeWrite(
      "dispatch_ask",
      { issue: "DSP-42", question: "Should the billing service retry?" },
      advice({
        session_writes_since_human: 3,
        suggestions: {
          outcome: "not_made",
          related: [],
          missing: "the search behind it did not answer within 300ms",
        },
      })
    );
    const lines = result.text.split("\n");

    expect(lines.slice(0, 4)).toEqual([
      askedLine,
      "No related-item check was made: the search behind it did not answer within 300ms. Search before you rely on this being new: dispatch search --project DSP --query 'Should billing service'",
      decisionSupportLine,
      followsLine,
    ]);
    expect(lines.at(-1)).toStartWith("Posted. You've sent 3 messages on DSP-42");
  });
});

describe("dispatch_doc_edit's ask block checks", () => {
  const askBlock =
    ':::ask{urgency="med"}\nShould webhook deliveries back off exponentially?\n:::\n';
  const editArgs = {
    issue: "DSP-42",
    artifact: "spec",
    ops: [{ op: "insert", after: "end", markdown: askBlock }],
  };
  const appliedLine = `Applied 1 ops (no new version) ${issueSuffix}`;

  // If this test fails because it is brittle, delete it.
  test("prints each new block's check under its id, after the applied line", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({
        decision_blocks_added: 2,
        decision_block_checks: [
          {
            block_id: "ask-block-1",
            question: "Should webhook deliveries back off exponentially?",
            suggestions: {
              outcome: "found",
              search: "keywords_only",
              search_note: "meaning search is off on this server",
              related: [issueItem("DSP-7", "Webhook retries")],
            },
          },
          {
            block_id: "ask-block-2",
            question: "Which queue holds them?",
            suggestions: {
              outcome: "not_made",
              related: [],
              missing: "more than five new ask blocks in one edit",
            },
          },
        ],
      })
    );

    expect(result.text).toBe(
      [
        appliedLine,
        "Ask block ask-block-1:",
        "Related items (searched by keywords only: meaning search is off on this server):",
        "- DSP-7 [backlog] Webhook retries → http://dispatch.test/issues/DSP-7",
        "Ask block ask-block-2:",
        "No related-item check was made: more than five new ask blocks in one edit. Search before you rely on this being new: dispatch search --project DSP --query 'Which queue holds'",
        "Document token: sha256:edited",
      ].join("\n")
    );
  });

  test("an older server that only counts the new blocks gets one not-made line, searched by the block's question", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({ decision_blocks_added: 1 })
    );

    expect(result.text).toBe(
      [
        appliedLine,
        "1 new ask block:",
        "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'Should webhook deliveries'",
        "Document token: sha256:edited",
      ].join("\n")
    );
  });

  test("an older server's count with no block text in the edit searches by the issue's title", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      { issue: "DSP-42", artifact: "spec", ops: [{ op: "replace", find: "draft", with: "final" }] },
      advice({ decision_blocks_added: 1 })
    );

    expect(result.text.split("\n")[2]).toEndWith("--query 'Original title'");
  });

  test("an older server's count on a replace searches by the ask block its with holds", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      {
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: "draft", with: askBlock }],
      },
      advice({ decision_blocks_added: 1 })
    );

    expect(result.text).toBe(
      [
        appliedLine,
        "1 new ask block:",
        "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'Should webhook deliveries'",
        "Document token: sha256:edited",
      ].join("\n")
    );
  });

  test("an edit that added no block prints no check", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({ decision_blocks_added: 0 })
    );

    expect(result.text).toBe([appliedLine, "Document token: sha256:edited"].join("\n"));
  });
});

test("dispatch_doc_edit names the answered ask whose decided words come back", async () => {
  const result = await executeWrite(
    "dispatch_doc_edit",
    { issue: "DSP-42", artifact: "spec", ops: [{ op: "replace", find: "carries", with: "moves" }] },
    advice({
      answered_asks_reverting: [
        {
          id: "01234567-0000-4000-8000-000000000042",
          question: "Which train carries the parcels?",
        },
      ],
    })
  );

  expect(result.text).toEndWith(
    'This edit changed what the answered ask 01234567-0000-4000-8000-000000000042 asks: "Which train carries the parcels?". ' +
      "Dispatch writes back what the person answered when the document next settles, so this change does not last. A different question needs a new ask."
  );
});

describe("a document write that superseded a person's approval", () => {
  const stored =
    "Stored version 15, superseding version 14, which alice approved. That approval is stale until someone approves version 15 or a later write stores the text of version 14 again exactly, with the document still meeting its approval checks. Such a write carries this document's approval alone: another document of the same approval request does not carry with it.";
  const nextStep =
    "Meant to change the approved design? Request approval with `dispatch request-approval`. Meant a correction beside it? Tell the issue's architect, and keep the next one in a comment or in the plan.";
  const supersededLine = `${stored} ${nextStep}`;
  const superseded = {
    approved_version: 14,
    carries_version: null,
    version: 15,
    approved_by: "alice",
  };
  const editArgs = {
    issue: "DSP-42",
    artifact: "spec",
    ops: [{ op: "replace", find: "a stale sentence", with: "" }],
  };

  async function editWithGates(design_gates: SupersededApprovalGate[]) {
    return executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({ superseded_approval: { ...superseded, design_gates } })
    );
  }

  test.each([
    ["dispatch_doc_edit", editArgs],
    ["dispatch_artifact", { issue: "DSP-42", name: "spec.md", content: "# Spec\n" }],
  ])("%s names the approval its version superseded, last", async (tool, args) => {
    const result = await executeWrite(tool, args, advice({ superseded_approval: superseded }));

    expect(result.text).toEndWith(supersededLine);
    expect(result.text).not.toContain("design gate");
  });

  test("an approval a carry moved forward names the version the person approved too", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({ superseded_approval: { ...superseded, carries_version: 11 } })
    );

    expect(result.text).toContain(
      "a later write stores the text of version 14, or of version 11, which that approval carries forward, again exactly, with the document still meeting its approval checks."
    );
  });

  test("a parent architect's approval is not carried by restored text, and the spec's command names the requirement map", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({ superseded_approval: { ...superseded, kind: "parent_owner" } })
    );

    expect(result.text).toContain(
      "That approval is the parent's architect naming the exact versions it covers, so restored text does not carry it: Dispatch carries it to a later version only over a changed check `run` or moved prose, where that is the whole change since the version it stands at. Version 15 needs an approval of its own."
    );
    expect(result.text).toEndWith(
      "That architect records it again with `dispatch parent-approve --issue DSP-42 --spec-version 15`, naming every version the approval covers. For each requirement added or changed since the last approved spec, add `--divides-json` with a map from the requirement's block ID to the link of the approved parent requirement it divides, such as `--divides-json '{\"<requirement-id>\":\"dispatch://<PARENT>/spec#b-<parent-requirement-id>\"}'`. Without that entry Dispatch records no approval and refuses with `PARENT_APPROVAL_NEEDS_PERSON`. A change the parent cannot cover, such as a check it can no longer read as strong, needs a person's approval instead: `dispatch request-approval`."
    );
    expect(result.text).not.toContain("stores the text of version 14 again exactly");
    expect(result.text).not.toContain("Meant to change the approved design?");
  });

  test("a Verification write names the Verification's own version flag", async () => {
    const result = await executeWrite(
      "dispatch_artifact",
      { issue: "DSP-42", name: "verification.md", content: "# Verification\n" },
      advice({ superseded_approval: { ...superseded, kind: "parent_owner" } })
    );

    expect(result.text).toEndWith(
      "That architect records it again with `dispatch parent-approve --issue DSP-42 --verification-version 15`, naming every version the approval covers. A change the parent cannot cover, such as a check it can no longer read as strong, needs a person's approval instead: `dispatch request-approval`."
    );
    expect(result.text).not.toContain("--spec-version");
    expect(result.text).not.toContain("--divides-json");
  });

  test("a record that names no gate prints the line without the clause", async () => {
    const result = await editWithGates([]);

    expect(result.text).toEndWith(supersededLine);
    expect(result.text).not.toContain("design gate");
  });

  test("one gate names its issue and step", async () => {
    const result = await editWithGates([{ issue: "INFRA-1503", step: "spec" }]);

    expect(result.text).toEndWith(
      `${stored} A Legion design gate records this document, so every READY in its tree is refused until that approval comes back: INFRA-1503, step spec. ${nextStep}`
    );
  });

  test("two gates name both trees, in the order the server sent them", async () => {
    const result = await editWithGates([
      { issue: "INFRA-1503", step: "spec" },
      { issue: "INFRA-2200", step: "criteria" },
    ]);

    expect(result.text).toEndWith(
      `${stored} A Legion design gate records this document, so every READY in each tree is refused until that approval comes back: INFRA-1503, step spec; INFRA-2200, step criteria. ${nextStep}`
    );
  });

  const planUpload = { issue: "DSP-42", name: "plan.md", content: "# Plan\n\nTwo.\n", force: true };
  const planEdit = {
    issue: "DSP-42",
    artifact: "plan.md",
    ops: [{ op: "replace", find: "One.", with: "Two." }],
  };
  test.each([
    [
      "dispatch_artifact",
      "a plan review",
      planUpload,
      "01a1b464-9df7-7298-a78f-4ff4f8284ce7",
      "plan_review",
    ],
    [
      "dispatch_doc_edit",
      "a plan review",
      planEdit,
      "01a1b464-9df7-7298-a78f-4ff4f8284ce7",
      "plan_review",
    ],
    ["dispatch_artifact", "a person", planUpload, "alice", "person"],
    ["dispatch_doc_edit", "a person", planEdit, "alice", "person"],
  ] as const)(
    "%s on a plan %s approved names dispatch plan-approve, not dispatch request-approval",
    async (tool, _approver, args, approvedBy, kind) => {
      const plan = {
        id: "artifact-43",
        issue_key: "DSP-42",
        project: "DSP",
        name: "plan.md",
        slug: "plan-md",
        role: "plan",
        primary: false,
      };
      const superseded = {
        approved_version: 1,
        carries_version: null,
        version: 2,
        approved_by: approvedBy,
        kind,
      };
      const staled = advice({ superseded_approval: superseded });
      const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
        const target = new URL(String(url));
        const method = init?.method ?? "GET";
        const body = init?.body === undefined ? {} : JSON.parse(String(init.body));
        const text = textRead(target, method);
        if (text !== undefined) return text;
        if (target.pathname === "/api/v2/issues/DSP-42" && method === "GET") {
          return response({
            key: "DSP-42",
            title: "Original title",
            status: "in_progress",
            labels: [],
            route: null,
            parent: null,
            external_links: [],
            primary_artifact_id: "artifact-42",
            artifacts: [
              {
                id: "artifact-42",
                issue_key: "DSP-42",
                project: "DSP",
                name: "spec.md",
                slug: "spec",
                primary: true,
              },
              plan,
            ],
          });
        }
        if (target.pathname === "/api/v1/issues/DSP-42/artifacts" && method === "GET") {
          return response([plan]);
        }
        if (target.pathname === "/api/v2/markdown-round-trips" && method === "POST") {
          return response({ markdown: body.markdown });
        }
        if (target.pathname === "/api/v2/issues/DSP-42/artifacts" && method === "POST") {
          return response(withAdvice({ artifact: plan, version: { number: 2 } }, staled));
        }
        if (target.pathname === "/api/v2/artifacts/artifact-43/edits" && method === "POST") {
          return response(
            withAdvice({ applied: 1, version: { number: 2 }, token: "sha256:edited" }, staled)
          );
        }
        if (target.pathname === "/api/v2/projects/DSP/architecture-sources" && method === "GET") {
          return response({ items: [], total: 0, limit: 200, offset: 0 });
        }
        throw new Error(`unexpected request: ${method} ${target.pathname}`);
      };

      const result = await executeDispatchTool({
        tool,
        args,
        cwd: "/workspace",
        host: "omp",
        sessionId: "session-1",
        config,
        env: {},
        exec: repoExec(),
        fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
        subscriptions: async () => [],
      });

      expect(result.text).toContain(
        `Stored version 2, superseding version 1, which ${approvedBy} approved.`
      );
      expect(result.text).toContain("dispatch plan-approve");
      expect(result.text).not.toContain("dispatch request-approval");
    }
  );

  const roleLessPlan = {
    id: "artifact-43",
    issue_key: "DSP-42",
    project: "DSP",
    name: "plan.md",
    slug: "plan-md",
    primary: false,
  };
  const projectPlan = {
    id: "artifact-91",
    issue_key: null,
    project: "DSP",
    name: "plan.md",
    slug: "plan-md",
    primary: false,
  };
  test.each([
    ["dispatch_artifact", "an issue's plan.md with no role", planUpload, roleLessPlan, true],
    ["dispatch_doc_edit", "an issue's plan.md with no role", planEdit, roleLessPlan, true],
    [
      "dispatch_artifact",
      "a project document named plan.md",
      { project: "DSP", name: "plan.md", content: "# Plan\n\nTwo.\n", force: true },
      projectPlan,
      false,
    ],
    [
      "dispatch_doc_edit",
      "a project document named plan.md",
      {
        project: "DSP",
        artifact: "plan.md",
        ops: [{ op: "replace", find: "One.", with: "Two." }],
      },
      projectPlan,
      false,
    ],
  ])(
    "%s on %s a person approved names the command that restores it",
    async (tool, _which, args, document, isPlan) => {
      const superseded = {
        approved_version: 1,
        carries_version: null,
        version: 2,
        approved_by: "alice",
      };
      const staled =
        document.issue_key === null
          ? { decision_blocks: 0, decision_blocks_added: 0, superseded_approval: superseded }
          : advice({ superseded_approval: superseded });
      const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
        const target = new URL(String(url));
        const method = init?.method ?? "GET";
        const body = init?.body === undefined ? {} : JSON.parse(String(init.body));
        const text = textRead(target, method);
        if (text !== undefined) return text;
        if (target.pathname === "/api/v2/issues/DSP-42" && method === "GET") {
          return response({
            key: "DSP-42",
            title: "Original title",
            status: "in_progress",
            labels: [],
            route: null,
            parent: null,
            external_links: [],
            primary_artifact_id: "artifact-42",
            artifacts: [
              {
                id: "artifact-42",
                issue_key: "DSP-42",
                project: "DSP",
                name: "spec.md",
                slug: "spec",
                primary: true,
              },
              roleLessPlan,
            ],
          });
        }
        if (target.pathname === "/api/v1/issues/DSP-42/artifacts" && method === "GET") {
          return response([roleLessPlan]);
        }
        if (target.pathname === "/api/v2/projects/DSP/artifacts" && method === "GET") {
          return response({
            items: [
              {
                ...projectPlan,
                session_id: null,
                ref_key: "DSP/plan-md",
                kind: "doc",
                created_by: { kind: "user", id: "alice" },
                created_at: "2026-09-27T00:00:00Z",
                latest_version: 1,
                latest_version_at: "2026-09-27T00:00:00Z",
                latest_version_size: 12,
                version_count: 1,
                unsettled: null,
              },
            ],
            limit: 200,
            offset: 0,
            total: 1,
          });
        }
        if (
          (target.pathname === "/api/v1/projects/DSP/artifacts/plan-md" ||
            target.pathname === "/api/v1/projects/DSP/artifacts/plan.md") &&
          method === "GET"
        ) {
          return response(projectPlan);
        }
        if (target.pathname === "/api/v2/markdown-round-trips" && method === "POST") {
          return response({ markdown: body.markdown });
        }
        if (
          (target.pathname === "/api/v2/issues/DSP-42/artifacts" ||
            target.pathname === "/api/v2/projects/DSP/artifacts") &&
          method === "POST"
        ) {
          return response(withAdvice({ artifact: document, version: { number: 2 } }, staled));
        }
        if (target.pathname === `/api/v2/artifacts/${document.id}/edits` && method === "POST") {
          return response(
            withAdvice({ applied: 1, version: { number: 2 }, token: "sha256:edited" }, staled)
          );
        }
        if (target.pathname === "/api/v2/projects/DSP/architecture-sources" && method === "GET") {
          return response({ items: [], total: 0, limit: 200, offset: 0 });
        }
        throw new Error(`unexpected request: ${method} ${target.pathname}`);
      };

      const result = await executeDispatchTool({
        tool,
        args,
        cwd: "/workspace",
        host: "omp",
        sessionId: "session-1",
        config,
        env: {},
        exec: repoExec(),
        fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
        subscriptions: async () => [],
      });

      expect(result.text).toContain(
        "Stored version 2, superseding version 1, which alice approved."
      );
      if (isPlan) {
        expect(result.text).toContain("`dispatch plan-approve --issue DSP-42 --version 2`");
        expect(result.text).not.toContain("dispatch request-approval");
      } else {
        expect(result.text).toContain("Request approval with `dispatch request-approval`");
        expect(result.text).not.toContain("plan-approve");
      }
    }
  );
});

describe("a document write that moved an open approval request", () => {
  const ask = "01234567-0000-4000-8000-000000000045";
  const specDocument = {
    artifact_id: "artifact-42",
    name: "spec.md",
    primary: true,
    requested_version: 9,
    version: 9,
  };
  const verificationDocument = {
    artifact_id: "artifact-77",
    name: "verification.md",
    primary: false,
    role: "verification",
    requested_version: 16,
    version: 17,
  };
  const notesDocument = {
    artifact_id: "artifact-91",
    name: "notes.md",
    primary: false,
    requested_version: 3,
    version: 4,
  };
  const editArgs = {
    issue: "DSP-42",
    artifact: "spec",
    ops: [{ op: "replace", find: "draft", with: "final" }],
  };
  const uploadArgs = { issue: "DSP-42", name: "spec.md", content: "# Spec\n" };

  function request(overrides: Partial<MovedApprovalRequest> = {}): MovedApprovalRequest {
    return {
      ask_id: ask,
      issue: "DSP-42",
      documents: [specDocument, verificationDocument],
      ...overrides,
    };
  }

  function movedAdvice(moved: MovedApprovalRequest): WriteAdvice {
    return advice({ decision_blocks: 1, moved_approval_request: moved });
  }

  function movedLine(clauses: string, command: string): string {
    return (
      `This write moved the open approval request (ask ${ask}): it waits on an agent now, not ` +
      `on the person, and nothing tells the person. ${clauses}. Once the human has agreed to ` +
      `every point in it, hand the same request back: ${command}. Not yours to hand back? Tell ` +
      "the issue's architect."
    );
  }

  function adviceLines(text: string): string[] {
    return text
      .split("\n")
      .filter(
        (line) =>
          !line.startsWith("Applied ") &&
          !line.startsWith("Uploaded ") &&
          !line.startsWith("Document token: ")
      );
  }

  const verificationMoved = movedLine(
    "verification.md asked about version 16 and is now version 17",
    "dispatch request-approval --issue DSP-42 --include-verification " +
      "--summary '<what changed since version 16>'"
  );

  test.each([
    ["dispatch_doc_edit", editArgs],
    ["dispatch_artifact", uploadArgs],
  ])("%s names the document that moved, with both its versions", async (tool, args) => {
    const result = await executeWrite(tool, args, movedAdvice(request()));

    expect(adviceLines(result.text)).toEqual([verificationMoved]);
    expect(adviceLines(result.text)[0]).not.toContain("spec.md");
  });

  // If this test fails because it is brittle, delete it.
  test("two documents that moved are named in the report's order, in one sentence", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      movedAdvice(request({ documents: [{ ...specDocument, version: 10 }, verificationDocument] }))
    );

    expect(adviceLines(result.text)).toEqual([
      movedLine(
        "spec.md asked about version 9 and is now version 10; " +
          "verification.md asked about version 16 and is now version 17",
        "dispatch request-approval --issue DSP-42 --include-verification " +
          "--summary '<what changed since version 9>'"
      ),
    ]);
  });

  test.each([
    [
      "the issue's primary document",
      "dispatch_doc_edit",
      editArgs,
      movedAdvice(request({ documents: [{ ...specDocument, version: 10 }] })),
      "dispatch request-approval --issue DSP-42 --summary '<what changed since version 9>'",
    ],
    [
      "another document of the issue",
      "dispatch_doc_edit",
      editArgs,
      movedAdvice(request({ documents: [notesDocument] })),
      "dispatch request-approval --issue DSP-42 --artifact artifact-91 " +
        "--summary '<what changed since version 3>'",
    ],
    [
      "a project document",
      "dispatch_artifact",
      { project: "DSP", name: "notes.md", content: "# Notes\n" },
      {
        decision_blocks: 1,
        decision_blocks_added: 0,
        moved_approval_request: {
          ask_id: ask,
          project: "DSP",
          documents: [notesDocument],
        },
      } satisfies DocumentWriteAdvice,
      "dispatch request-approval --project DSP --artifact artifact-91 " +
        "--summary '<what changed since version 3>'",
    ],
  ])(
    "a request whose first document is %s names it that way in the call",
    async (_case, tool, args, rawAdvice, command) => {
      const result = await executeWrite(tool, args, rawAdvice);

      expect(adviceLines(result.text)[0]).toEndWith(
        `hand the same request back: ${command}. Not yours to hand back? Tell the issue's architect.`
      );
    }
  );

  test("a request over the Verification document alone carries no --include-verification", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      movedAdvice(request({ documents: [verificationDocument] }))
    );

    expect(adviceLines(result.text)).toEqual([
      movedLine(
        "verification.md asked about version 16 and is now version 17",
        "dispatch request-approval --issue DSP-42 --artifact artifact-77 " +
          "--summary '<what changed since version 16>'"
      ),
    ]);
  });

  test("the whole write that prints the line reads no ask", async () => {
    const requestPaths: string[] = [];
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      movedAdvice(request()),
      requestPaths
    );

    expect(adviceLines(result.text)).toEqual([verificationMoved]);
    expect(requestPaths.length).toBeGreaterThan(0);
    expect(requestPaths.filter((path) => path.startsWith("/api/v1/asks/"))).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("an open ask of this session is named before the moved request", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({
        decision_blocks: 1,
        your_open_asks: [{ id: "ask-1", question: "Choose the format?" }],
        moved_approval_request: request(),
      })
    );

    expect(adviceLines(result.text)).toEqual([
      'You still have an open ask on DSP-42: "Choose the format?" (ask-1). Still needed? See the `using-dispatch` skill.',
      verificationMoved,
    ]);
  });

  test("the superseded-approval line stays the last advice line, after this one", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      advice({
        decision_blocks: 1,
        moved_approval_request: request(),
        superseded_approval: {
          approved_version: 14,
          carries_version: null,
          version: 15,
          approved_by: "alice",
        },
      })
    );
    const lines = adviceLines(result.text);

    expect(lines).toHaveLength(2);
    expect(lines[0]).toBe(verificationMoved);
    expect(lines.at(-1)).toStartWith(
      "Stored version 15, superseding version 14, which alice approved."
    );
  });

  test.each([
    ["a write that moved no request", advice({ decision_blocks: 1 })],
    ["a report that names no document", movedAdvice(request({ documents: null }))],
    [
      "a report whose documents all stand at the version asked about",
      movedAdvice(request({ documents: [specDocument, { ...verificationDocument, version: 16 }] })),
    ],
    [
      "a report that names neither an issue nor a project",
      movedAdvice({ ask_id: ask, documents: [{ ...specDocument, version: 10 }] }),
    ],
  ])("prints no line for %s", async (_case, rawAdvice) => {
    const result = await executeWrite("dispatch_doc_edit", editArgs, rawAdvice);

    expect(result.text).not.toContain("moved the open approval request");
    expect(result.text).not.toContain("request-approval");
  });
});

describe("dispatch_related", () => {
  async function related(args: Record<string, unknown>, answer: Suggestions) {
    const requests: Array<{ method: string; path: string; body: unknown }> = [];
    const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const target = new URL(String(url));
      requests.push({
        method: init?.method ?? "GET",
        path: `${target.pathname}${target.search}`,
        body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
      });
      return response(answer);
    };
    const result = await executeDispatchTool({
      tool: "dispatch_related",
      args,
      cwd: "/workspace",
      host: "omp",
      sessionId: "session-1",
      config,
      env: {},
      exec: repoExec(),
      fetchImpl: keyedLayer(fetchImpl) as typeof fetch,
    });
    return { result, requests };
  }

  test("posts the title, text and switches to the project's related route and prints the form", async () => {
    const answer: Suggestions = {
      outcome: "found",
      search: "keywords_only",
      search_note: "the caller asked for keywords only",
      related: [issueItem("DSP-7", "Webhook retries")],
    };
    const { result, requests } = await related(
      {
        project: "DSP",
        title: "Retry failed webhook deliveries",
        text: "Back off exponentially.",
        exclude_issues: ["DSP-9"],
        keywords_only: true,
      },
      answer
    );

    expect(requests).toEqual([
      {
        method: "POST",
        path: "/api/v2/projects/DSP/related-searches?include=other_projects",
        body: {
          title: "Retry failed webhook deliveries",
          text: "Back off exponentially.",
          exclude_issues: ["DSP-9"],
          keywords_only: true,
        },
      },
    ]);
    expect(result.text).toBe(
      [
        "Related items (searched by keywords only: the caller asked for keywords only):",
        "- DSP-7 [backlog] Webhook retries → http://dispatch.test/issues/DSP-7",
      ].join("\n")
    );
    expect(result.details).toEqual({ project: "DSP", suggestions: answer });
  });

  test("a check not made names the project and the text's words to search by", async () => {
    const { result, requests } = await related(
      { project: "DSP", text: "the a of" },
      { outcome: "not_made", related: [], missing: "the text holds no word to search for" }
    );

    expect(requests.map(({ body }) => body)).toEqual([{ text: "the a of" }]);
    expect(result.text).toBe(
      "No related-item check was made: the text holds no word to search for. Search before you rely on this being new: dispatch search --project DSP with two or three of its words as --query"
    );
  });

  test("prints that it found nothing", async () => {
    const { result } = await related(
      { project: "DSP", title: "Quantum teleportation" },
      { outcome: "none", search: "meaning_and_keywords", related: [] }
    );

    expect(result.text).toBe(
      "Related-item check searched (meaning and keywords) and found nothing."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("prints the answered questions of other projects after its own project's items", async () => {
    const { result } = await related(
      { project: "DSP", title: "Retry failed webhook deliveries" },
      {
        outcome: "found",
        search: "meaning_and_keywords",
        related: [issueItem("DSP-7", "Webhook retries")],
        other_projects: [otherProjectAsk("OPS-9", "a9", "OPS")],
      }
    );

    expect(result.text).toBe(
      [
        "Related items (searched by meaning and keywords):",
        "- DSP-7 [backlog] Webhook retries → http://dispatch.test/issues/DSP-7",
        "Answered questions in other projects:",
        "- OPS: OPS-9 [done] Webhook retries → http://dispatch.test/issues/OPS-9#ask-a9",
        "  Answered. Open the link to read the answer.",
      ].join("\n")
    );
  });
});

describe("the answered questions of other projects", () => {
  const question = { issue: "DSP-42", question: "Should the billing service retry?" };
  const ownItem = issueItem("DSP-9", "Billing retries", "in_progress");
  const ownLines = [
    "Related items (searched by meaning and keywords):",
    "- DSP-9 [in_progress] Billing retries → http://dispatch.test/issues/DSP-9",
  ];
  const opsLinkLine =
    "- OPS: OPS-9 [done] Webhook retries → http://dispatch.test/issues/OPS-9#ask-a9";
  const opsLines = [opsLinkLine, "  Answered. Open the link to read the answer."];
  const opsAnswerLines = [
    opsLinkLine,
    "  Answered by sami at 2026-09-09T00:00:00Z · options chosen: none",
    "  Answer text: Back off exponentially.",
  ];
  const opsItem = otherProjectAsk("OPS-9", "a9", "OPS");

  // If this test fails because it is brittle, delete it.
  test("dispatch_ask prints them under their heading, after its own project's items", async () => {
    const result = await executeWrite(
      "dispatch_ask",
      question,
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [ownItem],
          other_projects: [opsItem, otherProjectAsk("WEB-3", "a3", "WEB")],
        },
      })
    );

    expect(result.text).toBe(
      [
        askedLine,
        ...ownLines,
        "Answered questions in other projects:",
        ...opsAnswerLines,
        "- WEB: WEB-3 [done] Webhook retries → http://dispatch.test/issues/WEB-3#ask-a3",
        "  Answered by sami at 2026-09-03T00:00:00Z · options chosen: none",
        "  Answer text: Retry twice, then stop.",
        decisionSupportLine,
        followsLine,
      ].join("\n")
    );
  });

  test("an ask owned by another project's document names that project once", async () => {
    const runbookAsk: WriteSuggestion = {
      kind: "ask",
      owner: {
        artifact_id: "document-7",
        kind: "document",
        name: "Delivery runbook",
        project: "OPS",
        slug: "delivery-runbook",
      },
      id: "a7",
      snippet: "Should webhook deliveries back off?",
      href: "/projects/OPS/documents/delivery-runbook?ask=a7",
      ask: { state: "answered" },
    };
    const result = await executeWrite(
      "dispatch_ask",
      question,
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [ownItem],
          other_projects: [runbookAsk],
        },
      })
    );

    expect(result.text).toBe(
      [
        askedLine,
        ...ownLines,
        "Answered questions in other projects:",
        "- Delivery runbook (OPS/delivery-runbook) → http://dispatch.test/projects/OPS/documents/delivery-runbook?ask=a7",
        "  Answered by sami at 2026-09-07T00:00:00Z · options chosen: none",
        "  Answer text: Page the owner.",
        decisionSupportLine,
        followsLine,
      ].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch_doc_edit prints them under the new block's own items", async () => {
    const result = await executeWrite(
      "dispatch_doc_edit",
      {
        issue: "DSP-42",
        artifact: "spec",
        ops: [
          {
            op: "insert",
            after: "end",
            markdown: ':::ask{urgency="med"}\nShould webhook deliveries back off?\n:::\n',
          },
        ],
      },
      advice({
        decision_blocks_added: 1,
        decision_block_checks: [
          {
            block_id: "ask-block-1",
            question: "Should webhook deliveries back off?",
            suggestions: {
              outcome: "found",
              search: "meaning_and_keywords",
              related: [issueItem("DSP-7", "Webhook retries")],
              other_projects: [opsItem],
            },
          },
        ],
      })
    );

    expect(result.text).toBe(
      [
        `Applied 1 ops (no new version) ${issueSuffix}`,
        "Ask block ask-block-1:",
        "Related items (searched by meaning and keywords):",
        "- DSP-7 [backlog] Webhook retries → http://dispatch.test/issues/DSP-7",
        "Answered questions in other projects:",
        ...opsLines,
        "Document token: sha256:edited",
      ].join("\n")
    );
  });

  test.each([
    ["absent", {}],
    ["null", { other_projects: null }],
    ["an empty list", { other_projects: [] }],
  ] as const)("a check that offered none (%s) prints no heading", async (_shape, offered) => {
    const result = await executeWrite(
      "dispatch_ask",
      question,
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [ownItem],
          ...offered,
        } as unknown as Suggestions,
      })
    );

    expect(result.text).toBe([askedLine, ...ownLines, decisionSupportLine, followsLine].join("\n"));
  });

  test("an older server's past-decision field is ignored, and costs no line", async () => {
    const result = await executeWrite(
      "dispatch_ask",
      question,
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [ownItem],
          other_projects: [opsItem],
          decision: {
            ...otherProjectAsk("OPS-4", "a4", "OPS"),
            answered_by: "sami",
            answered_at: "2026-09-01T09:00:00Z",
          },
        } as unknown as Suggestions,
      })
    );

    expect(result.text).toBe(
      [
        askedLine,
        ...ownLines,
        "Answered questions in other projects:",
        ...opsAnswerLines,
        decisionSupportLine,
        followsLine,
      ].join("\n")
    );
    expect(result.text).not.toContain("OPS-4");
  });

  test("a check whose own project found nothing says so, then prints them", async () => {
    const result = await executeWrite(
      "dispatch_ask",
      question,
      advice({
        suggestions: {
          outcome: "none",
          search: "meaning_and_keywords",
          related: [],
          other_projects: [opsItem],
        },
      })
    );

    expect(result.text).toBe(
      [
        askedLine,
        "Related-item check searched (meaning and keywords) and found nothing.",
        "Answered questions in other projects:",
        ...opsAnswerLines,
        decisionSupportLine,
        followsLine,
      ].join("\n")
    );
  });
});

const meaningTimedOut = {
  search: "keywords_only",
  search_note: "meaning search did not answer within the write's 200ms search budget",
} as const;

const wordsHeader = `Related items (searched by keywords only: ${meaningTimedOut.search_note}):`;
const meaningHeader = "Related items (searched by meaning and keywords):";

const byWords: Suggestions = {
  outcome: "found",
  ...meaningTimedOut,
  related: [issueItem("DSP-7", "Found by its words")],
};

function byMeaning(related: WriteSuggestion[], more: Partial<Suggestions> = {}): Suggestions {
  return { outcome: "found", search: "meaning_and_keywords", related, ...more };
}

function documentItem(id: string, artifact: string): WriteSuggestion {
  return {
    kind: "ask",
    owner: {
      kind: "document",
      artifact_id: artifact,
      project: "DSP",
      slug: artifact,
      name: `${artifact}.md`,
    },
    id,
    snippet: "Should the billing service retry?",
    href: `/projects/DSP/documents/${artifact}#ask-${id}`,
    ask: { state: "open" },
  };
}

function standIn(
  answer: Suggestions | RelatedStandIn["answer"],
  onWritten?: (line: string) => void
): RelatedStandIn {
  return {
    asked: [],
    answer: typeof answer === "function" ? answer : () => response(answer),
    ...(onWritten === undefined ? {} : { onWritten }),
  };
}

const question = "Should the billing service retry?";
const issueArgs = { project: "DSP", title: "Created issue", spec: "Bills are sent twice." };
const askArgs = { issue: "DSP-42", question };
const editArgs = {
  issue: "DSP-42",
  artifact: "spec",
  ops: [{ op: "insert", after: "end", markdown: `:::ask{urgency="med"}\n${question}\n:::\n` }],
};
const onDocument = { project: "DSP", artifact: "spec" };

function blockCheck(suggestions: Suggestions, place = 1): DecisionBlockCheck {
  return { block_id: `ask-block-${place}`, question: `${question} ${place}`, suggestions };
}

function blockAdvice(...checks: Suggestions[]): WriteAdvice {
  return advice({
    decision_blocks_added: checks.length,
    decision_block_checks: checks.map((suggestions, index) => blockCheck(suggestions, index + 1)),
  });
}

function checkedWrites(
  first: Suggestions
): readonly (readonly [string, Record<string, unknown>, WriteAdvice])[] {
  return [
    ["dispatch_issue", issueArgs, advice({ suggestions: first })],
    ["dispatch_ask", askArgs, advice({ suggestions: first })],
    ["dispatch_doc_edit", editArgs, blockAdvice(first)],
  ];
}

describe("the check asked again by meaning", () => {
  const found = byMeaning([issueItem("DSP-9", "Says it in other words")], {
    other_projects: [otherProjectAsk("OPS-9", "a9", "OPS")],
  });
  const meaningLines = [
    meaningHeader,
    "- DSP-9 [backlog] Says it in other words → http://dispatch.test/issues/DSP-9",
    "Answered questions in other projects:",
    "- OPS: OPS-9 [done] Webhook retries → http://dispatch.test/issues/OPS-9#ask-a9",
  ];

  test("its answer by meaning is the one list, right under the line of the new item", async () => {
    const issue = standIn(found);
    const created = await executeWrite(
      "dispatch_issue",
      issueArgs,
      advice({ suggestions: byWords }),
      undefined,
      {},
      issue
    );
    expect(created.text.split("\n").slice(0, 7)).toEqual([
      createdLine,
      ...meaningLines,
      "  Answered. Open the link to read the answer.",
      decisionSupportLine,
    ]);
    expect(created.text).not.toContain("DSP-7");
    expect(created.details["advice"]).toEqual(advice({ suggestions: found }));
    expect(issue.asked).toEqual([
      { title: "Created issue", text: "Bills are sent twice.", exclude_issue: "DSP-42" },
    ]);

    const ask = standIn(found);
    const asked = await executeWrite(
      "dispatch_ask",
      askArgs,
      advice({ suggestions: byWords }),
      undefined,
      {},
      ask
    );
    expect(asked.text.split("\n").slice(0, 8)).toEqual([
      askedLine,
      ...meaningLines,
      "  Answered by sami at 2026-09-09T00:00:00Z · options chosen: none",
      "  Answer text: Back off exponentially.",
      decisionSupportLine,
    ]);
    expect(asked.text).not.toContain("DSP-7");
    expect(asked.details["advice"]).toEqual(advice({ suggestions: found }));
    expect(ask.asked).toEqual([{ text: question, exclude_issue: "DSP-42" }]);
  });

  test("an edit asks again for each new question whose meaning half ran out, and for no other", async () => {
    const check = standIn((body) =>
      response(byMeaning([issueItem(body.text?.endsWith("1") ? "DSP-91" : "DSP-93", "Same ask")]))
    );
    const second = byMeaning([issueItem("DSP-5", "Compared at once")]);
    const result = await executeWrite(
      "dispatch_doc_edit",
      editArgs,
      blockAdvice(byWords, second, byWords),
      undefined,
      {},
      check
    );

    expect(result.text.split("\n").slice(0, 10)).toEqual([
      `Applied 1 ops (no new version) ${issueSuffix}`,
      "Ask block ask-block-1:",
      meaningHeader,
      "- DSP-91 [backlog] Same ask → http://dispatch.test/issues/DSP-91",
      "Ask block ask-block-2:",
      meaningHeader,
      "- DSP-5 [backlog] Compared at once → http://dispatch.test/issues/DSP-5",
      "Ask block ask-block-3:",
      meaningHeader,
      "- DSP-93 [backlog] Same ask → http://dispatch.test/issues/DSP-93",
    ]);
    expect(check.asked).toEqual([
      { text: `${question} 1`, exclude_issue: "DSP-42" },
      { text: `${question} 3`, exclude_issue: "DSP-42" },
    ]);
    expect(result.details["advice"]).toEqual(
      blockAdvice(
        byMeaning([issueItem("DSP-91", "Same ask")]),
        second,
        byMeaning([issueItem("DSP-93", "Same ask")])
      )
    );
  });

  test.each<[string, RelatedStandIn["answer"]]>([
    ["is refused", () => response({ code: "INTERNAL", error: "internal error" }, 500)],
    ["finds no route", () => response({ code: "NOT_FOUND", error: "no route for POST" }, 404)],
    ["loses its connection", () => Promise.reject(new TypeError("fetch failed"))],
    ["is not JSON", () => new Response("<html>", { status: 200 })],
    [
      "is by words again",
      () =>
        response({
          outcome: "found",
          search: "keywords_only",
          search_note: "meaning search did not answer within 3s",
          related: [issueItem("DSP-8", "Another by words")],
        }),
    ],
    [
      "is a check not made",
      () => response({ outcome: "not_made", related: [], missing: "the search behind it failed" }),
    ],
  ])("the list by words stands where the second answer %s", async (_, answer) => {
    for (const [tool, args, first] of checkedWrites(byWords)) {
      const check = standIn(answer);
      const result = await executeWrite(tool, args, first, undefined, {}, check);

      expect(result.text, tool).toContain(
        `\n${wordsHeader}\n- DSP-7 [backlog] Found by its words → http://dispatch.test/issues/DSP-7\n`
      );
      expect(result.text.match(/Related items/g), tool).toHaveLength(1);
      expect(result.details["advice"], tool).toEqual(first);
      expect(result.refused, tool).toBeUndefined();
      expect(check.asked, tool).toHaveLength(1);
    }
  });

  test("a second answer that does not come is given up after five seconds", async () => {
    for (const [tool, args, first] of checkedWrites(byWords)) {
      const deadlines = holdDeadlines(5_000);
      try {
        const check = standIn(
          (_, signal) =>
            new Promise((_resolve, reject) => {
              signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
            })
        );
        const written = executeWrite(tool, args, first, undefined, {}, check);
        await until(`${tool} asks again`, () => check.asked.length === 1);
        deadlines.end();
        const result = await written;

        expect(result.text, tool).toContain(`\n${wordsHeader}\n- DSP-7 `);
        expect(check.asked, tool).toHaveLength(1);
      } finally {
        deadlines.restore();
      }
    }
  });

  test.each<[string, Suggestions]>([
    ["compared by meaning", byMeaning([issueItem("DSP-7", "Existing issue")])],
    ["found nothing by meaning", { outcome: "none", search: "meaning_and_keywords", related: [] }],
    ...[
      "meaning search is off on this server",
      "the text could not be embedded for meaning search",
      "meaning search failed",
      "keywords only was asked for",
    ].map((note): [string, Suggestions] => [
      `searched by words because ${note}`,
      { ...byWords, search_note: note },
    ]),
    ["was not made", { outcome: "not_made", related: [], missing: "the search behind it failed" }],
    ["names no reason", { outcome: "found", search: "keywords_only", related: byWords.related }],
    ["is an older server's", { outcome: "found", related: byWords.related }],
  ])("nothing is asked again where the first answer %s", async (_, first) => {
    for (const [tool, args, given] of checkedWrites(first)) {
      const check = standIn(found, () => {
        throw new Error("nothing is written early");
      });
      const result = await executeWrite(tool, args, given, undefined, {}, check);

      expect(check.asked, tool).toEqual([]);
      expect(result.details["advice"], tool).toEqual(given);
    }
  });

  test("no other write asks again", async () => {
    for (const [tool, args] of [
      ["dispatch_artifact", { issue: "DSP-42", name: "notes.md", content: "Hello\n" }],
      ["dispatch_comment", { issue: "DSP-42", body: "Hello" }],
      ["dispatch_message", { issue: "DSP-42", body: "Hello" }],
      ["dispatch_issue_update", { issue: "DSP-42", title: "Another title" }],
    ] as const) {
      const check = standIn(found);
      await executeWrite(
        tool,
        args,
        { ...blockAdvice(byWords), suggestions: byWords },
        undefined,
        {},
        check
      );
      expect(check.asked, tool).toEqual([]);
    }
  });

  test("a question on a project document leaves out what that document holds, and nothing else", async () => {
    const own = documentItem("ask-new", "artifact-42");
    const other = documentItem("a4", "artifact-7");
    const otherLine =
      "- artifact-7.md (DSP/artifact-7) → http://dispatch.test/projects/DSP/documents/artifact-7#ask-a4";
    for (const [tool, args, first] of [
      ["dispatch_ask", { ...onDocument, question }, advice({ suggestions: byWords })],
      ["dispatch_doc_edit", { ...onDocument, ops: editArgs.ops }, blockAdvice(byWords)],
    ] as const) {
      const check = standIn(byMeaning([own, other]));
      const result = await executeWrite(tool, args, first, undefined, {}, check);
      expect(check.asked[0], tool).not.toHaveProperty("exclude_issue");
      expect(result.text, tool).toContain(`\n${meaningHeader}\n${otherLine}\n`);
      expect(result.text, tool).not.toContain("artifact-42.md");

      const alone = await executeWrite(tool, args, first, undefined, {}, standIn(byMeaning([own])));
      expect(alone.text, tool).toContain(
        `\n${wordsHeader}\n- DSP-7 [backlog] Found by its words → http://dispatch.test/issues/DSP-7\n`
      );
      expect(alone.details["advice"], tool).toEqual(first);

      const elsewhere = await executeWrite(
        tool,
        args,
        first,
        undefined,
        {},
        standIn({
          ...byMeaning([own]),
          other_projects: [otherProjectAsk("OPS-9", "a9", "OPS")],
        })
      );
      expect(elsewhere.text, tool).toContain(
        `\n${wordsHeader}\n- DSP-7 [backlog] Found by its words → http://dispatch.test/issues/DSP-7\n` +
          "Answered questions in other projects:\n- OPS: OPS-9 ["
      );

      const nothing: Suggestions = { ...byMeaning([]), outcome: "none" };
      const none = await executeWrite(tool, args, first, undefined, {}, standIn(nothing));
      expect(none.text, tool).toContain(
        "\nRelated-item check searched (meaning and keywords) and found nothing.\n"
      );
    }
  });

  test.each<[string, unknown]>([
    ["one entry is null", [null]],
    ["an entry beside a readable one is null", [blockCheck(byWords), null]],
    ["they are no list", { block_id: "ask-block-1" }],
  ])("a saved edit is told as saved where %s in its checks", async (_, checks) => {
    const given = { ...blockAdvice(), decision_block_checks: checks } as WriteAdvice;
    const check = standIn(found);
    const result = await executeWrite("dispatch_doc_edit", editArgs, given, undefined, {}, check);

    expect(result.text).toStartWith(`Applied 1 ops (no new version) ${issueSuffix}\n`);
    expect(result.text).toContain("this client could not read the ask blocks' checks (");
    expect(result.details["advice"]).toEqual(given);
    expect(result.refused).toBeUndefined();
    expect(check.asked).toEqual([]);
  });

  test("a check that holds no suggestions is told as not made, and the one beside it is asked again", async () => {
    const bare = { block_id: "ask-block-1", question };
    const given = {
      ...blockAdvice(),
      decision_block_checks: [bare, blockCheck(byWords, 2)],
    } as WriteAdvice;
    const check = standIn(found);
    const result = await executeWrite("dispatch_doc_edit", editArgs, given, undefined, {}, check);

    expect(result.text).toContain("the server sent no check result");
    expect(result.text).toContain(`\nAsk block ask-block-2:\n${meaningLines.join("\n")}\n`);
    expect(check.asked).toEqual([{ text: `${question} 2`, exclude_issue: "DSP-42" }]);
  });

  test("what the create alone looked for stays under the second answer", async () => {
    const forced = {
      key: "DSP-3",
      title: "Created issues",
      status: "todo",
      snippet: "Created issues",
      shared_terms: 2,
      href: "/issues/DSP-3",
    } as const;
    const result = await executeWrite(
      "dispatch_issue",
      issueArgs,
      advice({
        suggestions: {
          ...byWords,
          likely_duplicate: forced,
          near_copy_check: "its text could not be compared",
          title_matches: [forced],
        },
      }),
      undefined,
      {},
      standIn(byMeaning([issueItem("DSP-9", "Says it in other words")]))
    );

    expect(result.text.split("\n").slice(1, 7)).toEqual([
      ...meaningLines.slice(0, 2),
      "Likely duplicate: DSP-3 [todo] Created issues → http://dispatch.test/issues/DSP-3",
      "Read it. If it is the same work, fold this issue into it by the duplicate rule of skill://using-dispatch.",
      "No near-copy check was made: its text could not be compared.",
      "Near copy you forced past: DSP-3 [todo] Created issues → http://dispatch.test/issues/DSP-3",
    ]);
  });

  test("the line of the new item is told before the second question is asked, once, as the result prints it", async () => {
    for (const [tool, args, first] of checkedWrites(byWords)) {
      const told: string[] = [];
      let toldBefore = 0;
      const check = standIn(
        () => {
          toldBefore = told.length;
          return response(found);
        },
        (line) => told.push(line)
      );
      const result = await executeWrite(tool, args, first, undefined, {}, check);

      expect(toldBefore, tool).toBe(1);
      expect(told, tool).toEqual([result.text.split("\n")[0] ?? ""]);
    }
  });
});
