import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { type KeptTab, keptTab, keyMinted, memoryFiles } from "../../__tests__/kept-sends-harness";
import { ApiError, api, NetworkError, type WriteBounds, type WriteRequest } from "../../api/client";
import { FIRST_BACKOFF_MS } from "../writes/keyed-write";
import type { KeptState } from "../writes/write-storage";
import "../writes/kinds";
import { type Write, Writes } from "../writes/write-store";
import { type BoardPlace, boardPlaceWrite, placeAttempt, yieldsToNewerMove } from "./board-place";

/** A page's query client with the reader signed in, whose login stamps each write and lets the
 *  store keep it for a reload. */
function signedIn(): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** The place a lane drop of CORE-1 makes: the card as the press read it, and the rank and
 *  priority chosen for the cell it was dropped in. */
const place: BoardPlace = {
  at: { priority: null, rank: "a", status: "in_progress" },
  input: { priority: 0, rank: { after: "CORE-3" } },
  key: "CORE-1",
};

/** CORE-1 as Dispatch answers a read of it: the card as the press of the place read it. */
const card = { ...place.at, key: "CORE-1" };

/** Presses the place `detail` on `writes`, as the board presses one: a write of the board's on
 *  the issue's line, made by an attempt that reads the card and then sends the PATCH. */
function pressPlace(writes: Writes, detail: BoardPlace = place): Promise<unknown> {
  return writes.run({
    detail,
    kind: boardPlaceWrite,
    label: "CORE-1 moved on the board",
    method: "PATCH",
    presentation: "indicator",
    target: "issue:CORE-1",
    write: (bounds) => placeAttempt(detail, bounds),
  });
}

/** The one write `writes` holds. */
function row(writes: Writes): Write | undefined {
  return writes.rows()[0];
}

// An attempt that ends without Dispatch's verdict is made again under the same key, and the
// first PATCH may have reached Dispatch though its connection failed: the card then stands at
// the very place this write set, so a read of it before the second attempt finds the card
// changed and refuses a place that landed. Only the attempt made where nothing has gone out
// under the key (`WriteBounds.carried`) reads and compares; Dispatch answers the repeat with
// what the first one did.
test("a place whose first PATCH fails at the connection is placed by the attempt after it, and reads the card once", async () => {
  await onFakeClock(async () => {
    // Dispatch takes the first PATCH and answers nothing, so from then on it holds the card at
    // the place this write set.
    let placedThere = false;
    const reads = spyOn(api, "getIssue").mockImplementation(
      async () => (placedThere ? { ...card, priority: 0, rank: "m" } : card) as never
    );
    let first = true;
    // The client tells `sent` as the request goes out, whatever becomes of it, which is how the
    // key comes to have carried a `PATCH` (`writeUnderKey`).
    const send = spyOn(api, "send").mockImplementation((async (
      request: WriteRequest,
      bounds: WriteBounds
    ) => {
      bounds.sent?.(request);
      placedThere = true;
      if (!first) return { key: "CORE-1", rank: "m" };
      first = false;
      throw new NetworkError("/api/v1/issues/CORE-1", new TypeError("failed"));
    }) as typeof api.send);
    const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
    try {
      const placed = pressPlace(writes);
      await settle();
      expect(send, "the place sent nothing before its read answered").toHaveBeenCalledTimes(1);
      await tick(FIRST_BACKOFF_MS);
      expect(await placed).toEqual({ key: "CORE-1", rank: "m" });
      expect(send).toHaveBeenCalledTimes(2);
      expect(reads, "the attempt made again read the card a second time").toHaveBeenCalledTimes(1);
    } finally {
      writes.clear();
      send.mockRestore();
      reads.mockRestore();
    }
  });
});

/** The PATCH a place of `place` sends, as the store keeps it once it has gone out. */
const placePatch: WriteRequest = {
  body: { priority: 0, rank: { after: "CORE-3" } },
  method: "PATCH",
  path: "/api/v1/issues/CORE-1",
};

/** Keeps in `tab`, under `key`, the place a reload interrupted once a PATCH of it had gone out
 *  under that key (`carried`), standing as `state` says. */
function keepPlaceUnder(tab: KeptTab, key: string, state: KeptState): void {
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: "PATCH",
      detail: place,
      key,
      keyed: true,
      kind: boardPlaceWrite.name,
      label: "CORE-1 moved on the board",
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request: placePatch,
      sent: true,
      state,
      target: "issue:CORE-1",
      version: 1,
    })
  );
}

// A reload takes up a place whose PATCH had gone out under its key: the attempt it is made
// again by sends that PATCH again under that key, which Dispatch answers with what the first
// one did. Nothing is read: the card may stand at this place already.
test("a resumed place whose PATCH had gone out sends it again and reads nothing", async () => {
  await onFakeClock(async () => {
    const reads = spyOn(api, "getIssue").mockResolvedValue(card as never);
    const tab = keptTab();
    const key = keyMinted(Date.now());
    keepPlaceUnder(tab, key, { status: "sending" });
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1", rank: "m" } as never);
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      writes.resume("alice");
      await settle();
      expect(send.mock.calls.map(([request]) => request)).toEqual([placePatch]);
      expect(reads, "the resumed place read the card again").not.toHaveBeenCalled();
      expect(writes.rows()).toEqual([]);
    } finally {
      writes.clear();
      send.mockRestore();
      reads.mockRestore();
      tab.close();
    }
  });
});

