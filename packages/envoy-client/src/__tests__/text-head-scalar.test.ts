import { describe, expect, test } from "bun:test";
import { type Envelope, legacyDispatchIssueSubject, type SessionAnswer } from "@legion/contracts";
import { decode } from "@toon-format/toon";
import { textHead } from "../ask-answer";
import { renderInbound } from "../delivery";
import { EXCERPT_SCAN_LIMIT, excerpt } from "../excerpt";
import { renderSessionAnswerItem } from "../session-answers";

const reader = "01a01111-2222-7333-4444-555555555555";
const actor = { kind: "session", id: "session-1" };

function envelope(overrides: Partial<Envelope> = {}): Envelope {
  return {
    event_id: "event-1",
    source: "agent",
    source_event_id: "agent.ses_sender.event-1",
    topic: "notifications.agent.ses_target",
    dedupe_key: "agent.ses_target.event-1",
    issued_at: 1,
    payload_summary: "message",
    trace_id: "trace-1",
    ...overrides,
  };
}

function dispatchEvent(type: string, payload: object): string {
  return JSON.stringify(
    envelope({
      event_id: "dispatch-1",
      source: "dispatch",
      source_event_id: "1",
      topic: legacyDispatchIssueSubject("DSP-1", ">"),
      payload_summary: "Dispatch update",
      payload: JSON.stringify({
        id: 1,
        issue_key: "DSP-1",
        seq: 7,
        type,
        actor,
        notify: true,
        created_at: "2026-09-09T00:00:00Z",
        payload,
      }),
    })
  );
}

describe("textHead does not split a Unicode scalar value", () => {
  test("a string that fits entirely is returned unchanged", () => {
    expect(textHead("hello world")).toBe("hello world");
  });

  test("an ordinary ASCII string longer than the limit is truncated", () => {
    expect(textHead("a".repeat(200))).toBe(`${"a".repeat(120)}\u2026`);
  });

  test("an astral character whose high surrogate falls at the boundary is excluded whole", () => {
    const prefix = "x".repeat(119);
    const head = textHead(`${prefix}\uD83D\uDE00 tail`, 120);
    expect(head).toBe(`${prefix}\u2026`);
  });

  test("an astral character that fits entirely within the limit is kept", () => {
    const prefix = "x".repeat(118);
    const head = textHead(`${prefix}\uD83D\uDE00 tail`, 120);
    expect(head).toBe(`${prefix}\uD83D\uDE00\u2026`);
  });

  test("a string of exactly the limit length is returned unchanged", () => {
    expect(textHead("b".repeat(120), 120)).toBe("b".repeat(120));
  });

  test("whitespace collapsing does not affect the surrogate-safe cut", () => {
    const prefix = "y".repeat(117);
    const head = textHead(`${prefix}   \uD83D\uDE00 tail`, 120);
    expect(head).toBe(`${prefix} \uD83D\uDE00\u2026`);
  });

  test("a lone high surrogate at the boundary is excluded", () => {
    const prefix = "h".repeat(119);
    const head = textHead(`${prefix}\uD83D tail`, 120);
    expect(head).toBe(`${prefix}\u2026`);
  });

  test("a lone low surrogate at the boundary is excluded", () => {
    const prefix = "l".repeat(119);
    const head = textHead(`${prefix}\uDE00 tail`, 120);
    expect(head).toBe(`${prefix}\u2026`);
  });

  test("a short string with an astral character is returned unchanged", () => {
    expect(textHead("ok \uD83D\uDE00")).toBe("ok \uD83D\uDE00");
  });
});

