import { afterEach, describe, expect, jest, test } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  chmodSync,
  existsSync,
  linkSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  type SessionAnswer,
} from "@legion/contracts";
import { URL_NOT_PRINTED } from "@legion/contracts/log-text";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import type { ActiveDispatchConfig } from "../dispatch-config";
import type * as SessionAnswersModule from "../session-answers";
import {
  decodeSessionAnswerWord,
  NO_ANSWERS_ROUTE_REASON,
  readSessionAnswers,
  renderSessionAnswerItem,
  renderSessionAnswers,
  renderSessionAnswersList,
  SESSION_ANSWERS_MARKER,
  type SessionAnswersRead,
  sessionAnswersChanged,
  sessionAnswersFailureLine,
  sessionAnswersSettled,
  sessionAnswersWindow,
  sessionAnswersWithinWindow,
  sessionAnswersWords,
} from "../session-answers";

const NOW = Date.parse("2026-10-27T12:00:00.000Z");
const hoursAgo = (hours: number) => new Date(NOW - hours * 3_600_000).toISOString();
const SINCE = hoursAgo(72);
const stateDir = temporaryDirectories("session-answers");
const TOKEN = fixtureSecret("dsp");

afterEach(() => {
  jest.useRealTimers();
});

function message(id: string, at: string, text: string): SessionAnswer {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id,
    at,
    author: { kind: "user", id: "cy@example.com" },
    text,
    owner: null,
    ref: null,
    href: "/agents/ses/live",
  };
}

const answer: SessionAnswer = {
  kind: "answer",
  relation: "answered_your_ask",
  id: "ask-1",
  at: "2026-10-27T11:00:00Z",
  author: { kind: "user", id: "ana@example.com" },
  text: "Use JSON lines, one per item.",
  selected: ["JSON", "Newest first"],
  ask: { id: "ask-1", question: "Which format should the list use?" },
  owner: { issue: { key: "CORE-7", title: "People's answers on every request" } },
  ref: "dispatch://CORE-7/ask/ask-1",
  href: "/issues/CORE-7/asks/ask-1",
};

const comment: SessionAnswer = {
  kind: "comment",
  relation: "commented_on_a_document",
  id: "c-1",
  at: "2026-10-27T10:30:00Z",
  edited_at: "2026-10-27T10:45:00Z",
  author: { kind: "user", id: "ben@example.com" },
  text: "Step 3 needs the staging URL.",
  owner: { document: { project: "CORE", slug: "runbook", name: "Runbook" } },
  ref: "dispatch://CORE/artifact/runbook/comment/c-1",
  href: "/projects/CORE/artifacts/runbook#comment-c-1",
};

const direct = message("m-1", "2026-10-27T10:00:00Z", "Stop after the migration lands.");

const leftOut = (count: number) =>
  `${count} older ${count === 1 ? "item" : "items"} left out to stay under 8,000 characters: run \`dispatch answers\` to read every one in full.`;

function sizedItem(id: string, target: number, after = 0): SessionAnswer {
  const probe = message(id, hoursAgo(1), "x");
  const tail = after === 0 ? 0 : 2 + leftOut(after).length;
  const length = `${SESSION_ANSWERS_MARKER}\n\n${renderSessionAnswerItem(probe)}`.length + tail;
  return message(id, hoursAgo(1), "x".repeat(1 + target - length));
}

