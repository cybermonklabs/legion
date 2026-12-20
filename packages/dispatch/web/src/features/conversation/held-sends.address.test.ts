import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { type MutationKey, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { type HeldSend, type HeldSends, heldSends, useHeldSendsTo } from "./held-sends";
import { agentKey, agentSend, heldOf, request, verdict } from "./held-sends-fixture";
import { requestFor, SendMovedError, type SentRequest } from "./send-request";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// The held-send store's rows about the address a refused or stopped send's draft lives at: its
// Retry goes there alone, and the reader's own move takes it along (`HeldSends.carry`,
// `HeldSends.carryInto`). The store's other rows are in `held-sends.test.ts`.

/** A comment on a project document, Send's own. */
const documentSend: SentRequest = {
  ...request,
  owner: { artifactId: "artifact-1", kind: "artifact", project: "CORE" },
  sendKey: "send-document",
};

/** A reply to comment `id` on CORE-1, Send's own. */
function replySend(id: string): SentRequest {
  return {
    ...request,
    replyTo: { actor: { id: "bob", kind: "user" }, excerpt: "Earlier", id, parentKind: "comment" },
    sendKey: `send-reply-${id}`,
  };
}

/** Every write a composer's send makes, by the address it reaches: the first is refused with
 *  Dispatch's verdict, and every later one lands. */
function watchAddresses(): { reached: string[]; restore: () => void } {
  const reached: string[] = [];
  const reach = async (where: string, reply: string | null | undefined): Promise<never> => {
    reached.push(reply === null || reply === undefined ? where : `${where}, reply to ${reply}`);
    if (reached.length === 1) throw verdict;
    return {} as never;
  };
  const spies = [
    spyOn(api, "createAgentMessage").mockImplementation((session, input) =>
      reach(`session ${session}`, input.in_reply_to)
    ),
    spyOn(api, "createComment").mockImplementation((issue, input) =>
      reach(`issue ${issue}`, input.reply_to)
    ),
    spyOn(api, "createArtifactComment").mockImplementation((artifact, input) =>
      reach(`document ${artifact}`, input.reply_to)
    ),
  ];
  return {
    reached,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
  };
}

/** A composer's Send or Retry over the refusal it holds under `name`, as `MentionComposer` makes
 *  one (`useComposerSend`'s `send`): the request `requestFor` builds from what the composer shows
 *  now, handed to the store. Says whether the store took it. */
function pressOver(
  store: HeldSends,
  name: MutationKey,
  shown: Omit<SentRequest, "sendKey">
): boolean {
  const held = store.get(name);
  return store.send(
    name,
    requestFor(held?.request, held?.status === "refused" ? held.refusal : undefined, shown)
  );
}

/** `sent` as a composer shows it, without the key its Send minted, with `change` over it. */
function shownAs(
  sent: SentRequest,
  change: Partial<Omit<SentRequest, "sendKey">> = {}
): Omit<SentRequest, "sendKey"> {
  const { sendKey: _key, ...shown } = sent;
  return { ...shown, ...change };
}

/** Refuses `sent` under a composer's name, then presses that composer's Retry twice: once while
 *  its host has moved it to `elsewhere`, another address than the one `sent` was written for,
 *  with nothing carried there (`HeldSends.carry`), and once back on that address, with `draft` in
 *  the field both times. Answers every address a write reached. */
async function retriedFrom(
  sent: SentRequest,
  elsewhere: Partial<Omit<SentRequest, "sendKey">>,
  draft: SentRequest["draft"] = sent.draft
): Promise<{ away: boolean; reached: string[] }> {
  const watched = watchAddresses();
  const { held } = heldOf();
  const name: MutationKey = ["composer", sent.sendKey];
  try {
    held.send(name, sent);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    const away = pressOver(held, name, shownAs(sent, { ...elsewhere, draft }));
    await settle();
    // Whatever the store made of that press, the composer is back on the send's own address.
    if (held.get(name)?.status === "refused") pressOver(held, name, shownAs(sent, { draft }));
    await waitFor(() => expect(held.get(name)).toBeUndefined());
    return { away, reached: watched.reached };
  } finally {
    watched.restore();
  }
}

// A Retry belongs to the address its refused send's draft lives at. From a composer its host has
// moved to another one - another row, a Reply on a message - it is refused, and nothing goes; back
// on that address, it goes there.
test("a refused message to a session is retried to that session alone", async () => {
  const { away, reached } = await retriedFrom(agentSend, {
    owner: { issueKey: "CORE-1", kind: "issue" },
  });
  expect(reached).toEqual(["session planner-session", "session planner-session"]);
  expect(away).toBe(false);
});

// The same of a comment on an issue, from a composer its host moved onto the session.
test("a refused comment on an issue is retried to that issue alone", async () => {
  const { away, reached } = await retriedFrom(request, {
    owner: { kind: "session", sessionId: "planner-session" },
  });
  expect(reached).toEqual(["issue CORE-1", "issue CORE-1"]);
  expect(away).toBe(false);
});

// The same of a comment on a document, from a composer drawn for another document.
test("a refused comment on a document is retried to that document alone", async () => {
  const { away, reached } = await retriedFrom(documentSend, {
    owner: { artifactId: "artifact-2", kind: "artifact", project: "CORE" },
  });
  expect(reached).toEqual(["document artifact-1", "document artifact-1"]);
  expect(away).toBe(false);
});

// An edited draft is still the one written for that address: a press from a composer its host
// moved off the reply is refused, and back on the reply it sends the edited words there.
test("an edited reply refused once is retried as a reply to the same comment alone", async () => {
  const edited = { body: "Held, and then some", replacement: "" };
  const { away, reached } = await retriedFrom(replySend("comment-1"), { replyTo: null }, edited);
  expect(reached).toEqual(["issue CORE-1, reply to comment-1", "issue CORE-1, reply to comment-1"]);
  expect(away).toBe(false);
});

// A refusal goes with the reader's own move of its composer (`carry`), from the address its draft
// lives at alone: a move from another address - one its host had moved the composer to - leaves
// it where it is. The press from where the reader took the draft is its Retry, a new write under
// a key of its own, and a press from the address it left - the host moving the composer back
// there - is refused, since the draft lives elsewhere now.
test("a refused reply the reader carries off its comment goes from where they took it", async () => {
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(verdict)
    .mockResolvedValue({} as never);
  const { held } = heldOf();
  const sent = replySend("comment-1");
  const name: MutationKey = ["composer", sent.sendKey];
  try {
    held.send(name, sent);
    await waitFor(() => expect(held.get(name)?.status).toBe("refused"));
    held.carry(name, replySend("comment-2"), { owner: sent.owner, replyTo: null });
    expect(held.get(name)?.request).toEqual(sent);
    held.carry(name, sent, { owner: sent.owner, replyTo: null });

    expect(pressOver(held, name, shownAs(sent))).toBe(false);
    expect(pressOver(held, name, shownAs(sent, { replyTo: null }))).toBe(true);
    await waitFor(() => expect(held.get(name)).toBeUndefined());
    expect(createComment.mock.calls.map(([issue, input]) => [issue, input])).toEqual([
      ["CORE-1", { body: "Held", reply_to: "comment-1" }],
      ["CORE-1", { body: "Held" }],
    ]);
    const [first, carried] = createComment.mock.calls.map(([, , bounds]) => bounds.key);
    expect(carried).not.toBe(first);
  } finally {
    createComment.mockRestore();
  }
});

// The send's queue target stays where its press put it. Its current request, including a
// refusal the reader carries from an issue to a session, decides which session reads it.
test("a refused send carried from an issue to a session shows in that session's held sends, also after a reload", async () => {
  const client = signedInClient();
  const writes = writesOf(client);
  const held = heldSends(client);
  const sent = { ...request, sendKey: "send-carried-to-session" };
  const owner = { kind: "session", sessionId: "planner-session" } as const;
  const createComment = spyOn(api, "createComment").mockRejectedValue(verdict);
  const live = renderHook(() => useHeldSendsTo(owner.sessionId), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  let kept: Record<string, unknown>;
  try {
    await act(async () => {
      expect(held.send(agentKey, sent)).toBe(true);
      await settle();
    });
    expect(held.get(agentKey)?.status).toBe("refused");
    expect(live.result.current).toEqual([]);
    act(() => held.carry(agentKey, sent, { owner, replyTo: null }));
    const carried = held.get(agentKey);
    if (carried === undefined) throw new Error("expected the carried send to stay held");
    expect(live.result.current).toEqual([carried]);
    expect(live.result.current).toMatchObject([
      { draft: { draft: sent.draft }, request: { owner }, status: "refused" },
    ]);
    expect(writes.rows()[0]?.target).toBeUndefined();
    kept = keptWriteOf(sent.sendKey);
  } finally {
    live.unmount();
    writes.clear();
    client.clear();
    createComment.mockRestore();
  }

  const reloaded = reloadWith(sent.sendKey, kept);
  const after = renderHook(() => useHeldSendsTo(owner.sessionId), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: reloaded.client }, children),
  });
  try {
    expect(after.result.current).toMatchObject([
      { draft: { draft: sent.draft }, request: { owner }, restored: true, status: "refused" },
    ]);
    expect(after.result.current).toHaveLength(1);
    expect(reloaded.writes.rows()[0]?.target).toBeUndefined();
  } finally {
    after.unmount();
    reloaded.writes.clear();
    reloaded.client.clear();
  }
});

