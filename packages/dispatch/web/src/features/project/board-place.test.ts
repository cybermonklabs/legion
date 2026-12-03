import { expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { keptWrites } from "../../__tests__/kept-sends-harness";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, issuePatchRequest } from "../../api/client";
import type { StatusChangeAnswer } from "../../api/types";
import {
  answerBy,
  closeAcme4,
  fixtureAnswer,
  fixtureRefusal,
  never,
  refuse,
  requests,
  type StatusChangeAnswerer,
} from "../issue/parent-status/status-change-fixtures";
import {
  type OnGivenUp,
  type StatusMoveEnd,
  useParentStatusMove,
} from "../issue/parent-status/useParentStatusMove";
import { SEND_DEADLINE_MS, SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import { KEPT_SEND_RESUME_MS, type KeptWrite } from "../writes/write-storage";
import { plainWrite, type Write, writeRetries, writesOf } from "../writes/write-store";
import {
  boardPlaceWrite,
  markGivenUpPlace,
  movedOnTheBoard,
  placeNotKeptMessage,
} from "./board-place";

/** A page's query client with the reader, alice, signed in: the store stamps each write with her
 *  login and keeps it for a reload. */
function signedIn(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** The card the reader drops: ACME-4, into Done. A child of it is in work, so the rule asks
 *  (`closeAcme4`, the route's `conflict`), and the reader chooses Move them with it. */
const card = "ACME-4";

/** The drop's chosen change, as `requests` names a request of the route. */
const chosenChange = "write of done with include_children";

/** The status-change route as the drop's question meets it: the drop's dry run refused under the
 *  rule, Move them with it's dry run answered, and each write of the chosen change answered by
 *  `change`. */
function answerTheDrop(change: () => Promise<StatusChangeAnswer>): Mock<StatusChangeAnswerer> {
  return answerBy({
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with unlink_children": never,
    [chosenChange]: change,
  });
}

/** Each write of the chosen change answered in turn - the first by the first of `answers`, the
 *  next by the next, any after the last never: the page's write, then the one a reload or a copy
 *  of the tab makes of it again. */
function inTurn(
  ...answers: readonly (() => Promise<StatusChangeAnswer>)[]
): () => Promise<StatusChangeAnswer> {
  let made = 0;
  return () => {
    const answer = answers[made] ?? never;
    made += 1;
    return answer();
  };
}

/** The writes of the chosen change the route was sent: nothing of a mark goes out. */
function changesSent(statusChanges: Mock<StatusChangeAnswerer>): string[] {
  return requests(statusChanges).filter((request) => request.startsWith("write"));
}

/** The keys the writes of the chosen change went out under, in order. */
function changeKeysSent(statusChanges: Mock<StatusChangeAnswerer>): string[] {
  return statusChanges.mock.calls
    .filter(([, input]) => input.dry_run !== true)
    .map(([, , bounds]) => bounds.key);
}

/** Each write the store of `client` holds, as the shell's Pending changes lists it: its kind, and
 *  where it stands. */
function held(client: QueryClient): (readonly [string, string])[] {
  return writesOf(client)
    .rows()
    .map((write) => [write.kind, write.status] as const);
}

/** Why `write` was refused, in the words the shell's Pending changes says. */
function refusalOf(write: Write | undefined): string | undefined {
  return write?.status === "refused" ? write.refusal.message : undefined;
}

/** Each write the tab keeps for a reload, as the store wrote it (`WriteStorage.keep`). */
function keptInTab(): KeptWrite[] {
  return keptWrites().map(
    (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "null") as KeptWrite
  );
}

/** A board's drop of ACME-4 with its question open and the reader's choice out. */
interface Drop {
  readonly client: QueryClient;
  /** How the move ended. */
  readonly ended: Promise<StatusMoveEnd>;
  /** What each mark the drop made comes to: the words of its refusal, or `null` where it ended
   *  with nothing said. */
  readonly marks: readonly Promise<string | null>[];
  /** The reader presses the question's Close, the board still drawn. */
  readonly close: () => void;
  /** The reader leaves the board: it goes away with the question open. */
  readonly leave: () => void;
  /** The page goes - a reload, the tab closed - with the board drawn (`pagehide`). */
  readonly unload: () => void;
}

/**
 * Drops ACME-4 into Done as the board drops a card the rule may refuse (`board-moves.ts`): through
 * the parent-status question (`useParentStatusMove`), which the reader answers with Move them with
 * it, so the chosen change is out and the question still open. The move is told where its question
 * closes with that change out (`OnGivenUp`), and marks then the place the drop gives up, as the
 * board's `markGivenUp` does: shown on the board while it is drawn, else in the shell's Pending
 * changes.
 */
async function dropAndChoose(client = signedIn()): Promise<Drop> {
  let drawn = true;
  const marks: Promise<string | null>[] = [];
  const onGivenUp: OnGivenUp = (change, landing) => {
    const landed = landing.then((end) => end.kind === "landed");
    marks.push(
      markGivenUpPlace(client, { change, key: card }, landed, () => drawn).then(
        () => null,
        (refusal: unknown) => (refusal instanceof Error ? refusal.message : String(refusal))
      )
    );
  };
  const hook = renderHook(() => useParentStatusMove(), {
    wrapper: ({ children }: { readonly children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  let ended: Promise<StatusMoveEnd> = Promise.resolve({ kind: "busy" });
  await act(async () => {
    ended = hook.result.current.move({ ...closeAcme4(), onGivenUp });
    await settle();
  });
  await act(async () => {
    hook.result.current.question?.choose("include_children");
    await settle();
  });
  expect(hook.result.current.question?.writing, "the chosen change did not go out").toBe(
    "include_children"
  );
  const leave = () => {
    if (!drawn) return;
    drawn = false;
    hook.unmount();
  };
  return {
    client,
    close: () => act(() => hook.result.current.question?.close()),
    ended,
    leave,
    marks,
    unload: () =>
      act(() => {
        window.dispatchEvent(new Event("pagehide"));
      }),
  };
}

/** How a move ends whose question closed with its chosen change out. */
const writing = { kind: "writing", landing: expect.any(Promise) } as const;

// The reader leaves the board while the drop's chosen change is out, so the question closes with
// it and the board marks the place the drop gives up (`markGivenUpPlace`). The mark waits behind the
// change on the card's line and says nothing while the change is out. Once the change has landed,
// it says in the board's words that the place was not kept: in the shell's Pending changes, since
// the board has gone, with Discard and no Retry, and nothing of it sent.
test("a mark says the place was not kept once its change has landed, and not before", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerTheDrop(() => change.promise);
    const drop = await dropAndChoose();
    try {
      drop.leave();
      expect(await drop.ended).toEqual(writing);
      expect(drop.marks).toHaveLength(1);
      let ended = false;
      const said = drop.marks[0]?.finally(() => {
        ended = true;
      });
      await act(settle);
      expect(
        held(drop.client),
        "the mark did not wait behind the change on the card's line"
      ).toEqual([
        ["write", "sending"],
        ["board-place", "queued"],
      ]);
      expect(ended, "the mark ended while its change was out").toBe(false);

      await act(async () => {
        change.resolve(fixtureAnswer("changed"));
        await settle();
      });
      expect(await said).toBe(placeNotKeptMessage(card, "landed"));
      const writes = writesOf(drop.client);
      const [mark, ...more] = writes.rows();
      expect(more, "the change stayed in the store once it landed").toEqual([]);
      expect([mark?.kind, mark?.label, mark?.target, mark?.sent]).toEqual([
        boardPlaceWrite.name,
        movedOnTheBoard(card),
        `issue:${card}`,
        false,
      ]);
      expect(refusalOf(mark)).toBe(placeNotKeptMessage(card, "landed"));
      expect(
        mark === undefined ? undefined : writeRetries(mark),
        "the mark offered a Retry that cannot change it"
      ).toBe(false);
      writes.retry(mark?.id ?? 0);
      await act(settle);
      expect(writes.rows(), "a Retry made the mark again").toEqual([mark]);
      expect(changesSent(statusChanges), "the mark sent a request").toEqual([chosenChange]);
    } finally {
      drop.leave();
    }
  });
});

// The reader presses Close while the chosen change is out, and Dispatch refuses the change: the
// card stands where it stood, and the board says the refusal itself, so the store lets the
// change's refusal go at once (`useParentStatusMove`'s `inline`). The mark says nothing - the
// change did not land - and nothing of it stays.
test("a mark behind a change Dispatch refuses while the board is drawn says nothing", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    answerTheDrop(() => change.promise);
    const drop = await dropAndChoose();
    try {
      drop.close();
      expect(await drop.ended).toEqual(writing);
      await act(async () => {
        change.reject(fixtureRefusal("browser-only"));
        await settle();
      });
      expect(await drop.marks[0]).toBeNull();
      expect(held(drop.client), "the mark said the place of a change that did not land").toEqual(
        []
      );
    } finally {
      drop.leave();
    }
  });
});

/**
 * Holds the store of `client` to what a mark comes to behind a change that did not land and that
 * the store keeps for a Retry: refused (`said`, the mark's own answer) in words that do not say
 * the change landed, with no Retry of its own, beside the change, which is offered one. Then
 * Retries the change, whose next attempt `landNext` lets land: the mark's line is left as it was,
 * and no second is made.
 */
async function expectNotLandedThenRetried(
  client: QueryClient,
  said: Promise<string | null> | undefined,
  landNext: () => void
): Promise<void> {
  const words = await said;
  expect(words).toBe(placeNotKeptMessage(card, "not landed"));
  expect(words, "the mark said the change landed").not.toContain("landed");
  expect(held(client), "the change or its mark was not kept").toEqual([
    ["write", "refused"],
    ["board-place", "refused"],
  ]);
  const writes = writesOf(client);
  const [change, mark] = writes.rows();
  expect(
    change === undefined ? undefined : writeRetries(change),
    "the store kept the change with no Retry"
  ).toBe(true);
  expect(refusalOf(mark)).toBe(placeNotKeptMessage(card, "not landed"));
  expect(
    mark === undefined ? undefined : writeRetries(mark),
    "the mark offered a Retry that cannot change it"
  ).toBe(false);

  landNext();
  writes.retry(change?.id ?? 0);
  await tick(1_000);
  expect(
    writes.rows(),
    "the Retry that landed the change did not leave the mark's one line as it was"
  ).toEqual([mark]);
}

// The same refusal once the reader has left the board: nothing of the board is left to say it, so
// the store keeps the change in the shell's Pending changes, with Retry and Discard. The mark,
// reading at its turn that the store keeps its change for a Retry, says the place was not kept in
// words that do not say the change landed, with Discard and no Retry: it cannot wait for that
// Retry, which joins the card's line behind it. A Retry that lands the change leaves the mark's
// line as it was, and makes no second.
test("a mark behind a change Dispatch refuses once the board has gone says the place was not kept, and a Retry that lands the change leaves that one line", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerTheDrop(
      inTurn(
        () => change.promise,
        async () => fixtureAnswer("changed")
      )
    );
    const drop = await dropAndChoose();
    try {
      drop.leave();
      await act(async () => {
        change.reject(fixtureRefusal("browser-only"));
        await settle();
      });
      await expectNotLandedThenRetried(drop.client, drop.marks[0], () => {});
      expect(changesSent(statusChanges)).toEqual([chosenChange, chosenChange]);
    } finally {
      drop.leave();
    }
  });
});