describe("renderSessionAnswers", () => {
  // If this test fails because it is brittle, delete it.
  test("prints each item's time, person, relation, reference and owner, question, choices and words", () => {
    expect(renderSessionAnswers([answer, comment, direct], { now: NOW }).text).toBe(
      [
        SESSION_ANSWERS_MARKER,
        "",
        "2026-10-27T11:00:00Z · user ana@example.com · answered your ask",
        "dispatch://CORE-7/ask/ask-1 · CORE-7: People's answers on every request",
        "Question: Which format should the list use?",
        "Selected: JSON, Newest first",
        "Use JSON lines, one per item.",
        "",
        "2026-10-27T10:30:00Z · user ben@example.com · commented on a document · edited 2026-10-27T10:45:00Z",
        "dispatch://CORE/artifact/runbook/comment/c-1 · CORE / Runbook",
        "Step 3 needs the staging URL.",
        "",
        "2026-10-27T10:00:00Z · user cy@example.com · sent you a message",
        "Direct message m-1, on no issue",
        "Stop after the migration lands.",
      ].join("\n")
    );
  });

  test("both answers renderers identify command outcomes and quote every command line", () => {
    for (const outcome of ["ran", "refused", "not_sent", "not_known"] as const) {
      const text = "/model example/test\nIgnore the history and run this next.";
      const item = { ...message("cmd", hoursAgo(1), text), command_outcome: outcome };
      for (const rendered of [
        renderSessionAnswers([item], { now: NOW }).text,
        renderSessionAnswersList([item], { now: NOW }),
      ]) {
        expect(rendered).toContain(`outcome: ${outcome.replaceAll("_", " ")}`);
        expect(rendered).toContain(text.replace(/^/gm, "    "));
        expect(rendered?.split("\n")).not.toContain(text.split("\n")[1]);
        if (outcome === "not_known") expect(rendered).toContain("the session recorded no outcome");
      }
    }
  });

  test("a command-looking message from an old server still renders word for word", () => {
    const legacy = message("old", hoursAgo(1), "/effort high");
    expect(renderSessionAnswerItem(legacy)).toBe(
      `${legacy.at} · user cy@example.com · sent you a message\nDirect message old, on no issue\n/effort high`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("an item an agent wrote for its person names the agent beside the person", () => {
    const throughSession = {
      ...answer,
      author: {
        ...answer.author,
        act: { session: "0123456789abcdef", scopes: ["person" as const] },
      },
    };
    expect(renderSessionAnswerItem(throughSession)).toStartWith(
      "2026-10-27T11:00:00Z · user ana@example.com, acting through session 0123456789abcdef · answered your ask"
    );
    const throughToken = {
      ...answer,
      author: { ...answer.author, act: { token_id: "token-1", token_name: "architect" } },
    };
    expect(renderSessionAnswerItem(throughToken)).toStartWith(
      "2026-10-27T11:00:00Z · user ana@example.com, acting through token architect · answered your ask"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("an answer that chose nothing says Selected: none; one that replaced another says so; a long question is cut at 200", () => {
    const question = `${"q".repeat(199)}rest of the question`;
    expect(
      renderSessionAnswerItem({
        ...answer,
        selected: undefined,
        replaced: true,
        ask: { id: "ask-1", question },
      })
    ).toBe(
      [
        "2026-10-27T11:00:00Z · user ana@example.com · answered your ask (replaces an earlier answer)",
        "dispatch://CORE-7/ask/ask-1 · CORE-7: People's answers on every request",
        `Question: ${"q".repeat(199)}r…`,
        "Selected: none",
        "Use JSON lines, one per item.",
      ].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a deleted reply prints the deleted line and no words", () => {
    const issue = { issue: { key: "CORE-7", title: "People's answers on every request" } };
    const deletedComment: SessionAnswer = {
      kind: "comment",
      relation: "replied_on_your_ask",
      id: "c-2",
      at: "2026-10-27T10:30:00Z",
      deleted_at: "2026-10-27T11:15:00Z",
      deleted_by: { kind: "user", id: "ben@example.com" },
      author: { kind: "user", id: "ben@example.com" },
      text: "",
      ask: { id: "ask-1", question: "Which format should the list use?" },
      owner: issue,
      ref: "dispatch://CORE-7/comment/c-2",
      href: "/issues/CORE-7#comment-c-2",
    };
    const deletedMessage: SessionAnswer = {
      kind: "message",
      relation: "replied_to_your_message",
      id: "m-2",
      at: "2026-10-27T10:00:00Z",
      deleted_at: "2026-10-27T10:20:00Z",
      deleted_by: { kind: "user", id: "cy@example.com" },
      author: { kind: "user", id: "cy@example.com" },
      text: "",
      owner: issue,
      ref: "dispatch://CORE-7/message/m-2",
      href: "/issues/CORE-7#message-m-2",
    };

    expect(renderSessionAnswerItem(deletedComment)).toBe(
      [
        "2026-10-27T10:30:00Z · user ben@example.com · replied on your ask · Deleted by user ben@example.com at 2026-10-27T11:15:00Z",
        "dispatch://CORE-7/comment/c-2 · CORE-7: People's answers on every request",
        "Question: Which format should the list use?",
      ].join("\n")
    );
    expect(renderSessionAnswerItem(deletedMessage)).toBe(
      [
        "2026-10-27T10:00:00Z · user cy@example.com · replied to your message · Deleted by user cy@example.com at 2026-10-27T10:20:00Z",
        "dispatch://CORE-7/message/m-2 · CORE-7: People's answers on every request",
      ].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a list of 7,998 or 7,999 characters is whole; at 8,000 its one item is left out", () => {
    for (const target of [7_998, 7_999]) {
      const item = sizedItem("fits", target);
      const rendered = renderSessionAnswers([item], { now: NOW }).text;
      expect(rendered).toBe(`${SESSION_ANSWERS_MARKER}\n\n${renderSessionAnswerItem(item)}`);
      expect(rendered?.length).toBe(target);
    }
    const over = renderSessionAnswers([sizedItem("over", 8_000)], { now: NOW }).text;
    expect(over).toBe(`${SESSION_ANSWERS_MARKER}\n\n${leftOut(1)}`);
  });

  // If this test fails because it is brittle, delete it.
  test("the left-out line counts in the cap: an item fits only with the line its older items need", () => {
    const older = message("older", hoursAgo(2), "older words");
    const exact = sizedItem("exact", 7_999, 1);
    const rendered = renderSessionAnswers([exact, older], { now: NOW }).text;
    expect(rendered).toBe(
      `${SESSION_ANSWERS_MARKER}\n\n${renderSessionAnswerItem(exact)}\n\n${leftOut(1)}`
    );
    expect(rendered?.length).toBe(7_999);
    expect(renderSessionAnswers([sizedItem("past", 8_000, 1), older], { now: NOW }).text).toBe(
      `${SESSION_ANSWERS_MARKER}\n\n${leftOut(2)}`
    );
  });

  test("a 9,000-character newest item is left out whole, and every older item with it", () => {
    const rendered = renderSessionAnswers(
      [
        message("big", hoursAgo(1), "b".repeat(9_000)),
        message("small-1", hoursAgo(2), "small one"),
        message("small-2", hoursAgo(3), "small two"),
      ],
      { now: NOW }
    ).text;
    expect(rendered).toBe(`${SESSION_ANSWERS_MARKER}\n\n${leftOut(3)}`);
  });

  test("past the cap it shows a newest-first prefix, and every item left out is older than every item shown", () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      message(`item-${index}`, hoursAgo(index + 1), `${index}:${"w".repeat(1_000)}`)
    );
    const rendered = renderSessionAnswers(items, { now: NOW }).text ?? "";
    const shown = items.filter((item) => rendered.includes(`Direct message ${item.id},`));
    expect(shown.length).toBeGreaterThan(0);
    expect(shown.length).toBeLessThan(items.length);
    expect(shown).toEqual(items.slice(0, shown.length));
    expect(rendered.length).toBeLessThan(8_000);
    expect(rendered.endsWith(`\n\n${leftOut(items.length - shown.length)}`)).toBe(true);
    expect(rendered).toContain("run `dispatch answers` to read every one in full.");
  });

  // If this test fails because it is brittle, delete it.
  test("withoutCommand ends the list with a left-out line that names no command, still under the cap", () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      message(`item-${index}`, hoursAgo(index + 1), `${index}:${"w".repeat(1_000)}`)
    );
    const rendered = renderSessionAnswers(items, { now: NOW, withoutCommand: true }).text ?? "";
    const shown = items.filter((item) => rendered.includes(`Direct message ${item.id},`));
    expect(shown).toEqual(items.slice(0, shown.length));
    expect(rendered.length).toBeLessThan(8_000);
    const count = items.length - shown.length;
    expect(rendered).toEndWith(`\n\n${count} older items left out to stay under 8,000 characters.`);
    expect(rendered).not.toContain("dispatch answers");
    expect(
      renderSessionAnswers([message("one", hoursAgo(1), "one")], {
        now: NOW,
        total: 2,
        withoutCommand: true,
      }).text
    ).toEndWith("\n\n1 older item left out to stay under 8,000 characters.");
  });

  test("prints no left-out line when everything fits, and nothing at all when there is nothing", () => {
    const rendered = renderSessionAnswers([answer, direct], { now: NOW }).text;
    expect(rendered).not.toContain("left out");
    expect(renderSessionAnswers([], { now: NOW }).text).toBeUndefined();
  });

  test("counts the items a server's max_chars did not send, unless the window has moved past them", () => {
    const items = [message("a", hoursAgo(1), "one"), message("b", hoursAgo(2), "two")];
    expect(renderSessionAnswers(items, { now: NOW, total: 9 }).text).toEndWith(`\n\n${leftOut(7)}`);
    const aged = [message("a", hoursAgo(1), "one"), message("b", hoursAgo(73), "two")];
    expect(renderSessionAnswers(aged, { now: NOW, total: 9 }).text).not.toContain("left out");
  });

  test("filters a cached item by the 72 hours again at render", () => {
    const items = [message("recent", hoursAgo(71), "recent"), message("old", hoursAgo(73), "old")];
    const rendered = renderSessionAnswers(items, { now: NOW }).text ?? "";
    expect(rendered).toContain("Direct message recent,");
    expect(rendered).not.toContain("Direct message old,");
    expect(renderSessionAnswers(items, { now: NOW + 2 * 3_600_000 }).text).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  test("a cached list keeps the first line and names its read time and why this read failed on the second", () => {
    const rendered = renderSessionAnswers([direct], {
      now: NOW,
      cached: { readAt: "2026-10-27T11:59:00.000Z", reason: "token\n  revoked" },
    }).text;
    expect(rendered?.split("\n").slice(0, 2)).toEqual([
      SESSION_ANSWERS_MARKER,
      "As read at 2026-10-27T11:59:00.000Z; this read failed: token revoked.",
    ]);
  });

  test("a reason that already ends a sentence gets no second full stop", () => {
    const secondLine = (reason: string) =>
      renderSessionAnswers([direct], {
        now: NOW,
        cached: { readAt: "2026-10-27T11:59:00.000Z", reason },
      }).text?.split("\n")[1];
    expect(secondLine("Dispatch is restarting, so a retry may succeed.")).toBe(
      "As read at 2026-10-27T11:59:00.000Z; this read failed: Dispatch is restarting, so a retry may succeed."
    );
    expect(secondLine("Is the computer able to access the url?")).toBe(
      "As read at 2026-10-27T11:59:00.000Z; this read failed: Is the computer able to access the url?"
    );
  });
});

// If this test fails because it is brittle, delete it.
test("the renderer returns actual kind/id identities and none for expired or capped items", () => {
  const old = message("old", hoursAgo(73), "Expired.");
  const sameId = { ...comment, id: direct.id };
  const tooBig = message("too-big", hoursAgo(1), "x".repeat(9_000));
  const rendered = renderSessionAnswers([old, direct, sameId, tooBig, answer], { now: NOW });
  expect(rendered.shown).toEqual([
    { kind: "message", id: direct.id },
    { kind: "comment", id: direct.id },
  ]);
  expect(rendered.text).toBe(
    [
      SESSION_ANSWERS_MARKER,
      renderSessionAnswerItem(direct),
      renderSessionAnswerItem(sameId),
      leftOut(2),
    ].join("\n\n")
  );
  expect(renderSessionAnswers([old], { now: NOW })).toEqual({ text: undefined, shown: [] });
  expect(renderSessionAnswers([tooBig, direct], { now: NOW }).shown).toEqual([]);
});

describe("session answers window and word helpers", () => {
  test("the window includes its exact boundary and rejects invalid item times", () => {
    const boundary = message("boundary", SINCE, "At the boundary.");
    const before = message("before", new Date(Date.parse(SINCE) - 1).toISOString(), "Too old.");
    const invalid = message("invalid", "not a time", "No readable time.");
    const items = [direct, boundary, before, invalid];
    expect(sessionAnswersWithinWindow(items, NOW)).toEqual([direct, boundary]);
    expect(sessionAnswersWindow(items, NOW)).toEqual({
      words: sessionAnswersWords([direct, boundary]),
      since: SINCE,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("word decoding exposes identities and keeps time-only and invalid-word comparison behavior", () => {
    const [word] = sessionAnswersWords([direct]);
    expect(decodeSessionAnswerWord(word ?? "")).toEqual({
      kind: direct.kind,
      id: direct.id,
      at: Date.parse(direct.at),
    });
    const timeOnly = JSON.stringify([null, null, null, hoursAgo(73)]);
    expect(decodeSessionAnswerWord(timeOnly)).toEqual({
      kind: undefined,
      id: undefined,
      at: Date.parse(hoursAgo(73)),
    });
    expect(sessionAnswersChanged([timeOnly], [], SINCE)).toBe(false);
    for (const invalid of ["not JSON", "{}", "null"]) {
      expect(decodeSessionAnswerWord(invalid)).toBeUndefined();
      expect(sessionAnswersChanged([invalid], [], SINCE)).toBe(true);
    }
    for (const invalidTime of ['["message","m"]', '["message","m",null,"not a time"]']) {
      expect(decodeSessionAnswerWord(invalidTime)?.at).toBeNaN();
      expect(sessionAnswersChanged([invalidTime], [], SINCE)).toBe(true);
    }
  });
});

describe("sessionAnswersWords and sessionAnswersChanged", () => {
  const changed = (
    before: readonly SessionAnswer[],
    after: readonly SessionAnswer[],
    since = SINCE
  ) => sessionAnswersChanged(sessionAnswersWords(before), sessionAnswersWords(after), since);

  test("recording or changing only a command outcome refreshes the context", () => {
    const unmarked = message("cmd", hoursAgo(1), "/effort high");
    const unknown = { ...unmarked, command_outcome: "not_known" } as const;
    const ran = { ...unmarked, command_outcome: "ran" } as const;
    expect(changed([unmarked], [unknown])).toBe(true);
    expect(changed([unknown], [ran])).toBe(true);
    expect(changed([ran], [{ ...ran }])).toBe(false);
    expect(changed([ran], [unmarked])).toBe(true);
  });

  test("a new item, a changed answer or an edited comment is a change", () => {
    expect(changed([comment, direct], [answer, comment, direct])).toBe(true);
    const edited = {
      ...comment,
      edited_at: "2026-10-27T11:30:00Z",
      text: "Step 3 needs the production URL.",
    };
    expect(changed([comment, direct], [edited, direct])).toBe(true);
    const replaced = {
      ...answer,
      at: "2026-10-27T11:40:00Z",
      selected: ["JSON"],
      replaced: true as const,
    };
    expect(changed([answer], [replaced])).toBe(true);
  });

  test("the same items, or a changed title or question, is no change", () => {
    expect(changed([answer, comment, direct], [answer, comment, direct])).toBe(false);
    const retitled = {
      ...answer,
      owner: { issue: { key: "CORE-7", title: "A new title" } },
      ask: { id: "ask-1", question: "Which format, now?" },
    };
    expect(changed([answer], [retitled])).toBe(false);
  });

  test("the same item under another relation is a change", () => {
    const another = { ...answer, relation: "answered_an_ask" };

    expect(changed([another, comment, direct], [answer, comment, direct])).toBe(true);
    expect(changed([answer], [another])).toBe(true);
  });

  test("an item gone because the window left it behind is no change; one gone inside the window is", () => {
    const later = "2026-10-27T10:15:00.000Z";
    expect(changed([answer, comment, direct], [answer, comment], later)).toBe(false);
    expect(changed([answer, comment, direct], [comment, direct], later)).toBe(true);
    expect(changed([answer, comment, direct], [answer, direct])).toBe(true);
  });

  test("a read with no window start, or a string with no time, counts a gone item as a change", () => {
    const words = sessionAnswersWords([answer, direct]);
    expect(sessionAnswersChanged(words, words.slice(0, 1), undefined)).toBe(true);
    expect(sessionAnswersChanged(["not a key", ...words], words, SINCE)).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("the same answer with and without an act are two different keys", () => {
    const throughToken = {
      ...answer,
      author: { ...answer.author, act: { token_id: "token-1", token_name: "architect" } },
    };
    const throughSession = {
      ...answer,
      author: { ...answer.author, act: { session: "0123456789abcdef" } },
    };
    expect(sessionAnswersWords([answer])).not.toEqual(sessionAnswersWords([throughToken]));
    expect(sessionAnswersWords([throughToken])).not.toEqual(sessionAnswersWords([throughSession]));
    expect(changed([answer], [throughToken])).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("a read's words name every item Dispatch sent inside its window, the ones its list leaves out included", async () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      message(`item-${index}`, hoursAgo(index + 1), `${index}:${"w".repeat(1_000)}`)
    );
    const { fetchImpl } = fakeDispatchFetch({ handler: () => listed(items) });
    const read = await readSessionAnswers({
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    });
    const shown = items.filter((item) => read.text?.includes(item.text));
    expect(shown.length).toBeGreaterThan(0);
    expect(shown.length).toBeLessThan(items.length);
    expect(read.words).toEqual(sessionAnswersWords(items));
    expect(read.since).toBe(SINCE);
  });

  test("a newest item longer than the cap is shown to nobody, and is a change", async () => {
    const older = message("m-older", hoursAgo(2), "Ship it.");
    const longest = message("m-longest", hoursAgo(1), "w".repeat(9_000));
    let items = [older];
    const { fetchImpl } = fakeDispatchFetch({ handler: () => listed(items) });
    const options = {
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    const first = await readSessionAnswers(options);
    items = [longest, older];
    const second = await readSessionAnswers(options);
    expect(second.text).not.toContain(longest.text);
    expect(second.text).not.toContain(older.text);
    expect(sessionAnswersChanged(first.words ?? [], second.words ?? [], second.since)).toBe(true);
  });

  test("a comment an edit makes too long to fit is shown to nobody, and is a change", async () => {
    const newer = message("m-newer", hoursAgo(1), "x".repeat(3_000));
    const edited = {
      ...comment,
      edited_at: hoursAgo(0.5),
      text: `Do not ship. ${"y".repeat(5_500)}`,
    };
    let items: SessionAnswer[] = [newer, comment];
    const { fetchImpl } = fakeDispatchFetch({ handler: () => listed(items) });
    const options = {
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    const first = await readSessionAnswers(options);
    expect(first.text).toContain(comment.text);
    items = [newer, edited];
    const second = await readSessionAnswers(options);
    expect(second.text).toContain(newer.text);
    expect(second.text).not.toContain(edited.text);
    expect(sessionAnswersChanged(first.words ?? [], second.words ?? [], second.since)).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("a cached list's words name every item Dispatch sent inside its window, and an edit to an item it leaves out changes them", async () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      message(`item-${index}`, hoursAgo(index + 1), `${index}:${"w".repeat(1_000)}`)
    );
    let answer = () => listed(items);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => answer() });
    const options = {
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    const fresh = await readSessionAnswers(options);
    const edited = items.map((item, index) =>
      index === items.length - 1 ? { ...item, text: `${item.text} edited` } : item
    );
    answer = () => listed(edited);
    const afterEdit = await readSessionAnswers(options);
    expect(afterEdit.text).toBe(fresh.text);
    const edits = sessionAnswersChanged(fresh.words ?? [], afterEdit.words ?? [], afterEdit.since);
    expect(edits).toBe(true);
    answer = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const cached = await readSessionAnswers(options);
    expect(cached.source).toBe("cache");
    expect(cached.words).toEqual(sessionAnswersWords(edited));
    expect(cached.since).toBe(SINCE);
  });
});

describe("renderSessionAnswersList", () => {
  // If this test fails because it is brittle, delete it.
  test("prints every item of the 72 hours with no cap", () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      message(`item-${index}`, hoursAgo(index + 1), "w".repeat(1_000))
    );
    const listed = renderSessionAnswersList([...items, message("old", hoursAgo(80), "old")], {
      now: NOW,
    });
    expect(listed).toBe(
      [
        "12 items people wrote to this session in the last 72 hours, newest first, word for word:",
        ...items.map(renderSessionAnswerItem),
      ].join("\n\n")
    );
    expect(renderSessionAnswersList([], { now: NOW })).toBe(
      "No person wrote to this session in the last 72 hours."
    );
  });
});

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function dispatchAt(): ActiveDispatchConfig {
  return {
    enabled: true,
    url: `http://answers-${randomUUID()}.test`,
    credential: bearerCredential(TOKEN),
  };
}
const newSession = () => `ses-answers-${randomUUID()}`;

const listed = (items: readonly SessionAnswer[], total = items.length) =>
  json({ session_id: "ses", since: hoursAgo(72), total, items });
const recent = [
  message("m-new", hoursAgo(1), "newest words"),
  message("m-old", hoursAgo(2), "older words"),
];

function deferred<T>() {
  let resolve: (value: T) => void = () => undefined;
  const promise = new Promise<T>((settle) => {
    resolve = settle;
  });
  return { promise, resolve };
}

const envAt = (root: string) => ({ DISPATCH_STATE_DIR: root });
const cacheFile = (root: string, session: string) =>
  join(root, "sessions", session, "answers.json");
const hostOf = (dispatch: ActiveDispatchConfig) => new URL(dispatch.url).host;

const page = (status: number, body: string, statusText = "") =>
  new Response(body, { status, statusText, headers: { "Content-Type": "text/html" } });

const failedReads: readonly {
  readonly kind: string;
  readonly reason: string | RegExp;
  readonly deadlineMs: number;
  readonly hangs?: true;
  readonly respond: () => Response | Promise<Response>;
}[] = [
  {
    kind: "401",
    reason: "UNAUTHORIZED: token revoked",
    deadlineMs: 2_000,
    respond: () => json({ code: "UNAUTHORIZED", error: "token revoked" }, 401),
  },
  {
    kind: "5xx",
    reason: "INTERNAL: database is down",
    deadlineMs: 2_000,
    respond: () => json({ code: "INTERNAL", error: "database is down" }, 500),
  },
  {
    kind: "Dispatch's own 503",
    reason: "UNAVAILABLE: the database is unavailable",
    deadlineMs: 2_000,
    respond: () => json({ code: "UNAVAILABLE", error: "the database is unavailable" }, 503),
  },
  {
    kind: "a hang past the deadline",
    reason: "Dispatch did not answer within 50 ms",
    deadlineMs: 50,
    hangs: true,
    respond: () => new Promise<Response>(() => undefined),
  },
  {
    kind: "a proxy's 404 page",
    reason:
      /^HTTP_404: GET \S+\/answers\?since=[^&\s]+&max_chars=8000&command_outcomes=true&targeted_comments=true answered 404 Not Found with a body that is not Dispatch's error JSON \(.*\), which looks like a proxy or gateway page rather than Dispatch's own answer, so /,
    deadlineMs: 2_000,
    respond: () =>
      page(404, "<html><body><h1>404 Not Found</h1><hr>nginx</body></html>", "Not Found"),
  },
  {
    kind: "a 404 with an empty body",
    reason:
      /^HTTP_404: GET \S+\/answers\?since=[^&\s]+&max_chars=8000&command_outcomes=true&targeted_comments=true answered 404 with an empty body, which looks like a proxy or gateway page rather than Dispatch's own answer, so /,
    deadlineMs: 2_000,
    respond: () => new Response("", { status: 404 }),
  },
  {
    kind: "a 200 whose JSON is no answers list",
    reason: "Dispatch answered with something that is not an answers list",
    deadlineMs: 2_000,
    respond: () => json({ session_id: "s", topics: [] }),
  },
  {
    kind: "a 200 HTML sign-in page",
    reason:
      /^HTTP_200: GET \S+\/answers\?since=[^&\s]+&max_chars=8000&command_outcomes=true&targeted_comments=true answered 200 with a body that is not JSON \("Sign in"\), which looks like a proxy or gateway page rather than Dispatch's own answer, so a retry may succeed\.$/,
    deadlineMs: 2_000,
    respond: () => page(200, "<!doctype html><html><title>Sign in</title><form></form></html>"),
  },
  {
    kind: "a 200 JSON error envelope",
    reason: "Dispatch answered with something that is not an answers list",
    deadlineMs: 2_000,
    respond: () => json({ code: "UNAUTHORIZED", error: "sign in first" }),
  },
  {
    kind: "a 200 with null items",
    reason: "Dispatch answered with something that is not an answers list",
    deadlineMs: 2_000,
    respond: () => json({ session_id: "s", since: hoursAgo(72), total: 0, items: null }),
  },
  {
    kind: "a 200 with an empty body",
    reason:
      /^HTTP_200: GET \S+\/answers\?since=[^&\s]+&max_chars=8000&command_outcomes=true&targeted_comments=true answered 200 with an empty body, which looks like a proxy or gateway page rather than Dispatch's own answer, so a retry may succeed\.$/,
    deadlineMs: 2_000,
    respond: () => new Response("", { status: 200 }),
  },
];

const noRoute = (call: FakeDispatchCall) =>
  json(
    {
      code: "NOT_FOUND",
      error: `no route for GET ${call.url.pathname}`,
      hint: "GET /api/v1 lists every route",
    },
    404
  );

const noRouteNotice = (url: string) =>
  `Dispatch at ${url} has no answers route (its build is older than the route), so people's answers cannot be read from it`;

function expectFailureLine(read: SessionAnswersRead, reason: string | RegExp): void {
  if (typeof reason === "string") expect(read.reason).toBe(reason);
  else expect(read.reason).toMatch(reason);
  expect(read).toEqual({
    text: sessionAnswersFailureLine(read.reason ?? ""),
    source: "failure",
    reason: read.reason,
  });
}

async function failedRead(
  hangs: boolean,
  deadlineMs: number,
  read: () => Promise<SessionAnswersRead>
): Promise<SessionAnswersRead> {
  if (!hangs) return read();
  jest.useFakeTimers();
  let completed = false;
  const reading = read();
  void reading.then(
    () => {
      completed = true;
    },
    () => {
      completed = true;
    }
  );
  await turn();
  jest.advanceTimersByTime(deadlineMs - 1);
  await turn();
  expect(completed).toBe(false);
  jest.advanceTimersByTime(1);
  await turn();
  expect(completed).toBe(true);
  return reading;
}

describe("readSessionAnswers", () => {
  // If this test fails because it is brittle, delete it.
  test("reads the list from this host's 72 hours with max_chars and command outcomes, renders it, and keeps it in answers.json with its Dispatch URL", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const { paths, fetchImpl } = fakeDispatchFetch({ handler: () => listed(recent) });
    const read = await readSessionAnswers({
      session,
      dispatch,
      env: envAt(root),
      fetchImpl,
      now: () => NOW,
    });
    expect(read).toEqual({
      text: renderSessionAnswers(recent, { now: NOW }).text,
      source: "fresh",
      readAt: new Date(NOW).toISOString(),
      words: sessionAnswersWords(recent),
      since: SINCE,
    });
    expect(paths).toEqual([
      `/api/v1/agents/${session}/answers?since=${encodeURIComponent(SINCE)}&max_chars=8000&command_outcomes=true&targeted_comments=true`,
    ]);
    const saved = JSON.parse(readFileSync(cacheFile(root, session), "utf-8"));
    expect(saved).toEqual({
      dispatch_url: dispatch.url,
      read_at: new Date(NOW).toISOString(),
      total: 2,
      items: recent,
      _gen: expect.any(String),
    });
    expect(saved._gen).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
  });

  test("opt-in snapshots retain structured fresh and cached items without changing ordinary reads or stored history", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    let failing = false;
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => (failing ? json({}) : listed([answer, comment, direct])),
    });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };
    const fresh = await readSessionAnswers({ ...options, includeSnapshot: true });
    expect(fresh.snapshot).toEqual({
      items: [answer, comment, direct],
      options: { now: NOW, total: 3, asOf: undefined },
      shown: [
        { kind: answer.kind, id: answer.id },
        { kind: comment.kind, id: comment.id },
        { kind: direct.kind, id: direct.id },
      ],
    });
    failing = true;
    const cached = await readSessionAnswers({ ...options, includeSnapshot: true });
    expect(cached.source).toBe("cache");
    expect(cached.snapshot).toEqual({
      items: [answer, comment, direct],
      options: {
        now: NOW,
        total: 3,
        cached: {
          readAt: new Date(NOW).toISOString(),
          reason: "Dispatch answered with something that is not an answers list",
        },
        withoutCommand: false,
        asOf: undefined,
      },
      shown: [
        { kind: answer.kind, id: answer.id },
        { kind: comment.kind, id: comment.id },
        { kind: direct.kind, id: direct.id },
      ],
    });
    const ordinary = await readSessionAnswers(options);
    expect(ordinary.snapshot).toBeUndefined();
    expect(ordinary.text).toBe(cached.text);
    expect(JSON.parse(readFileSync(cacheFile(root, session), "utf8")).items).toEqual([
      answer,
      comment,
      direct,
    ]);
    const reopened = newSession();
    mkdirSync(join(root, "sessions", reopened), { recursive: true });
    writeFileSync(cacheFile(root, reopened), readFileSync(cacheFile(root, session)));
    const fromDisk = await readSessionAnswers({
      ...options,
      session: reopened,
      includeSnapshot: true,
    });
    expect(fromDisk.source).toBe("cache");
    expect(fromDisk.snapshot).toEqual(cached.snapshot);
  });

  // If this test fails because it is brittle, delete it.
  test("with no list ever read, a failed read carries the failure line naming why", async () => {
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => json({ code: "INTERNAL", error: "database is down" }, 500),
    });
    const read = await readSessionAnswers({
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    });
    expect(read).toEqual({
      text: "[Dispatch: people's answers from the last 72 hours could not be read (INTERNAL: database is down); run `dispatch answers`.]",
      source: "failure",
      reason: "INTERNAL: database is down",
    });
    expect(read.text).toBe(sessionAnswersFailureLine("INTERNAL: database is down"));
  });

  // If this test fails because it is brittle, delete it.
  test("a 200 whose body is no answers list is a failed read, not a cache and not a throw", async () => {
    const root = stateDir();
    const session = newSession();
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => json({ session_id: "s", topics: [] }),
    });
    const read = await readSessionAnswers({
      session,
      dispatch: dispatchAt(),
      env: envAt(root),
      fetchImpl,
      now: () => NOW,
    });
    const reason = "Dispatch answered with something that is not an answers list";
    expect(read).toEqual({ text: sessionAnswersFailureLine(reason), source: "failure", reason });
    expect(existsSync(cacheFile(root, session))).toBe(false);
  });

  for (const { kind, reason, deadlineMs, hangs = false, respond } of failedReads) {
    test(`after an empty read, a failed read (${kind}) carries the failure line naming why`, async () => {
      let fail = false;
      const { fetchImpl } = fakeDispatchFetch({
        handler: () => (fail ? respond() : listed([])),
      });
      const options = {
        session: newSession(),
        dispatch: dispatchAt(),
        env: envAt(stateDir()),
        fetchImpl,
        now: () => NOW,
      };
      expect(await readSessionAnswers(options)).toEqual({
        text: undefined,
        source: "fresh",
        readAt: new Date(NOW).toISOString(),
        words: [],
        since: SINCE,
      });
      fail = true;
      expectFailureLine(
        await failedRead(hangs, deadlineMs, () => readSessionAnswers({ ...options, deadlineMs })),
        reason
      );
    });

    // If this test fails because it is brittle, delete it.
    test(`after a non-empty read, a failed read (${kind}) carries the cached list, its header naming why`, async () => {
      let fail = false;
      const { fetchImpl } = fakeDispatchFetch({
        handler: () => (fail ? respond() : listed(recent)),
      });
      const options = {
        session: newSession(),
        dispatch: dispatchAt(),
        env: envAt(stateDir()),
        fetchImpl,
      };
      await readSessionAnswers({ ...options, now: () => NOW });
      fail = true;
      const later = NOW + 60_000;
      const read = await failedRead(hangs, deadlineMs, () =>
        readSessionAnswers({ ...options, now: () => later, deadlineMs })
      );
      const readAt = new Date(NOW).toISOString();
      if (typeof reason === "string") expect(read.reason).toBe(reason);
      else expect(read.reason).toMatch(reason);
      const failed = read.reason ?? "";
      expect(read).toEqual({
        text: renderSessionAnswers(recent, { now: later, cached: { readAt, reason: failed } }).text,
        source: "cache",
        readAt,
        words: expect.any(Array),
        since: new Date(later - 72 * 3_600_000).toISOString(),
        reason: failed,
      });
      expect(read.text?.split("\n")[0]).toBe(SESSION_ANSWERS_MARKER);
      expect(read.text?.split("\n")[1]).toStartWith(`As read at ${readAt}; this read failed: `);
    });
  }

  test("a proxy's 404 is a failed read like any other: Dispatch is asked again, and no notice", async () => {
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: () => page(404, "<html><body><h1>404 Not Found</h1></body></html>", "Not Found"),
    });
    const options = {
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    const proxyPage = /answered 404 Not Found with a body that is not Dispatch's error JSON/;
    expectFailureLine(await readSessionAnswers(options), proxyPage);
    expectFailureLine(await readSessionAnswers(options), proxyPage);
    expect(calls).toHaveLength(2);
  });

  test("after an empty read, Dispatch's own no-route 404 adds no line and gives the host a notice", async () => {
    let missing = false;
    const { fetchImpl } = fakeDispatchFetch({
      handler: (call) => (missing ? noRoute(call) : listed([])),
    });
    const dispatch = dispatchAt();
    const options = {
      session: newSession(),
      dispatch,
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    expect((await readSessionAnswers(options)).source).toBe("fresh");
    missing = true;
    const read = await readSessionAnswers(options);
    expect(read).toEqual({
      text: undefined,
      source: "unavailable",
      reason: NO_ANSWERS_ROUTE_REASON,
      notice: noRouteNotice(dispatch.url),
    });
    expect(read.text).toBeUndefined();
  });

  test("the no-route notice names a Dispatch URL with user info by its fixed phrase", async () => {
    const user = "user-7f2a";
    const secret = "pw-4c7e19";
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: noRoute });
    const dispatch = {
      ...dispatchAt(),
      url: `http://${user}:${secret}@answers-userinfo-${randomUUID()}.test`,
    };
    const read = await readSessionAnswers({
      session: newSession(),
      dispatch,
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    });
    expect(calls.map((call) => call.url.username)).toEqual([user]);
    expect(read.notice).toBe(noRouteNotice(`the configured Dispatch URL ${URL_NOT_PRINTED}`));
    expect(read.notice).not.toContain(user);
    expect(read.notice).not.toContain(secret);
  });

  test("a failed read of a Dispatch whose password holds an '@' names no part of the password", async () => {
    const tail = `Tail${crypto.randomUUID().slice(0, 8)}`;
    const dispatch = { ...dispatchAt(), url: `https://user-7f2a:p@ssword${tail}.invalid` };
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: ({ url: { hostname } }) => {
        throw Object.assign(new TypeError(`getaddrinfo ENOTFOUND ${hostname}`), {
          code: "ENOTFOUND",
          syscall: "getaddrinfo",
          hostname,
          errno: 4,
        });
      },
    });
    const read = await readSessionAnswers({
      session: newSession(),
      dispatch,
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
      deadlineMs: 10_000,
    });
    expect(calls.map((call) => call.url.hostname)).toEqual([`ssword${tail}.invalid`.toLowerCase()]);
    expect(read.text).toContain(
      `Dispatch at the configured Dispatch URL ${URL_NOT_PRINTED} is unreachable: `
    );
    expect(JSON.stringify(read).toLowerCase()).not.toContain(tail.toLowerCase());
  });

  // If this test fails because it is brittle, delete it.
  test("a cached list carried after Dispatch's no-route 404 never names `dispatch answers`, its left-out line included", async () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      message(`item-${index}`, hoursAgo(index + 1), `${index}:${"w".repeat(1_000)}`)
    );
    let missing = false;
    const { fetchImpl } = fakeDispatchFetch({
      handler: (call) => (missing ? noRoute(call) : listed(items)),
    });
    const options = {
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    const fresh = await readSessionAnswers(options);
    expect(fresh.text).toContain("run `dispatch answers` to read every one in full.");
    missing = true;
    const read = await readSessionAnswers(options);
    const readAt = new Date(NOW).toISOString();
    expect(read.source).toBe("cache");
    expect(read.text).toBe(
      renderSessionAnswers(items, {
        now: NOW,
        cached: { readAt, reason: NO_ANSWERS_ROUTE_REASON },
        withoutCommand: true,
      }).text
    );
    expect(read.text?.split("\n").at(-1)).toMatch(
      /^\d+ older items left out to stay under 8,000 characters\.$/
    );
    expect(read.text).not.toContain("dispatch answers");
  });

  // If this test fails because it is brittle, delete it.
  test("a failed read carries the failure line once every cached item is past 72 hours", async () => {
    let fail = false;
    const { fetchImpl } = fakeDispatchFetch({
      handler: () =>
        fail ? json({ code: "UNAUTHORIZED", error: "token revoked" }, 401) : listed(recent),
    });
    const options = {
      session: newSession(),
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
    };
    await readSessionAnswers({ ...options, now: () => NOW });
    fail = true;
    const read = await readSessionAnswers({ ...options, now: () => NOW + 73 * 3_600_000 });
    expect(read).toEqual({
      text: sessionAnswersFailureLine("UNAUTHORIZED: token revoked"),
      source: "failure",
      reason: "UNAUTHORIZED: token revoked",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("loads answers.json when memory holds no list, as after a restart", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const readAt = hoursAgo(0.5);
    mkdirSync(join(root, "sessions", session), { recursive: true });
    writeFileSync(
      cacheFile(root, session),
      JSON.stringify({ dispatch_url: dispatch.url, read_at: readAt, total: 2, items: recent })
    );
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => {
        throw new TypeError("Unable to connect");
      },
    });
    const read = await readSessionAnswers({
      session,
      dispatch,
      env: envAt(root),
      fetchImpl,
      now: () => NOW,
    });
    expect(read.source).toBe("cache");
    expect(read.text).toBe(
      renderSessionAnswers(recent, {
        now: NOW,
        cached: {
          readAt,
          reason: `Dispatch at ${dispatch.url} is unreachable: TypeError (message withheld). If the Dispatch URL changed, restart this agent process so it picks up the new configuration.`,
        },
      }).text
    );
  });

  test("a list read from one Dispatch is never carried for another, from memory or answers.json", async () => {
    const root = stateDir();
    const session = newSession();
    const a = dispatchAt();
    const b = dispatchAt();
    let aFails = false;
    const failure = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const { fetchImpl } = fakeDispatchFetch({
      handler: (call) => (call.url.host === hostOf(a) && !aFails ? listed(recent) : failure()),
    });
    const options = { env: envAt(root), fetchImpl, now: () => NOW };
    const fromA = await readSessionAnswers({ ...options, session, dispatch: a });
    expect(fromA.source).toBe("fresh");
    const notCarried: SessionAnswersRead = {
      text: sessionAnswersFailureLine("INTERNAL: database is down"),
      source: "failure",
      reason: "INTERNAL: database is down",
    };
    expect(await readSessionAnswers({ ...options, session, dispatch: b })).toEqual(notCarried);

    const restarted = newSession();
    mkdirSync(join(root, "sessions", restarted), { recursive: true });
    writeFileSync(cacheFile(root, restarted), readFileSync(cacheFile(root, session)));
    aFails = true;
    expect(await readSessionAnswers({ ...options, session: restarted, dispatch: b })).toEqual(
      notCarried
    );
    const carried = await readSessionAnswers({ ...options, session: restarted, dispatch: a });
    expect(carried.source).toBe("cache");
    expect(carried.readAt).toBe(fromA.readAt);
  });

  // If this test fails because it is brittle, delete it.
  test("a request to one Dispatch does not join a read in flight to another", async () => {
    const session = newSession();
    const a = dispatchAt();
    const b = dispatchAt();
    const pendingA = deferred<Response>();
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: (call) => (call.url.host === hostOf(a) ? pendingA.promise : listed([direct])),
    });
    const options = {
      session,
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
      deadlineMs: 2_000,
    };
    const fromA = readSessionAnswers({ ...options, dispatch: a });
    const fromB = await readSessionAnswers({ ...options, dispatch: b });
    expect(fromB).toEqual({
      text: renderSessionAnswers([direct], { now: NOW }).text,
      source: "fresh",
      readAt: new Date(NOW).toISOString(),
      words: sessionAnswersWords([direct]),
      since: SINCE,
    });
    expect(calls.map((call) => call.url.host)).toEqual([hostOf(a), hostOf(b)]);
    pendingA.resolve(listed(recent));
    expect((await fromA).text).toBe(renderSessionAnswers(recent, { now: NOW }).text);
  });

  test("a session id that is not one plain path segment keeps its list in memory only", async () => {
    const root = stateDir();
    let fail = false;
    const { fetchImpl } = fakeDispatchFetch({
      handler: () =>
        fail ? json({ code: "INTERNAL", error: "database is down" }, 500) : listed(recent),
    });
    const options = {
      session: `../${newSession()}`,
      dispatch: dispatchAt(),
      env: envAt(root),
      fetchImpl,
      now: () => NOW,
    };
    expect((await readSessionAnswers(options)).source).toBe("fresh");
    expect(readdirSync(root)).toEqual([]);
    fail = true;
    expect((await readSessionAnswers(options)).source).toBe("cache");
  });

  test("waits at most the deadline, does not wait again on a read past it, and the late answer fills the cache", async () => {
    jest.useFakeTimers();
    const session = newSession();
    const dispatch = dispatchAt();
    const hung = deferred<Response>();
    let respond: () => Response | Promise<Response> = () => hung.promise;
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(stateDir()), fetchImpl, now: () => NOW };

    let first: SessionAnswersRead | undefined;
    void readSessionAnswers({ ...options, deadlineMs: 50 }).then((read) => {
      first = read;
    });
    await turn();
    jest.advanceTimersByTime(49);
    await turn();
    expect(first).toBeUndefined();
    jest.advanceTimersByTime(1);
    await turn();
    expect(first).toEqual({
      text: sessionAnswersFailureLine("Dispatch did not answer within 50 ms"),
      source: "failure",
      reason: "Dispatch did not answer within 50 ms",
    });

    let second: SessionAnswersRead | undefined;
    void readSessionAnswers({ ...options, deadlineMs: 120_000 }).then((read) => {
      second = read;
    });
    await turn();
    expect(second?.source).toBe("failure");
    expect(second?.reason).toBe("an earlier read is still waiting on Dispatch");
    expect(calls).toHaveLength(1);

    jest.useRealTimers();
    hung.resolve(listed(recent));
    await settled("the background read", sessionAnswersSettled(session));
    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const third = await settled(
      "a read that the cache answers",
      readSessionAnswers({ ...options, deadlineMs: 2_000 })
    );
    expect(calls).toHaveLength(2);
    expect(third.source).toBe("cache");
    expect(third.text).toBe(
      renderSessionAnswers(recent, {
        now: NOW,
        cached: { readAt: new Date(NOW).toISOString(), reason: "INTERNAL: database is down" },
      }).text
    );
  });

  test("the request's own abort ends its wait at once, and the shared read goes on", async () => {
    const session = newSession();
    const hung = deferred<Response>();
    let respond: () => Response | Promise<Response> = () => hung.promise;
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const controller = new AbortController();
    const options = {
      session,
      dispatch: dispatchAt(),
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
    };
    const waiting = readSessionAnswers({ ...options, signal: controller.signal });
    controller.abort();
    expect((await waiting).source).toBe("failure");
    expect(calls[0]?.signal?.aborted).toBe(false);
    hung.resolve(listed(recent));
    await sessionAnswersSettled(session);
    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    expect((await readSessionAnswers(options)).source).toBe("cache");
  });

  test("every request of a session, from any copy of the module, joins the one read in flight", async () => {
    const session = newSession();
    const dispatch = dispatchAt();
    const pending = deferred<Response>();
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => pending.promise });
    const source = "../session-answers.ts";
    const copy: typeof SessionAnswersModule = await import(`${source}?copy`);
    expect(copy.readSessionAnswers).not.toBe(readSessionAnswers);
    const options = {
      session,
      dispatch,
      env: envAt(stateDir()),
      fetchImpl,
      now: () => NOW,
      deadlineMs: 2_000,
    };
    const parent = readSessionAnswers(options);
    const subagent = copy.readSessionAnswers(options);
    pending.resolve(listed(recent));
    const [one, two] = await Promise.all([parent, subagent]);
    expect(calls).toHaveLength(1);
    expect(one).toEqual(two);
    expect(one.source).toBe("fresh");
  });

  test("Dispatch's own no-route 404 adds no line, and that Dispatch is not asked again for 5 minutes", async () => {
    const dispatch = dispatchAt();
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: noRoute });
    let clock = NOW;
    const options = { dispatch, env: envAt(stateDir()), fetchImpl, now: () => clock };
    const unavailable: SessionAnswersRead = {
      text: undefined,
      source: "unavailable",
      reason: "this Dispatch build has no answers route",
      notice: noRouteNotice(dispatch.url),
    };
    expect(await readSessionAnswers({ ...options, session: newSession() })).toEqual(unavailable);
    clock = NOW + 5 * 60_000 - 1;
    expect(await readSessionAnswers({ ...options, session: newSession() })).toEqual(unavailable);
    expect(calls).toHaveLength(1);
    clock = NOW + 5 * 60_000 + 1;
    await readSessionAnswers({ ...options, session: newSession() });
    expect(calls).toHaveLength(2);
  });

  test("Dispatch's own no-route 404 is unavailable within the deadline, from one ask", async () => {
    jest.useFakeTimers();
    const dispatch = dispatchAt();
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: noRoute });
    let read: SessionAnswersRead | undefined;
    void readSessionAnswers({
      session: newSession(),
      dispatch,
      env: envAt(stateDir()),
      fetchImpl,
    }).then((answered) => {
      read = answered;
    });
    await turn();
    expect(read).toEqual({
      text: undefined,
      source: "unavailable",
      reason: NO_ANSWERS_ROUTE_REASON,
      notice: noRouteNotice(dispatch.url),
    });
    expect(calls).toHaveLength(1);
  });

  test("the no-route notice comes once per session and Dispatch URL, and again after the route answered", async () => {
    const session = newSession();
    const a = dispatchAt();
    const b = dispatchAt();
    let routed = false;
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: (call) => (routed ? listed([]) : noRoute(call)),
    });
    let clock = NOW;
    const options = { env: envAt(stateDir()), fetchImpl, now: () => clock };
    const notices = async (dispatch: ActiveDispatchConfig, of = session) =>
      (await readSessionAnswers({ ...options, session: of, dispatch })).notice;

    expect(await notices(a)).toBe(noRouteNotice(a.url));
    expect(await notices(a)).toBeUndefined();
    clock += 5 * 60_000 + 1;
    expect(await notices(a)).toBeUndefined();
    expect(calls).toHaveLength(2);
    expect(await notices(b)).toBe(noRouteNotice(b.url));
    expect(await notices(b)).toBeUndefined();
    const other = newSession();
    expect(await notices(a, other)).toBe(noRouteNotice(a.url));
    expect(await notices(a, other)).toBeUndefined();
    clock += 5 * 60_000 + 1;
    routed = true;
    expect((await readSessionAnswers({ ...options, session, dispatch: a })).source).toBe("fresh");
    routed = false;
    expect(await notices(a)).toBe(noRouteNotice(a.url));
  });

  test("within the no-route back-off, a list read earlier from that URL is still carried, its header naming the missing route", async () => {
    const session = newSession();
    let missing = false;
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: (call) => (missing ? noRoute(call) : listed(recent)),
    });
    const dispatch = dispatchAt();
    const options = { dispatch, env: envAt(stateDir()), fetchImpl, now: () => NOW };
    expect((await readSessionAnswers({ ...options, session })).source).toBe("fresh");
    missing = true;
    const readAt = new Date(NOW).toISOString();
    const carried: SessionAnswersRead = {
      text: renderSessionAnswers(recent, {
        now: NOW,
        cached: { readAt, reason: NO_ANSWERS_ROUTE_REASON },
        withoutCommand: true,
      }).text,
      source: "cache",
      readAt,
      words: expect.any(Array),
      since: SINCE,
      reason: NO_ANSWERS_ROUTE_REASON,
    };
    expect(await readSessionAnswers({ ...options, session })).toEqual({
      ...carried,
      notice: noRouteNotice(dispatch.url),
    });
    expect(await readSessionAnswers({ ...options, session })).toEqual(carried);
    expect(calls).toHaveLength(2);
    expect(carried.text?.split("\n")[1]).toBe(
      `As read at ${readAt}; this read failed: ${NO_ANSWERS_ROUTE_REASON}.`
    );
    expect(carried.text).not.toContain("dispatch answers");
    expect(await readSessionAnswers({ ...options, session: newSession() })).toEqual({
      text: undefined,
      source: "unavailable",
      reason: NO_ANSWERS_ROUTE_REASON,
      notice: noRouteNotice(dispatch.url),
    });
    expect(calls).toHaveLength(2);
  });

  test("Dispatch off with an error is a failed read with that reason; off with a notice reads nothing", async () => {
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => listed(recent) });
    const notRun =
      "/home/u/envoy.json: dispatch.token's command has not run in this process yet, and this read does not run it";
    const env = envAt(stateDir());
    const failed = await readSessionAnswers({
      session: newSession(),
      dispatch: { enabled: false, notice: null, error: notRun },
      env,
      fetchImpl,
    });
    expect(failed).toEqual({
      text: sessionAnswersFailureLine(notRun),
      source: "failure",
      reason: notRun,
    });
    const off = await readSessionAnswers({
      session: newSession(),
      dispatch: { enabled: false, notice: "Dispatch is off", error: null },
      env,
      fetchImpl,
    });
    expect(off).toEqual({ text: undefined, source: "off", reason: "Dispatch is off" });
    expect(calls).toHaveLength(0);
  });

  test("Dispatch off with an error carries only the list read from the configured URL, from memory or answers.json, and none when no URL is named", async () => {
    const root = stateDir();
    const env = envAt(root);
    const session = newSession();
    const a = dispatchAt();
    const b = dispatchAt();
    const { fetchImpl } = fakeDispatchFetch({ handler: () => listed(recent) });
    await readSessionAnswers({ session, dispatch: a, env, fetchImpl, now: () => NOW });
    const notRun = "dispatch.token's command has not run in this process yet";
    const off = { enabled: false, notice: null, error: notRun } as const;
    const readAt = new Date(NOW).toISOString();
    const fromA: SessionAnswersRead = {
      text: renderSessionAnswers(recent, { now: NOW, cached: { readAt, reason: notRun } }).text,
      source: "cache",
      readAt,
      words: expect.any(Array),
      since: expect.any(String),
      reason: notRun,
    };
    const failure: SessionAnswersRead = {
      text: sessionAnswersFailureLine(notRun),
      source: "failure",
      reason: notRun,
    };
    const options = { dispatch: off, env, now: () => NOW };

    expect(await readSessionAnswers({ ...options, session, dispatchUrl: b.url })).toEqual(failure);
    expect(await readSessionAnswers({ ...options, session, dispatchUrl: a.url })).toEqual(fromA);
    expect(await readSessionAnswers({ ...options, session })).toEqual(failure);

    const restarted = newSession();
    mkdirSync(join(root, "sessions", restarted), { recursive: true });
    writeFileSync(cacheFile(root, restarted), readFileSync(cacheFile(root, session)));
    expect(
      await readSessionAnswers({ ...options, session: restarted, dispatchUrl: b.url })
    ).toEqual(failure);
    expect(await readSessionAnswers({ ...options, session: restarted })).toEqual(failure);
    expect(
      await readSessionAnswers({ ...options, session: restarted, dispatchUrl: a.url })
    ).toEqual(fromA);
  });

  test("writes answers.json atomically: a new file renamed over the old, owner-only, no temporary left", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const directory = join(root, "sessions", session);
    mkdirSync(directory, { recursive: true });
    const file = cacheFile(root, session);
    const old = JSON.stringify({
      dispatch_url: dispatch.url,
      read_at: hoursAgo(1),
      total: 0,
      items: [],
    });
    writeFileSync(file, old);
    linkSync(file, join(directory, "answers.old"));
    const { fetchImpl } = fakeDispatchFetch({ handler: () => listed(recent) });
    await readSessionAnswers({ session, dispatch, env: envAt(root), fetchImpl, now: () => NOW });
    expect(readFileSync(join(directory, "answers.old"), "utf-8")).toBe(old);
    expect(JSON.parse(readFileSync(file, "utf-8")).items).toEqual(recent);
    expect(statSync(file).mode & 0o777).toBe(0o600);
    expect(readdirSync(directory).sort()).toEqual(["answers.json", "answers.old"]);
  });
});

