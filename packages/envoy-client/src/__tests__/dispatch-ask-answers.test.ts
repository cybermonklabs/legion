import { describe, expect, test } from "bun:test";
import type { WriteAdvice, WriteSuggestion } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import type { ExecFn } from "../dispatch-cwd";
import { executeDispatchTool, resetAdviceMemory } from "../dispatch-execute";

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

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

function answeredAskItem(
  key: string,
  id: string,
  question: string,
  status = "done",
): WriteSuggestion {
  return {
    kind: "ask",
    owner: { kind: "issue", key, title: question, status },
    id,
    snippet: question,
    href: `/issues/${key}/asks/${id}`,
    ask: { state: "answered" },
  };
}

function documentAskItem(
  name: string,
  project: string,
  slug: string,
  id: string,
  question: string,
): WriteSuggestion {
  return {
    kind: "ask",
    owner: {
      artifact_id: `doc-${slug}`,
      kind: "document",
      name,
      project,
      slug,
    },
    id,
    snippet: question,
    href: `/projects/${project}/documents/${slug}?ask=${id}`,
    ask: { state: "answered" },
  };
}

function openAskItem(key: string, id: string, question: string): WriteSuggestion {
  return {
    kind: "ask",
    owner: { kind: "issue", key, title: question, status: "in_progress" },
    id,
    snippet: question,
    href: `/issues/${key}/asks/${id}`,
    ask: { state: "open" },
  };
}

function issueItem(key: string, title: string, status = "backlog"): WriteSuggestion {
  return {
    kind: "issue",
    owner: { kind: "issue", key, title, status },
    id: key,
    snippet: title,
    href: `/issues/${key}`,
  };
}

interface AskAnswer {
  readonly user: string;
  readonly selected: readonly string[];
  readonly text: string | null;
  readonly at: string;
}

interface AskReadOverrides {
  readonly id?: string;
  readonly issue_key?: string;
  readonly state?: string;
}

