import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { sessionDirectory } from "../dispatch-session-directory";
import {
  hasFinalCommandOutcome,
  NO_ANSWERS_ROUTE_REASON,
  type RenderSessionAnswersOptions,
  readSessionAnswers,
  recoverSessionAnswersSnapshot,
  renderSessionAnswerItem,
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
  sessionAnswerHeld,
  sessionAnswersAfterTakes,
  sessionAnswersFailureLine,
  sessionAnswersReadLineFailure,
  sessionAnswersWindow,
  sessionAnswersWords,
  sessionAnswerTaken,
} from "../session-answers";

const NOW = Date.parse("2026-10-27T12:00:00.000Z");
const hoursAgo = (hours: number) => new Date(NOW - hours * 3_600_000).toISOString();
const NONE: ReadonlySet<string> = new Set();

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

function targeted(item: SessionAnswer): SessionAnswer {
  return { ...item, targeted: true };
}

const leftOut = (count: number) =>
  `${count} older ${count === 1 ? "item" : "items"} left out to stay under 8,000 characters: run \`dispatch answers\` to read every one in full.`;

function readOf(
  items: readonly SessionAnswer[],
  options: RenderSessionAnswersOptions & { readonly now: number } = { now: NOW },
  reason?: string
) {
  const rendered = renderSessionAnswers(items, options);
  return {
    text: rendered.text,
    ...sessionAnswersWindow(items, options.now),
    ...(reason === undefined ? {} : { reason }),
    snapshot: { items, options, shown: rendered.shown },
  };
}

function listText(items: readonly SessionAnswer[], options: RenderSessionAnswersOptions): string {
  const { text } = renderSessionAnswers(items, options);
  if (text === undefined) throw new Error("the fixture must render a list");
  return text;
}

const waiting = targeted(message("m-waiting", hoursAgo(1), "Also check the docs."));
const taken = targeted(message("m-taken", hoursAgo(2), "Keep the old name."));
const sameId: SessionAnswer = {
  kind: "comment",
  relation: "commented_on_a_document",
  id: waiting.id,
  at: hoursAgo(3),
  author: { kind: "user", id: "ben@example.com" },
  text: "Step 3 needs the staging URL.",
  owner: { document: { project: "CORE", slug: "runbook", name: "Runbook" } },
  ref: `dispatch://CORE/artifact/runbook/comment/${waiting.id}`,
  href: `/projects/CORE/artifacts/runbook#comment-${waiting.id}`,
};
const sameWords: SessionAnswer = {
  ...message("m-on-issue", hoursAgo(4), waiting.text),
  ref: "dispatch://CORE-1/message/m-on-issue",
};