/** What a stopped direct message says once the reader has carried its draft elsewhere: what it
 *  was where it went, a message, and no kind for what a send from here makes - on CORE-1, the
 *  draft goes as a comment. */
const STOPPED_AS_DIRECT_MESSAGE =
  "Dispatch has not confirmed this message, sent as a direct message: it may have been delivered there. " +
  "Sending from here is a new write. Your text may appear twice.";

// A send the reader stopped may have been delivered where it went, so its key is used only there.
// Carried by the reader's own move to another address - here, from the session to CORE-1, where
// the draft goes as a comment - it goes on under a key nothing has gone out under, its refusal
// says the first, a message, may have been delivered, and a reload keeps all of it; carried back,
// it is the stopped send again, under its own key and in its own words.
test("a stopped send carried away goes on under a new key, and carried back is its own again", async () => {
  const tab = keptTab();
  await onFakeClock(async () => {
    const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "down" })
    );
    const { held } = heldOf(tab);
    try {
      held.send(agentKey, agentSend);
      for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.stop(agentKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      held.carry(agentKey, agentSend, {
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      const away = held.get(agentKey);
      expect(away?.request.owner).toEqual({ issueKey: "CORE-1", kind: "issue" });
      expect(away?.request.sendKey).not.toBe(agentSend.sendKey);
      expect(away?.status === "refused" && away.refusal.message).toBe(STOPPED_AS_DIRECT_MESSAGE);

      const { held: reloaded, writes } = heldOf(tab);
      writes.resume("alice");
      await settle();
      const kept = reloaded.get(agentKey);
      expect(kept?.request).toEqual(away?.request);
      expect(kept?.status === "refused" && kept.refusal.message).toBe(STOPPED_AS_DIRECT_MESSAGE);

      // Back from CORE-1's own address, where `request` goes, to the session.
      reloaded.carry(agentKey, request, { owner: agentSend.owner, replyTo: null });
      const back = reloaded.get(agentKey);
      expect(back?.request).toEqual(agentSend);
      expect(back?.status === "refused" && back.refusal.message).toBe(
        new SendStoppedError().message
      );
    } finally {
      createAgentMessage.mockRestore();
      tab.close();
    }
  });
});

