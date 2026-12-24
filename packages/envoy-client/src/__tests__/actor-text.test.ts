import { describe, expect, test } from "bun:test";
import type { Actor } from "@legion/contracts";
import { actorText } from "../actor-text";

describe("actorText", () => {
  const person: Actor = { kind: "user", id: "ana@example.com" };

  // If this test fails because it is brittle, delete it.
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
  });
});