// The same refusal once the reader has left the board, while another tab's sign-out of the same
// person holds the person's writes (`Writes.holdFor`), which delays the mark's turn: the reader
// Retries the change first, which puts it back in the card's line behind the mark, under a new
// key. When the hold lifts (`Writes.release`) the mark's turn comes: the page was told the change
// was refused, and the store holds it again, waiting behind the mark, so what it comes to is
// still open, and the mark says the place was not kept in words that do not say the change
// landed, with Discard and no Retry, as it would where the Retry came after its turn. The Retry
// then lands the change, and leaves that one line.
test("a mark whose refused change a Retry makes again before its turn says the place was not kept in words that do not say it landed, and the Retry's landing leaves that one line", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerTheDrop(
      inTurn(
        () => change.promise,
        async () => fixtureAnswer("changed")
      )
    );
    const drop = await dropAndChoose();
    const writes = writesOf(drop.client);
    try {
      drop.leave();
      act(() => writes.holdFor("alice"));
      await act(async () => {
        change.reject(fixtureRefusal("browser-only"));
        await settle();
      });
      expect(held(drop.client), "the hold did not delay the mark's turn").toEqual([
        ["write", "refused"],
        ["board-place", "queued"],
      ]);

      const refused = writes.rows().find((write) => write.kind === plainWrite.name);
      act(() => writes.retry(refused?.id ?? 0));
      expect(held(drop.client), "the Retry did not put the change back behind the mark").toEqual([
        ["write", "queued"],
        ["board-place", "queued"],
      ]);
      await act(async () => {
        writes.release("alice");
        await settle();
      });
      expect(
        await drop.marks[0],
        "the mark of a change a Retry made again before its turn did not say the place was not kept"
      ).toBe(placeNotKeptMessage(card, "not landed"));
      const [mark, ...more] = writes.rows();
      expect(more, "the change stayed in the store once its Retry landed").toEqual([]);
      expect([mark?.kind, mark?.status]).toEqual([boardPlaceWrite.name, "refused"]);
      expect(refusalOf(mark)).toBe(placeNotKeptMessage(card, "not landed"));
      expect(
        mark === undefined ? undefined : writeRetries(mark),
        "the mark offered a Retry that cannot change it"
      ).toBe(false);
      expect(changesSent(statusChanges), "the Retry did not make the change again").toEqual([
        chosenChange,
        chosenChange,
      ]);
    } finally {
      writes.clear();
      drop.leave();
    }
  });
});

