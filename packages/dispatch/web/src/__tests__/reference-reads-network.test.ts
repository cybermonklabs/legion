import { expect, spyOn, test } from "bun:test";
import { requestsThatReachedNetwork } from "./network";
import { api } from "./shared-api";

// What these rows claim is how the suite's network (`network.ts`) answers a read of several
// records (`GET /api/v1/reference-reads`): each member by its single read's api method, called as
// the read is sent, so a spy that stood then answers it however late MSW runs the handler - tens
// of milliseconds after the send, by when a row that ended has restored its spies - while a member
// whose method nothing answers still reaches the network and fails its test. Each row sends its
// read through `api.getReferenceReads`, as a page's loader does
// (`features/refs/reference-reads-together.ts`).

/** The single read each row sends inside its read of several records: an ask's thread, which
 *  `api.getAsk` reads. */
const ASK_READ = "/api/v1/asks/ask-x";

/** The page's client bound to a person's read: a page's loader sends its read of several records
 *  through the client of the read it is for (`ReadsTogether`). */
const interactive = api.reading({ purpose: "interactive" });

/** What a row's spy of `api.getAsk` answers, the member's body: nothing reads its shape here, so
 *  it carries only what tells one answer from another. */
function thread(question: string) {
  return { answers: [], ask: { id: "ask-x", question }, edits: [] };
}

/** The member a read of several records carries for `ASK_READ` where `body` answered it. */
function answered(body: Record<string, unknown>) {
  return { body, read: ASK_READ, status: 200 };
}

test("a member is answered by the spy that stood as its read was sent, though the row restores it before the handler runs", async () => {
  const body = thread("Ship behind a flag?");
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(body as never);
  const sent = interactive.getReferenceReads([ASK_READ]);
  // MSW runs the read's handler well after this line, as it ran after a row whose page sent its
  // read as the row ended: the spy is gone by then.
  getAsk.mockRestore();
  expect((await sent).items).toEqual([answered(body)]);
  expect(requestsThatReachedNetwork()).toEqual([]);
});

test("a member whose single read nothing answers still reaches the network and is reported", async () => {
  // No spy answers `api.getAsk`, so the member's own read goes to `fetch`, where no handler
  // answers it and the network errors it. What the read of several then answers for that member
  // is that failure, which this row does not read.
  await interactive.getReferenceReads(["/api/v1/asks/ask-unmocked"]).catch(() => undefined);
  // Reading the report empties it, so the preload's `afterEach` then finds no request and does
  // not fail this row for the one asserted here.
  expect(requestsThatReachedNetwork()).toEqual(["GET /api/v1/asks/ask-unmocked"]);
});

test("two reads of the same records sent in a row are each answered as the spy answered at its own send, in order", async () => {
  const first = thread("Ship behind a flag?");
  const second = thread("Ship to every region?");
  const getAsk = spyOn(api, "getAsk")
    .mockResolvedValueOnce(first as never)
    .mockResolvedValueOnce(second as never);
  const sentFirst = interactive.getReferenceReads([ASK_READ]);
  const sentSecond = interactive.getReferenceReads([ASK_READ]);
  // Both handlers run after this line, and each finds the members started for its own request by
  // the request's list of reads, which the two share.
  getAsk.mockRestore();
  expect((await sentFirst).items).toEqual([answered(first)]);
  expect((await sentSecond).items).toEqual([answered(second)]);
  expect(requestsThatReachedNetwork()).toEqual([]);
});

test("a row's own answer to the read of several records starts no member, and its restore brings back the members started as each read is sent", async () => {
  const body = thread("Ship behind a flag?");
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(body as never);
  try {
    const page = { items: [], limit: 0, offset: 0, total: 0 };
    const reads = spyOn(api, "getReferenceReads").mockResolvedValue(page as never);
    try {
      expect(await interactive.getReferenceReads([ASK_READ])).toEqual(page);
      expect(getAsk).not.toHaveBeenCalled();
    } finally {
      reads.mockRestore();
    }
    const sent = interactive.getReferenceReads([ASK_READ]);
    // Asked for as the read is sent, before MSW could run its handler.
    expect(getAsk).toHaveBeenCalledTimes(1);
    expect((await sent).items).toEqual([answered(body)]);
  } finally {
    getAsk.mockRestore();
  }
});

test("a row's spy of the read of several records that calls through still starts each member as the read is sent", async () => {
  const body = thread("Ship behind a flag?");
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(body as never);
  const reads = spyOn(api, "getReferenceReads");
  try {
    const sent = interactive.getReferenceReads([ASK_READ]);
    // Asked for as the read is sent, before MSW could run its handler.
    expect(getAsk).toHaveBeenCalledTimes(1);
    expect((await sent).items).toEqual([answered(body)]);
    expect(reads).toHaveBeenCalledTimes(1);
  } finally {
    reads.mockRestore();
    getAsk.mockRestore();
  }
});