/** The phone thread composer's send name, and the docked composer's, which the thread composer's
 *  Cancel reply carries its draft into (`HeldSends.carryInto`). */
const threadKey: MutationKey = ["conversation-composer", "CORE-1", "phone-thread"];
const dockedKey: MutationKey = ["conversation-composer", "CORE-1"];

// The reader's own move can end the composer a refusal was made in - the phone thread composer's
// Cancel reply - while another composer shows the address they took the draft to. The refusal
// goes into that one (`carryInto`): a press from there is its Retry, a new write under a key of
// its own, and nothing is left under the name it left. Whether that composer takes the draft is
// its own to say, before anything is carried: one holding a send of its own takes none
// (`DraftIntake`).
test("a refused reply carried into another composer goes from there", async () => {
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(verdict)
    .mockResolvedValue({} as never);
  const { held } = heldOf();
  const sent = replySend("comment-1");
  try {
    held.send(threadKey, sent);
    await waitFor(() => expect(held.get(threadKey)?.status).toBe("refused"));
    held.carryInto(threadKey, dockedKey, { owner: sent.owner, replyTo: null });
    expect(held.get(threadKey)).toBeUndefined();
    expect(pressOver(held, dockedKey, shownAs(sent))).toBe(false);
    expect(pressOver(held, dockedKey, shownAs(sent, { replyTo: null }))).toBe(true);
    await waitFor(() => expect(held.get(dockedKey)).toBeUndefined());
    expect(createComment.mock.calls.map(([issue, input]) => [issue, input])).toEqual([
      ["CORE-1", { body: "Held", reply_to: "comment-1" }],
      ["CORE-1", { body: "Held" }],
    ]);
    const [first, carried] = createComment.mock.calls.map(([, , bounds]) => bounds.key);
    expect(carried).not.toBe(first);
  } finally {
    createComment.mockRestore();
  }
});

