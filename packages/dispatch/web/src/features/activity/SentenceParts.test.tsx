import { afterEach, beforeAll, expect, test } from "bun:test";
import { cleanup, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import {
  answerQuestionOf,
  NAMED_ASK,
  NAMED_DOCUMENT,
  NAMED_QUESTION,
} from "../../__tests__/question-answers";
import type { DispatchEvent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { activityDescription } from "./activity-model";
import { SentenceParts } from "./SentenceParts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

const ASK_ID = "ask-1";

/** An `ask.opened` event of CORE-1 whose question is `question`. */
function opened(question: string): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-09-10T10:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      anchor: null,
      answer: null,
      artifact_id: null,
      author: { id: "planner", kind: "session" },
      block_id: null,
      created_at: "2026-09-10T10:00:00Z",
      id: ASK_ID,
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question,
      state: "open",
      urgency: "med",
    },
    seq: 1,
    type: "ask.opened",
  } as unknown as DispatchEvent;
}

/** A `comment.created` event of CORE-1: a reply to the ask above whose question is `question`,
 *  with the documents the events read named for its reader - the reply's own
 *  (`question_document`) and the quoted ask's (`ask_question_document`). */
function replied(
  question: string,
  documents: { readonly ask: string | null; readonly reply: string | null }
): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    ask_question_document: documents.ask,
    created_at: "2026-09-10T10:05:00Z",
    id: 2,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      anchor: null,
      artifact_name: "",
      ask_id: ASK_ID,
      ask_question: question,
      author: { id: "alice", kind: "user" },
      body: "Answering that.",
      created_at: "2026-09-10T10:05:00Z",
      id: "reply-1",
      issue_key: "CORE-1",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
    },
    question_document: documents.reply,
    seq: 2,
    type: "comment.created",
  } as unknown as DispatchEvent;
}

/** Draws an event's line as the Activity tab draws it. */
function line(event: DispatchEvent) {
  return render(
    <MemoryRouter>
      <p>
        <SentenceParts parts={activityDescription(event)} />
      </p>
    </MemoryRouter>
  );
}

/** Waits until the quoted question names the ask its `#q2` declares, as a link reading as it. */
async function expectNamed(container: HTMLElement, sentence: string): Promise<void> {
  await waitFor(() => {
    const link = container.querySelector<HTMLAnchorElement>(`a[data-dispatch-ref="${NAMED_ASK}"]`);
    expect(link?.textContent).toBe(NAMED_QUESTION);
    expect(link?.getAttribute("href")).toBeTruthy();
  });
  expect(container.textContent).toBe(sentence);
}

// An event's line is in no link or button, so the question it quotes is drawn by the renderer
// as the ask's own record: a `#id` in it names the question of the ask's document and is a link
// reading as that question, as it is on the ask's card. Drawn as the projection with no record,
// the line would keep `#q2` as plain words. An event held from a live frame, which names no
// document, reads the ask's own binding first.
test("a #id in the question an event's line quotes is a link reading as the question it names", async () => {
  const answers = answerQuestionOf("ask", ASK_ID);
  const view = line(opened("Decide #q2 now."));
  try {
    await expectNamed(view.container, `asked “Decide ${NAMED_QUESTION} now.”`);
    expect(answers.questions.mock.calls).toEqual([
      ["ask", ASK_ID],
      ["artifact", NAMED_DOCUMENT],
    ]);
  } finally {
    view.unmount();
    answers.restore();
  }
});

// The events read names the ask's document for its reader, so the line reads that document's
// map alone and never the ask's binding.
test("an event the events read named draws its #id from the named document's map alone", async () => {
  const answers = answerQuestionOf("ask", ASK_ID);
  const view = line({ ...opened("Decide #q2 now."), question_document: NAMED_DOCUMENT });
  try {
    await expectNamed(view.container, `asked “Decide ${NAMED_QUESTION} now.”`);
    expect(answers.questions.mock.calls).toEqual([["artifact", NAMED_DOCUMENT]]);
  } finally {
    view.unmount();
    answers.restore();
  }
});

// A reply's line quotes the question of the ask it answers, whose document is the ask's for the
// reader and not the reply's: one of the two can be reserved to its author. An ask the reader
// may not see the document of names none, though the reply names one, so its `#q2` stays the
// words written and no map is read; a reply reserved away from the reader names none, though
// the ask it quotes names its document, whose `#q2` links.
test("a reply's quoted ask whose document the reader may not see keeps its #id as written", async () => {
  const answers = answerQuestionOf("ask", ASK_ID);
  const view = line(replied("Decide #q2 now.", { ask: null, reply: NAMED_DOCUMENT }));
  try {
    await waitFor(() => expect(view.container.textContent).toBe("replied to “Decide #q2 now.”"));
    expect(view.container.querySelector("a[data-dispatch-ref]")).toBeNull();
    expect(answers.questions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    answers.restore();
  }
});

test("a reply reserved from the reader still links the #id of the ask it quotes", async () => {
  const answers = answerQuestionOf("ask", ASK_ID);
  const view = line(replied("Decide #q2 now.", { ask: NAMED_DOCUMENT, reply: null }));
  try {
    await expectNamed(view.container, `replied to “Decide ${NAMED_QUESTION} now.”`);
    expect(answers.questions.mock.calls).toEqual([["artifact", NAMED_DOCUMENT]]);
  } finally {
    view.unmount();
    answers.restore();
  }
});
