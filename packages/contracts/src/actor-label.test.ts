import { expect, test } from "bun:test";

import {
  actorActText,
  actorAttribution,
  actorLabel,
  actorName,
  answererText,
  isLegionDaemonSession,
  sessionLabel,
  shortSessionId,
} from "./actor-label";
import type { ActorAct } from "./dispatch-api";
import { ActorActSchema } from "./dispatch-api-core";

const titles = new Map([["abcdef1234567890", "Planner"]]);

test("a session is labelled by its live registry title, else its stamped title, else its short id", () => {
  expect(
    actorLabel(
      { id: "abcdef1234567890", kind: "session", origin: { session_title: "old title" } },
      titles
    )
  ).toBe("Planner");
  expect(
    actorLabel({ id: "zzz", kind: "session", origin: { session_title: "Fix Margin Log" } }, titles)
  ).toBe("Fix Margin Log");
  expect(actorLabel({ id: "0123456789abcdef", kind: "session" }, titles)).toBe("session:01234567…");
  expect(
    actorLabel({ id: "0123456789abcdef", kind: "session", origin: { session_title: "  " } })
  ).toBe(shortSessionId("0123456789abcdef"));
  expect(actorLabel({ id: "alice", kind: "user" }, titles)).toBe("alice");
});

test("a bare session id is labelled by the title given, else its short id", () => {
  expect(sessionLabel("0123456789abcdef", " Planner ")).toBe("Planner");
  expect(sessionLabel("0123456789abcdef", "   ")).toBe("session:01234567…");
  expect(sessionLabel("0123456789abcdef", undefined)).toBe("session:01234567…");
});

test("the Legion daemon's write identity reads whole, not as a short session id", () => {
  expect(actorLabel({ id: "legion-daemon:INFRA", kind: "session" })).toBe("legion-daemon:INFRA");
  expect(actorLabel({ id: "legion-daemonic-session", kind: "session" })).toBe("session:legion-d…");
});

test("only an id that opens with the daemon's prefix is a Legion daemon's", () => {
  expect(isLegionDaemonSession("legion-daemon:INFRA")).toBe(true);
  for (const id of [
    "legion-daemonic-session",
    "legion-daemon",
    "ses_legion-daemon:INFRA",
    "01a0cccc-dddd-7eee-ffff-0123456789ab",
  ]) {
    expect(isLegionDaemonSession(id)).toBe(false);
  }
});

test("an actor's name never carries the owner or service attribution", () => {
  expect(
    actorName(
      { id: "abcdef1234567890", kind: "session", owner: "alice", origin: { session_title: "x" } },
      titles
    )
  ).toBe("Planner");
  expect(
    actorName(
      { id: "abcdef1234567890", kind: "session", origin: { session_title: "Stamped" } },
      new Map([["abcdef1234567890", "  "]])
    )
  ).toBe("Stamped");
  expect(actorName({ id: "architecture-importer", kind: "system" })).toBe("architecture-importer");
});

test("a personally attributed session keeps its human owner after the same label", () => {
  expect(
    actorLabel({
      id: "architect-session",
      kind: "session",
      origin: { session_title: "Architect" },
      owner: "alice",
    })
  ).toBe("Architect (for alice)");
  expect(
    actorLabel(
      {
        id: "abcdef1234567890",
        kind: "session",
        origin: { session_title: "old title" },
        owner: "alice",
      },
      titles
    )
  ).toBe("Planner (for alice)");
  expect(actorLabel({ id: "0123456789abcdef", kind: "session", owner: "bob" })).toBe(
    "session:01234567… (for bob)"
  );
});

test("a session a service token authenticated keeps the service account after the label", () => {
  expect(
    actorLabel({
      id: "worker-session",
      kind: "session",
      origin: { session_title: "Implementer" },
      service: "system:serviceaccount:legion:legion-worker",
    })
  ).toBe("Implementer (as legion/legion-worker)");
  expect(
    actorLabel(
      { id: "abcdef1234567890", kind: "session", service: "system:serviceaccount:legion:dispatch" },
      titles
    )
  ).toBe("Planner (as legion/dispatch)");
  expect(
    actorLabel({
      id: "other-session",
      kind: "session",
      service: "system:serviceaccount:kube-system:default",
    })
  ).toBe("session:other-se… (as kube-system/default)");
  expect(actorLabel({ id: "0123456789abcdef", kind: "session", service: "legion-worker" })).toBe(
    "session:01234567… (as legion-worker)"
  );
});

test("an actor's attribution is what its label adds after its name", () => {
  expect(actorAttribution({ id: "s", kind: "session", owner: "alice" })).toBe(" (for alice)");
  expect(
    actorAttribution({
      id: "s",
      kind: "session",
      owner: "alice",
      service: "system:serviceaccount:legion:legion-worker",
    })
  ).toBe(" (for alice)");
  expect(
    actorAttribution({
      id: "s",
      kind: "session",
      service: "system:serviceaccount:legion:legion-worker",
    })
  ).toBe(" (as legion/legion-worker)");
  expect(actorAttribution({ id: "s", kind: "session", origin: { session_title: "x" } })).toBe("");
  expect(actorAttribution({ id: "alice", kind: "user" })).toBe("");
  expect(actorAttribution({ id: "architecture-importer", kind: "system" })).toBe("");
  const owned = { id: "abcdef1234567890", kind: "session" as const, owner: "bob" };
  expect(actorLabel(owned, titles)).toBe(`${actorName(owned, titles)}${actorAttribution(owned)}`);
});

test("a person who acted themselves is the person alone", () => {
  expect(actorActText("ana@example.com", undefined)).toBe("ana@example.com");
  expect(actorActText("ana@example.com", { scopes: ["person"] })).toBe("ana@example.com");
});

test("an act made through a session names the session, and one through a token names the token", () => {
  const throughSession: ActorAct = {
    session: "0123456789abcdef",
    token_id: "token-1",
    token_name: "architect",
    scopes: ["person", "approve"],
  };
  expect(actorActText("ana@example.com", throughSession)).toBe(
    "ana@example.com, acting through session 0123456789abcdef"
  );
  expect(actorActText("ana@example.com", { token_id: "token-1", token_name: "architect" })).toBe(
    "ana@example.com, acting through token architect"
  );
});

test("an answer that Dispatch carried over names Dispatch, and any other answer its person's act", () => {
  const act: ActorAct = { agent: "dispatch", scopes: ["approve"] };
  expect(answererText("ana@example.com", act)).toBe("ana@example.com, carried over by Dispatch");
  expect(answererText("ana@example.com", undefined)).toBe("ana@example.com");
  expect(answererText("ana@example.com", { token_name: "architect" })).toBe(
    "ana@example.com, acting through token architect"
  );
});

test("a command-bar act identifies the command bar and the personal token it used", () => {
  const act = ActorActSchema.parse({ agent: "command-bar", run: "run-1" });
  expect(act.run).toBe("run-1");
  expect(actorActText("ana@example.com", act)).toBe("ana@example.com, through the command bar");
  expect(
    actorActText("ana@example.com", { ...act, token_id: "token-1", token_name: "architect" })
  ).toBe("ana@example.com, through the command bar with token architect");
});
