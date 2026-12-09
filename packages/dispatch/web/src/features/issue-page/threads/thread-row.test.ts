import { expect, test } from "bun:test";
import type {
  AskRead,
  AskThreadRow,
  CommentThreadRow,
  MessageRead,
  MessageThreadPage,
} from "@legion/contracts";

import type { Actor } from "../../../api/types";
import approvalBody from "./fixtures/asks-approval.json";
import decisionsBody from "./fixtures/asks-decision-block.json";
import changedBody from "./fixtures/comments-orphaned-changed.json";
import deletedBody from "./fixtures/comments-orphaned-deleted.json";
import resolvedBody from "./fixtures/comments-resolved.json";
import agentsBody from "./fixtures/messages-between-agents.json";
import noteBody from "./fixtures/messages-note.json";
import { capturedRecord, orphanedRow, fixtureRecord as record } from "./thread-fixtures";
import type { ThreadSource } from "./thread-records";
import { cutRowLine, cutRowWords, rowDocument, rowMeta, threadRow } from "./thread-row";

const names = {
  author: (actor: Actor) => actor.origin?.session_title ?? actor.id,
  project: "PDFD720CB",
};

const approval = capturedRecord(approvalBody as AskRead);
const decision = capturedRecord(decisionsBody[0] as AskThreadRow);
const note = capturedRecord(noteBody as MessageRead);
const agents = capturedRecord((agentsBody as MessageThreadPage).threads?.[0] as ThreadSource);
const deleted = capturedRecord(orphanedRow(deletedBody));
const changed = capturedRecord(orphanedRow(changedBody));

test("ROW-1: the fixture's approval, block decision and untargeted agent note have their own kinds and marks", () => {
  expect(threadRow(approval, names)).toMatchObject({ glyph: "✓", kind: "Approval request" });
  expect(threadRow(decision, names)).toMatchObject({ glyph: "◆", kind: "Decision" });
  expect(threadRow(note, names)).toMatchObject({ glyph: "⁕", kind: "Note" });
  const person = approval.writes.find((write) => write.author.kind === "user");
  if (person === undefined) throw new Error("No captured person's write.");
  expect(threadRow({ ...note, writes: [...note.writes, person] }, names).kind).toBe("Note");
  expect(threadRow(record("b5979723"), names).kind).toBe("Comment");
  expect(threadRow(record("c1d04870"), names).kind).toBe("Comment on text");
  expect(threadRow(record("99945b76"), names).kind).toBe("Note");
  expect(threadRow(record("b788d337"), names).kind).toBe("Message");
});

test("ROW-1, U1: a targeted message names its role or its session's whole title", () => {
  expect(threadRow(record("2dc5b959"), names).kind).toBe("Message to planner");
  expect(threadRow(record("a92a5f53"), names).kind).toBe("Message to Planner (threads)");
  expect(threadRow(agents, names).agent).toBeDefined();
  expect(threadRow(note, names).agent).toBeUndefined();
});

test("ROW-1, U1: the row uses the resolved role holder's whole name and keeps the vacant-role fallback", () => {
  const shown = record("2dc5b959");
  const recipient = {
    id: "current-holder",
    kind: "session",
    origin: { session_title: "Legion architect · ACME-1196" },
  } as const;
  expect(threadRow(shown, { ...names, recipient })).toMatchObject({
    agent: "Legion architect · ACME-1196",
    kind: "Message to Legion architect · ACME-1196",
  });
  expect(threadRow(shown, names).kind).toBe("Message to planner");
  expect(
    threadRow(shown, {
      ...names,
      recipient: { ...recipient, origin: { session_title: "The current live title" } },
    }).kind
  ).toBe("Message to The current live title");
});

test("ROW-1, U1: an explicit session target is named from the record's complete authors where no held write is its own", () => {
  const shown = record("a92a5f53");
  // A page row holds the newest replies alone, and names every author of its thread: here the
  // target's own reply is among those authors and not among the writes the row holds.
  const held = shown.writes.filter((write) => write.author.id !== "threads-planner");
  expect(held).toHaveLength(shown.writes.length - 1);
  expect(threadRow({ ...shown, writes: held }, names).kind).toBe("Message to Planner (threads)");
});