/** What a stopped reply to a comment - a comment itself - says once the reader has carried its
 *  draft into another composer. */
const STOPPED_AS_REPLY =
  "Dispatch has not confirmed this comment, sent as a reply: it may have been posted there. " +
  "Sending from here is a new write. Your text may appear twice.";

// A stopped reply may have been posted where it went, whichever composer shows its draft next:
// carried into another composer, it goes on there under a key nothing has gone out under, and its
// refusal says the first, a comment, may have been posted.
test("a stopped reply carried into another composer goes on there under a new key", async () => {
  await onFakeClock(async () => {
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "down" })
    );
    const { held } = heldOf();
    const sent = replySend("comment-1");
    try {
      held.send(threadKey, sent);
      for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.stop(threadKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      held.carryInto(threadKey, dockedKey, { owner: sent.owner, replyTo: null });
      expect(held.get(threadKey)).toBeUndefined();
      const carried = held.get(dockedKey);
      expect(carried?.request.replyTo).toBeNull();
      expect(carried?.request.sendKey).not.toBe(sent.sendKey);
      expect(carried?.status === "refused" && carried.refusal.message).toBe(STOPPED_AS_REPLY);
    } finally {
      createComment.mockRestore();
    }
  });
});

/** The margin's compose on CORE-1's spec, and the name the margin sets a stopped compose aside
 *  under once a newer compose on that document takes its place (`HeldSends.setAside`), until the
 *  reader's Use my draft takes it into the newer one (`HeldSends.carryInto`). */
const composeKey: MutationKey = ["margin-composer", "core-1-spec"];
const asideKey: MutationKey = ["margin-composer-kept", "core-1-spec"];

/** A comment on words of CORE-1's spec, as the margin's compose on a closed issue's document sends
 *  it: by the quote and which reading of it the reader selected, with no mark (`quoteAnchor`). */
const quoteSend: SentRequest = {
  ...request,
  anchor: { artifact: "core-1-spec", occurrence: 0, quote: "the outline scrolls" },
  draft: { body: "Even on a phone?", replacement: "" },
  sendKey: "send-quote",
};

/** What became of `quoteSend` once the reader stopped it, a newer compose at `at` - its words and
 *  its kind - took its place, and the reader pressed Use my draft there: the send that compose
 *  holds then, and each request that compose's Retry made with the draft unedited, with its key. */