/** A refusal only the reader can settle (`isConflict`, conflicts.ts), which the shell's line
 *  offers no Retry of. The status-change route answers none such today, so this one stands for
 *  any conflict the store keeps a change refused with. */
const conflict = new ApiError(409, { code: "ADVANCES_REVISION", error: "changed meanwhile" });

// Once the reader has left the board, Dispatch refuses the change with a conflict: the store keeps
// it in the shell's Pending changes with Discard and no Retry, since a Retry would be refused the
// same way, so nothing can land the change after the mark's turn. The mark says nothing.
test("a mark behind a change refused with a conflict once the board has gone says nothing", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    answerTheDrop(() => change.promise);
    const drop = await dropAndChoose();
    try {
      drop.leave();
      await act(async () => {
        change.reject(conflict);
        await settle();
      });
      expect(await drop.marks[0]).toBeNull();
      expect(held(drop.client), "the mark said the place of a change no Retry can land").toEqual([
        ["write", "refused"],
      ]);
      const [refused] = writesOf(drop.client).rows();
      expect(
        refused === undefined ? undefined : writeRetries(refused),
        "the store offered a Retry of a conflict"
      ).toBe(false);
    } finally {
      drop.leave();
    }
  });
});

const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

// The reader leaves the board while Dispatch cannot be reached: the change goes late, the mark
// waits behind it, and the reader stops the change in Pending changes. It may have been made, and
// the store keeps it stopped, offering a Retry that makes it again under its key (`Writes.stop`):
// the mark says the place was not kept in words that do not say the change landed, with no Retry,
// and a Retry that lands the change once Dispatch can be reached leaves that one line.
test("a mark behind a change the reader stops says the place was not kept, and a Retry that lands the change leaves that one line", async () => {
  await onFakeClock(async () => {
    let reachable = false;
    answerTheDrop(() =>
      reachable ? Promise.resolve(fixtureAnswer("changed")) : Promise.reject(unavailable)
    );
    const drop = await dropAndChoose();
    try {
      drop.leave();
      await tick(SEND_DEADLINE_MS + 1_000);
      expect(held(drop.client), "the mark did not wait behind the late change").toEqual([
        ["write", "late"],
        ["board-place", "queued"],
      ]);
      const writes = writesOf(drop.client);
      const late = writes.rows().find((write) => write.kind === plainWrite.name);
      expect(writes.stop(late?.id ?? 0)).toBe(true);
      await tick(1_000);
      const stopped = writes.rows().find((write) => write.kind === plainWrite.name);
      expect(stopped?.status === "refused" && stopped.refusal).toBeInstanceOf(SendStoppedError);
      await expectNotLandedThenRetried(drop.client, drop.marks[0], () => {
        reachable = true;
      });
    } finally {
      drop.leave();
    }
  });
});