// The same place, refused by Dispatch's verdict and taken up by a reload: its Retry goes under
// a new key, which is the person's action anew rather than a repeat of the first, so it reads
// the card and compares it again and writes nothing where the card no longer stands as the
// press read it. Only an attempt under the key a PATCH of this place went out under sends with
// no read.
test("a resumed place retried under a new key reads and compares the card again", async () => {
  await onFakeClock(async () => {
    // Another tab ranked the card since the place was refused.
    const reads = spyOn(api, "getIssue").mockResolvedValue({ ...card, rank: "z" } as never);
    const tab = keptTab();
    const key = keyMinted(Date.now());
    keepPlaceUnder(tab, key, {
      refusal: {
        code: "RANK_INPUT",
        kind: "api",
        message: "rank neighbours are not ordered",
        status: 400,
      },
      status: "refused",
    });
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1", rank: "m" } as never);
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      writes.resume("alice");
      await settle();
      const refused = row(writes);
      expect(refused?.status).toBe("refused");

      writes.retry(refused?.id ?? 0);
      await settle();
      expect(
        reads,
        "the Retry under a new key sent its PATCH without reading"
      ).toHaveBeenCalledWith("CORE-1", expect.objectContaining({ key: expect.any(String) }));
      expect(send, "the Retry wrote a place for a card that had changed").not.toHaveBeenCalled();
      const retried = row(writes);
      expect(retried?.key, "the Retry went under the refused write's key").not.toBe(refused?.key);
      expect(retried?.status === "refused" ? retried.refusal.message : undefined).toBe(
        "CORE-1 changed since you moved it, so the place you moved it to was not kept."
      );
    } finally {
      writes.clear();
      send.mockRestore();
      reads.mockRestore();
      tab.close();
    }
  });
});

// A Retry of a place Dispatch refused goes under a new key, so it is the person's action anew
// rather than a repeat of the first: it reads the card and compares it again, and writes nothing
// where the card no longer stands as the press read it.
test("a Retry of a refused place under a new key reads and compares the card again", async () => {
  await onFakeClock(async () => {
    const reads = spyOn(api, "getIssue").mockResolvedValue(card as never);
    const send = spyOn(api, "send").mockRejectedValue(
      new ApiError(400, { code: "RANK_INPUT", error: "rank neighbours are not ordered" })
    );
    const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
    try {
      await pressPlace(writes).catch(() => undefined);
      expect(reads).toHaveBeenCalledTimes(1);
      const refused = row(writes);
      expect(refused?.status).toBe("refused");

      // Another tab ranked the card meanwhile, so the Retry's own read refuses the place.
      reads.mockResolvedValue({ ...card, rank: "z" } as never);
      writes.retry(refused?.id ?? 0);
      await settle();
      expect(
        reads,
        "the Retry under a new key sent its PATCH without reading"
      ).toHaveBeenCalledTimes(2);
      expect(send, "the Retry wrote a place for a card that had changed").toHaveBeenCalledTimes(1);
      expect(row(writes)?.key, "the Retry went under the refused write's key").not.toBe(
        refused?.key
      );
      const retried = row(writes);
      expect(retried?.status === "refused" ? retried.refusal.message : undefined).toBe(
        "CORE-1 changed since you moved it, so the place you moved it to was not kept."
      );
    } finally {
      writes.clear();
      send.mockRestore();
      reads.mockRestore();
    }
  });
});

// A place a newer move of the card supersedes writes nothing: it answers as a place with no
// answer to give, which the store meets with a read of every query the app holds, as it meets a
// landing Dispatch had no answer for - one that may have written the card. Nothing of this one
// went out, and the newer move writes the card and reads the lists after it, so its kind reads
// nothing again for it.
test("a place that yielded to a newer move reads no query of the app again", async () => {
  await onFakeClock(async () => {
    const reads = spyOn(api, "getIssue").mockResolvedValue(card as never);
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1", rank: "m" } as never);
    const client = signedIn();
    const refreshed = spyOn(client, "invalidateQueries");
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    try {
      const superseded = yieldsToNewerMove({ ...place }, () => true);
      const placed = pressPlace(writes, superseded);
      await settle();
      expect(await placed, "a place that yields gives no answer").toBeNull();
      expect(send, "the yielded place sent its PATCH").not.toHaveBeenCalled();
      expect(reads, "the yielded place read the card").not.toHaveBeenCalled();
      expect(refreshed, "the yielded place read the app's queries again").not.toHaveBeenCalled();
    } finally {
      writes.clear();
      send.mockRestore();
      reads.mockRestore();
      refreshed.mockRestore();
    }
  });
});

// The reader can begin a newer move of the card while the place's read of that card is out: the
// place is not the card's newest from that moment, and nothing of it has gone out until the
// PATCH. So it asks again after the read and the compare, and writes nothing.
test("a place a newer move supersedes while its read of the card is out writes nothing", async () => {
  await onFakeClock(async () => {
    const answered = Promise.withResolvers<unknown>();
    const reads = spyOn(api, "getIssue").mockImplementation(() => answered.promise as never);
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1", rank: "m" } as never);
    const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
    let newer = false;
    try {
      const superseded = yieldsToNewerMove({ ...place }, () => newer);
      const placed = pressPlace(writes, superseded);
      await settle();
      expect(reads, "the place read the card at its turn").toHaveBeenCalledTimes(1);
      // The reader drags the card again while that read is out.
      newer = true;
      answered.resolve(card);
      await settle();
      expect(await placed, "a place that yields gives no answer").toBeNull();
      expect(send, "the place a newer move superseded sent its PATCH").not.toHaveBeenCalled();
    } finally {
      writes.clear();
      send.mockRestore();
      reads.mockRestore();
    }
  });
});
