import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { api } from "../../api/client";
import "../writes/kinds";
import { type Write, Writes, writeRetries } from "../writes/write-store";
import { boardPlaceWrite, type GivenUpPlace, refusePlace } from "./board-place";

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
