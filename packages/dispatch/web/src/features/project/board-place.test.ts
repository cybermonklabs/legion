import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles, UnloadTarget } from "../../__tests__/kept-sends-harness";
import { api, statusChangeRequest } from "../../api/client";
import type { StatusChangeInput } from "../../api/types";
import {
  answerStatusChanges,
  fixtureAnswer,
  never,
} from "../issue/parent-status/status-change-fixtures";
import "../writes/kinds";
import { WriteStorage } from "../writes/write-storage";
import { type Write, Writes, writeRetries, writesOf } from "../writes/write-store";
import {
  boardDropChangeWrite,
  boardPlaceWrite,
  type GivenUpPlace,
  movedOnTheBoard,
  placeNotKeptMessage,
  refusePlace,
} from "./board-place";

/** A page's query client with the reader signed in, whose login stamps each write and lets the
 *  store keep it for a reload. */
function signedIn(): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** The place of CORE-1 a drop gave up once its question closed with its chosen change out. */
const place: GivenUpPlace = { key: "CORE-1" };

/** What the board and the shell's Pending changes say of that place, as the reader reads it. */
const notKept =
  "The place you moved CORE-1 to was not kept, because its change landed after the question closed. Move it again on the board to place it.";

/** Presses the given-up place on `writes`, as the board presses it once the shell's Pending
 *  changes is to say it, and counts each attempt the store makes of it (`attempts`). */
function pressGivenUp(writes: Writes): { attempts: () => number; pressed: Promise<unknown> } {
  let attempts = 0;
  const pressed = writes.run({
    detail: place,
    kind: boardPlaceWrite,
    label: "CORE-1 moved on the board",
    method: "PATCH",
    presentation: "indicator",
    write: () => {
      attempts += 1;
      return refusePlace(place);
    },
  });
  return { attempts: () => attempts, pressed };
}

/** The one write `writes` holds. */
function row(writes: Writes): Write | undefined {
  return writes.rows()[0];
}

/** Why `write` was refused, in the words the shell's Pending changes says. */
function refusalOf(write: Write | undefined): string | undefined {
  return write?.status === "refused" ? write.refusal.message : undefined;
}

// The board writes no place once a chosen change lands after its question closed, and says so as
// one write the page refuses itself before anything goes out: the store holds it refused in the
// board's words, and nothing reached Dispatch.
test("a given-up place is refused at once in the board's words, and sends nothing", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send");
    const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
    try {
      const { pressed } = pressGivenUp(writes);
      const refusal = await pressed.then(
        () => undefined,
        (error: unknown) => error
      );
      expect(refusal instanceof Error ? refusal.message : refusal).toBe(notKept);
      expect(refusalOf(row(writes))).toBe(notKept);
      expect(send, "the given-up place sent a request").not.toHaveBeenCalled();
    } finally {
      writes.clear();
      send.mockRestore();
    }
  });
});

// The same attempt made again is refused the same way, so the kind offers no Retry
// (`writeRetries`), and a Retry pressed all the same makes no attempt: Discard, and a move of the
// card on the board, are what the reader can do.
test("a given-up place offers no Retry, and a Retry pressed anyway makes no attempt", async () => {
  await onFakeClock(async () => {
    const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
    try {
      const { attempts, pressed } = pressGivenUp(writes);
      await pressed.catch(() => undefined);
      const refused = row(writes);
      expect(
        refused === undefined ? undefined : writeRetries(refused),
        "the given-up place offered a Retry that cannot succeed"
      ).toBe(false);

      writes.retry(refused?.id ?? 0);
      await settle();
      expect(attempts(), "a Retry made the given-up place again").toBe(1);
      expect(row(writes)?.key, "a Retry made the place again under a new key").toBe(refused?.key);
      expect(refusalOf(row(writes))).toBe(notKept);
    } finally {
      writes.clear();
    }
  });
});

// Once the board has gone, the shell's Pending changes is what says the place was not kept, and a
// reload keeps that: the tab holds the write with its key alone, and the page the reload brings
// up takes it up again refused, in the board's words, with no Retry and nothing sent.
test("a reload keeps a given-up place and takes it up again, refused, from its key alone", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send");
    const tab = keptTab();
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    let after: Writes | undefined;
    try {
      await pressGivenUp(before).pressed.catch(() => undefined);
      const key = row(before)?.key ?? "";
      const kept = tab.kept(key) as { readonly detail?: unknown; readonly kind?: unknown };
      expect([kept?.kind, kept?.detail]).toEqual(["board-place", { key: "CORE-1" }]);

      // The reader reloads: the page's own store takes up what the tab kept.
      after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      const back = row(after);
      expect(back?.key).toBe(key);
      expect(refusalOf(back)).toBe(notKept);
      expect(back === undefined ? undefined : writeRetries(back)).toBe(false);
      expect(send, "the place taken up after the reload sent a request").not.toHaveBeenCalled();
    } finally {
      after?.clear();
      before.clear();
      send.mockRestore();
      tab.close();
    }
  });
});

/** The drop of ACME-2 whose question chose `include_parent`: the card, and the change. Its answer
 *  is the route's own as the real server wrote it (`fixtureAnswer`). */