describe("renderInbound delivery preserves scalars in ask questions", () => {
  test("an ask.opened event whose question boundary crosses an astral character", () => {
    const questionPrefix = "z".repeat(119);
    const raw = dispatchEvent("ask.opened", {
      id: "ask-scalar",
      issue_key: "DSP-1",
      author: actor,
      question: `${questionPrefix}\uD83D\uDE00 and more words beyond the head`,
      options: [],
      multiple: false,
      urgency: "med",
      opened_event_id: 7,
      state: "open",
      answer: null,
      created_at: "2026-09-09T00:00:00Z",
    });
    const { content } = renderInbound(raw, reader);
    const card = decode(content) as { envoy: { dispatch: { question?: string } } };
    const question = card.envoy.dispatch.question ?? "";
    expect(question).toBe(`${questionPrefix}\u2026`);
  });

  test("an ask.opened event whose question fits within HEAD_LENGTH", () => {
    const question = "short \uD83D\uDE00 question";
    const raw = dispatchEvent("ask.opened", {
      id: "ask-short",
      issue_key: "DSP-1",
      author: actor,
      question,
      options: [],
      multiple: false,
      urgency: "med",
      opened_event_id: 7,
      state: "open",
      answer: null,
      created_at: "2026-09-09T00:00:00Z",
    });
    const { content } = renderInbound(raw, reader);
    const card = decode(content) as { envoy: { dispatch: { question?: string } } };
    expect(card.envoy.dispatch.question).toBe(question);
  });

  test("an ask.edited event truncates previous.question and anchor.quote without splitting a surrogate pair", () => {
    const previousPrefix = "p".repeat(119);
    const quotePrefix = "w".repeat(119);
    const raw = dispatchEvent("ask.edited", {
      id: "ask-edited-scalar",
      issue_key: "DSP-1",
      author: actor,
      question: "short current question",
      options: [{ label: "Option A" }],
      multiple: false,
      urgency: "med",
      opened_event_id: 7,
      anchor: {
        artifact_id: "artifact-1",
        block_id: "block-1",
        mark_id: "mark-1",
        quote: `${quotePrefix}\uD83D\uDE00 rest of the anchor quote`,
        orphaned: false,
      },
      state: "open",
      answer: null,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: "2026-09-11T03:26:00Z",
      previous: {
        question: `${previousPrefix}\uD83D\uDE00 rest of the previous question`,
        options: [{ label: "Old Option" }],
        multiple: false,
        urgency: "low",
      },
      edited_by: actor,
    });
    const { content } = renderInbound(raw, reader);
    const card = decode(content) as { envoy: { dispatch: Record<string, unknown> } };
    expect(card.envoy.dispatch["previous"]).toBe(`${previousPrefix}\u2026`);
    expect(card.envoy.dispatch["quote"]).toBe(`${quotePrefix}\u2026`);
  });

  test("a comment.created event truncates ask_question without splitting a surrogate pair", () => {
    const askQuestionPrefix = "c".repeat(119);
    const raw = JSON.stringify(
      envelope({
        event_id: "dispatch-2",
        source: "dispatch",
        source_event_id: "2",
        topic: "notifications.agent.session-asker",
        payload_summary: "DSP-1 comment created",
        in_reply_to: "ask-comment-scalar",
        payload: JSON.stringify({
          id: 2,
          issue_key: "DSP-1",
          seq: 8,
          type: "comment.created",
          actor,
          notify: true,
          created_at: "2026-09-09T00:00:00Z",
          payload: {
            id: "comment-scalar",
            issue_key: "DSP-1",
            author: actor,
            body: "A reply.",
            anchor: {
              artifact_id: "artifact-1",
              mark_id: "m-1",
              quote: "old line",
              orphaned: false,
            },
            reply_to: "comment-0",
            resolved: false,
            suggestion: null,
            created_at: "2026-09-09T00:00:00Z",
            artifact_name: "spec.md",
            ask_id: "ask-comment-scalar",
            ask_question: `${askQuestionPrefix}\uD83D\uDE00 rest of the ask question on this comment`,
          },
        }),
      })
    );
    const { content } = renderInbound(raw, reader);
    const card = decode(content) as { envoy: { dispatch: Record<string, unknown> } };
    expect(card.envoy.dispatch["question"]).toBe(`${askQuestionPrefix}\u2026`);
  });
});

describe("renderSessionAnswerItem preserves scalars in ask questions", () => {
  test("a session answer whose ask question boundary crosses an astral character", () => {
    const questionPrefix = "q".repeat(199);
    const item: SessionAnswer = {
      kind: "answer",
      relation: "answered_your_ask",
      id: "ask-scalar",
      at: "2026-10-27T11:00:00Z",
      author: { kind: "user", id: "tester@example.com" },
      text: "The answer text.",
      selected: ["Choice A"],
      ask: { id: "ask-scalar", question: `${questionPrefix}\uD83D\uDE00 more` },
      owner: { issue: { key: "CORE-1", title: "Scalar test" } },
      ref: "dispatch://CORE-1/ask/ask-scalar",
      href: "/issues/CORE-1/asks/ask-scalar",
    };
    const rendered = renderSessionAnswerItem(item);
    expect(rendered).toContain(`Question: ${questionPrefix}\u2026`);
    expect(rendered).not.toMatch(/[\uD800-\uDFFF]/u);
  });

  test("a session answer whose ask question fits within QUESTION_HEAD", () => {
    const question = "Will this \uD83D\uDE00 work?";
    const item: SessionAnswer = {
      kind: "answer",
      relation: "answered_your_ask",
      id: "ask-fit",
      at: "2026-10-27T11:00:00Z",
      author: { kind: "user", id: "tester@example.com" },
      text: "Yes.",
      selected: [],
      ask: { id: "ask-fit", question },
      owner: null,
      ref: null,
      href: "/agents/ses/live",
    };
    const rendered = renderSessionAnswerItem(item);
    expect(rendered).toContain(`Question: ${question}`);
    expect(rendered).not.toMatch(/[\uD800-\uDFFF]/u);
  });
});

describe("excerpt preserves scalars via textHead", () => {
  test("a tool result whose excerpt head falls on an astral boundary", () => {
    const prefix = "r".repeat(119);
    const result = excerpt(`${prefix}\uD83D\uDE00 rest of the tool output`, []);
    expect(result).toBe(`${prefix}\u2026`);
  });

  test("a tool result that fits within the excerpt head is kept whole", () => {
    expect(excerpt("short \uD83D\uDE00 output", [])).toBe("short \uD83D\uDE00 output");
  });

  test("a redacted token pushes an astral character onto the cut boundary", () => {
    const prefix = "d".repeat(109);
    const token = "secret12";
    const result = excerpt(`${prefix}${token}\uD83D\uDE00 text after the redacted boundary`, [
      token,
    ]);
    expect(result).toBe(`${prefix}[redacted]\u2026`);
  });
});