/** What a reload while the chosen change is out leaves: the page the reload brings up
 *  (`client`), the drop on the page before it, the keys the tab kept the change and its mark
 *  under, and the route. */
interface Reloaded {
  readonly client: QueryClient;
  readonly drop: Drop;
  readonly change: string;
  readonly mark: string;
  readonly statusChanges: Mock<StatusChangeAnswerer>;
}

/**
 * The page goes - a reload - with the drop's question open and its chosen change out: it closes
 * the question as it goes (`pagehide`), so the tab keeps the change and, behind it on the card's
 * line, the mark of the place the drop gives up, which the shell shows only once it is refused.
 * `between` does to the tab what the page the reload brings up reads differently, if anything.
 * That page, whose store lives with `client`, takes up what the tab keeps (`Writes.resume`), and
 * its write of the change waits for `change`.
 */
async function reloadWhileOut(
  change: Promise<StatusChangeAnswer>,
  between: () => void = () => {},
  client: QueryClient = signedIn()
): Promise<Reloaded> {
  const statusChanges = answerTheDrop(inTurn(never, () => change));
  const drop = await dropAndChoose();
  drop.unload();
  const kept = keptInTab();
  const changeKept = kept.find((write) => write.kind === plainWrite.name);
  const markKept = kept.find((write) => write.kind === boardPlaceWrite.name);
  expect(kept, "the tab did not keep the change and its mark alone").toHaveLength(2);
  expect([changeKept?.target, changeKept?.state]).toEqual([`issue:${card}`, { status: "sending" }]);
  expect([markKept?.detail, markKept?.target, markKept?.state, markKept?.presentation]).toEqual([
    { change: changeKept?.key, key: card },
    `issue:${card}`,
    { status: "queued" },
    "once-refused",
  ]);
  expect(await drop.ended).toEqual(writing);
  between();
  await act(async () => {
    writesOf(client).resume("alice");
    await settle();
  });
  return {
    change: changeKept?.key ?? "",
    client,
    drop,
    mark: markKept?.key ?? "",
    statusChanges,
  };
}

/**
 * Holds alice's writes after a reload (`Writes.holdFor`), refuses the taken-up change with
 * `fixtureRefusal("browser-only")` so the hold delays the mark's turn behind it, and Retries the
 * refused change while the hold is still on. Returns the refused change's store id, which the
 * Retry keeps.
 */
