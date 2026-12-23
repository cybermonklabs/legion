import { afterEach, expect, test } from "bun:test";

import { inboxOpenResultSelector } from "./inbox-open-timing";

afterEach(() => {
  document.body.replaceChildren();
});

/** The reading column as it shows the approval request `askId`: its head, which holds Approve,
 *  above the scroller with the request's question and the document under it. */
function approvalPane(askId: string) {
  document.body.innerHTML = `
    <main id="main-content">
      <section id="inbox-pane">
        <header><button data-approval-request-approve=""><span id="approve">Approve</span></button></header>
        <section data-inbox-pane-scroller="">
          <div data-inbox-pane-content="">
            <div data-inbox-approval-question="${askId}"><p id="question">May this ship?</p></div>
            <div data-approval-held=""><p id="document">The document under review</p></div>
          </div>
        </section>
      </section>
    </main>`;
  const byId = (id: string) => document.getElementById(id) as HTMLElement;
  return { approve: byId("approve"), document: byId("document"), question: byId("question") };
}

test("an approval's result holds its question and the head that holds Approve, and not the document", () => {
  const { approve, document: version, question } = approvalPane("ask-1");
  const result = inboxOpenResultSelector("ask-1", "ask");
  expect(question.closest(result)).not.toBeNull();
  expect(approve.closest(result)).not.toBeNull();
  expect(version.closest(result)).toBeNull();
});

test("another request's result holds nothing of the approval the column shows", () => {
  const { approve, question } = approvalPane("ask-1");
  const other = inboxOpenResultSelector("ask-2", "ask");
  expect(question.closest(other)).toBeNull();
  expect(approve.closest(other)).toBeNull();
});

test("on a phone an approval's result holds the request's state under the replies, and not the document", () => {
  document.body.innerHTML = `
    <section id="inbox-pane">
      <section data-inbox-pane-scroller="">
        <div data-inbox-pane-content="">
          <div data-inbox-approval-question="ask-1"><p id="question">May this ship?</p></div>
          <div data-approval-held=""><div>
            <div data-inbox-request-state="ask-1"><span data-request-awaits="" id="state">Spec v4</span></div>
            <p id="document">The document under review</p>
          </div></div>
        </div>
      </section>
    </section>`;
  const state = document.getElementById("state");
  expect(state?.closest(inboxOpenResultSelector("ask-1", "ask"))).not.toBeNull();
  expect(state?.closest(inboxOpenResultSelector("ask-2", "ask"))).toBeNull();
  expect(
    document.getElementById("document")?.closest(inboxOpenResultSelector("ask-1", "ask"))
  ).toBeNull();
});

test("a card's, a record's and a decision's result is the element that names the ask, without the head", () => {
  for (const attribute of ["data-ask-card", "data-ask-record", "data-inbox-decision"]) {
    document.body.innerHTML = `
      <section id="inbox-pane">
        <header><button><span id="head">Snooze</span></button></header>
        <div ${attribute}="ask-1"><p id="words">What should ship?</p></div>
      </section>`;
    const result = inboxOpenResultSelector("ask-1", "ask");
    expect(document.getElementById("words")?.closest(result)).not.toBeNull();
    expect(document.getElementById("head")?.closest(result)).toBeNull();
  }
});

test("a settled card's result holds the Referenced by and the thread drawn beside its record, and another ask's holds nothing of them", () => {
  document.body.innerHTML = `
    <section id="inbox-pane">
      <div data-answer-card="ask-1">
        <article data-ask-record="ask-1"><p id="record">Answered</p></article>
        <div data-inbox-ask-references="ask-1"><button aria-controls="panel" id="references">Referenced by (1)</button></div>
        <section data-inbox-ask-thread="ask-1"><ul><li data-reply=""><p id="reply">Looked at it.</p></li></ul><button id="send">Send</button></section>
      </div>
    </section>`;
  for (const id of ["record", "references", "reply", "send"]) {
    const element = document.getElementById(id);
    expect(element?.closest(inboxOpenResultSelector("ask-1", "ask")), id).not.toBeNull();
    expect(element?.closest(inboxOpenResultSelector("ask-2", "ask")), id).toBeNull();
  }
});

test("an approval's result holds the replies under its question", () => {
  document.body.innerHTML = `
    <section id="inbox-pane">
      <section data-inbox-pane-scroller="">
        <div data-inbox-approval-question="ask-1"><p>May this ship?</p></div>
        <div><section data-inbox-ask-thread="ask-1"><ul><li data-reply=""><p id="reply">Looked at it.</p></li></ul></section></div>
        <div data-approval-held=""><p id="document">The document under review</p></div>
      </section>
    </section>`;
  const result = inboxOpenResultSelector("ask-1", "ask");
  expect(document.getElementById("reply")?.closest(result)).not.toBeNull();
  expect(document.getElementById("document")?.closest(result)).toBeNull();
});

test("a thread's result is its own element in the reading column", () => {
  document.body.innerHTML = `
    <section id="inbox-pane">
      <header><span id="head">Open page</span></header>
      <div data-inbox-thread="thread-1"><p id="words">A reply</p></div>
    </section>`;
  const result = inboxOpenResultSelector("thread-1", "thread");
  expect(document.getElementById("words")?.closest(result)).not.toBeNull();
  expect(document.getElementById("head")?.closest(result)).toBeNull();
});

test("an Agent thread's result holds the line after the thread saying its session is not listed, and another thread's holds nothing of it", () => {
  document.body.innerHTML = `
    <section id="inbox-pane">
      <div class="contents"><div data-inbox-thread="thread-1"><p id="words">A reply</p></div></div>
      <div data-inbox-thread-ended="thread-1" id="ended">Not in the live session list — it may have ended.</div>
    </section>`;
  const ended = document.getElementById("ended");
  expect(ended?.closest(inboxOpenResultSelector("thread-1", "thread"))).not.toBeNull();
  expect(ended?.closest(inboxOpenResultSelector("thread-2", "thread"))).toBeNull();
});