function askReadResponse(
  id: string,
  question: string,
  answer: AskAnswer | null,
  overrides: AskReadOverrides = {},
) {
  return {
    ask: {
      id: overrides.id ?? id,
      issue_key: overrides.issue_key ?? "DSP-10",
      question,
      state: overrides.state ?? (answer !== null ? "answered" : "open"),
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
    answers: answer !== null ? [answer] : [],
    followers: [],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

const DEFAULT_ANSWER: AskAnswer = {
  user: "sami",
  selected: ["Ship"],
  text: "We should ship it now",
  at: "2026-09-12T13:20:00Z",
};

type AskReadResult = AskAnswer | null | "error" | "slow" | { answer: AskAnswer; overrides: AskReadOverrides };

function executeAsk(
  args: Record<string, unknown>,
  serverAdvice: WriteAdvice | undefined,
  askAnswers: Record<string, AskReadResult> = {},
  tracker?: { posts: string[]; gets: string[] },
) {
  const fetchImpl = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const target = new URL(String(url));
    const method = init?.method ?? "GET";
    const body = init?.body === undefined ? {} : JSON.parse(String(init.body));

    if (target.pathname === "/api/v1/issues/DSP-42/asks" && method === "POST") {
      tracker?.posts.push(target.pathname);
      return response(
        {
          id: "ask-new",
          issue_key: "DSP-42",
          question: body.question,
          urgency: body.urgency ?? "med",
          ...(serverAdvice === undefined ? {} : { advice: serverAdvice }),
        },
        201,
      );
    }

    const askMatch = /^\/api\/v1\/asks\/(.+)$/.exec(target.pathname);
    if (askMatch !== null && method === "GET") {
      const askId = askMatch[1]!;
      tracker?.gets.push(askId);
      const entry = askAnswers[askId];
      if (entry === "error") {
        return response({ code: "FORBIDDEN", message: "access denied" }, 403);
      }
      if (entry === "slow") {
        return new Promise<Response>(() => {});
      }
      if (entry === undefined || entry === null) {
        return response(askReadResponse(askId, "Previous question", entry ?? null));
      }
      if (typeof entry === "object" && "overrides" in entry) {
        return response(askReadResponse(askId, "Previous question", entry.answer, entry.overrides));
      }
      return response(askReadResponse(askId, "Previous question", entry));
    }

    if (target.pathname === "/api/v1/issues/DSP-42" && method === "GET") {
      return response({
        key: "DSP-42",
        title: "Original title",
        status: "in_progress",
        labels: [],
        route: null,
        parent: null,
        external_links: [],
      });
    }

    if (target.pathname === "/api/v1/markdown/round-trip" && method === "POST") {
      return response({ markdown: body.markdown });
    }

    throw new Error(`unexpected request: ${method} ${target.pathname}`);
  };

  resetAdviceMemory();
  return executeDispatchTool({
    tool: "dispatch_ask",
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
}

const OPEN_LINK_TEXT = "Answered. Open the link to read the answer.";
const decisionSupportLine =
  "Before asking a person, run skill://dispatch-decision-support.";
const followsSuffix =
  "You follow this ask: its answer and replies reach you directly. " +
  "For every event on DSP-42: envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.>";

describe("dispatch_ask previous answers", () => {
  test("an answered issue suggestion replaces the open-link text with the answer inline", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": DEFAULT_ANSWER },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain(
      "- DSP-10 [done] Should we ship v1? → http://dispatch.test/issues/DSP-10/asks/ask-prev",
    );
    expect(lines).toContain("  sami answered: Ship - We should ship it now");
    expect(result.text).not.toContain(OPEN_LINK_TEXT);
  });

  test("an answered document-owned suggestion shows the answer inline", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [documentAskItem("Deploy runbook", "OPS", "deploy-runbook", "ask-doc", "Ship now?")],
        },
      }),
      { "ask-doc": DEFAULT_ANSWER },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain(
      "- Deploy runbook (OPS/deploy-runbook) → http://dispatch.test/projects/OPS/documents/deploy-runbook?ask=ask-doc",
    );
    expect(lines).toContain("  sami answered: Ship - We should ship it now");
    expect(result.text).not.toContain(OPEN_LINK_TEXT);
  });

  test("an answered suggestion with only selected options shows them", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Which option?")],
        },
      }),
      { "ask-prev": { user: "sami", selected: ["Option A"], text: null, at: "2026-09-12T13:20:00Z" } },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain("  sami answered: Option A");
  });

  test("an answered suggestion with only text shows the text", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "What to do?")],
        },
      }),
      { "ask-prev": { user: "sami", selected: [], text: "Just do it", at: "2026-09-12T13:20:00Z" } },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain("  sami answered: Just do it");
  });

  test("open ask suggestions keep the open-state text unchanged", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [openAskItem("DSP-10", "ask-open", "Should we ship v1?")],
        },
      }),
    );

    const lines = result.text.split("\n");
    expect(lines).toContain("  Open: no answer yet.");
    expect(result.text).not.toContain("answered");
  });

  test("issue suggestions produce no answer lines", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [issueItem("DSP-10", "Related issue")],
        },
      }),
    );

    expect(result.text).not.toContain("answered");
    expect(result.text).not.toContain(OPEN_LINK_TEXT);
  });

  test("no suggestions produces no answer fetches", async () => {
    const tracker = { posts: [] as string[], gets: [] as string[] };
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice(),
      {},
      tracker,
    );

    expect(tracker.gets).toHaveLength(0);
    expect(result.text).not.toContain("answered");
  });

  test("an inaccessible answer keeps the link with the original open-link text", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": "error" },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain(
      "- DSP-10 [done] Should we ship v1? → http://dispatch.test/issues/DSP-10/asks/ask-prev",
    );
    expect(lines).toContain(`  ${OPEN_LINK_TEXT}`);
    expect(result.text).not.toContain("answered");
  });

  test("a response with wrong ask id is not shown as an answer", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": { answer: DEFAULT_ANSWER, overrides: { id: "ask-wrong" } } },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain(`  ${OPEN_LINK_TEXT}`);
    expect(result.text).not.toContain("sami answered:");
  });

  test("a response with declined state is not shown as an answer", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": { answer: DEFAULT_ANSWER, overrides: { state: "resolved" } } },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain(`  ${OPEN_LINK_TEXT}`);
    expect(result.text).not.toContain("sami answered:");
  });

  test("terminal control characters in answer text and user are stripped", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      {
        "ask-prev": {
          user: "sami\x1b[31m\x07",
          selected: ["Ship\x1b[0m"],
          text: "do\x00it\x1b[2J",
          at: "2026-09-12T13:20:00Z",
        },
      },
    );

    const lines = result.text.split("\n");
    const answerLine = lines.find((l) => l.includes("answered:"));
    expect(answerLine).toBeDefined();
    expect(answerLine).not.toMatch(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]/);
    expect(answerLine).not.toContain("\x1b");
    expect(answerLine).toContain("sami");
    expect(answerLine).toContain("Ship");
    expect(answerLine).toContain("do");
    expect(answerLine).toContain("it");
  });

  test("duplicate suggestions in related produce only one fetch", async () => {
    const item = answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?");
    const tracker = { posts: [] as string[], gets: [] as string[] };
    await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [item, item],
        },
      }),
      { "ask-prev": DEFAULT_ANSWER },
      tracker,
    );

    expect(tracker.gets.filter((id) => id === "ask-prev")).toHaveLength(1);
  });

  test("the new ask's own id is not fetched", async () => {
    const tracker = { posts: [] as string[], gets: [] as string[] };
    await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-42", "ask-new", "Should we ship?")],
        },
      }),
      { "ask-new": DEFAULT_ANSWER },
      tracker,
    );

    expect(tracker.gets).not.toContain("ask-new");
  });

  test("other_projects answered asks are shown inline", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [],
          other_projects: [
            {
              kind: "ask",
              owner: {
                kind: "issue",
                key: "CORE-5",
                title: "Ship the webhook",
                status: "done",
                project: "CORE",
              },
              id: "ask-other",
              snippet: "Ship?",
              href: "/issues/CORE-5/asks/ask-other",
              ask: { state: "answered" },
            },
          ],
        },
      }),
      { "ask-other": DEFAULT_ANSWER },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain("  sami answered: Ship - We should ship it now");
    expect(result.text).not.toContain(OPEN_LINK_TEXT);
  });

  test("answer appears inline in check lines before decision support", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          search: "meaning_and_keywords",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": DEFAULT_ANSWER },
    );

    const lines = result.text.split("\n");
    const relatedIdx = lines.findIndex((l) => l.startsWith("Related items"));
    const answerIdx = lines.findIndex((l) => l.includes("sami answered:"));
    const dspIdx = lines.findIndex((l) => l.startsWith("Before asking a person"));

    expect(relatedIdx).toBeGreaterThanOrEqual(0);
    expect(answerIdx).toBeGreaterThan(relatedIdx);
    expect(dspIdx).toBeGreaterThan(answerIdx);
  });

  test("the receipt line is preserved even when answer lookups fail", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": "error" },
    );

    expect(result.text).toStartWith("Asked ask-new on DSP-42 (urgency med): Should we ship?");
    expect(result.text).toContain(decisionSupportLine);
    expect(result.text).toContain(followsSuffix);
  });

  test("an empty answer shows the empty-answer message inline", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "What to do?")],
        },
      }),
      { "ask-prev": { user: "sami", selected: [], text: "", at: "2026-09-12T13:20:00Z" } },
    );

    const lines = result.text.split("\n");
    expect(lines).toContain("  Answered, but the answer is empty.");
  });

  test("a slow read times out without blocking the receipt", async () => {
    const result = await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": "slow" },
    );

    expect(result.text).toStartWith("Asked ask-new on DSP-42 (urgency med): Should we ship?");
    expect(result.text).toContain(followsSuffix);
    expect(result.text).toContain(OPEN_LINK_TEXT);
    expect(result.text).not.toContain("sami answered:");
  });

  test("at most five reads are made when more suggestions are present", async () => {
    const items: WriteSuggestion[] = [];
    const answers: Record<string, AskAnswer> = {};
    for (let i = 0; i < 8; i += 1) {
      items.push(answeredAskItem(`DSP-${100 + i}`, `ask-${i}`, `Question ${i}`));
      answers[`ask-${i}`] = { user: "sami", selected: [`Yes ${i}`], text: null, at: "2026-09-12T13:20:00Z" };
    }
    const tracker = { posts: [] as string[], gets: [] as string[] };
    await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: { outcome: "found", related: items },
      }),
      answers,
      tracker,
    );

    expect(tracker.gets).toHaveLength(5);
  });

  test("exactly one POST write occurs", async () => {
    const tracker = { posts: [] as string[], gets: [] as string[] };
    await executeAsk(
      { issue: "DSP-42", question: "Should we ship?" },
      advice({
        suggestions: {
          outcome: "found",
          related: [answeredAskItem("DSP-10", "ask-prev", "Should we ship v1?")],
        },
      }),
      { "ask-prev": DEFAULT_ANSWER },
      tracker,
    );

    expect(tracker.posts).toHaveLength(1);
  });

  test("a failed write still fails", async () => {
    const failFetch = async (url: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const target = new URL(String(url));
      const method = init?.method ?? "GET";
      if (target.pathname === "/api/v1/issues/DSP-42/asks" && method === "POST") {
        return response({ code: "BAD_REQUEST", message: "invalid ask" }, 400);
      }
      if (target.pathname === "/api/v1/issues/DSP-42" && method === "GET") {
        return response({
          key: "DSP-42",
          title: "Title",
          status: "in_progress",
          labels: [],
          route: null,
          parent: null,
          external_links: [],
        });
      }
      if (target.pathname === "/api/v1/markdown/round-trip" && method === "POST") {
        const body = JSON.parse(String(init?.body));
        return response({ markdown: body.markdown });
      }
      throw new Error(`unexpected request: ${method} ${target.pathname}`);
    };

    resetAdviceMemory();
    const result = executeDispatchTool({
      tool: "dispatch_ask",
      args: { issue: "DSP-42", question: "Should we ship?" },
      cwd: "/workspace",
      host: "omp",
      sessionId: "session-1",
      config,
      env: {},
      exec: repoExec(),
      fetchImpl: keyedLayer(failFetch) as typeof fetch,
      subscriptions: async () => [],
    });

    await expect(result).rejects.toThrow();
  });
});
