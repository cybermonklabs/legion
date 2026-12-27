import { describe, expect, test } from "bun:test";
import { readDispatchPayload } from "./dispatch-api";

const COMMENT = "0b3f6a52-6f0e-4c0e-9a51-3a1c3a0e7b10";
const PERSON = { kind: "user", id: "alice" };

const unmarked = {
  attempt: 2,
  mode: "steer",
  comment_id: COMMENT,
  target: "session:ses_target",
} as const;
const send = {
  ...unmarked,
  event_key: "dispatch-4711",
  retry: true,
  retry_key: "dispatch-retry:v1:WyJkaXNwYXRjaC00NzExIl0",
  retry_number: 7304,
} as const;
const marked = { ...send, event_id: "dispatch-comment:v1:WyJjLTEiXQ" } as const;

const payload = {
  id: COMMENT,
  issue_key: "CORE-1",
  artifact_id: null,
  author: PERSON,
  body: "@ses_target please look",
  reply_to: null,
  ask_id: null,
  mentions: [],
  deliveries: [],
  created_at: "2026-12-27T04:00:00Z",
  artifact_name: "",
};

const event = {
  id: 4711,
  issue_key: "CORE-1",
  artifact_id: null,
  project: "CORE",
  seq: 9,
  type: "comment.created",
  actor: PERSON,
  notify: true,
  created_at: "2026-12-27T04:00:00Z",
  payload,
};

function readCopy(members: object) {
  const reading = readDispatchPayload({ ...event, quiet: false, ...members });
  if (reading.kind !== "event") throw new Error(`the copy reads as ${reading.kind}`);
  return reading.event;
}

describe("the delivery part of a comment's send", () => {
  test("a send with no mark is read with its four members", () => {
    const reading = readDispatchPayload({ event, delivery: unmarked });
    expect(reading.kind === "event" && reading.delivery).toEqual(unmarked);
  });

  test("a marked Retry whose number is not its attempt's is read with every member it has", () => {
    const reading = readDispatchPayload({ event, delivery: marked });
    expect(reading.kind === "event" && reading.delivery).toEqual(marked);
  });

  test("a frame whose event is incomplete still names its whole send", () => {
    const { artifact_name: _, ...incomplete } = payload;
    const reading = readDispatchPayload({
      event: { ...event, payload: incomplete },
      delivery: marked,
    });
    expect(reading.kind === "recovered" && reading.failure.delivery).toEqual(marked);
  });

  test.each([0, -1, 1.5])("a Retry numbered %p is refused", (retry_number) => {
    expect(readDispatchPayload({ event, delivery: { ...marked, retry_number } })).toEqual({
      kind: "raw",
      targeted: true,
    });
  });
});

describe("the sends that a comment's copy names", () => {
  test("each entry is read whole", () => {
    const first = { ...unmarked, attempt: 1, mode: "btw", event_key: "dispatch-4711" } as const;
    expect(readCopy({ comment_sends: [first, send] }).comment_sends).toEqual([first, send]);
  });

  test("a copy that names no send differs from one that says nothing of them", () => {
    expect(readCopy({ comment_sends: [] }).comment_sends).toEqual([]);
    expect(readCopy({})).not.toHaveProperty("comment_sends");
  });

  test("an entry gives no event id", () => {
    expect(readCopy({ comment_sends: [marked] }).comment_sends).toEqual([send]);
  });
});