test("ROW-2: approvals say Changes requested or Approved, not the ask head's Answered", () => {
  expect(threadRow(approval, names).state).toBe("Changes requested");
  if (approval.kind !== "ask" || approval.root.answer === null)
    throw new Error("No approval answer.");
  expect(
    threadRow(
      {
        ...approval,
        root: { ...approval.root, answer: { ...approval.root.answer, selected: ["Approve"] } },
      },
      names
    ).state
  ).toBe("Approved");
  expect(threadRow(decision, names).state).toBe("Answered");
});

test("ROW-2 and ROW-3: only an open ask has urgency and only the known reader's turn says Waiting on you", () => {
  const ask = record("4b7efdcf");
  expect(ask.waitsOn).toBeDefined();
  expect(threadRow(ask, { ...names, reader: ask.waitsOn })).toMatchObject({
    state: "Waiting on you",
    waiting: true,
  });
  expect(threadRow(ask, names)).toMatchObject({ state: "Open", waiting: false });
  expect(threadRow(ask, { ...names, reader: "somebody-else" }).state).toBe("Open");
  expect(threadRow(ask, names).urgency).toBeDefined();
  expect(threadRow(approval, names).urgency).toBeUndefined();
  expect(threadRow(note, names).state).toBeUndefined();
});

test("ROW-2: every closed-without-answer state reads the resolution, not only resolved", () => {
  const ask = record("59ab65ed");
  if (ask.kind !== "ask") throw new Error("No ask.");
  for (const [kind, state] of [
    ["declined", "Declined"],
    ["retracted", "Retracted"],
    ["withdrawn", "Withdrawn"],
    ["resolved", "Resolved"],
  ] as const) {
    const closed = {
      ...ask,
      root: {
        ...ask.root,
        state: "resolved" as const,
        resolution: { actor: ask.root.author, at: ask.root.created_at, kind, reason: "" },
      },
    };
    expect(threadRow(closed, names)).toMatchObject({ state, urgency: undefined, waiting: false });
  }
});

test("GONE-1 and TEXT-4: the captured block status distinguishes deleted text from changed text without reading a block", () => {
  expect(threadRow(deleted, names).state).toBe("On deleted text");
  expect(threadRow(changed, names).state).toBeUndefined();
  expect(threadRow(capturedRecord(resolvedBody[0] as CommentThreadRow), names).state).toBe(
    "Resolved"
  );
});

test("ROW-8, U1 and LS-8: first-write order and actor identity, never a duplicate name, decide the participants", () => {
  const shown = record("73914aae");
  expect(threadRow(shown, names).people).toEqual([
    "alice",
    "Planner (threads)",
    "Legion daemon · PDFD720CB",
  ]);
  const sameNames = threadRow(shown, { ...names, author: () => "Same name" });
  expect(sameNames.actors).toHaveLength(3);
  expect(sameNames.people).toEqual(["Same name", "Same name", "Legion daemon · PDFD720CB"]);
  expect(threadRow(note, names).actors.length).toBeLessThan(note.writes.length);
});

test("ROW-18 and ROW-19: a quoting record has only its own authors, replies and activity", () => {
  const post = record("18ddeb81");
  const quoting = record("b6099daa");
  expect(threadRow(quoting, names).people).toEqual(["Planner (threads)", "Reviewer (threads)"]);
  expect(threadRow(post, names).people).toEqual(["alice", "bob"]);
  expect(threadRow(post, names)).toMatchObject({
    activity: post.replies[0]?.created_at,
    replies: post.replies.length,
  });
  expect(threadRow(quoting, names)).toMatchObject({
    activity: quoting.replies[0]?.created_at,
    replies: quoting.replies.length,
  });
});

