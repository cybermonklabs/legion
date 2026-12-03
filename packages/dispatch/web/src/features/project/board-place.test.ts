import { expect, type Mock, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { keptWrites } from "../../__tests__/kept-sends-harness";
import { ApiError } from "../../api/client";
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
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import type { KeptWrite } from "../writes/write-storage";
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
      expect(await said).toBe(placeNotKeptMessage(card));
      const writes = writesOf(drop.client);
      const [mark, ...more] = writes.rows();
      expect(more, "the change stayed in the store once it landed").toEqual([]);
      expect([mark?.kind, mark?.label, mark?.target, mark?.sent]).toEqual([
        boardPlaceWrite.name,
        movedOnTheBoard(card),
        `issue:${card}`,
        false,
      ]);
      expect(refusalOf(mark)).toBe(placeNotKeptMessage(card));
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

// The same refusal once the reader has left the board: the change's refusal stays in the shell's
// Pending changes, and the mark says nothing beside it.
test("a mark behind a change Dispatch refuses once the board has gone says nothing", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    answerTheDrop(() => change.promise);
    const drop = await dropAndChoose();
    try {
      drop.leave();
      await act(async () => {
        change.reject(fixtureRefusal("browser-only"));
        await settle();
      });
      expect(await drop.marks[0]).toBeNull();
      expect(held(drop.client), "the mark said the place of a change that did not land").toEqual([
        ["write", "refused"],
      ]);
    } finally {
      drop.leave();
    }
  });
});

const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

// The reader leaves the board while Dispatch cannot be reached: the change goes late, the mark
// waits behind it, and the reader stops the change in Pending changes. It may have been made, and
// Pending changes says so with its Retry; the mark says nothing of the place.
test("a mark behind a change the reader stops says nothing", async () => {
  await onFakeClock(async () => {
    answerTheDrop(() => Promise.reject(unavailable));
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
      expect(await drop.marks[0]).toBeNull();
      const [stopped, ...more] = writes.rows();
      expect(more, "the mark said the place of a change that did not land").toEqual([]);
      expect(stopped?.status === "refused" && stopped.refusal).toBeInstanceOf(SendStoppedError);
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
 * line, the mark of the place the drop gives up. `between` does to the tab what the page the
 * reload brings up reads differently, if anything. That page takes up what the tab keeps
 * (`Writes.resume`), and its write of the change waits for `change`.
 */
async function reloadWhileOut(
  change: Promise<StatusChangeAnswer>,
  between: () => void = () => {}
): Promise<Reloaded> {
  const statusChanges = answerTheDrop(inTurn(never, () => change));
  const drop = await dropAndChoose();
  drop.unload();
  const kept = keptInTab();
  const changeKept = kept.find((write) => write.kind === plainWrite.name);
  const markKept = kept.find((write) => write.kind === boardPlaceWrite.name);
  expect(kept, "the tab did not keep the change and its mark alone").toHaveLength(2);
  expect([changeKept?.target, changeKept?.state]).toEqual([`issue:${card}`, { status: "sending" }]);
  expect([markKept?.detail, markKept?.target, markKept?.state]).toEqual([
    { change: changeKept?.key, key: card },
    `issue:${card}`,
    { status: "queued" },
  ]);
  expect(await drop.ended).toEqual(writing);
  between();
  const client = signedIn();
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

// The page the reload brings up takes the change and its mark up again: the mark waits behind the
// change, which goes again under its key. Once it lands, the mark reads at its turn that the store
// no longer holds the change (it landed), and says in Pending changes that the place was not kept,
// with no Retry.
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
      expect(refusalOf(said)).toBe(placeNotKeptMessage(card));
      expect(said === undefined ? undefined : writeRetries(said)).toBe(false);
      expect(changeKeysSent(reloaded.statusChanges)).toEqual([reloaded.change, reloaded.change]);
    } finally {
      reloaded.drop.leave();
    }
  });
});

// The change taken up after the reload is refused: no surface of that page shows it, so the store
// keeps it for Pending changes, and the mark, reading at its turn that the store holds its change
// refused, says nothing and is kept no longer.
test("after a reload the mark behind a change Dispatch refuses says nothing", async () => {
  await onFakeClock(async () => {
    const change = Promise.withResolvers<StatusChangeAnswer>();
    const reloaded = await reloadWhileOut(change.promise);
    try {
      await act(async () => {
        change.reject(fixtureRefusal("browser-only"));
        await settle();
      });
      expect(
        held(reloaded.client),
        "the mark said the place of a change that did not land"
      ).toEqual([["write", "refused"]]);
      expect(keptWrites()).not.toContain(`dispatch.write:${reloaded.mark}`);
    } finally {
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

/** Reads the tab as a build of the page that knows only plain writes reads it: each kept write of
 *  another kind names a kind that build does not know. This build knows the mark's kind, so it
 *  stands for one that does not - a build before the kind, served beside this one during a
 *  rollout or after a rollback - by the kind's name. */
function knowsOnlyPlainWrites(): void {
  for (const name of keptWrites()) {
    const kept = JSON.parse(window.sessionStorage.getItem(name) ?? "null") as KeptWrite;
    if (kept.kind === plainWrite.name) continue;
    window.sessionStorage.setItem(name, JSON.stringify({ ...kept, kind: `unknown ${kept.kind}` }));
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
