import { expect, test } from "bun:test";
import * as api from "./legion-api";
import * as subjects from "./subject";

test("worker events use their own subject and carry every kind but prompt_confirmed", () => {
  expect(subjects.legionWorkerSubject("legion")).toBe("notifications.legion.legion.worker");
  const message: api.LegionWorkerMessage = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [
      {
        kind: "launch",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        model: "vendor/model",
        release: "v1",
        image: "worker:v1",
        start: "fresh",
      },
      {
        kind: "prompt",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        delivery: "d1",
        send: "d1.a",
        reason: "start",
      },
      {
        kind: "prompt_result",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        delivery: "d1",
        send: "d1.a",
        outcome: "sent",
      },
      {
        kind: "prompt_refused",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        delivery: "d1",
        send: "d1.a",
        reason: "agent_busy",
      },
      { kind: "release", issue: "LEGION-1", role: "implementer", session: "s1", pod: "pod1" },
      { kind: "end", issue: "LEGION-1", role: "implementer", session: "s1" },
      {
        kind: "launch",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        model: "vendor/model",
        release: "v2",
        image: "worker:v2",
        start: "resume",
        resumes: "s1",
      },
    ],
  };
  expect(api.legionWorkerMessage.parse(message)).toEqual(message);
});

test("a tmux launch carries no image", () => {
  const message: api.LegionWorkerMessage = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [
      {
        kind: "launch",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        model: "vendor/model",
        release: "v1",
        start: "fresh",
      },
    ],
  };
  expect(api.legionWorkerMessage.parse(message)).toEqual(message);
});

test("a resumed launch names its session and a fresh launch resumes none", () => {
  const launch = {
    kind: "launch",
    issue: "LEGION-1",
    role: "implementer",
    session: "s1",
    model: "@default",
    release: "v1",
  };
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
  };
  expect(
    api.legionWorkerMessage.safeParse({ ...message, events: [{ ...launch, start: "resume" }] })
      .success
  ).toBe(false);
  expect(
    api.legionWorkerMessage.safeParse({
      ...message,
      events: [{ ...launch, start: "fresh", resumes: "s1" }],
    }).success
  ).toBe(false);
  expect(
    api.legionWorkerMessage.safeParse({
      ...message,
      events: [{ ...launch, start: "resume", resumes: "s1" }],
    }).success
  ).toBe(true);
});

test("a launch without its daemon release is rejected", () => {
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [
      {
        kind: "launch",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        model: "",
        release: "",
        start: "fresh",
      },
    ],
  };
  expect(api.legionWorkerMessage.safeParse(message).success).toBe(false);
});

test("prompt results require their delivery, their send and an outcome", () => {
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [
      {
        kind: "prompt_result",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        delivery: "d1",
        send: "d1.a",
        outcome: "",
      },
    ],
  };
  expect(api.legionWorkerMessage.safeParse(message).success).toBe(false);
  for (const outcome of ["sent", "refused", "transport lost"]) {
    expect(
      api.legionWorkerMessage.safeParse({
        ...message,
        events: [{ ...message.events[0], outcome }],
      }).success
    ).toBe(true);
  }
  for (const missing of ["delivery", "send"]) {
    expect(
      api.legionWorkerMessage.safeParse({
        ...message,
        events: [{ ...message.events[0], outcome: "sent", [missing]: undefined }],
      }).success
    ).toBe(false);
  }
});

test("each fact of a send names its delivery and its send, and a late refusal names why", () => {
  const refused = {
    kind: "prompt_refused",
    issue: "LEGION-1",
    role: "implementer",
    session: "s1",
    delivery: "d1",
    send: "d1.a",
    reason: "agent_busy",
  };
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [refused],
  };
  expect(api.legionWorkerMessage.safeParse(message).success).toBe(true);
  expect(
    api.legionWorkerMessage.safeParse({ ...message, events: [{ ...refused, reason: "" }] }).success
  ).toBe(false);
  for (const kind of ["prompt", "prompt_refused"]) {
    for (const missing of ["delivery", "send"]) {
      expect(
        api.legionWorkerMessage.safeParse({
          ...message,
          events: [{ ...refused, kind, [missing]: "" }],
        }).success
      ).toBe(false);
    }
  }
});

