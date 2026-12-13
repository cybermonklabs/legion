import { expect, spyOn, test } from "bun:test";
import { screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { tick } from "../../__tests__/fake-clock";
import { page, session } from "../../__tests__/registry-page";
import { ApiError, api } from "../../api/client";
import type { Comment, IssueCollaborators } from "../../api/types";
import {
  type ConversationScope,
  ConversationScopeReads,
  conversationScope,
  listedScope,
  useScopeAnswered,
} from "./ConversationScopeReads";
import { buildConversations, type ConversationInput } from "./conversation-model";
import { FIRST_CARDS } from "./near-cards";

/** The session a text names, which the listener lists. */
const NAMED = "01a1058e-f14f-7684-87eb-3dc885955552";

/** The comment a text cites. */
const CITED = "11111111-1111-4111-8111-111111111111";

/** The session a text names once it is edited after the landing. */
const RENAMED = "01a1058e-f14f-7684-87eb-3dc885955553";

/** A text that cites a comment and names a session and a role. */
const CITING = `See dispatch://CORE-1/comment/${CITED} with [@Old](dispatch://agent/${NAMED}) and dispatch://role/reviewer.`;

/** CORE-1's stored roles: none, as Dispatch answers them with the Legion registry answering. */
const NO_STORED_ROLES: IssueCollaborators = {
  agents: [],
  issue_key: "CORE-1",
  legion_registry: "ok",
  people: [],
};

/** Root comment `index` of CORE-1 by a person, `index` minutes into the day, so a higher index is
 *  a newer card. */
function comment(index: number, body = `Comment ${index}`): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: `2026-09-20T00:${String(index).padStart(2, "0")}:00Z`,
    edited_at: null,
    id: `comment-${index}`,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** The Conversation's cards of `comments`, newest first, as the tab lists them. */
function cards(comments: readonly Comment[]) {
  return buildConversations({ asks: [], comments, handoffs: [], messages: [] });
}

/** `FIRST_CARDS` comments and one older card after them, whose text is `far`. */
function withFarCard(far: string): Comment[] {
  const first = Array.from({ length: FIRST_CARDS }, (_, index) => comment(index + 1));
  return [comment(0, far), ...first];
}

// The tab lists its cards anew on every read that answers, each a new object over the records the
// reads keep. What a card reads before it is drawn is built once for its records: the same reader
// for a first card, and the same parties for a card past them, until its text changes.
test("a card's early reads are built once for its records, and anew for a changed text", () => {
  const comments = withFarCard("Ask dispatch://role/reviewer.");
  const first = conversationScope(cards(comments));
  const again = conversationScope(cards([...comments]));
  expect(first.readers).toHaveLength(FIRST_CARDS);
  expect(again.readers.map((reader, index) => reader === first.readers[index])).toEqual(
    first.readers.map(() => true)
  );
  expect(first.roles).toHaveLength(1);
  expect(again.roles[0]).toBe(first.roles[0]);

  const newest = comments.at(-1) ?? comment(FIRST_CARDS);
  const changed = [...comments.slice(0, -1), { ...newest, body: "Edited" }];
  const edited = conversationScope(cards(changed));
  expect(
    edited.readers.map((reader, index) => reader === first.readers[index]),
    "only the card whose text changed"
  ).toEqual([false, ...first.readers.slice(1).map(() => true)]);
});

/** The landing's lists of CORE-1 with `comments` and nothing else. */
function landedWith(comments: readonly Comment[]): ConversationInput {
  return { asks: [], comments, handoffs: [], messages: [] };
}

// The tab and its early reads name the Conversation's cards by one rule: every card the landing's
// lists hold is named once for the lists, its text by its parties, and a first card of the cards
// drawn reads what its text cites. Each page the list lands draws more cards over the same records,
// and names nothing again; a card drawn over another record than the lists hold, edited since the
// landing, is named after its own.
test("the listed scope names the landed lists' cards once for the lists, and a card drawn since they were listed", () => {
  const comments = [comment(0, CITING), comment(1), comment(2)];
  const landed = landedWith(comments);
  const before = listedScope(landed, cards(comments));
  expect(before.readers).toHaveLength(3);
  expect(before.roles.map((party) => party.role)).toEqual(["reviewer"]);
  expect(before.names.sessions).toContain(NAMED);

  const drawn = listedScope({ ...landed }, cards(comments).slice(0, 2));
  expect(drawn.names, "named once for the same four lists").toBe(before.names);
  expect(drawn.roles).toBe(before.roles);
  expect(drawn.readers.map((reader, index) => reader === before.readers[index])).toEqual([
    true,
    true,
  ]);

  const newest = comment(2, `Ask [@Planner](dispatch://agent/${RENAMED}).`);
  const edited = listedScope(landed, cards([...comments.slice(0, 2), newest]));
  expect(edited.names.sessions).toEqual(expect.arrayContaining([NAMED, RENAMED]));
  expect(
    edited.readers.map((reader, index) => reader === before.readers[index]),
    "only the edited card reads anew"
  ).toEqual([false, true, true]);

  const unlanded = listedScope(undefined, cards(comments));
  expect(unlanded.readers, "no landed lists: the cards drawn").toEqual(before.readers);
  expect(unlanded.roles, "every card drawn is a first one").toEqual([]);
});

// The landed lists' cards are named from the records themselves, by the cards' own rules: a
// comment thread's collapsed card draws its root alone, so a reply's text names nothing, and a
// comment under an ask is that ask's card's, which draws it in its own thread.
test("the landed lists name each root comment's text, and no reply's or ask comment's", () => {
  const renaming = `Ask [@Planner](dispatch://agent/${RENAMED}).`;
  const reply = { ...comment(1, renaming), reply_to: "comment-0" };
  const onAsk = { ...comment(2, renaming), ask_id: "ask-1" };
  const scope = listedScope(landedWith([comment(0, CITING), reply, onAsk]), []);
  expect(scope.names.sessions).toEqual([NAMED]);
  expect(scope.roles.map((party) => party.role)).toEqual(["reviewer"]);
});

test.each([
  ["a fenced party", "\ufeff```\ndispatch://role/reviewer\n```\n", [], []],
  ["front matter", "\ufeff---\nrole: dispatch://role/reviewer\n---\n", [], []],
  [
    "typed-opener attributes",
    '\ufeff:::callout{title="dispatch://role/reviewer"}\nBody\n:::\n',
    [],
    [],
  ],
  [
    "a code block's comment before visible parties",
    `\ufeff~~~\n<!--\n~~~\n\n[@Planner](dispatch://agent/${NAMED}) and dispatch://role/reviewer\n`,
    [NAMED],
    ["reviewer"],
  ],
  [
    "a second mark that stays in the body",
    "\ufeff\ufeff---\nrole: dispatch://role/reviewer\n---\n",
    [],
    ["reviewer"],
  ],
] as const)(
  "whole post party selection preserves %s for far and landed cards",
  (_name, body, sessions, roles) => {
    const scopes = [
      conversationScope(cards(withFarCard(body))),
      listedScope(landedWith([comment(0, body)]), []),
    ];
    for (const scope of scopes) {
      expect(scope.names.sessions).toEqual([...sessions]);
      expect(scope.names.roles).toEqual([...roles]);
      expect(scope.roles.map((party) => party.role)).toEqual([...roles]);
    }
  }
);

// A card past the first ones holds its reads until it comes near the screen, so before it is drawn
// its text names its session and role for the page's first states read, and starts no read of what
// it cites: no comment read. A role it names starts the issue's stored roles, which name a role no
// session holds.
test("a far card's text names its session and role, and reads none of the targets it cites", async () => {
  const view = page(() => [session(NAMED, { title: "Planner" })]);
  const cited = spyOn(api, "getComment").mockRejectedValue(new Error("a far card reads no target"));
  const stored = spyOn(api, "getIssueCollaborators").mockResolvedValue(NO_STORED_ROLES);
  try {
    const scope = conversationScope(cards(withFarCard(CITING)));
    await view.show(<ConversationScopeReads issueKey="CORE-1" scope={scope} />);
    expect(view.reads.map(({ roles, sessions }) => ({ roles, sessions }))).toEqual([
      { roles: ["reviewer"], sessions: [NAMED] },
    ]);
    expect(cited).not.toHaveBeenCalled();
    expect(stored.mock.calls).toEqual([["CORE-1"]]);
  } finally {
    view.end();
    cited.mockRestore();
    stored.mockRestore();
  }
});

// A first card never holds its reads, so its text reads, before it is drawn, what it reads as it
// mounts: the comment it cites among them.
test("a first card's text reads the targets it cites", async () => {
  const view = page(() => [session(NAMED, { title: "Planner" })]);
  const cited = spyOn(api, "getComment").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no such comment" })
  );
  const stored = spyOn(api, "getIssueCollaborators").mockResolvedValue(NO_STORED_ROLES);
  try {
    const scope = conversationScope(cards([comment(0, CITING)]));
    await view.show(<ConversationScopeReads issueKey="CORE-1" scope={scope} />);
    expect(cited.mock.calls).toEqual([[CITED]]);
    expect(view.reads.flatMap(({ sessions }) => sessions)).toEqual([NAMED]);
  } finally {
    view.end();
    cited.mockRestore();
    stored.mockRestore();
  }
});