async function retriedAfterUseMyDraft(at: Pick<SentRequest, "anchor" | "kind">): Promise<{
  held: HeldSend | undefined;
  retried: { anchor: unknown; issue: string; key: string; suggestion: unknown }[];
}> {
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "down" })
  );
  const { held } = heldOf();
  let taken: HeldSend | undefined;
  let before = 0;
  try {
    await onFakeClock(async () => {
      held.send(composeKey, quoteSend);
      for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
        jest.advanceTimersByTime(500);
        await settle();
      }
      expect(held.stop(composeKey)).toBe(true);
      await settle();
      jest.advanceTimersByTime(60_000);
      await settle();

      held.setAside(composeKey, asideKey);
      held.carryInto(asideKey, composeKey, { owner: quoteSend.owner, replyTo: null }, at);
      taken = held.get(composeKey);
      before = createComment.mock.calls.length;
      createComment.mockResolvedValue({} as never);
      expect(pressOver(held, composeKey, shownAs(quoteSend, at))).toBe(true);
      await settle();
    });
    expect(held.get(composeKey)).toBeUndefined();
    return {
      held: taken,
      retried: createComment.mock.calls.slice(before).map(([issue, input, bounds]) => ({
        anchor: input.anchor,
        issue,
        key: bounds.key,
        suggestion: input.suggestion,
      })),
    };
  } finally {
    createComment.mockRestore();
  }
}

/** Which key a request went under: the stopped send's, or one nothing had gone out under. */
function keyName(key: string): string {
  return key === quoteSend.sendKey ? "the stopped send's key" : "a new key";
}

// A stopped margin send may have been posted at its own words, so its key is used only there. Once
// the reader takes its draft with Use my draft into a newer compose at other words of the same
// document, it goes from there as the offer says: the Retry, with the draft unedited, sends the new
// quote under a key nothing has gone out under.
test("unsent work: a stopped margin send that Use my draft takes to other words sends the new quote under a new key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 0, quote: "the box stays at the foot" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "comment" });
  expect(retried.map(({ anchor, issue, key }) => [issue, anchor, keyName(key)])).toEqual([
    ["CORE-1", at, "a new key"],
  ]);
  expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendMovedError);
});

// Taken to a newer compose at the very words it went out at, in the same kind, the stopped send is
// at its own address again: its Retry is that send, under its own key, which Dispatch takes once.
test("unsent work: a stopped margin send that Use my draft takes to the same words sends them under its own key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 0, quote: "the outline scrolls" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "comment" });
  expect(retried).toEqual([
    { anchor: at, issue: "CORE-1", key: quoteSend.sendKey, suggestion: undefined },
  ]);
  expect(held?.request).toEqual(quoteSend);
  expect(held?.status === "refused" && held.refusal).not.toBeInstanceOf(SendMovedError);
});

// The same words at another reading of them in the document are other words: the Retry sends that
// occurrence, under a new key.
test("unsent work: a stopped margin send that Use my draft takes to another occurrence of its words sends that occurrence under a new key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 1, quote: "the outline scrolls" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "comment" });
  expect(retried.map(({ anchor, issue, key }) => [issue, anchor, keyName(key)])).toEqual([
    ["CORE-1", at, "a new key"],
  ]);
  expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendMovedError);
});

// A newer compose at the same words in another kind is another write there: the send it holds is
// in that kind under a new key, saying the stopped one may have been posted, and its Retry sends a
// suggestion under that key.
test("unsent work: a stopped margin send that Use my draft takes to its words in another kind goes in that kind under a new key", async () => {
  const at = { artifact: "core-1-spec", occurrence: 0, quote: "the outline scrolls" };
  const { held, retried } = await retriedAfterUseMyDraft({ anchor: at, kind: "suggestion" });
  expect(
    retried.map(({ anchor, issue, key, suggestion }) => [issue, anchor, suggestion, keyName(key)])
  ).toEqual([["CORE-1", at, { replace_with: "" }, "a new key"]]);
  expect(held?.request.kind).toBe("suggestion");
  expect(held?.request.sendKey).toBe(retried[0]?.key);
  expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendMovedError);
});