async function refuseAndRetryWhileHeld(
  reloaded: Reloaded,
  reject: (reason: unknown) => void
): Promise<number | undefined> {
  const writes = writesOf(reloaded.client);
  act(() => writes.holdFor("alice"));
  await act(async () => {
    reject(fixtureRefusal("browser-only"));
    await settle();
  });
  expect(held(reloaded.client), "the hold did not delay the mark's turn").toEqual([
    ["write", "refused"],
    ["board-place", "queued"],
  ]);

  const refused = writes.rows().find((write) => write.key === reloaded.change);
  act(() => writes.retry(refused?.id ?? 0));
  return refused?.id;
}

// The page the reload brings up takes the change and its mark up again: the mark waits behind the
// change, which goes again under its key. Once it lands, the mark hears its landing
// (`Writes.onOutcome`), and at its turn says in Pending changes that the place was not kept in the
// landed words, with no Retry.
test("after a reload the mark waits behind the change taken up again, and says the place was not kept once it lands", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise);
    try {
      expect(held(reloaded.client), "the mark did not wait behind the change").toEqual([
        ["write", "sending"],
        ["board-place", "queued"],
      ]);

      await act(async () => {
        change.resolve(fixtureAnswer("changed"));
        await settle();
      });
      const [said, ...more] = writesOf(reloaded.client).rows();
      expect(more, "the change stayed in the store once it landed").toEqual([]);
      expect([said?.kind, said?.key, said?.detail, said?.label]).toEqual([
        boardPlaceWrite.name,
        reloaded.mark,
        { change: reloaded.change, key: card },
        movedOnTheBoard(card),
      ]);
      expect(refusalOf(said)).toBe(placeNotKeptMessage(card, "landed"));
      expect(said === undefined ? undefined : writeRetries(said)).toBe(false);
      expect(changeKeysSent(reloaded.statusChanges)).toEqual([reloaded.change, reloaded.change]);
    } finally {
      reloaded.drop.leave();
    }
  });
});

// The change taken up after the reload is refused, with a Retry offered: no surface of that page
// shows it, so the store keeps it for Pending changes, and the mark, reading at its turn that the
// store holds its change refused with a Retry, says the place was not kept in words that do not say
// the change landed, with no Retry, and is kept so. A reload after that takes both up again as
// they were refused, the mark in the same words.
test("after a reload the mark behind a change Dispatch refuses says the place was not kept, and a reload after keeps its words", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise);
    try {
      await act(async () => {
        change.reject(fixtureRefusal("browser-only"));
        await settle();
      });
      expect(held(reloaded.client), "the change or its mark was not kept").toEqual([
        ["write", "refused"],
        ["board-place", "refused"],
      ]);
      const said = writesOf(reloaded.client)
        .rows()
        .find((write) => write.key === reloaded.mark);
      expect(refusalOf(said)).toBe(placeNotKeptMessage(card, "not landed"));
      expect(said === undefined ? undefined : writeRetries(said)).toBe(false);

      const again = signedIn();
      await act(async () => {
        writesOf(again).resume("alice");
        await settle();
      });
      expect(held(again), "the reload after the refusals did not take both up").toEqual([
        ["write", "refused"],
        ["board-place", "refused"],
      ]);
      const kept = writesOf(again)
        .rows()
        .find((write) => write.key === reloaded.mark);
      expect(refusalOf(kept), "the reload after the mark's refusal changed its words").toBe(
        placeNotKeptMessage(card, "not landed")
      );
      expect(kept === undefined ? undefined : writeRetries(kept)).toBe(false);
      expect(changesSent(reloaded.statusChanges), "the reload after made the change again").toEqual(
        [chosenChange, chosenChange]
      );
    } finally {
      reloaded.drop.leave();
    }
  });
});

// After a reload, another tab's sign-out of the same person holds the person's writes while the
// chosen change is out (`Writes.holdFor`): Dispatch refuses the change, the mark hears the refusal
// (`Writes.onOutcome`), and the hold delays the mark's turn, so the reader can Retry the change
// first, which puts it back in the card's line behind the mark, under a new key. When that
// sign-out ends and the hold lifts (`Writes.release`), the mark's turn comes: the store holds the
// change again, waiting behind the mark, so what it comes to is still open, and a refusal heard
// settles nothing. The mark says the place was not kept in words that do not say the change
// landed, with Discard and no Retry: words that stay true once the Retry lands, and nothing else
// would say it then.
test("after a reload a mark whose refused change is retried while a hold delays its turn says the place was not kept in words that do not say it landed", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise);
    const writes = writesOf(reloaded.client);
    try {
      await refuseAndRetryWhileHeld(reloaded, change.reject);
      await act(async () => {
        writes.release("alice");
        await settle();
      });
      expect(
        held(reloaded.client),
        "the mark said nothing of the place though its refused change was retried before its turn"
      ).toEqual([
        ["write", "sending"],
        ["board-place", "refused"],
      ]);
      const mark = writes.rows().find((write) => write.key === reloaded.mark);
      expect(refusalOf(mark)).toBe(placeNotKeptMessage(card, "not landed"));
      expect(
        mark === undefined ? undefined : writeRetries(mark),
        "the mark offered a Retry that cannot change it"
      ).toBe(false);
      act(() => {
        expect(writes.discard(mark?.id ?? 0), "the reader could not discard the mark").toBe(true);
      });
      expect(held(reloaded.client), "the mark's Discard left it in the store").toEqual([
        ["write", "sending"],
      ]);
    } finally {
      writes.clear();
      reloaded.drop.leave();
    }
  });
});