test("ROW-7: documents come from the issue's already-read artifacts or the block ask's slug", () => {
  if (decision.kind !== "ask" || decision.root.block_artifact === undefined)
    throw new Error("No block document.");
  const document = decision.root.block_artifact;
  expect(rowDocument(decision, [{ id: document.id, name: "spec.md" }])).toBe("spec.md");
  expect(rowDocument(decision, [])).toBe(document.slug);
  expect(rowDocument(note, [])).toBeUndefined();
  if (deleted.kind !== "comment" || deleted.root.anchor === null) throw new Error("No anchor.");
  expect(rowDocument(deleted, [{ id: deleted.root.anchor.artifact_id, name: "notes.md" }])).toBe(
    "notes.md"
  );
});

test("U5: a cut ends at a whole short word, including a hyphen, date or slash", () => {
  for (const word of ["code-owner", "2026-11-28", "agent-infra", "src/file.ts"]) {
    expect(cutRowWords(`Needs a ${word} next`, (value) => value.length <= 13)).toBe("Needs a…");
  }
  expect(cutRowWords("A short whole line", (value) => value.length <= 30)).toBe(
    "A short whole line"
  );
});

test("U5: only a word of at least sixteen characters may end inside, and a surrogate pair stays whole", () => {
  expect(cutRowWords("Read abcdefghijklmnop next", (value) => value.length <= 15)).toBe(
    "Read abcdefghi…"
  );
  expect(cutRowWords("abcdefghijklmnop", (value) => value.length <= 9)).toBe("abcdefgh…");
  expect(cutRowWords("abcdefghijklmno next", (value) => value.length <= 9)).toBe("…");
  expect(cutRowWords("abcdefghijklmn😀more", (value) => value.length <= 16)).toBe(
    "abcdefghijklmn…"
  );
});

test("ROW-6: a shortened line does not put its ellipsis after punctuation", () => {
  for (const stop of [".", ",", ";", ":", '."']) {
    expect(
      cutRowWords(`First word${stop} more words`, (value) => value.length <= 11 + stop.length)
    ).toBe("First…");
  }
});

test("ROW-6: the room is two measured lines, not one sentence or a hundred characters", () => {
  const text = "Read the first sentence. Read the second sentence too.";
  expect(cutRowLine(text, 30, (value) => value.length)).toBe(text);
  expect(cutRowLine(text, 20, (value) => value.length)).toBe("Read the first sentence. Read the…");
  expect(cutRowLine("a".repeat(240), 140, (value) => value.length)).toHaveLength(240);
});

test("U9: a reference's key and separator are never cut or broken", () => {
  expect(cutRowWords("Read ACME-123\u00a0·\u00a0a question", (value) => value.length <= 15)).toBe(
    "Read…"
  );
});

test("ROW-7 and ROW-8: the document gives way first and the author keeps at least its first word", () => {
  const width = (text: string) => text.length;
  expect(rowMeta("First author", "weekend-docket-2026-11-07.md", 32, width)).toEqual({
    document: "weekend-docket-2…",
    name: "First author",
  });
  expect(rowMeta("First author name", "spec.md", 20, width)).toEqual({
    document: "spec.md",
    name: "First…",
  });
  expect(rowMeta("First author name", "spec.md", 10, width)).toEqual({
    document: "…",
    name: "First…",
  });
  expect(rowMeta("First author name", undefined, 10, width)).toEqual({
    document: undefined,
    name: "First…",
  });
});

test("route strings use the shared urgency fallback, known closed-state words and nullable approval selections", () => {
  const open = record("4b7efdcf");
  if (open.kind !== "ask" || approval.kind !== "ask" || approval.root.answer === null)
    throw new Error("The captured asks are missing.");
  expect(threadRow({ ...open, root: { ...open.root, urgency: "new-level" } }, names).urgency).toBe(
    "Medium"
  );
  const withoutSelection = {
    ...approval,
    root: { ...approval.root, answer: { ...approval.root.answer, selected: null } },
  };
  expect(threadRow(withoutSelection, names).state).toBe("Approved");
  expect(
    threadRow(
      {
        ...open,
        root: {
          ...open.root,
          state: "resolved",
          resolution: {
            actor: open.root.author,
            at: open.root.created_at,
            kind: "new-resolution",
            reason: "",
          },
        },
      },
      names
    ).state
  ).toBe("Resolved");
});