test("a confirmation of a send whose wait ran out names its delivery and its send", () => {
  const confirmed = {
    kind: "prompt_confirmed",
    issue: "LEGION-1",
    role: "implementer",
    session: "s1",
    delivery: "d1",
    send: "d1.a",
  };
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [confirmed],
  };
  expect(api.legionWorkerMessage.safeParse(message).success).toBe(true);
  for (const missing of ["delivery", "send"]) {
    expect(
      api.legionWorkerMessage.safeParse({ ...message, events: [{ ...confirmed, [missing]: "" }] })
        .success
    ).toBe(false);
  }
});

test("a worker event names a role a plan defines, and no name outside the step grammar", () => {
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [
      {
        kind: "launch",
        issue: "LEGION-1",
        role: "code-checker",
        session: "s1",
        model: "claude-opus-4-5",
        release: "v1",
        start: "fresh",
      },
    ],
  };
  expect(api.legionWorkerMessage.safeParse(message).success).toBe(true);
  for (const role of ["implementer", "merger", "acceptance"]) {
    expect(
      api.legionWorkerMessage.safeParse({ ...message, events: [{ ...message.events[0], role }] })
        .success
    ).toBe(true);
  }
  for (const role of ["controller", "Checker", "", "session-writer"]) {
    expect(
      api.legionWorkerMessage.safeParse({ ...message, events: [{ ...message.events[0], role }] })
        .success
    ).toBe(false);
  }
});

test("role notices and send-backs carry a digest but no text", () => {
  const digest = "a".repeat(64);
  const notice = {
    kind: "notice",
    issue: "LEGION-1",
    role: "controller",
    notice: "child-status",
    reason: "child started",
    text_sha256: digest,
  } as const;
  const sendBack = {
    kind: "send_back",
    issue: "LEGION-1",
    role: "tester",
    from: "testing",
    to: "implementing",
    reason: "tester_failed",
    text_sha256: digest,
  } as const;
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [notice, { ...notice, session: "s1" }, sendBack],
  };
  expect(api.legionWorkerMessage.parse(message)).toEqual(message);
  for (const event of [notice, sendBack]) {
    for (const fields of [{ reason: "" }, { text_sha256: digest.toUpperCase() }]) {
      const changed = { ...message, events: [{ ...event, ...fields }] };
      expect(api.legionWorkerMessage.safeParse(changed).success).toBe(false);
    }
    const received = { ...message, events: [{ ...event, text: "private" }] };
    expect(api.legionWorkerMessage.parse(received).events).toEqual([event]);
  }
  const missingPhase = { ...message, events: [{ ...sendBack, to: undefined }] };
  expect(api.legionWorkerMessage.safeParse(missingPhase).success).toBe(false);
});

test("a tick names the published state sequence and no issue, role or session", () => {
  const message: api.LegionWorkerMessage = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:05:00Z",
    events: [{ kind: "tick", state_seq: 42 }],
  };
  expect(api.legionWorkerMessage.parse(message)).toEqual(message);
  expect(
    api.legionWorkerMessage.parse({ ...message, events: [{ kind: "tick", state_seq: 0 }] }).events
  ).toEqual([{ kind: "tick", state_seq: 0 }]);
  for (const state_seq of [-1, 1.5, undefined, "42"]) {
    expect(
      api.legionWorkerMessage.safeParse({ ...message, events: [{ kind: "tick", state_seq }] })
        .success
    ).toBe(false);
  }
  const named = { ...message, events: [{ kind: "tick", state_seq: 42, issue: "LEGION-1" }] };
  expect(api.legionWorkerMessage.parse(named).events).toEqual([{ kind: "tick", state_seq: 42 }]);
});