describe("sessionAnswersAfterTakes", () => {
  test("an item with no `targeted: true` goes on as read, the same object, whatever the takes", () => {
    const read = readOf([
      message("m-1", hoursAgo(1), "One."),
      { ...message("m-2", hoursAgo(2), "Two."), targeted: false },
      sameId,
    ]);
    expect(sessionAnswersAfterTakes(read, NONE, new Set(["m-1", "m-2"]))).toBe(read);
    const unstructured = { text: sessionAnswersFailureLine("read timed out") };
    expect(sessionAnswersAfterTakes(unstructured, NONE)).toBe(unstructured);
  });

  // If this test fails because it is brittle, delete it.
  test("a printed targeted message the session has not taken, or that the request carries as new input, leaves the list; every other item prints as read", () => {
    const read = readOf([waiting, taken, sameId, sameWords]);

    const untaken = sessionAnswersAfterTakes(read, new Set([taken.id]));
    expect(untaken.text).toBe(renderSessionAnswers([taken, sameId, sameWords], { now: NOW }).text);
    expect(untaken.words).toEqual(sessionAnswersWords([taken, sameId, sameWords]));
    expect(untaken.since).toBe(read.since);
    expect(untaken.snapshot?.shown).toEqual([
      { kind: "message", id: taken.id },
      { kind: "comment", id: sameId.id },
      { kind: "message", id: sameWords.id },
    ]);

    const both = new Set([waiting.id, taken.id]);
    expect(sessionAnswersAfterTakes(read, both, new Set([taken.id])).text).toBe(
      renderSessionAnswers([waiting, sameId, sameWords], { now: NOW }).text
    );
    expect(sessionAnswersAfterTakes(read, both)).toBe(read);
  });

  // A person's direct post is a comment the session's own delivery reached, listed targeted as a
  // direct message is; a base Dispatch lists the same post as a targeted message.
  test("a printed targeted comment the session has not taken leaves the list as a targeted message does; an untargeted item under its id stays", () => {
    const post = targeted({
      ...message("c-direct", hoursAgo(1), "Ship the fix."),
      kind: "comment",
    });
    const underItsId = message(post.id, hoursAgo(3), "An untargeted message under the post's id.");
    const read = readOf([post, taken, underItsId]);

    const untaken = sessionAnswersAfterTakes(read, new Set([taken.id]));
    expect(untaken.text).toBe(renderSessionAnswers([taken, underItsId], { now: NOW }).text);
    expect(untaken.snapshot?.shown).toEqual([
      { kind: "message", id: taken.id },
      { kind: "message", id: underItsId.id },
    ]);
    expect(sessionAnswersAfterTakes(read, new Set([post.id, taken.id]))).toBe(read);
  });

  // A base process lists an issue post that mentions the session, and a moved post's comment twin,
  // with no targeted mark: the caller's record of the deliveries it received marks it instead.
  const mention: SessionAnswer = {
    kind: "comment",
    relation: "mentioned_you",
    id: "c-mention",
    at: hoursAgo(1),
    author: { kind: "user", id: "ana@example.com" },
    text: "Take a look at the flaky test.",
    owner: { issue: { key: "CORE-7", title: "Flaky test" } },
    ref: "dispatch://CORE-7/comment/c-mention",
    href: "/issues/CORE-7#comment-c-mention",
  };

  test("an unmarked item whose delivery the caller received is held while untaken and dropped once taken", () => {
    const read = readOf([mention, taken]);
    const received = new Set([mention.id]);

    const untaken = sessionAnswersAfterTakes(read, new Set([taken.id]), undefined, received);
    expect(untaken.text).toBe(renderSessionAnswers([taken], { now: NOW }).text);
    expect(untaken.snapshot?.shown).toEqual([{ kind: "message", id: taken.id }]);

    const both = new Set([mention.id, taken.id]);
    expect(sessionAnswersAfterTakes(read, both, new Set([mention.id]), received).text).toBe(
      renderSessionAnswers([taken], { now: NOW }).text
    );
    expect(sessionAnswersAfterTakes(read, both, undefined, received)).toBe(read);
  });

  test("an unmarked item not received shows", () => {
    const read = readOf([mention, taken]);
    expect(sessionAnswersAfterTakes(read, new Set([taken.id]))).toBe(read);
    expect(sessionAnswersAfterTakes(read, new Set([taken.id]), undefined, new Set(["other"]))).toBe(
      read
    );
  });

  // While a base process is live, a moved post reaches the session as the base's message frame,
  // and the base lists the post twice: its message, targeted, and its comment twin, unmarked.
  test("an unmarked comment item whose message frame was received is held, then dropped on its take and on Stop", () => {
    const sent = targeted(message("m-moved", hoursAgo(1), "Rebase onto main."));
    const twin: SessionAnswer = {
      ...mention,
      id: sent.id,
      at: hoursAgo(1.5),
      text: sent.text,
      ref: `dispatch://CORE-7/comment/${sent.id}`,
      href: `/issues/CORE-7#comment-${sent.id}`,
    };
    const read = readOf([sent, twin, taken]);
    const frameReceived = new Set([sent.id]);
    const onlyTaken = renderSessionAnswers([taken], { now: NOW }).text;

    // A Stop that withdraws the frame before its take leaves no take, so the item stays out.
    expect(sessionAnswersAfterTakes(read, new Set([taken.id]), undefined, frameReceived).text).toBe(
      onlyTaken
    );
    const both = new Set([sent.id, taken.id]);
    expect(sessionAnswersAfterTakes(read, both, new Set([sent.id]), frameReceived).text).toBe(
      onlyTaken
    );
    expect(sessionAnswersAfterTakes(read, both, undefined, frameReceived)).toBe(read);
  });

  test("a command whose outcome is `ran`, `refused` or `not_sent` is taken with no record; `not_known` needs the session's take", () => {
    const command = (id: string, outcome: NonNullable<SessionAnswer["command_outcome"]>) => ({
      ...targeted(message(id, hoursAgo(1), `/model ${id}`)),
      command_outcome: outcome,
    });
    for (const outcome of ["ran", "refused", "not_sent"] as const) {
      expect(hasFinalCommandOutcome(command(outcome, outcome))).toBe(true);
      expect(sessionAnswerTaken(command(outcome, outcome), NONE)).toBe(true);
    }
    const unknown = command("unknown", "not_known");
    expect(hasFinalCommandOutcome(unknown)).toBe(false);
    expect(hasFinalCommandOutcome(waiting)).toBe(false);
    expect(sessionAnswerTaken(unknown, NONE)).toBe(false);
    expect(sessionAnswerTaken(unknown, new Set([unknown.id]))).toBe(true);
    expect(sessionAnswerTaken(waiting, NONE)).toBe(false);
    expect(sessionAnswerHeld(unknown, { taken: NONE })).toBe(true);
    expect(sessionAnswerHeld(unknown, { taken: new Set([unknown.id]) })).toBe(false);
    const ended = command("ended", "ran");
    expect(sessionAnswerHeld(ended, { taken: NONE })).toBe(false);
    expect(sessionAnswerHeld(ended, { taken: NONE, newInput: new Set([ended.id]) })).toBe(true);

    const ran = command("ran", "ran");
    const read = readOf([ran, unknown]);
    expect(sessionAnswersAfterTakes(read, NONE).text).toBe(
      renderSessionAnswers([ran], { now: NOW }).text
    );
    expect(sessionAnswersAfterTakes(read, new Set([unknown.id]), new Set([ran.id])).text).toBe(
      renderSessionAnswers([unknown], { now: NOW }).text
    );
  });

  // If this test fails because it is brittle, delete it.
  test("the list keeps its cut: no item the cap left out takes a removed item's place, and the left-out line counts the same items", () => {
    const first = targeted(message("m-first", hoursAgo(1), "a".repeat(3_000)));
    const second = message("m-second", hoursAgo(2), "b".repeat(3_000));
    const capped = message("m-capped", hoursAgo(3), "c".repeat(3_000));
    const read = readOf([first, second, capped], { now: NOW, total: 5 });
    expect(read.snapshot.shown.map(({ id }) => id)).toEqual([first.id, second.id]);

    const after = sessionAnswersAfterTakes(read, NONE);
    expect(after.text).toBe(
      [SESSION_ANSWERS_MARKER, renderSessionAnswerItem(second), leftOut(3)].join("\n\n")
    );
    expect(after.text).not.toContain(capped.text);
    expect(renderSessionAnswers([second, capped], { now: NOW, total: 4 }).text).toContain(
      capped.text
    );
    expect(after.words).toEqual(sessionAnswersWords([second, capped]));
    expect(after.snapshot?.options.total).toBe(4);
    expect(sessionAnswersAfterTakes(after, NONE)).toBe(after);
  });

  test("a targeted message the cap never printed is not taken out: the list keeps its bytes", () => {
    const big = message("m-big", hoursAgo(1), "d".repeat(7_000));
    const unprinted = targeted(message("m-unprinted", hoursAgo(2), "e".repeat(2_000)));
    const read = readOf([big, unprinted]);
    expect(read.snapshot.shown.map(({ id }) => id)).toEqual([big.id]);
    expect(sessionAnswersAfterTakes(read, NONE)).toBe(read);
  });

  // If this test fails because it is brittle, delete it.
  test("a cached list read at a cut keeps its read line, its cut and its window", () => {
    const cut = "2026-10-27T11:59:00.000000Z";
    const reason = "Dispatch did not answer within 800 ms";
    const unworded = {
      kind: "answer",
      relation: "answered_your_ask",
      id: "ask-1",
      at: hoursAgo(2),
      author: { kind: "user", id: "ana@example.com" },
      text: "Use JSON lines.",
      selected: ["JSON"],
      ask: { id: "ask-1" },
      owner: null,
      ref: "dispatch://CORE-7/ask/ask-1",
      href: "/issues/CORE-7/asks/ask-1",
    } as unknown as SessionAnswer;
    const expired = message("m-old", hoursAgo(80), "Old.");
    const options = { now: NOW, asOf: cut, cached: { readAt: hoursAgo(0.5), reason } };
    const read = readOf([waiting, unworded, expired], options, reason);

    const after = sessionAnswersAfterTakes(read, NONE);
    expect(after.text).toBe(renderSessionAnswers([unworded, expired], options).text);
    expect(after.text).toContain(`As read at ${options.cached.readAt}`);
    expect(after.text).toContain(`Question: left out at ${cut}`);
    expect(after.since).toBe(read.since);
    expect(after.words).toEqual(sessionAnswersWords([unworded]));
    expect(after.reason).toBe(reason);
  });

  // If this test fails because it is brittle, delete it.
  test("with nothing left to print, a read gives no text, a failed read its failure line, and one with no answers route nothing", () => {
    const after = sessionAnswersAfterTakes(readOf([waiting]), NONE);
    expect(after.text).toBeUndefined();
    expect(after.words).toEqual([]);

    const cached = { readAt: hoursAgo(0.5), reason: "read timed out" };
    expect(
      sessionAnswersAfterTakes(readOf([waiting], { now: NOW, cached }, "read timed out"), NONE).text
    ).toBe(sessionAnswersFailureLine("read timed out"));
    expect(
      sessionAnswersAfterTakes(
        readOf([waiting], { now: NOW, withoutCommand: true }, NO_ANSWERS_ROUTE_REASON),
        NONE
      ).text
    ).toBeUndefined();
  });
});

