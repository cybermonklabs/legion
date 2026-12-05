import { describe, expect, test } from "bun:test";
import type {
  AdviceDeclinedAsk,
  SessionAnswer,
  WriteAdvice,
  WriteSuggestion,
} from "@legion/contracts";
import { declinedAskLines, relatedCheckLines } from "../related-check";
import { renderSessionAnswerItem } from "../session-answers";

/** The four sentences Dispatch writes beside a person's note when they decline to answer
 *  (`model.DeclineDispatchWords`). Every reader of a decline prints them, so they are written
 *  here as the server writes them. */
const DISPATCH_WORDS =
  "The person chose not to answer this question. Decide the next step without an answer. " +
  "Do not ask this question again unless the facts change. Write in your work what you assumed.";

/** The write these lines stand on: a declined ask is only ever printed for a write on an issue,
 *  so the key is always known, and the link is made absolute against the Dispatch URL. */
const ISSUE_KEY = "CORE-7";
const CONFIG_URL = "http://dispatch.test";

/** A write's advice as the ask route and the document-edit route answer it, carrying the
 *  issue's declined asks when the server read them and nothing where it sent none. */
function advice(declined?: readonly AdviceDeclinedAsk[]): WriteAdvice {
  return {
    decision_blocks: 0,
    decision_blocks_added: 0,
    issue_status: "in_progress",
    session_writes_since_human: 0,
    your_open_asks: null,
    ...(declined === undefined ? {} : { declined_asks: [...declined] }),
  };
}

const transport: AdviceDeclinedAsk = {
  id: "ask-1",
  question: "Which transport ships first?",
  note: "Whoever builds it decides.",
};
const region: AdviceDeclinedAsk = {
  id: "ask-2",
  question: "Which region goes first?",
  note: "",
};

describe("what a write about to ask is told of the issue's declined asks", () => {
  test("a declined ask of the issue is printed as declined and never as answered", () => {
    const lines = declinedAskLines(advice([transport, region]), ISSUE_KEY, CONFIG_URL);

    expect(lines).toEqual([
      "This issue holds 2 questions a person declined to answer. Ask one again only if the facts have changed:",
      "- Declined: Which transport ships first? → http://dispatch.test/issues/CORE-7/asks/ask-1",
      "  Their note: Whoever builds it decides.",
      "- Declined: Which region goes first? → http://dispatch.test/issues/CORE-7/asks/ask-2",
    ]);
    // A decline is not an answer: a reader that took one for the other would stop waiting on a
    // person who said nothing.
    expect(lines.join("\n")).not.toMatch(/answered|answer:/iu);

    expect(declinedAskLines(advice([transport]), ISSUE_KEY, CONFIG_URL)[0]).toBe(
      "This issue holds a question a person declined to answer. Ask it again only if the facts have changed:"
    );

    // The server cuts the question and the note to the length this line shows and marks what
    // it cut, so the line prints both as they came: cutting again here would take a reader's
    // text away twice. The note is longer than that head, so a client that still cut its own
    // would shorten it.
    const sentCut: AdviceDeclinedAsk = {
      id: "ask-3",
      question: "Which queue, of the ones the exporter already writes to,…",
      note: `${"word ".repeat(80).trim()}…`,
    };
    expect(declinedAskLines(advice([sentCut]), ISSUE_KEY, CONFIG_URL)).toEqual([
      "This issue holds a question a person declined to answer. Ask it again only if the facts have changed:",
      `- Declined: ${sentCut.question} → http://dispatch.test/issues/CORE-7/asks/ask-3`,
      `  Their note: ${sentCut.note}`,
    ]);
  });

  test("a write the server sent no declined asks on prints nothing, and a broken one prints why", () => {
    expect(declinedAskLines(undefined, ISSUE_KEY, CONFIG_URL)).toEqual([]);
    expect(declinedAskLines(advice(), ISSUE_KEY, CONFIG_URL)).toEqual([]);
    expect(declinedAskLines(advice([]), ISSUE_KEY, CONFIG_URL)).toEqual([]);

    // The lines ride on a write that already succeeded, so a result this client cannot read
    // costs the reader these lines and nothing above them.
    const unreadable = {
      get declined_asks(): readonly AdviceDeclinedAsk[] {
        throw new Error("the advice could not be read");
      },
    } as unknown as WriteAdvice;

    expect(declinedAskLines(unreadable, ISSUE_KEY, CONFIG_URL)).toEqual([
      "The issue's declined asks could not be shown: the advice could not be read",
    ]);
  });

  // The server-side check proves what `GET /api/v1/agents/{session_id}/answers` answers, not
  // what the session reads: this is the line `dispatch answers` and the per-request list print.
  test("dispatch answers prints a decline with the person's note apart from Dispatch's words", () => {
    const declined: SessionAnswer = {
      kind: "declined",
      relation: "declined_your_ask",
      id: "ask-1",
      at: "2026-10-27T11:00:00Z",
      author: { kind: "user", id: "ana@example.com" },
      text: "Whoever builds it decides.",
      dispatch_words: DISPATCH_WORDS,
      ask: { id: "ask-1", question: "Which transport ships first?" },
      owner: { issue: { key: "CORE-7", title: "One transport for the service" } },
      ref: "dispatch://CORE-7/ask/ask-1",
      href: "/issues/CORE-7/asks/ask-1",
    };

    expect(renderSessionAnswerItem(declined)).toBe(
      [
        "2026-10-27T11:00:00Z · user ana@example.com · declined to answer your ask",
        "dispatch://CORE-7/ask/ask-1 · CORE-7: One transport for the service",
        "<question>",
        "Which transport ships first?",
        "</question>",
        "<dispatch_words>",
        DISPATCH_WORDS,
        "</dispatch_words>",
        "<text>",
        "Whoever builds it decides.",
        "</text>",
      ].join("\n")
    );

    // A decline with no note is the ordinary one: Dispatch's words stand alone, with no block
    // where the person's note would be.
    expect(renderSessionAnswerItem({ ...declined, text: "" })).toBe(
      [
        "2026-10-27T11:00:00Z · user ana@example.com · declined to answer your ask",
        "dispatch://CORE-7/ask/ask-1 · CORE-7: One transport for the service",
        "<question>",
        "Which transport ships first?",
        "</question>",
        "<dispatch_words>",
        DISPATCH_WORDS,
        "</dispatch_words>",
      ].join("\n")
    );
  });
});