const drop: GivenUpPlace = { key: "ACME-2" };
const chosen: StatusChangeInput = { include_parent: true, status: "in_progress" };

/** Presses the drop's chosen change on `writes`, as the board's question makes it
 *  (`useParentStatusMove`'s `change`): a write to the card's issue from its request alone, of the
 *  drop's own kind, whose record is the dropped card. */
function pressChosenChange(writes: Writes): Promise<unknown> {
  return writes.run({
    detail: drop,
    kind: boardDropChangeWrite,
    label: "ACME-2 set to In progress",
    presentation: "indicator",
    request: statusChangeRequest(drop.key, chosen),
    target: `issue:${drop.key}`,
  });
}

// The reader reloads while a drop's chosen change is out. The page the reload brings up takes the
// change up again and it lands, but no move of the board waits for it any more, to place the card
// or give its place up and say so (`givePlaceUp`): the change's kind reads every query again, as a
// plain write's landing that no press waits for does, and gives the place up itself, said in the
// shell's Pending changes as one refused write of the card's place, in the board's words, with no
// Retry. The page the reload brings up is the app's own store (`writesOf`), where that write is
// made, so the page before it kept the change in the tab's own sessionStorage.
test("a chosen change a reload took up says, once it lands, that the card's place was not kept", async () => {
  await onFakeClock(async () => {
    const statusChanges = answerStatusChanges()
      .mockImplementationOnce(never)
      .mockResolvedValue(fixtureAnswer("changed"));
    const before = new Writes(
      signedIn(),
      new WriteStorage(window.sessionStorage, new UnloadTarget()),
      memoryFiles()
    );
    const client = signedIn();
    const readAgain = spyOn(client, "invalidateQueries");
    try {
      void pressChosenChange(before).catch(() => {});
      await settle();

      // The reader reloads: the app's store takes up what the tab kept, and the change lands.
      const after = writesOf(client);
      after.resume("alice");
      await settle();
      expect(statusChanges.mock.calls.map(([key, input]) => [key, input])).toEqual([
        [drop.key, chosen],
        [drop.key, chosen],
      ]);
      expect(
        readAgain,
        "the landing no press waited for read nothing again"
      ).toHaveBeenCalledWith();
      const [said, ...more] = after.rows();
      expect(more).toEqual([]);
      expect([said?.kind, said?.detail, said?.label]).toEqual([
        "board-place",
        { key: drop.key },
        movedOnTheBoard(drop.key),
      ]);
      expect(refusalOf(said)).toBe(placeNotKeptMessage(drop.key));
      expect(said === undefined ? undefined : writeRetries(said)).toBe(false);
    } finally {
      writesOf(client).clear();
      before.clear();
    }
  });
});

// The same reload, but another person than the one who pressed the change is signed in by the
// time it lands: the page has read who is signed in again, and the store has not yet been told
// (`Writes.signedIn`), so the change still goes and lands. Its kind reads every query again, and
// says nothing of the card's place, as the board's own move says nothing then (`givePlaceUp`):
// nothing of it shows under the other person's login.
test("a chosen change a reload took up that lands while another person is signed in says nothing of the card's place", async () => {
  await onFakeClock(async () => {
    const statusChanges = answerStatusChanges()
      .mockImplementationOnce(never)
      .mockResolvedValue(fixtureAnswer("changed"));
    const before = new Writes(
      signedIn(),
      new WriteStorage(window.sessionStorage, new UnloadTarget()),
      memoryFiles()
    );
    const client = signedIn();
    const readAgain = spyOn(client, "invalidateQueries");
    try {
      void pressChosenChange(before).catch(() => {});
      await settle();

      // The reader reloads: the app's store takes up what the tab kept, and by the time the
      // change lands the page reads bob as the one signed in.
      const after = writesOf(client);
      after.resume("alice");
      client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "bob" });
      await settle();
      expect(statusChanges.mock.calls.map(([key, input]) => [key, input])).toEqual([
        [drop.key, chosen],
        [drop.key, chosen],
      ]);
      expect(
        readAgain,
        "the landing no press waited for read nothing again"
      ).toHaveBeenCalledWith();
      expect(
        after.rows(),
        "the landing of alice's change said her card's place under bob's login"
      ).toEqual([]);
    } finally {
      writesOf(client).clear();
      before.clear();
    }
  });
});

// A chosen change that lands while the board's move waits for it is that move's to finish: it
// places the card, or gives its place up and says so itself (`givePlaceUp`), and reads what the
// change wrote (`landStatusChange`). The change's kind says nothing of the place, and reads
// nothing again.
test("a chosen change that lands while its press waits says nothing of the card's place", async () => {
  await onFakeClock(async () => {
    const answer = fixtureAnswer("changed");
    answerStatusChanges().mockResolvedValue(answer);
    const client = signedIn();
    const readAgain = spyOn(client, "invalidateQueries");
    const writes = writesOf(client);
    try {
      expect(await pressChosenChange(writes)).toEqual(answer);
      await settle();
      expect(writes.rows(), "the landing the board's move waited for said the place").toEqual([]);
      expect(
        readAgain,
        "the landing the board's move waited for read every query"
      ).not.toHaveBeenCalledWith();
    } finally {
      writes.clear();
    }
  });
});
