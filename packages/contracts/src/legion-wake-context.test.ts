import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { LegionContextRequest, LegionContextResponse, LegionWakeContext } from "./legion-api";

const credentials = {
  claimToken: "legion-legion-legion-208-reviewer",
  sessionId: "ses_reviewer_208",
  secret: fixtureSecret("claim"),
};
const context = {
  id: "9007199254740993",
  content: "The pod resumed. Review entry: entry-208.",
  wakeKind: "role_message",
  eventId: "event-208",
};

test("wake context requests retain credentials and duplicate saved IDs", () => {
  expect(LegionContextRequest.parse(credentials)).toEqual(credentials);
  const saved = { ...credentials, saved: ["2", "2", "9007199254740993"] };
  expect(LegionContextRequest.parse(saved)).toEqual(saved);
  for (const key of ["claimToken", "sessionId", "secret"] as const) {
    const missing = { ...credentials };
    delete (missing as Partial<typeof credentials>)[key];
    expect(LegionContextRequest.safeParse(missing).success).toBeFalse();
    expect(LegionContextRequest.safeParse({ ...credentials, [key]: "" }).success).toBeFalse();
  }
  expect(LegionContextRequest.safeParse({ ...credentials, generation: 1 }).success).toBeFalse();
});

for (const id of ["", "0", "00", "01", "-1", "+1", "1.0", "1e3", " 1", "1\n", "one", 1, null]) {
  test(`wake context rejects malformed ID ${JSON.stringify(id)} in reads and saves`, () => {
    expect(LegionWakeContext.safeParse({ ...context, id }).success).toBeFalse();
    expect(LegionContextResponse.safeParse({ contexts: [{ ...context, id }] }).success).toBeFalse();
    expect(LegionContextRequest.safeParse({ ...credentials, saved: [id] }).success).toBeFalse();
  });
}

test("wake context rows reject missing and malformed fields", () => {
  for (const key of ["id", "content", "wakeKind"] as const) {
    const missing = { ...context };
    delete (missing as Partial<typeof context>)[key];
    expect(LegionWakeContext.safeParse(missing).success).toBeFalse();
  }
  for (const change of [
    { content: "" },
    { content: 1 },
    { wakeKind: "" },
    { wakeKind: null },
    { eventId: "" },
    { eventId: 1 },
    { eventId: null },
  ]) {
    expect(
      LegionContextResponse.safeParse({ contexts: [{ ...context, ...change }] }).success
    ).toBeFalse();
  }
  for (const body of [{}, { contexts: null }, { contexts: {} }, { contexts: [null] }]) {
    expect(LegionContextResponse.safeParse(body).success).toBeFalse();
  }
});

test("nested context decoding retains every context field and strips only unknown fields", () => {
  const withoutEvent = { id: "2", content: "Unavailable original.", wakeKind: "agent_message" };
  expect(LegionContextResponse.shape.contexts.element).toBe(LegionWakeContext);
  expect(
    LegionContextResponse.parse({
      contexts: [{ ...context, futureRowField: true }, withoutEvent],
      futureAnswerField: true,
    })
  ).toEqual({ contexts: [context, withoutEvent] });
  expect(LegionContextResponse.parse({ contexts: [] })).toEqual({ contexts: [] });
});