describe("the related-item check's hits", () => {
  // A hit of a comment or a message carries the post's `snippet`, and a hit carries no mark of a
  // delete (`WriteSuggestion`). The line names the hit by its owner and links it, and prints no
  // snippet, so no check, fresh or kept, prints a part of a post's body.
  test("a hit of a comment or a message prints its owner and its link, and never its snippet", () => {
    const hit = (kind: string, key: string, id: string): WriteSuggestion => ({
      kind,
      owner: { kind: "issue", key, title: "Webhook retries", status: "triage" },
      id,
      snippet: `the <mark>webhook</mark> words of ${id}`,
      href: `/issues/${key}#${kind}-${id}`,
    });

    const lines = relatedCheckLines(
      {
        outcome: "found",
        search: "meaning_and_keywords",
        related: [hit("comment", "CORE-7", "c-1"), hit("message", "CORE-8", "m-1")],
      },
      { project: "CORE", text: "Retry webhook deliveries", linkBase: CONFIG_URL }
    );

    expect(lines).toEqual([
      "Related items (searched by meaning and keywords):",
      "- CORE-7 [triage] Webhook retries → http://dispatch.test/issues/CORE-7#comment-c-1",
      "- CORE-8 [triage] Webhook retries → http://dispatch.test/issues/CORE-8#message-m-1",
    ]);
  });

  test("answered suggestions keep the link and state without copying the answer", () => {
    const text = "Use the private worksheet for the first example.";
    const previousAsk = {
      state: "answered" as const,
      answer: { user: "alice", at: "2026-10-27T11:00:00Z", selected: [], text },
    };
    const item: WriteSuggestion = {
      kind: "ask",
      id: "ask-1",
      owner: { kind: "issue", key: ISSUE_KEY, title: "The old decision", status: "done" },
      href: `/issues/${ISSUE_KEY}/asks/ask-1`,
      snippet: text,
      ask: previousAsk,
    };
    const lines = relatedCheckLines(
      { outcome: "found", related: [item] },
      { project: "CORE", text: "Read the decision", linkBase: CONFIG_URL }
    );
    expect(lines.join("\n")).not.toContain(text);
    expect(lines[1]).toContain(`${CONFIG_URL}${item.href}`);
    expect(lines[2]).toContain("Answered");
  });
});
