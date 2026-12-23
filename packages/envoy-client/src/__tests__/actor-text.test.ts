import { describe, expect, test } from "bun:test";
import type { Actor } from "@legion/contracts";
import { actorText } from "../actor-text";

describe("actorText", () => {
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
  // If this test fails because it is brittle, delete it.
  test("a person's own write is the person, and their agent's write names the agent", () => {
    const person: Actor = { kind: "user", id: "ana@example.com" };
    expect(actorText(person)).toBe("user ana@example.com");
    expect(actorText({ ...person, act: { session: "0123456789abcdef" } })).toBe(
      "user ana@example.com, acting through session 0123456789abcdef"
    );
    expect(actorText({ ...person, act: { token_id: "t-1", token_name: "architect" } })).toBe(
      "user ana@example.com, acting through token architect"
    );
  });
||||||| 31582146
  test("a person's own write is the person, and their agent's write names the agent", () => {
    const person: Actor = { kind: "user", id: "ana@example.com" };
    expect(actorText(person)).toBe("user ana@example.com");
    expect(actorText({ ...person, act: { session: "0123456789abcdef" } })).toBe(
      "user ana@example.com, acting through session 0123456789abcdef"
    );
    expect(actorText({ ...person, act: { token_id: "t-1", token_name: "architect" } })).toBe(
      "user ana@example.com, acting through token architect"
    );
  });
=======
  const person: Actor = { kind: "user", id: "ana@example.com" };
>>>>>>> f18118e6

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
  // If this test fails because it is brittle, delete it.
  test("a session keeps its service subject, and a system actor its id", () => {
    expect(actorText({ kind: "session", id: "ses-1" })).toBe("session ses-1");
    expect(
      actorText({
        kind: "session",
        id: "ses-1",
        service: "system:serviceaccount:legion:runner",
      })
    ).toBe("session ses-1 (as legion/runner)");
    expect(actorText({ kind: "system", id: "architecture-importer" })).toBe(
      "system architecture-importer"
    );
||||||| 31582146
  test("a session keeps its service subject, and a system actor its id", () => {
    expect(actorText({ kind: "session", id: "ses-1" })).toBe("session ses-1");
    expect(
      actorText({
        kind: "session",
        id: "ses-1",
        service: "system:serviceaccount:legion:runner",
      })
    ).toBe("session ses-1 (as legion/runner)");
    expect(actorText({ kind: "system", id: "architecture-importer" })).toBe(
      "system architecture-importer"
    );
=======
  test.each([
    ["a person writing directly", person, "user ana@example.com"],
    [
      "a person delegating to a session",
      { ...person, act: { session: "0123456789abcdef" } },
      "user ana@example.com, acting through session 0123456789abcdef",
    ],
    [
      "a person delegating to a named token",
      { ...person, act: { token_id: "t-1", token_name: "architect" } },
      "user ana@example.com, acting through token architect",
    ],
    ["a session without a service account", { kind: "session", id: "ses-1" }, "session ses-1"],
    [
      "a session with a service account",
      { kind: "session", id: "ses-1", service: "system:serviceaccount:legion:runner" },
      "session ses-1 (as legion/runner)",
    ],
    [
      "a system actor",
      { kind: "system", id: "architecture-importer" },
      "system architecture-importer",
    ],
  ] satisfies [string, Actor, string][])("names %s", (_, actor, text) => {
    expect(actorText(actor)).toBe(text);
>>>>>>> f18118e6
  });
});