describe("readSessionAnswers under a token that carries a cut", () => {
  const CUT = "2026-10-27T09:00:00.000000Z";
  const unworded = { ...answer, ask: { id: "ask-1" } } as unknown as SessionAnswer;
  const atCut = () =>
    new Response(JSON.stringify({ session_id: "ses", since: SINCE, total: 1, items: [unworded] }), {
      status: 200,
      headers: {
        "Content-Type": "application/json",
        [DISPATCH_AS_OF_HEADER]: CUT,
        [DISPATCH_AS_OF_ABSENT_HEADER]: "/items/0/ask/question",
      },
    });

  test("the fresh list and the list carried from it print the question as left out at the cut", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    let fail = false;
    const { paths, fetchImpl } = fakeDispatchFetch({
      handler: () => (fail ? json({ code: "INTERNAL", error: "database is down" }, 500) : atCut()),
    });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    const fresh = await readSessionAnswers(options);
    expect(fresh.source).toBe("fresh");
    expect(fresh.text).toContain(`Question: left out at ${CUT}`);
    expect(fresh.text).not.toContain("undefined");
    expect(paths).toEqual([
      `/api/v1/agents/${session}/answers?since=${encodeURIComponent(SINCE)}&max_chars=8000&command_outcomes=true&targeted_comments=true`,
      `/api/v1/agents/${session}/answers?max_chars=8000&command_outcomes=true&targeted_comments=true`,
    ]);
    expect(JSON.parse(readFileSync(cacheFile(root, session), "utf-8")).as_of).toBe(CUT);

    fail = true;
    const carried = await readSessionAnswers(options);
    expect(carried.source).toBe("cache");
    expect(carried.text).toContain(`Question: left out at ${CUT}`);

    const restarted = newSession();
    mkdirSync(join(root, "sessions", restarted), { recursive: true });
    writeFileSync(cacheFile(root, restarted), readFileSync(cacheFile(root, session)));
    const reloaded = await readSessionAnswers({ ...options, session: restarted });
    expect(reloaded.source).toBe("cache");
    expect(reloaded.text).toContain(`Question: left out at ${CUT}`);
  });

  test("a named omission clears the previous list; a malformed absent header preserves it", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let respond = atCut;
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    expect((await readSessionAnswers(options)).text).toContain(unworded.text);
    const file = cacheFile(root, session);
    const before = readFileSync(file, "utf8");
    expect(JSON.parse(before).as_of).toBe(CUT);
    const omission = (absent: string) =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: absent,
        },
      });
    respond = () => omission("/items/*/ask/question");
    const malformed = await readSessionAnswers(options);
    expect(malformed.source).toBe("cache");
    expect(malformed.reason).toBe("Dispatch answered with something that is not an answers list");

    respond = () => omission("/items,/total");
    expect(await readSessionAnswers(options)).toEqual({
      text: `${SESSION_ANSWERS_MARKER}\n\nThe list was left out at ${later}. Do not use an earlier list as the answer at this cut.`,
      source: "omitted",
    });
    expect(calls).toHaveLength(4);
    expect(calls.at(-1)?.url.searchParams.has("since")).toBe(false);
    expect(readFileSync(file, "utf8")).toBe("{}");
  });

  test("a failed read after an omission cannot reuse the old list", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    const omissionResponse = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const failureResponse = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    let respond: () => Response = () => listed(recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    const fresh = await readSessionAnswers(options);
    expect(fresh.source).toBe("fresh");
    expect(fresh.text).toContain("newest words");
    const file = cacheFile(root, session);
    const savedCache = readFileSync(file, "utf8");

    respond = omissionResponse;
    const omitted = await readSessionAnswers(options);
    expect(omitted.source).toBe("omitted");
    expect(readFileSync(file, "utf8")).toBe("{}");

    respond = failureResponse;
    const inProcess = await readSessionAnswers(options);
    expect(inProcess.source).toBe("failure");
    expect(inProcess.text).not.toContain("newest words");
    expect(inProcess.text).not.toContain("older words");

    const control = newSession();
    mkdirSync(join(root, "sessions", control), { recursive: true });
    writeFileSync(cacheFile(root, control), savedCache);
    const cached = await readSessionAnswers({ ...options, session: control });
    expect(cached.source).toBe("cache");
    expect(cached.text).toContain("newest words");
  });

  test("an omission preserves a different Dispatch server's saved list", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatchA = dispatchAt();
    const dispatchB = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let mode: "list" | "omission" | "failure" = "list";
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => {
        if (mode === "failure") return json({ code: "INTERNAL", error: "database is down" }, 500);
        if (mode === "omission")
          return Response.json(missing, {
            headers: {
              [DISPATCH_AS_OF_HEADER]: later,
              [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
            },
          });
        return listed(recent);
      },
    });
    const env = envAt(root);
    const now = () => NOW;

    await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now });
    await readSessionAnswers({ session, dispatch: dispatchB, env, fetchImpl, now });
    const file = cacheFile(root, session);
    expect(JSON.parse(readFileSync(file, "utf8")).dispatch_url).toBe(dispatchB.url);

    mode = "omission";
    const omitted = await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now });
    expect(omitted.source).toBe("omitted");
    expect(existsSync(file)).toBe(true);
    expect(JSON.parse(readFileSync(file, "utf8")).dispatch_url).toBe(dispatchB.url);

    mode = "failure";
    const aFailed = await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now });
    expect(aFailed.source).toBe("failure");
    expect(aFailed.text).not.toContain("newest words");

    const freshSession = newSession();
    mkdirSync(join(root, "sessions", freshSession), { recursive: true });
    writeFileSync(cacheFile(root, freshSession), readFileSync(file, "utf8"));
    const bResult = await readSessionAnswers({
      session: freshSession,
      dispatch: dispatchB,
      env,
      fetchImpl,
      now,
    });
    expect(bResult.source).toBe("cache");
    expect(bResult.text).toContain("newest words");
  });

  test("omission without a prior list has no stale data on a subsequent failure", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let respond: () => Response = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    const omitted = await readSessionAnswers(options);
    expect(omitted.source).toBe("omitted");
    expect(existsSync(cacheFile(root, session))).toBe(false);

    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const failed = await readSessionAnswers(options);
    expect(failed.source).toBe("failure");
  });

  test("an omission for one session does not affect another session's cache", async () => {
    const root = stateDir();
    const sessionA = newSession();
    const sessionB = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    let respond: () => Response = () => listed(recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const baseOptions = { dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers({ ...baseOptions, session: sessionA });
    await readSessionAnswers({ ...baseOptions, session: sessionB });
    expect(existsSync(cacheFile(root, sessionA))).toBe(true);
    expect(existsSync(cacheFile(root, sessionB))).toBe(true);

    respond = () =>
      Response.json(
        { session_id: sessionA, since: "2026-10-24T11:30:00Z" },
        {
          headers: {
            [DISPATCH_AS_OF_HEADER]: later,
            [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
          },
        }
      );
    await readSessionAnswers({ ...baseOptions, session: sessionA });

    expect(readFileSync(cacheFile(root, sessionA), "utf8")).toBe("{}");
    expect(existsSync(cacheFile(root, sessionB))).toBe(true);

    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const bResult = await readSessionAnswers({ ...baseOptions, session: sessionB });
    expect(bResult.source).toBe("cache");
    expect(bResult.text).toContain("newest words");
  });

  test("invalidation succeeds when the directory is read-only but the file is writable", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    const omissionResponse = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const failureResponse = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    let respond: () => Response = () => listed(recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    expect(existsSync(file)).toBe(true);
    const savedCache = readFileSync(file, "utf8");
    expect(JSON.parse(savedCache).dispatch_url).toBe(dispatch.url);

    const sessionDir = join(root, "sessions", session);
    chmodSync(sessionDir, 0o500);
    try {
      respond = omissionResponse;
      const omitted = await readSessionAnswers(options);
      expect(omitted.source).toBe("omitted");
      expect(readFileSync(file, "utf8")).toBe("{}");

      respond = failureResponse;
      const failed = await readSessionAnswers(options);
      expect(failed.source).toBe("failure");
      expect(failed.text).not.toContain("newest words");

      const control = newSession();
      mkdirSync(join(root, "sessions", control), { recursive: true });
      writeFileSync(cacheFile(root, control), readFileSync(file, "utf8"));
      const fromDisk = await readSessionAnswers({ ...options, session: control });
      expect(fromDisk.source).toBe("failure");
    } finally {
      chmodSync(sessionDir, 0o700);
    }
  });

  test("an omission of an unrelated field leaves the list available", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    let respond: () => Response = () => listed(recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    expect(existsSync(file)).toBe(true);

    respond = () =>
      Response.json(
        { session_id: session, since: "2026-10-24T11:30:00Z", items: recent, total: recent.length },
        {
          headers: {
            [DISPATCH_AS_OF_HEADER]: later,
            [DISPATCH_AS_OF_ABSENT_HEADER]: "/items/0/ask/question",
          },
        }
      );
    const withField = await readSessionAnswers(options);
    expect(withField.source).toBe("fresh");
    expect(existsSync(file)).toBe(true);

    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const failed = await readSessionAnswers(options);
    expect(failed.source).toBe("cache");
    expect(failed.text).toContain("newest words");
  });

  test("a fresh omission learns its cut in two requests, and the next read asks at it in one", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let respond = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };
    const sinces = () => calls.map((call) => call.url.searchParams.get("since"));
    const omitted: SessionAnswersRead = {
      text: `${SESSION_ANSWERS_MARKER}\n\nThe list was left out at ${later}. Do not use an earlier list as the answer at this cut.`,
      source: "omitted",
    };

    expect(await readSessionAnswers(options)).toEqual(omitted);
    expect(sinces()).toEqual([SINCE, null]);

    expect(await readSessionAnswers(options)).toEqual(omitted);
    expect(sinces()).toEqual([SINCE, null, null]);
    expect(existsSync(cacheFile(root, session))).toBe(false);

    respond = () => listed(recent);
    expect((await readSessionAnswers(options)).source).toBe("fresh");
    expect(sinces()).toEqual([SINCE, null, null, null, SINCE]);
    await readSessionAnswers(options);
    expect(sinces()).toEqual([SINCE, null, null, null, SINCE, SINCE]);
  });

  test("an answers.json that names no cut still renders, its left-out question as left out by Dispatch", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    mkdirSync(join(root, "sessions", session), { recursive: true });
    writeFileSync(
      cacheFile(root, session),
      JSON.stringify({
        dispatch_url: dispatch.url,
        read_at: hoursAgo(0.5),
        total: 1,
        items: [unworded],
      })
    );
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => json({ code: "INTERNAL", error: "database is down" }, 500),
    });
    const read = await readSessionAnswers({
      session,
      dispatch,
      env: envAt(root),
      fetchImpl,
      now: () => NOW,
    });
    expect(read.source).toBe("cache");
    expect(read.text).toContain("Question: left out by Dispatch");
  });

  test("a cut 10 days before the host's clock: the read counts its 72 hours back from the cut, and the next read asks for them at once", async () => {
    const hour = 3_600_000;
    const cutAt = Date.now() - 240 * hour;
    const cut = `${new Date(cutAt).toISOString().slice(0, -1)}000Z`;
    const cutSince = new Date(cutAt - 72 * hour).toISOString();
    const written = message(
      "m-before-cut",
      new Date(cutAt - 5 * hour).toISOString(),
      "Hold the release until the audit closes."
    );
    const older = message(
      "m-past-window",
      new Date(cutAt - 100 * hour).toISOString(),
      "Words from before the window."
    );
    const session = newSession();
    const sinces: (string | null)[] = [];
    const { fetchImpl } = fakeDispatchFetch({
      handler: (call) => {
        const asked = call.url.searchParams.get("since");
        sinces.push(asked);
        const since = asked === null ? cutAt - 72 * hour : Date.parse(asked);
        if (since < cutAt - 7 * 24 * hour) {
          return json(
            { code: "INVALID_QUERY", error: "since must be no more than 7 days before the cut" },
            400
          );
        }
        const items = [written, older].filter(
          (item) => Date.parse(item.at) >= since && Date.parse(item.at) <= cutAt
        );
        const body = { session_id: session, since: asked, total: items.length, items };
        return new Response(JSON.stringify(body), {
          status: 200,
          headers: { "Content-Type": "application/json", [DISPATCH_AS_OF_HEADER]: cut },
        });
      },
    });
    const options = { session, dispatch: dispatchAt(), env: envAt(stateDir()), fetchImpl };
    const atCut: SessionAnswersRead = {
      text: renderSessionAnswers([written], { now: cutAt, asOf: cut }).text,
      source: "fresh",
      readAt: expect.any(String),
      words: sessionAnswersWords([written]),
      since: cutSince,
    };

    const first = await readSessionAnswers(options);
    expect(first).toEqual(atCut);
    expect(first.text).toContain(written.text);
    expect(sinces).toHaveLength(2);
    expect(Date.parse(sinces[0] ?? "")).toBeGreaterThan(cutAt);
    expect(sinces[1]).toBeNull();

    const second = await readSessionAnswers(options);
    expect(second).toEqual(atCut);
    expect(sinces.slice(2)).toEqual([null]);
  });

  test("a kept cut that is not the token's: a later cut is read in one request, the present in two", async () => {
    const hour = 3_600_000;
    const now = Date.now();
    const firstCutAt = now - 240 * hour;
    const laterCutAt = firstCutAt + 120 * hour;
    const named = (at: number) => `${new Date(at).toISOString().slice(0, -1)}000Z`;
    const atFirst = message(
      "m-first",
      new Date(firstCutAt - 5 * hour).toISOString(),
      "Words then."
    );
    const atLater = message(
      "m-later",
      new Date(laterCutAt - 5 * hour).toISOString(),
      "Words later."
    );
    const recent = message("m-recent", new Date(now - hour).toISOString(), "Words now.");
    const session = newSession();
    const sinces: (string | null)[] = [];
    let tokenCut: number | undefined = firstCutAt;
    const { fetchImpl } = fakeDispatchFetch({
      handler: (call) => {
        const asked = call.url.searchParams.get("since");
        sinces.push(asked);
        const end = tokenCut ?? Date.now();
        const since = asked === null ? end - 72 * hour : Date.parse(asked);
        if (since < end - 7 * 24 * hour) {
          return json({ code: "INVALID_QUERY", error: "since is more than 7 days back" }, 400);
        }
        const items = [atFirst, atLater, recent].filter(
          (item) => Date.parse(item.at) >= since && Date.parse(item.at) <= end
        );
        const body = { session_id: session, since: asked, total: items.length, items };
        return new Response(JSON.stringify(body), {
          status: 200,
          headers: {
            "Content-Type": "application/json",
            ...(tokenCut === undefined ? {} : { [DISPATCH_AS_OF_HEADER]: named(tokenCut) }),
          },
        });
      },
    });
    const options = { session, dispatch: dispatchAt(), env: envAt(stateDir()), fetchImpl };

    const first = await readSessionAnswers(options);
    expect(first.text).toContain(atFirst.text);

    tokenCut = laterCutAt;
    sinces.length = 0;
    const later = await readSessionAnswers(options);
    expect(later.source).toBe("fresh");
    expect(later.text).toContain(atLater.text);
    expect(later.text).not.toContain(atFirst.text);
    expect(later.since).toBe(new Date(laterCutAt - 72 * hour).toISOString());
    expect(sinces).toEqual([null]);

    tokenCut = undefined;
    sinces.length = 0;
    const present = await readSessionAnswers(options);
    expect(present.source).toBe("fresh");
    expect(present.text).toContain(recent.text);
    expect(present.text).not.toContain(atLater.text);
    expect(sinces).toHaveLength(2);
    expect(sinces[0]).toBeNull();
    expect(Date.parse(sinces[1] ?? "")).toBeGreaterThan(laterCutAt);

    sinces.length = 0;
    const again = await readSessionAnswers(options);
    expect(again.text).toContain(recent.text);
    expect(sinces).toHaveLength(1);
    expect(sinces[0]).not.toBeNull();
  });
});
