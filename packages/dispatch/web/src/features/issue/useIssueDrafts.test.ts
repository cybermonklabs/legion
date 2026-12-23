import { expect, test } from "bun:test";

import { Session, startIssue } from "./issue-drafts-fixture";

test("a title write that lands with no answer keeps the title it sent", () => {
  const session = new Session();
  session.type("a");
  session.end();
  session.step(() => {
    session.drafts.onIssueSuccess(session.issue, { title: "a" });
    session.drafts.onIssueSettled(null);
  });
  expect({
    title: session.drafts.title,
    changed: session.drafts.titleDirty,
    sent: session.titlesSent(),
  }).toEqual({ title: "a", changed: false, sent: ["a"] });
});

test("the issue's title typed back behind a queued save, with no end, lets the save go as the write ahead lands, and the end of the edit sends it", () => {
  const session = new Session();
  session.type("a");
  session.end();
  session.type("ab");
  session.end();
  session.type(startIssue.title);
  session.land();
  expect({ title: session.drafts.title, sent: session.titlesSent() }).toEqual({
    title: startIssue.title,
    sent: ["a", "ab"],
  });
  session.land();
  session.end();
  expect(session.titlesSent()).toEqual(["a", "ab", startIssue.title]);
});

test("a title queued behind another field's write is not sent once another reader sets the issue to it, and the field keeps it, the reader's ended choice, through that reader's next title", () => {
  const session = new Session();
  session.step(() => session.drafts.requestStatusSubmit("done"));
  session.type("X");
  session.end();
  session.otherReader("X");
  const landed = { ...session.issue, status: "done" };
  session.step(() => {
    session.drafts.onIssueSuccess(landed, { status: "done" });
    session.drafts.onIssueSettled(null);
  });
  session.otherReader("Plan the review");
  expect({ title: session.drafts.title, sent: session.received }).toEqual({
    title: "X",
    sent: [{ status: "done" }],
  });
});

test("a draft with a title queued behind another field's write keeps the reader's text as another reader's titles arrive", () => {
  const session = new Session();
  session.step(() => session.drafts.requestStatusSubmit("done"));
  session.type("t1");
  session.end();
  session.type("t2");
  session.otherReader("t2");
  session.otherReader("o1");
  const shown = session.drafts.title;
  session.land();
  session.land();
  expect({ shown, title: session.drafts.title, sent: session.titlesSent() }).toEqual({
    shown: "t2",
    title: "t2",
    sent: ["t1"],
  });
});