describe("excerpt preserves scalars at the scan limit", () => {
  const n = EXCERPT_SCAN_LIMIT;

  test("an astral character split at the scan limit is excluded without tokens", () => {
    const text = `${" ".repeat(n - 2)}v\uD83D\uDE00 more`;
    const result = excerpt(text, []);
    expect(result).toBe("v");
  });

  test("an astral character fitting within the scan limit is kept without tokens", () => {
    const text = `${" ".repeat(n - 3)}v\uD83D\uDE00 more`;
    const result = excerpt(text, []);
    expect(result).toBe("v\uD83D\uDE00");
  });

  test("an astral character split at the scan limit is excluded with a nonmatching token", () => {
    const text = `${" ".repeat(n - 2)}v\uD83D\uDE00 more`;
    const result = excerpt(text, ["nomatch9"]);
    expect(result).toBe("v");
  });

  test("an astral character fitting within the scan limit is kept with a nonmatching token", () => {
    const text = `${" ".repeat(n - 3)}v\uD83D\uDE00 more`;
    const result = excerpt(text, ["nomatch9"]);
    expect(result).toBe("v\uD83D\uDE00");
  });

  test("redaction expansion pushes an astral character onto the scan limit", () => {
    const token = "secret12";
    const text = `${" ".repeat(n - 11)}${token}\uD83D\uDE00 more`;
    const result = excerpt(text, [token]);
    expect(result).toBe("[redacted]");
    expect(result).not.toContain(token);
  });

  test("redaction expansion leaves an astral character within the scan limit", () => {
    const token = "secret12";
    const text = `${" ".repeat(n - 12)}${token}\uD83D\uDE00 more`;
    const result = excerpt(text, [token]);
    expect(result).toBe("[redacted]\uD83D\uDE00");
    expect(result).not.toContain(token);
  });

  test("a token spanning the scan limit is redacted without splitting the preceding astral character", () => {
    const token = "secret12";
    const text = `${" ".repeat(n - 3)}\uD83D\uDE00${token} tail`;
    const result = excerpt(text, [token]);
    expect(result).not.toContain(token);
    expect(result).toBe("\uD83D\uDE00[");
  });
});

describe("excerpt extends redaction coverage to whole characters", () => {
  const a = String.fromCodePoint(0x10437);
  const b = String.fromCodePoint(0x10438);
  const c = String.fromCodePoint(0x10837);

  test("a token piece ending inside a surrogate pair extends coverage forward", () => {
    const result = excerpt(`abcdefg${b} visible`, [`abcdefg${a}`]);
    expect(result).toBe("[redacted] visible");
    expect(result).not.toMatch(/[\uD800-\uDFFF]/u);
  });

  test("a token piece beginning inside a surrogate pair extends coverage backward", () => {
    const result = excerpt(`visible ${c}hijklmn`, [`${a}hijklmn`]);
    expect(result).toBe("visible [redacted]");
    expect(result).not.toMatch(/[\uD800-\uDFFF]/u);
  });

  test("token pieces splitting surrogate pairs at both ends extend coverage in both directions", () => {
    const result = excerpt(`visible ${c}abcdef${b} visible`, [`${a}abcdef${a}`]);
    expect(result).toBe("visible [redacted] visible");
    expect(result).not.toMatch(/[\uD800-\uDFFF]/u);
  });

  test("an exact token match covering whole surrogate pairs needs no extension", () => {
    const result = excerpt(`abcdefg${a} visible`, [`abcdefg${a}`]);
    expect(result).toBe("[redacted] visible");
    expect(result).not.toMatch(/[\uD800-\uDFFF]/u);
  });

  test("an unrelated token leaves supplementary characters intact", () => {
    const result = excerpt(`visible ${a} visible`, ["plain-99"]);
    expect(result).toBe(`visible ${a} visible`);
  });
});

describe("excerpt handles long-token shrink at the scan limit", () => {
  const n = EXCERPT_SCAN_LIMIT;
  const glyph = String.fromCodePoint(0x10437);

  test("a shrunk token whose last piece ends one position before the scan-limit astral character", () => {
    const token = "abcdefghijklmnop";
    const text = `${" ".repeat(n - 17)}${token}${glyph} more`;
    const result = excerpt(text, [token]);
    expect(result).toBe("[redacted]");
    expect(result).not.toContain(token);
    expect(result).not.toMatch(/[\uD800-\uDFFF]/u);
  });

  test("a shrunk token whose last piece ends two positions before the scan-limit astral character", () => {
    const token = "abcdefghijklmnop";
    const text = `${" ".repeat(n - 18)}${token}${glyph} more`;
    const result = excerpt(text, [token]);
    expect(result).toBe(`[redacted]${glyph}`);
    expect(result).not.toContain(token);
    expect(result).not.toMatch(/[\uD800-\uDFFF]/u);
  });
});