function Answered({ scope }: { scope: ConversationScope }): ReactNode {
  return <p data-testid="answered">{String(useScopeAnswered(scope, "CORE-1"))}</p>;
}

// The list draws its far cards once their names have had their first answer: the states read, and
// where a far card's text names a role, the issue's stored roles, which name a role no session
// holds. Until both have answered the scope waits; a read that fails ends the wait as an answer
// does.
test("a scope whose far text names a role waits for the states and the stored roles, answered or failed", async () => {
  const view = page(() => [session(NAMED, { title: "Planner" })]);
  const answer = Promise.withResolvers<IssueCollaborators>();
  const stored = spyOn(api, "getIssueCollaborators").mockReturnValue(answer.promise);
  try {
    const scope = conversationScope(cards(withFarCard(CITING)));
    const tree = (
      <>
        <ConversationScopeReads issueKey="CORE-1" scope={scope} />
        <Answered scope={scope} />
      </>
    );
    await view.show(tree);
    expect(view.reads).toHaveLength(1);
    expect(screen.getByTestId("answered").textContent, "the stored roles are out").toBe("false");
    answer.reject(new ApiError(503, { code: "UNAVAILABLE", error: "registry down" }));
    await tick(0);
    expect(screen.getByTestId("answered").textContent, "the stored roles failed").toBe("true");
  } finally {
    view.end();
    stored.mockRestore();
  }
});
