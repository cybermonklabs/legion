import { expect, test } from "bun:test";
import type { PageOfMyAnswerRow } from "@legion/contracts/dispatch-api-v2";

import { answersPageOf } from "./queries";

const shared = {
  ask_id: "ask-1",
  ask_kind: "question",
  ask_state: "answered",
  at: "2026-01-01T00:00:03Z",
  current: true,
  edited_at: null,
  labels: ["ops"],
  owner: { issue: { key: "DONE-1", title: "The rows the Done view draws" } },
  question: "Which transport?",
  ref: "/issues/DONE-1/asks/ask-1",
} as const;
const answer = { at: "2026-01-01T00:00:03Z", selected: ["No"], text: null, user: "alice" };
const reply = { body: "Alice's reply.", id: "reply-1" };
const token = { session: "session-owner-proxy", token_name: "owner-proxy" };

function rowsOf(...items: readonly object[]) {
  const page = { items, limit: 50, offset: 0, total: items.length } as unknown as PageOfMyAnswerRow;
  return answersPageOf(page).rows ?? [];
}

test("an answer that names no token and waits on no one leaves both out of its row", () => {
  const [row] = rowsOf({
    ...shared,
    agreement: null,
    answer,
    answer_event_id: 2,
    event_id: 2,
    kind: "answer",
    through_token: null,
    waiting_on_person: null,
  });
  expect(row).toMatchObject({ answer, event_id: 2, kind: "answer", labels: ["ops"] });
  expect(row).not.toHaveProperty("through_token");
  expect(row).not.toHaveProperty("waiting_on_person");
});

test("an answer keeps its token and the person it waits on, and a reply has no event", () => {
  const [answered, replied] = rowsOf(
    {
      ...shared,
      agreement: null,
      answer,
      event_id: 3,
      kind: "answer",
      through_token: token,
      waiting_on_person: "bob",
    },
    { ...shared, kind: "reply", reply, waiting_on_person: "alice" }
  );
  expect(answered).toMatchObject({ event_id: 3, through_token: token, waiting_on_person: "bob" });
  expect(replied).toMatchObject({ kind: "reply", reply, waiting_on_person: "alice" });
  expect(replied).not.toHaveProperty("event_id");
});

test("an answer from a server that names its event answer_event_id has the same row", () => {
  const [row] = rowsOf({ ...shared, answer, answer_event_id: 4, kind: "answer" });
  expect(row).toMatchObject({ answer, event_id: 4 });
});