describe("recoverSessionAnswersSnapshot", () => {
  const directories = temporaryDirectories("answers-take-recovery");

  // If this test fails because it is brittle, delete it.
  test("a same-session/URL cache must reproduce the whole legacy list, including its cached header and cap line", () => {
    const env = { XDG_STATE_HOME: directories() };
    const session = "ses_legacy";
    const url = "https://dispatch.example";
    const directory = sessionDirectory(env, session);
    mkdirSync(directory, { recursive: true });
    const items = [waiting, taken, sameId];
    const reason = "Dispatch did not answer within 800 ms";
    const readAt = new Date(NOW - 60_000).toISOString();
    writeFileSync(
      join(directory, "answers.json"),
      JSON.stringify({ dispatch_url: url, read_at: readAt, total: 8, items })
    );
    const options = { session, url, env, reason, now: () => NOW };
    const legacy = renderSessionAnswers(items, {
      now: NOW,
      total: 8,
      cached: { readAt, reason },
    }).text;
    if (legacy === undefined) throw new Error("the fixture must render a list");
    const snapshot = recoverSessionAnswersSnapshot(legacy, options);
    expect(snapshot?.items).toEqual(items);
    expect(sessionAnswersAfterTakes({ text: legacy, snapshot }, new Set([taken.id])).text).toBe(
      [
        `${SESSION_ANSWERS_MARKER}\nAs read at ${readAt}; this read failed: ${reason}.`,
        renderSessionAnswerItem(taken),
        renderSessionAnswerItem(sameId),
        leftOut(5),
      ].join("\n\n")
    );
    expect(recoverSessionAnswersSnapshot(`${legacy}\nExtra text.`, options)).toBeUndefined();
    expect(
      recoverSessionAnswersSnapshot(legacy.replace(leftOut(5), leftOut(6)), options)
    ).toBeUndefined();
    expect(
      recoverSessionAnswersSnapshot(legacy, { ...options, url: "https://other.example" })
    ).toBeUndefined();
    expect(
      recoverSessionAnswersSnapshot(legacy, { ...options, session: "ses_other" })
    ).toBeUndefined();
    expect(
      recoverSessionAnswersSnapshot(legacy, { ...options, reason: undefined })
    ).toBeUndefined();
    const written = sessionAnswersReadLineFailure(legacy);
    expect(written).toBe(`${reason}.`);
    expect(recoverSessionAnswersSnapshot(legacy, { ...options, reason: written })?.items).toEqual(
      items
    );
    expect(sessionAnswersReadLineFailure(listText(items, { now: NOW }))).toBeUndefined();
    expect(sessionAnswersReadLineFailure(sessionAnswersFailureLine(reason))).toBeUndefined();
  });

  test("a fixed old cut recovers using that cut, not the wall clock; a mismatched or absent cache proves nothing", () => {
    const env = { XDG_STATE_HOME: directories() };
    const session = "ses_cut";
    const url = "https://dispatch.example";
    const directory = sessionDirectory(env, session);
    mkdirSync(directory, { recursive: true });
    const items = [waiting, sameWords];
    const cut = new Date(NOW).toISOString();
    const legacy = renderSessionAnswers(items, { now: NOW, total: 2, asOf: cut }).text;
    if (legacy === undefined) throw new Error("the fixture must render a list");
    const options = { session, url, env, now: () => NOW + 100 * 3_600_000 };
    expect(recoverSessionAnswersSnapshot(legacy, options)).toBeUndefined();
    writeFileSync(
      join(directory, "answers.json"),
      JSON.stringify({
        dispatch_url: url,
        read_at: cut,
        total: 2,
        items,
        as_of: cut,
      })
    );
    const snapshot = recoverSessionAnswersSnapshot(legacy, options);
    expect(snapshot?.options.now).toBe(NOW);
    expect(sessionAnswersAfterTakes({ text: legacy, snapshot }, NONE).text).toBe(
      listText([sameWords], { now: NOW, asOf: cut })
    );
    writeFileSync(join(directory, "answers.json"), "{broken");
    expect(recoverSessionAnswersSnapshot(legacy, options)).toBeUndefined();
  });

  test("a completed raw read is recovered from shared process state without another request or a usable disk cache", async () => {
    const env = { DISPATCH_STATE_DIR: directories() };
    const session = `ses_memory_${crypto.randomUUID()}`;
    const url = "https://memory-dispatch.example";
    const items = [waiting, sameId];
    const { paths, fetchImpl } = fakeDispatchFetch({
      handler: () =>
        new Response(JSON.stringify({ session_id: session, total: 2, items }), {
          headers: { "Content-Type": "application/json" },
        }),
    });
    const read = await readSessionAnswers({
      session,
      dispatch: { enabled: true, url, credential: bearerCredential(fixtureSecret("dsp")) },
      env,
      fetchImpl,
      now: () => NOW,
    });
    if (read.text === undefined) throw new Error("the fixture must render a list");
    writeFileSync(join(sessionDirectory(env, session), "answers.json"), "{broken");
    const snapshot = recoverSessionAnswersSnapshot(read.text, {
      session,
      url,
      env,
      now: () => NOW,
    });
    expect(snapshot?.items).toEqual(items);
    expect(sessionAnswersAfterTakes({ text: read.text, snapshot }, NONE).text).toBe(
      listText([sameId], { now: NOW })
    );
    expect(paths).toHaveLength(1);
  });
});