// The same refusal and Retry while a hold delays the mark's turn, where the reader then discards
// the retried change before the hold lifts: the Retry gave the change a new pressed key while
// keeping its store id (`Writes.retry`), and the mark matches outcomes by id or pressed key
// (`matchChange`), so it hears the discard (`Writes.onOutcome`). When the hold lifts, the store
// no longer holds the change and the mark heard it ended, so it says nothing - matching the live
// page.
test("after a reload a mark whose refused change is retried and then discarded while a hold delays its turn says nothing", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise);
    const writes = writesOf(reloaded.client);
    try {
      const retriedId = await refuseAndRetryWhileHeld(reloaded, change.reject);
      const retried = writes.rows().find((write) => write.id === retriedId);
      expect(
        retried?.pressedKey,
        "the Retry did not make the change again under a new key"
      ).not.toBe(reloaded.change);
      expect(retried?.sent, "the retried change had gone out while held").toBe(false);

      act(() => {
        expect(
          writes.discard(retriedId ?? 0),
          "the reader could not discard the retried change"
        ).toBe(true);
      });
      await act(async () => {
        writes.release("alice");
        await settle();
      });
      expect(
        held(reloaded.client),
        "the mark said the place was not kept though the reader discarded the retried change"
      ).toEqual([]);
      expect(changesSent(reloaded.statusChanges), "the discarded Retry went out").toEqual([
        chosenChange,
        chosenChange,
      ]);
    } finally {
      writes.clear();
      reloaded.drop.leave();
    }
  });
});

// By the time the change taken up after the reload lands, the page reads bob as the one signed in,
// and the store has not been told yet (`Writes.signedIn`), so the change and the mark still go.
// The mark says nothing of alice's card under bob's login.
test("after a reload the mark says nothing where another person is signed in by its turn", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise);
    try {
      reloaded.client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "bob" });
      await act(async () => {
        change.resolve(fixtureAnswer("changed"));
        await settle();
      });
      expect(held(reloaded.client), "the mark said alice's card's place under bob's login").toEqual(
        []
      );
    } finally {
      reloaded.drop.leave();
    }
  });
});

// A reload more than five minutes after the question closed, with the change still out: the
// change comes back interrupted, for the reader to Retry under its key, since something they did
// that long ago may no longer be what they mean (`KEPT_SEND_RESUME_MS`). The mark sends nothing,
// so its age stands for nothing: it is taken up on its own, waits its turn behind the change, and
// at its turn reads the change refused with a Retry offered, so it says the place was not kept in
// words that do not say the change landed - never that a reload interrupted a request of its own,
// which it never sent. A Retry that lands the change leaves that one line.
test("a mark taken up more than five minutes after its question closed says the place was not kept behind the change the reload interrupted", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise, () => {
      jest.setSystemTime(Date.now() + KEPT_SEND_RESUME_MS + 1_000);
    });
    try {
      const rows = writesOf(reloaded.client).rows();
      const interrupted = rows.find((write) => write.key === reloaded.change);
      expect(
        interrupted?.status === "refused" && interrupted.refusal,
        "the change was taken up on its own though it is older than a reload makes again"
      ).toBeInstanceOf(SendInterruptedError);
      const mark = rows.find((write) => write.key === reloaded.mark);
      await expectNotLandedThenRetried(
        reloaded.client,
        Promise.resolve(refusalOf(mark) ?? null),
        () => change.resolve(fixtureAnswer("changed"))
      );
      expect(changeKeysSent(reloaded.statusChanges)).toEqual([reloaded.change, reloaded.change]);
    } finally {
      reloaded.drop.leave();
    }
  });
});

/** Makes an earlier write to the card's issue, a priority set, in the page of `client`, on the
 *  card's line, where the drop's chosen change queues behind it. The page before the reload
 *  makes it, and it never answers; the page after it makes it again under its key, and that one
 *  lands once the row calls what this answers. */
