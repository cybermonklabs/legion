import { expect, test } from "bun:test";
import * as api from "./legion-api";
import * as subjects from "./subject";

test("worker events use their own subject and carry each lifecycle kind", () => {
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
      { kind: "prompt", issue: "LEGION-1", role: "implementer", session: "s1", reason: "start" },
      {
        kind: "prompt_result",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
        outcome: "sent",
      },
      {
        kind: "prompt_refused",
        issue: "LEGION-1",
        role: "implementer",
        session: "s1",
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

test("prompt results require an outcome", () => {
  const message = {
    project: "LEGION",
    run: "c5f4af24-19b3-48d0-8000-66c3401349ff",
    at: "2026-01-01T00:00:00Z",
    events: [
      { kind: "prompt_result", issue: "LEGION-1", role: "implementer", session: "s1", outcome: "" },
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
});

test("a prompt refused after its acknowledgement names why", () => {
  const refused = {
    kind: "prompt_refused",
    issue: "LEGION-1",
    role: "implementer",
    session: "s1",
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
});