function earlierWriteOut(client: QueryClient): () => void {
  const earlier = Promise.withResolvers<null>();
  let made = 0;
  answerRoute<() => Promise<null>>("PATCH", "/api/v1/issues/*").mockImplementation(() => {
    made += 1;
    return made === 1 ? new Promise<null>(() => {}) : earlier.promise;
  });
  act(() => {
    void writesOf(client)
      .run({
        detail: null,
        kind: plainWrite,
        label: `${card} set to P1`,
        presentation: "indicator",
        request: issuePatchRequest(card, { priority: 1 }),
        target: `issue:${card}`,
      })
      .catch(() => undefined);
  });
  return () => earlier.resolve(null);
}

// The chosen change waits behind an earlier write to the card's issue, still out, when the page
// reloads. The page the reload brings up takes all three up, the change still waiting and never
// sent, so the reader may discard it, and does. Once the earlier write lands the mark's turn
// comes: the store no longer holds the change, which never went out, and the mark heard that the
// reader discarded it (`Writes.onOutcome`), so it says nothing - as it says nothing on the page
// that made the change, where a change discarded unsent is refused to its press, not landed.
test("after a reload a mark behind a change the reader discards unsent says nothing", async () => {
  await onFakeClock(async () => {
    const statusChanges = answerTheDrop(never);
    const client = signedIn();
    const landEarlier = earlierWriteOut(client);
    const drop = await dropAndChoose(client);
    try {
      drop.unload();
      expect(await drop.ended).toEqual(writing);
      const changeKey = keptInTab().find(
        (write) => write.kind === plainWrite.name && write.state.status === "queued"
      )?.key;
      const after = signedIn();
      await act(async () => {
        writesOf(after).resume("alice");
        await settle();
      });
      expect(held(after), "the reload did not take up the change behind the earlier write").toEqual(
        [
          ["write", "sending"],
          ["write", "queued"],
          ["board-place", "queued"],
        ]
      );
      const writes = writesOf(after);
      const waiting = writes.rows().find((write) => write.key === changeKey);
      expect(waiting?.sent, "the change taken up had gone out").toBe(false);
      act(() => {
        expect(writes.discard(waiting?.id ?? 0), "the reader could not discard the change").toBe(
          true
        );
      });
      await act(async () => {
        landEarlier();
        await settle();
      });
      expect(
        held(after),
        "the mark said the place of a change the reader discarded unsent was not kept"
      ).toEqual([]);
      expect(changesSent(statusChanges), "the discarded change went out").toEqual([]);
    } finally {
      drop.leave();
    }
  });
});

// The same earlier write, still out, with the chosen change waiting behind it, and the reader
// discards the change unsent on the page that made it; then the page reloads. The tab no longer
// keeps the change, so the page the reload brings up takes up the earlier write and the mark
// alone: the mark has no word of its change, and the store does not hold it. Once the earlier
// write lands the mark's turn comes, and it cannot tell a change that never landed from one that
// landed before the reload, which has left the store too, so it says the place was not kept in
// words that do not say the change landed, with Discard and no Retry - never the words of a
// landing, for a change Dispatch never received.
test("after a reload a mark with no word of its change, which the store does not hold, says the place was not kept in words that do not say it landed", async () => {
  await onFakeClock(async () => {
    const statusChanges = answerTheDrop(never);
    const client = signedIn();
    const landEarlier = earlierWriteOut(client);
    const drop = await dropAndChoose(client);
    try {
      drop.close();
      expect(await drop.ended).toEqual(writing);
      const writes = writesOf(client);
      const waiting = writes
        .rows()
        .find((write) => write.kind === plainWrite.name && write.status === "queued");
      expect(waiting?.sent, "the change had gone out").toBe(false);
      await act(async () => {
        expect(writes.discard(waiting?.id ?? 0), "the reader could not discard the change").toBe(
          true
        );
        await settle();
      });
      expect(
        keptInTab().map((write) => write.key),
        "the tab kept the change the reader discarded"
      ).not.toContain(waiting?.key);

      const after = signedIn();
      await act(async () => {
        writesOf(after).resume("alice");
        await settle();
      });
      expect(held(after), "the reload did not take up the earlier write and the mark").toEqual([
        ["write", "sending"],
        ["board-place", "queued"],
      ]);
      await act(async () => {
        landEarlier();
        await settle();
      });
      const [mark, ...more] = writesOf(after).rows();
      expect(more, "the earlier write stayed in the store once it landed").toEqual([]);
      expect([mark?.kind, mark?.status]).toEqual([boardPlaceWrite.name, "refused"]);
      expect(
        refusalOf(mark),
        "the mark with no word of its change said the words of a landing"
      ).toBe(placeNotKeptMessage(card, "not landed"));
      expect(
        mark === undefined ? undefined : writeRetries(mark),
        "the mark offered a Retry that cannot change it"
      ).toBe(false);
      expect(changesSent(statusChanges), "the discarded change went out").toEqual([]);
    } finally {
      drop.leave();
    }
  });
});

/** Counts the listeners for what becomes of its writes (`Writes.onOutcome`) that the store of
 *  `client` is told of from now on and that have not stopped listening yet. */
function outcomeListeners(client: QueryClient): () => number {
  const writes = writesOf(client);
  const listen = writes.onOutcome;
  let listening = 0;
  spyOn(writes, "onOutcome").mockImplementation((listener) => {
    listening += 1;
    const stop = listen(listener);
    return () => {
      listening -= 1;
      return stop();
    };
  });
  return () => listening;
}

// A mark a reload took up listens for what becomes of its change from its take-up on, and only
// until it has read what it heard: at its turn it stops, so it leaves no listener with the store
// once it has said its words.
test("a mark taken up after a reload stops listening for its change at its turn", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const page = signedIn();
    const listeners = outcomeListeners(page);
    const reloaded = await reloadWhileOut(change.promise, undefined, page);
    try {
      expect(listeners(), "the mark taken up did not listen for its change").toBe(1);
      await act(async () => {
        change.resolve(fixtureAnswer("changed"));
        await settle();
      });
      expect(refusalOf(writesOf(page).rows()[0])).toBe(placeNotKeptMessage(card, "landed"));
      expect(listeners(), "the mark listened on after its turn").toBe(0);
    } finally {
      reloaded.drop.leave();
    }
  });
});

// A mark the store lets go before its turn - here with every write of its person, as a sign-out
// that lands lets them go (`Writes.clear`) - stops listening for its change as it goes.
test("a mark taken up after a reload stops listening for its change as the store lets it go before its turn", async () => {
  await onFakeClock(async () => {
    const page = signedIn();
    const listeners = outcomeListeners(page);
    const reloaded = await reloadWhileOut(never(), undefined, page);
    try {
      expect(listeners(), "the mark taken up did not listen for its change").toBe(1);
      act(() => writesOf(page).clear());
      expect(writesOf(page).rows()).toEqual([]);
      expect(listeners(), "the mark the store let go listened on for its change").toBe(0);
    } finally {
      reloaded.drop.leave();
    }
  });
});

/** Reads the tab as a build of the page that knows only plain writes reads it: each kept write of
 *  another kind names a kind that build does not know. This build knows the mark's kind, so it
 *  stands for one that does not - a build before the kind, served beside this one during a
 *  rollout or after a rollback - by the kind's name. */
function knowsOnlyPlainWrites(): void {
  for (const kept of keptInTab()) {
    if (kept.kind === plainWrite.name) continue;
    window.sessionStorage.setItem(
      `dispatch.write:${kept.key}`,
      JSON.stringify({ ...kept, kind: `unknown ${kept.kind}` })
    );
  }
}

// The reload brings up a build of the page that does not know the mark's kind: it lets the mark go
// unmade, as it lets go any kept write of a kind it does not know (`Writes.resume`), and takes up
// the change, a plain write every build makes again. The status the reader chose goes; only the
// words of the place are lost.
test("a build that does not know the mark takes up the change, and lets only the mark go", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise, knowsOnlyPlainWrites);
    try {
      expect(held(reloaded.client), "the change was not taken up").toEqual([["write", "sending"]]);
      expect(keptWrites()).not.toContain(`dispatch.write:${reloaded.mark}`);

      await act(async () => {
        change.resolve(fixtureAnswer("changed"));
        await settle();
      });
      expect(held(reloaded.client)).toEqual([]);
      expect(changesSent(reloaded.statusChanges)).toEqual([chosenChange, chosenChange]);
      expect(changeKeysSent(reloaded.statusChanges)).toEqual([reloaded.change, reloaded.change]);
    } finally {
      reloaded.drop.leave();
    }
  });
});

// A copy of the tab made while the question is still open gets the tab's sessionStorage and takes
// up what it keeps. The mark is made only as the question closes, so the copy holds the change
// alone: it makes it again under its key and says nothing of the place, which the reader may still
// keep from the question in the tab they copied.
test("a copy of the tab made while the question is open makes the change and says nothing of the place", async () => {
  await onFakeClock(async () => {
    const statusChanges = answerTheDrop(inTurn(never, async () => fixtureAnswer("changed")));
    const drop = await dropAndChoose();
    try {
      expect(
        keptInTab().map((write) => write.kind),
        "the tab kept a mark while the question was open"
      ).toEqual([plainWrite.name]);
      const copy = signedIn();
      await act(async () => {
        writesOf(copy).resume("alice");
        await settle();
      });
      expect(changesSent(statusChanges)).toEqual([chosenChange, chosenChange]);
      expect(held(copy), "the copy said the place of a drop still asking was not kept").toEqual([]);
      expect(drop.marks).toEqual([]);
    } finally {
      drop.leave();
    }
  });
});
