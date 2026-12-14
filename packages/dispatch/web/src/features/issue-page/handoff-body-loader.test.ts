import { describe, expect, spyOn, test } from "bun:test";
import { HANDOFF_BODIES_MAX_IDS } from "@legion/contracts";
import { type QueryClient, QueryObserver } from "@tanstack/react-query";
import { http } from "msw";

import { jump, onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../__tests__/shared-api";
import { type Admission, backgroundAdmission } from "../../api/background-admission";
import { DispatchQueryClient } from "../../api/query-client";
import type { HandoffBodies } from "../../api/types";
import { HandoffBodyLoader, handoffBodyKey, handoffBodyQuery } from "./handoff-body-loader";

// The history tells the loader its observer band, scrolls, drawn answers, landing and Retry.
// Table B covers the original behavior. Q/O/W/R rows cover queued/out/waiting/requeued ids
// across those events; some cells reuse the B rows. Each row moves its own fake clock.
// Layout eligibility filters re-requests without changing the observer's band.

const KEY = "ACME-1";

/** The ids of `count` handoffs from `h<from>` on, in the order the history draws their entries,
 *  newest first. */
function handoffIds(count: number, from = 1): string[] {
  return Array.from({ length: count }, (_, index) => `h${from + index}`);
}

function bodyOf(id: string): string {
  return JSON.stringify({ summary: `The body of ${id}` });
}

interface Asked {
  readonly ids: readonly string[];
  readonly key: string;
  /** Answers each id asked with its body, but each of `left`, which the answer names as left,
   *  and each of `missing`, whose body is `null`, as for an id that is no handoff of the issue. */
  readonly answer: (left?: readonly string[], missing?: readonly string[]) => Promise<void>;
  readonly fail: () => Promise<void>;
}

interface Loading {
  readonly asked: Asked[];
  readonly client: QueryClient;
  readonly loader: HandoffBodyLoader;
  readonly idsOf: (index: number) => readonly string[] | undefined;
  readonly held: (id: string) => boolean;
}

/** Runs `body` on the fake clock with a loader of `KEY`; `eligibleLeft`, where given, filters
 *  previously waiting ids by current layout without changing band membership or sending reads. */
async function withLoader(
  body: (loading: Loading) => Promise<void>,
  eligibleLeft?: (ids: readonly string[]) => readonly string[]
): Promise<void> {
  const asked: Asked[] = [];
  const read = spyOn(api, "getHandoffBodies").mockImplementation((key, ids) => {
    const { promise, reject, resolve } = Promise.withResolvers<HandoffBodies>();
    asked.push({
      answer: async (left = [], missing = []) => {
        resolve({
          bodies: ids
            .filter((id) => !left.includes(id))
            .map((id) => ({ body: missing.includes(id) ? null : bodyOf(id), id })),
          left: ids.filter((id) => left.includes(id)),
        });
        await settle();
      },
      fail: async () => {
        reject(new Error("the bodies are down"));
        await settle();
      },
      ids: [...ids],
      key,
    });
    return promise;
  });
  const client = new DispatchQueryClient();
  const loader = new HandoffBodyLoader(KEY, client, eligibleLeft);
  await onFakeClock(async () => {
    try {
      await body({
        asked,
        client,
        held: (id) => client.getQueryData(handoffBodyKey(id)) !== undefined,
        idsOf: (index) => asked[index]?.ids,
        loader,
      });
    } finally {
      loader.close();
      read.mockRestore();
      client.clear();
    }
  });
}

describe("the loader asks as its table says", () => {
  test("B1: it starts with 6 entries in the band: one request for the 6 ids, in the order drawn", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.landed();
      loader.band(handoffIds(6));
      expect(asked).toHaveLength(1);
      expect(asked[0]?.key).toBe(KEY);
      expect(idsOf(0)).toEqual(handoffIds(6));
      await asked[0]?.answer();
      await tick(3_000);
      expect(asked, "a request of every body answered was followed by another").toHaveLength(1);
    });
  });

  test("B2: it starts with 25 in the band, then the reader scrolls: 20 ids, and the other 5 at the scroll", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(25));
      loader.landed();
      expect(HANDOFF_BODIES_MAX_IDS).toBe(20);
      expect(idsOf(0)).toEqual(handoffIds(HANDOFF_BODIES_MAX_IDS));
      await asked[0]?.answer();
      expect(asked, "the entries past 20 were asked for with no scroll").toHaveLength(1);
      loader.scrolled();
      expect(idsOf(1)).toEqual(handoffIds(5, 21));
    });
  });

  test("B3: the same, no scroll: the other 5 two seconds after the first answer is drawn", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(25));
      loader.landed();
      await asked[0]?.answer();
      await tick(3_000);
      expect(asked, "the entries past 20 were asked for before the answer was drawn").toHaveLength(
        1
      );
      loader.drawn();
      await tick(1_900);
      expect(asked, "the entries past 20 were asked for sooner than 2 s").toHaveLength(1);
      await tick(200);
      expect(idsOf(1)).toEqual(handoffIds(5, 21));
    });
  });

  test("B4: an answer leaves 2 ids: they are sent at the next scroll, or 2 seconds after the answer is drawn", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(6));
      loader.landed();
      await asked[0]?.answer(["h5", "h6"]);
      expect(asked, "the ids left were asked for at once").toHaveLength(1);
      loader.scrolled();
      expect(idsOf(1)).toEqual(["h5", "h6"]);
      await asked[1]?.answer();
    });
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(6));
      loader.landed();
      await asked[0]?.answer(["h5", "h6"]);
      loader.drawn();
      await tick(1_900);
      expect(asked, "the ids left were asked for sooner than 2 s").toHaveLength(1);
      await tick(200);
      expect(idsOf(1)).toEqual(["h5", "h6"]);
    });
  });

  test("B5: a left id's entry goes out of the band before that: it is not sent, and it is sent at once when the entry comes back", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(6));
      loader.landed();
      await asked[0]?.answer(["h5", "h6"]);
      loader.band(handoffIds(5));
      loader.drawn();
      await tick(2_100);
      expect(idsOf(1), "an id whose entry left the band was asked for").toEqual(["h5"]);
      await asked[1]?.answer();
      loader.scrolled();
      await tick(3_000);
      expect(asked).toHaveLength(2);
      loader.band(handoffIds(6));
      expect(idsOf(2), "the entry come back into the band was not asked for at once").toEqual([
        "h6",
      ]);
    });
  });

  test("B6: a scroll brings a new entry into the band: its id is sent in that frame, one request for all that came in", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(2));
      loader.landed();
      await asked[0]?.answer();
      loader.scrolled();
      expect(asked, "a scroll with nothing left to ask sent a request").toHaveLength(1);
      loader.band(handoffIds(4));
      expect(idsOf(1)).toEqual(["h3", "h4"]);
      expect(asked).toHaveLength(2);
    });
  });

  test("B7: ids come in while a request is out: they are sent when the answer is in, in one request", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(2));
      loader.landed();
      loader.band(handoffIds(3));
      loader.band(handoffIds(4));
      loader.scrolled();
      expect(asked, "a second request went out while the first was").toHaveLength(1);
      await asked[0]?.answer();
      expect(idsOf(1)).toEqual(["h3", "h4"]);
      expect(asked).toHaveLength(2);
    });
  });

  test("B8: a request fails, then Retry on one entry: each of its ids is failed, and Retry sends one request for those still drawn", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      let told = 0;
      const stop = loader.subscribe(() => {
        told += 1;
      });
      loader.band(handoffIds(3));
      loader.landed();
      expect(loader.state("h2").reading).toBe(true);
      told = 0;
      await asked[0]?.fail();
      expect(told, "the entries were not told of the failure").toBeGreaterThan(0);
      for (const id of handoffIds(3)) {
        expect(loader.state(id), `the state of ${id}`).toEqual({ failures: 1, reading: false });
      }
      await tick(3_000);
      loader.scrolled();
      expect(asked, "a failed request was sent again with no Retry").toHaveLength(1);

      loader.band(["h1", "h3"]);
      loader.retry("h3");
      expect(idsOf(1)).toEqual(["h1", "h3"]);
      expect(loader.state("h1").reading).toBe(true);
      expect(loader.state("h3")).toEqual({ failures: 1, reading: true });
      loader.retry("h1");
      loader.retry("h3");
      expect(asked, "a Retry pressed while its read is out sent another").toHaveLength(2);
      await asked[1]?.answer();
      expect(held("h1") && held("h3")).toBe(true);
      expect(loader.state("h3")).toEqual({ failures: 0, reading: false });
      expect(loader.state("h2"), "an entry no longer drawn was read again").toEqual({
        failures: 1,
        reading: false,
      });
      expect(held("h2")).toBe(false);
      stop();
    });
  });

  test("B9: an answer holds null for an id: that id is failed", async () => {
    await withLoader(async ({ asked, held, loader }) => {
      loader.band(handoffIds(3));
      loader.landed();
      await asked[0]?.answer([], ["h2"]);
      expect(loader.state("h2")).toEqual({ failures: 1, reading: false });
      expect(held("h2")).toBe(false);
      expect(held("h1") && held("h3")).toBe(true);
      expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
    });
  });

  test("B10: an entry whose body is held is drawn again: nothing is sent", async () => {
    await withLoader(async ({ asked, client, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.answer();
      loader.band([]);
      loader.band(["h1"]);
      loader.scrolled();
      loader.drawn();
      await tick(3_000);
      expect(asked, "a body held was asked for again").toHaveLength(1);
      loader.close();
      const again = new HandoffBodyLoader(KEY, client);
      try {
        again.band(["h1"]);
        again.landed();
        expect(asked, "a body held was asked for again by the next loader").toHaveLength(1);
      } finally {
        again.close();
      }
    });
  });

  test("B11: a folded handoff, then the reader opens it: nothing is sent while it is folded, and its id at once when opened", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      expect(idsOf(0)).toEqual(["h1"]);
      await asked[0]?.answer();
      loader.drawn();
      loader.scrolled();
      await tick(3_000);
      expect(asked, "the folded handoff's body was asked for").toHaveLength(1);
      loader.band(["h1", "h2"]);
      expect(idsOf(1)).toEqual(["h2"]);
    });
  });

  test("B12: an address names a handoff: the loader starts only after the landing, and that id is the first of the request", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(3));
      loader.drawn();
      loader.scrolled();
      await tick(3_000);
      expect(asked, "the loader asked before the history landed").toHaveLength(0);
      loader.landed("h3");
      expect(idsOf(0)).toEqual(["h3", "h1", "h2"]);
      expect(asked).toHaveLength(1);
    });
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.landed("h9");
      expect(asked, "the loader asked before the band was told").toHaveLength(0);
      loader.band(["h1", "h9", "h2"]);
      expect(idsOf(0)).toEqual(["h9", "h1", "h2"]);
      expect(asked).toHaveLength(1);
    });
  });

  test("B13: Details shuts with a request out and a timer set: nothing more is sent, and the answer is kept when it comes", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(handoffIds(25));
      loader.landed();
      await asked[0]?.answer();
      loader.drawn();
      loader.band(handoffIds(26));
      expect(idsOf(1)).toEqual(["h26"]);
      loader.close();
      await tick(3_000);
      loader.scrolled();
      loader.band(handoffIds(27));
      loader.retry("h21");
      expect(asked, "a shut loader sent a request").toHaveLength(2);
      await asked[1]?.answer();
      expect(held("h26"), "the answer that came after Details shut was dropped").toBe(true);
      await tick(3_000);
      expect(asked).toHaveLength(2);
    });
  });

  test("B14: a handoff arrives live in the band: its id is sent at once", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.answer();
      loader.drawn();
      loader.band(["h2", "h1"]);
      expect(idsOf(1)).toEqual(["h2"]);
      expect(asked).toHaveLength(2);
    });
  });

  // A body stays while an entry draws it, and the cache lets one go that no entry has drawn for
  // its default 5 minutes, so the bodies held are those drawn lately and not every body the tab
  // read; the loader asks for such a body again once its entry is drawn in the band again.
  test("B15: a body no entry draws is let go after the cache's 5 minutes, and asked for again when its entry is drawn", async () => {
    await withLoader(async ({ asked, client, held, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.answer();
      const drawing = new QueryObserver(client, handoffBodyQuery("h1"));
      const stop = drawing.subscribe(() => {});
      try {
        loader.band(["h1"]);
        await jump(299_000);
        expect(held("h2"), "a body no entry draws was let go within 5 minutes").toBe(true);
        await jump(2_000);
        expect(held("h2"), "a body no entry draws was kept past 5 minutes").toBe(false);
        expect(held("h1"), "a body an entry draws was let go").toBe(true);
      } finally {
        stop();
      }
      await jump(299_000);
      expect(held("h1"), "a body was let go within 5 minutes of its entry going").toBe(true);
      await jump(2_000);
      expect(held("h1"), "a body was kept past 5 minutes after its entry went").toBe(false);
      expect(asked, "a body let go was asked for again with no entry drawn").toHaveLength(1);
      loader.band(["h1", "h2"]);
      expect(idsOf(1)).toEqual(["h1", "h2"]);
    });
  });

  // The ids past one request's limit, and those an answer leaves, are of fields drawn open within
  // one screen of Details' view, since the band holds no other. Each shows its loading line until
  // its body comes, and the person who drew it open waits on it. So the request sent for them two
  // seconds after the answer is drawn is the person's read, which waits for no budget of
  // background starts. Here that budget hands out none, as where the browser's storage refused
  // it: the request goes at once all the same, and the bodies it brings are held for the fields.
  test("B16: with a budget that hands out no start, the ids past 20 are asked for two seconds after the answer is drawn, as the person's read, and held", async () => {
    const sent: { readonly ids: readonly string[]; readonly read: string | null }[] = [];
    answerRequests(
      http.get(`/api/v1/issues/${KEY}/handoffs/bodies`, ({ request }) => {
        const ids = new URL(request.url).searchParams.get("ids")?.split(",") ?? [];
        sent.push({ ids, read: request.headers.get("Dispatch-Web-Read") });
        return Response.json({
          bodies: ids.map((id) => ({ body: bodyOf(id), id })),
          left: [],
        } satisfies HandoffBodies);
      })
    );
    let waited = 0;
    const admit = spyOn(backgroundAdmission, "admit").mockImplementation(({ signal }) => {
      waited += 1;
      const { promise, reject } = Promise.withResolvers<Admission>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    });
    const client = new DispatchQueryClient();
    const loader = new HandoffBodyLoader(KEY, client);
    const held = (id: string) => client.getQueryData(handoffBodyKey(id)) !== undefined;
    await onFakeClock(async () => {
      try {
        loader.band(handoffIds(25));
        loader.landed();
        await tick(0);
        expect(handoffIds(HANDOFF_BODIES_MAX_IDS).every(held)).toBe(true);
        loader.drawn();
        await tick(2_100);
        expect({ sent, waited }).toEqual({
          sent: [
            { ids: handoffIds(HANDOFF_BODIES_MAX_IDS), read: "interactive" },
            { ids: handoffIds(5, 21), read: "interactive" },
          ],
          waited: 0,
        });
        expect(handoffIds(5, 21).filter((id) => !held(id))).toEqual([]);
      } finally {
        loader.close();
        admit.mockRestore();
        client.clear();
      }
    });
  });

  // A commit can push entries out of one screen of the view, and the 2 s wait can end before the
  // browser's observer reports it. A pure layout filter excludes those ids from this request,
  // while leaving the observer's band and the excluded ids' waiting work intact.
  test("a commit pushes 2 left ids' entries out of the band before the observer reports it: layout is checked as the wait ends, and only the eligible left id is sent", async () => {
    let checked = 0;
    await withLoader(
      async ({ asked, idsOf, loader }) => {
        loader.band(handoffIds(6));
        loader.landed();
        await asked[0]?.answer(["h4", "h5", "h6"]);
        loader.drawn();
        await tick(1_900);
        expect(checked, "layout was checked before the wait ended").toBe(0);
        expect(asked, "the ids left were asked for sooner than 2 s").toHaveLength(1);
        await tick(200);
        expect(
          idsOf(1),
          "an id whose entry the commit pushed out of the band was asked for"
        ).toEqual(["h4"]);
        expect(checked, "layout was not checked as the wait ended").toBe(1);
      },
      (ids) => {
        checked += 1;
        return ids.filter((id) => id === "h4");
      }
    );
    // Without a layout filter, the same answer and wait request every left id, h5 and h6 included.
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(handoffIds(6));
      loader.landed();
      await asked[0]?.answer(["h4", "h5", "h6"]);
      loader.drawn();
      await tick(2_100);
      expect(idsOf(1)).toEqual(["h4", "h5", "h6"]);
    });
  });

  test("layout-disqualified left ids stay waiting and are requested after layout returns without another band report", async () => {
    let near = false;
    await withLoader(
      async ({ asked, held, idsOf, loader }) => {
        loader.band(["h1", "h2"]);
        loader.landed();
        await asked[0]?.answer(["h2"]);
        loader.drawn();
        await tick(2_100);
        expect(asked, "a layout-disqualified id was requested as the wait ended").toHaveLength(1);
        loader.scrolled();
        expect(asked, "a layout-disqualified id was requested at a scroll").toHaveLength(1);

        near = true;
        loader.scrolled();
        expect(idsOf(1), "layout exclusion lost the waiting id").toEqual(["h2"]);
        expect(asked).toHaveLength(2);
        await asked[1]?.answer();
        expect(held("h1") && held("h2")).toBe(true);
      },
      (ids) => (near ? ids : [])
    );
  });

  test("left ids are checked when their request can send, not while another request is out", async () => {
    let near = true;
    await withLoader(
      async ({ asked, idsOf, loader }) => {
        loader.band(["h1", "h2"]);
        loader.landed();
        await asked[0]?.answer(["h2"]);
        loader.band(["h1", "h2", "h3"]);
        expect(idsOf(1)).toEqual(["h3"]);
        loader.scrolled();
        expect(asked, "waiting work sent while another request was out").toHaveLength(2);

        near = false;
        await asked[1]?.answer();
        expect(asked, "the request used layout from the earlier scroll").toHaveLength(2);
        near = true;
        loader.scrolled();
        expect(idsOf(2)).toEqual(["h2"]);
        expect(asked).toHaveLength(3);
      },
      (ids) => (near ? ids : [])
    );
  });

  test("a failed id retried then left stays reading when requeued while another request is out", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });
      loader.retry("h1");
      expect(idsOf(1)).toEqual(["h1"]);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[1]?.answer(["h1"]);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });

      loader.band(["h1", "h2"]);
      expect(idsOf(2)).toEqual(["h2"]);
      loader.scrolled();
      expect(asked, "the requeued retry sent while another request was out").toHaveLength(3);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      loader.retry("h1");
      expect(asked, "Retry sent a duplicate of the requeued retry").toHaveLength(3);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[2]?.answer();
      expect(idsOf(3)).toEqual(["h1"]);
      expect(asked).toHaveLength(4);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[3]?.answer();
      expect(held("h1")).toBe(true);
      expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
    });
  });

  test("a layout-disqualified retried id returns to idle and stays waiting for a later eligible scroll", async () => {
    let near = false;
    await withLoader(
      async ({ asked, idsOf, loader }) => {
        loader.band(["h1"]);
        loader.landed();
        await asked[0]?.fail();
        loader.retry("h1");
        await asked[1]?.answer(["h1"]);
        loader.scrolled();
        expect(asked, "layout-disqualified retry work was requested").toHaveLength(2);
        expect(loader.state("h1")).toEqual({ failures: 1, reading: false });

        near = true;
        loader.scrolled();
        expect(idsOf(2)).toEqual(["h1"]);
        expect(asked).toHaveLength(3);
        expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
        await asked[2]?.answer();
        expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
      },
      (ids) => (near ? ids : [])
    );
  });

  test("Q.band: observer removes a queued non-first id before it can send, and re-entry requests it once", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      loader.band(["h1", "h2", "h3"]);
      loader.band(["h1", "h2"]);
      expect(asked).toHaveLength(1);
      await asked[0]?.answer();
      expect(idsOf(1), "a queued id removed from the band was still requested").toEqual(["h2"]);
      expect(asked).toHaveLength(2);
      await asked[1]?.answer();
      expect(held("h1") && held("h2")).toBe(true);
      expect(held("h3")).toBe(false);

      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(2), "a re-entered id was not requested once").toEqual(["h3"]);
      expect(asked).toHaveLength(3);
      await asked[2]?.answer();
      expect(held("h3")).toBe(true);
      expect(asked).toHaveLength(3);
    });
  });

  test("Q.drawn: drawn-answer timer does not bypass an outstanding request while ids are queued", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.answer(["h2"]);
      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(1)).toEqual(["h3"]);
      loader.band(["h1", "h2", "h3", "h4"]);
      loader.drawn();
      await tick(2_100);
      expect(asked, "drawn-answer timer bypassed an outstanding request").toHaveLength(2);
      await asked[1]?.answer();
      expect(idsOf(2)).toEqual(["h2", "h4"]);
      expect(asked).toHaveLength(3);
    });
  });

  test("Q.landed: queued ids wait for the landing, the named address leads, and repeated landing starts no second read", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1", "h2", "h3"]);
      loader.scrolled();
      await tick(3_000);
      expect(asked, "queued ids were sent before the history landed").toHaveLength(0);
      loader.landed("h3");
      expect(idsOf(0)).toEqual(["h3", "h1", "h2"]);
      loader.band(["h1", "h2", "h3", "h4", "h5"]);
      loader.landed("h5");
      loader.landed();
      expect(asked, "repeated landing started a second read").toHaveLength(1);
      await asked[0]?.answer();
      expect(idsOf(1), "repeated landing moved a queued id").toEqual(["h4", "h5"]);
      expect(asked).toHaveLength(2);
    });
  });

  test("Q.retry: repeated Retry on already queued failed work does not duplicate requests", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.fail();
      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(1)).toEqual(["h3"]);
      loader.retry("h1");
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      expect(loader.state("h2")).toEqual({ failures: 1, reading: true });
      loader.retry("h1");
      loader.retry("h2");
      expect(asked, "repeated Retry on queued work started a second request").toHaveLength(2);
      await asked[1]?.answer();
      expect(idsOf(2)).toEqual(["h1", "h2"]);
      expect(asked).toHaveLength(3);
      await asked[2]?.answer();
      expect(held("h1") && held("h2") && held("h3")).toBe(true);
      expect(asked).toHaveLength(3);
    });
  });

  test("Q.answered: blocking answer sends queued ids in drawn order within MAX_IDS", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      const queued = handoffIds(23, 2);
      loader.band(["h1", ...queued]);
      expect(asked).toHaveLength(1);
      await asked[0]?.answer();
      expect(idsOf(1)).toEqual(handoffIds(HANDOFF_BODIES_MAX_IDS, 2));
      expect(asked).toHaveLength(2);
      await asked[1]?.answer();
      expect(asked, "overflow past MAX_IDS sent before scroll or drawn wait").toHaveLength(2);
      loader.scrolled();
      expect(idsOf(2)).toEqual(["h22", "h23", "h24"]);
    });
  });

  test("Q.refused: blocking refusal still progresses queued ids once without failing them", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      loader.band(["h1", "h2", "h3"]);
      await asked[0]?.fail();
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });
      expect(idsOf(1)).toEqual(["h2", "h3"]);
      expect(loader.state("h2")).toEqual({ failures: 0, reading: true });
      expect(loader.state("h3")).toEqual({ failures: 0, reading: true });
      await asked[1]?.answer();
      expect(held("h2") && held("h3")).toBe(true);
      expect(held("h1")).toBe(false);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });
      expect(asked).toHaveLength(2);
    });
  });

  test("Q.close: closing while ids are queued prevents sending them while caching the in-flight answer", async () => {
    await withLoader(async ({ asked, held, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      loader.band(["h1", "h2", "h3"]);
      loader.close();
      await asked[0]?.answer();
      expect(held("h1")).toBe(true);
      expect(held("h2") || held("h3")).toBe(false);
      expect(asked, "queued ids were sent after close").toHaveLength(1);
    });
  });

  test("Q.eligibility: newly queued ids follow the observer band and are not filtered by eligibleLeft", async () => {
    await withLoader(
      async ({ asked, idsOf, loader }) => {
        loader.band(["h1"]);
        loader.landed();
        loader.band(["h1", "h2", "h3"]);
        await asked[0]?.answer();
        expect(idsOf(1)).toEqual(["h2", "h3"]);
      },
      () => []
    );
  });

  test("O.band: leaving the band while a request is out neither repeats nor cancels it and its answer is kept", async () => {
    await withLoader(async ({ asked, held, loader }) => {
      loader.band(["h1", "h2", "h3"]);
      loader.landed();
      loader.band(["h1"]);
      expect(asked).toHaveLength(1);
      expect(loader.state("h2")).toEqual({ failures: 0, reading: true });
      loader.band(["h1", "h2"]);
      expect(asked, "a request out was repeated when its entry came back").toHaveLength(1);
      await asked[0]?.answer(["h3"]);
      expect(held("h1") && held("h2"), "a body of a departed entry was not kept").toBe(true);
      expect(held("h3")).toBe(false);
      expect(loader.state("h3")).toEqual({ failures: 0, reading: false });
      loader.scrolled();
      loader.drawn();
      await tick(2_100);
      expect(asked, "a left id whose entry left the band was asked for").toHaveLength(1);
    });
  });

  test("O.drawn: drawn-answer timer does not start a parallel read while a request is unresolved", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.answer(["h2"]);
      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(1)).toEqual(["h3"]);
      loader.drawn();
      await tick(2_100);
      expect(asked, "drawn-answer timer started a parallel read while h3 was out").toHaveLength(2);
      await asked[1]?.answer();
      expect(held("h3")).toBe(true);
      expect(idsOf(2)).toEqual(["h2"]);
      expect(asked).toHaveLength(3);
    });
  });

  test("O.landed: repeated landing while a request is out neither reorders nor repeats it", async () => {
    await withLoader(async ({ asked, held, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      loader.landed("h2");
      loader.landed("h3");
      expect(asked).toHaveLength(1);
      await asked[0]?.answer();
      expect(held("h1") && held("h2")).toBe(true);
      expect(held("h3")).toBe(false);
      expect(asked, "repeated landing while out queued another request").toHaveLength(1);
    });
  });

  test("O.retry: repeated Retry during the active request queues no follow-up after it answers", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      loader.retry("h1");
      expect(idsOf(1)).toEqual(["h1"]);
      loader.retry("h1");
      loader.retry("h1");
      expect(asked).toHaveLength(2);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[1]?.answer();
      expect(held("h1")).toBe(true);
      expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
      expect(asked, "repeated Retry while out queued a follow-up request").toHaveLength(2);
    });
  });

  test("O.eligibility: layout changes while a request is out neither start another read nor discard its cached body", async () => {
    let near = true;
    await withLoader(
      async ({ asked, held, idsOf, loader }) => {
        loader.band(["h1", "h2"]);
        loader.landed();
        await asked[0]?.answer(["h2"]);
        loader.band(["h1", "h2", "h3"]);
        expect(idsOf(1)).toEqual(["h3"]);
        near = false;
        loader.scrolled();
        expect(asked).toHaveLength(2);
        await asked[1]?.answer();
        expect(held("h3"), "layout change while out discarded the response").toBe(true);
        expect(asked, "layout-ineligible left id sent after h3 answered").toHaveLength(2);
      },
      (ids) => (near ? ids : [])
    );
  });

  test("W.landed: repeated landing does not flush waiting left ids", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.answer(["h2"]);
      loader.landed();
      loader.landed("h2");
      expect(asked, "repeated landing flushed a waiting left id").toHaveLength(1);
      loader.scrolled();
      expect(idsOf(1)).toEqual(["h2"]);
      expect(asked).toHaveLength(2);
    });
  });

  test("W.retry: Retry on a failed group does not drop waiting left work or duplicate requests", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1", "h2", "h3"]);
      loader.landed();
      await asked[0]?.answer(["h3"], ["h1"]);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });
      expect(held("h2")).toBe(true);
      loader.retry("h1");
      expect(idsOf(1)).toEqual(["h1"]);
      expect(asked).toHaveLength(2);
      await asked[1]?.answer();
      expect(held("h1")).toBe(true);
      expect(asked, "Retry flushed or duplicated waiting work").toHaveLength(2);
      loader.scrolled();
      expect(idsOf(2), "Retry lost the waiting left id").toEqual(["h3"]);
      expect(asked).toHaveLength(3);
    });
  });

  test("W.answered: another answer does not bypass the scroll or drawn wait for an already-left id", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.answer(["h2"]);
      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(1)).toEqual(["h3"]);
      await asked[1]?.answer();
      expect(held("h3")).toBe(true);
      await tick(3_000);
      expect(asked, "another answer bypassed the scroll/drawn wait for h2").toHaveLength(2);
      loader.drawn();
      await tick(1_900);
      expect(asked).toHaveLength(2);
      await tick(200);
      expect(idsOf(2)).toEqual(["h2"]);
    });
  });

  test("W.refused: another refusal fails only its own ids and leaves waiting ids unfailed", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.answer(["h2"]);
      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(1)).toEqual(["h3"]);
      await asked[1]?.fail();
      expect(loader.state("h3")).toEqual({ failures: 1, reading: false });
      expect(loader.state("h2")).toEqual({ failures: 0, reading: false });
      expect(asked).toHaveLength(2);
      loader.scrolled();
      expect(idsOf(2)).toEqual(["h2"]);
      await asked[2]?.answer();
      expect(held("h2")).toBe(true);
      expect(loader.state("h3")).toEqual({ failures: 1, reading: false });
    });
  });

  test("R.band: band exit drops requeued non-first work and its reading state with no request after blocking answer", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      loader.retry("h1");
      await asked[1]?.answer(["h1"]);
      loader.band(["h1", "h2"]);
      expect(idsOf(2)).toEqual(["h2"]);
      loader.scrolled();
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });

      loader.band(["h2"]);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });
      await asked[2]?.answer();
      expect(held("h2")).toBe(true);
      expect(held("h1")).toBe(false);
      expect(asked, "requeued id removed from band was still requested").toHaveLength(3);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: false });
    });
  });

  test("R.scroll: additional scrolls while requeued neither duplicate work nor bypass the active request", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      loader.retry("h1");
      await asked[1]?.answer(["h1"]);
      loader.band(["h1", "h2"]);
      expect(idsOf(2)).toEqual(["h2"]);
      loader.scrolled();
      loader.scrolled();
      loader.scrolled();
      expect(asked, "additional scrolls sent while blocking request was out").toHaveLength(3);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[2]?.answer();
      expect(idsOf(3)).toEqual(["h1"]);
      expect(asked).toHaveLength(4);
      await asked[3]?.answer();
      expect(held("h1")).toBe(true);
      expect(asked).toHaveLength(4);
    });
  });

  test("R.drawn: drawn-answer timer firing while blocked preserves reading and the single-request limit", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      loader.retry("h1");
      await asked[1]?.answer(["h1"]);
      loader.drawn();
      loader.band(["h1", "h2"]);
      expect(idsOf(2)).toEqual(["h2"]);
      await tick(2_100);
      expect(asked, "timer while blocked sent a second concurrent request").toHaveLength(3);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[2]?.answer();
      expect(idsOf(3)).toEqual(["h1"]);
      expect(asked).toHaveLength(4);
      await asked[3]?.answer();
      expect(held("h1")).toBe(true);
      expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
    });
  });

  test("R.landed: repeated landing while requeued is inert and preserves drawn order on send", async () => {
    await withLoader(async ({ asked, idsOf, loader }) => {
      loader.band(["h1", "h2", "h3"]);
      loader.landed();
      await asked[0]?.answer(["h2", "h3"]);
      loader.band(["h1", "h2", "h3", "h4"]);
      expect(idsOf(1)).toEqual(["h4"]);
      loader.scrolled();
      loader.landed("h3");
      expect(asked).toHaveLength(2);
      await asked[1]?.answer();
      expect(idsOf(2), "repeated landing reordered requeued ids").toEqual(["h2", "h3"]);
      expect(asked).toHaveLength(3);
    });
  });

  test("R.retry: repeated explicit Retry while requeued cannot enqueue or send the failed id twice", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1", "h2"]);
      loader.landed();
      await asked[0]?.fail();
      loader.band(["h1"]);
      loader.retry("h1");
      await asked[1]?.answer(["h1"]);
      loader.band(["h1", "h2", "h3"]);
      expect(idsOf(2)).toEqual(["h3"]);
      loader.scrolled();
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      expect(loader.state("h2")).toEqual({ failures: 1, reading: false });
      loader.retry("h1");
      loader.retry("h2");
      loader.retry("h2");
      expect(asked).toHaveLength(3);
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      expect(loader.state("h2")).toEqual({ failures: 1, reading: true });
      await asked[2]?.answer();
      expect(idsOf(3)).toEqual(["h2", "h1"]);
      expect(asked).toHaveLength(4);
      await asked[3]?.answer();
      expect(held("h1") && held("h2") && held("h3")).toBe(true);
      expect(asked).toHaveLength(4);
    });
  });

  test("R.answered: blocking answer sends only currently eligible requeued ids while failed ones stay reading", async () => {
    await withLoader(
      async ({ asked, held, idsOf, loader }) => {
        loader.band(["h1", "h2"]);
        loader.landed();
        await asked[0]?.fail();
        loader.retry("h1");
        await asked[1]?.answer(["h1", "h2"]);
        loader.band(["h1", "h2", "h3"]);
        expect(idsOf(2)).toEqual(["h3"]);
        loader.scrolled();
        expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
        expect(loader.state("h2")).toEqual({ failures: 1, reading: true });
        await asked[2]?.answer();
        expect(idsOf(3)).toEqual(["h1"]);
        expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
        expect(loader.state("h2")).toEqual({ failures: 1, reading: false });
        await asked[3]?.answer();
        expect(held("h1") && held("h3")).toBe(true);
        expect(held("h2")).toBe(false);
        expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
      },
      (ids) => ids.filter((id) => id === "h1")
    );
  });

  test("R.refused: blocking refusal still permits the eligible requeued retry without incrementing its failures", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      loader.retry("h1");
      await asked[1]?.answer(["h1"]);
      loader.band(["h1", "h2"]);
      expect(idsOf(2)).toEqual(["h2"]);
      loader.scrolled();
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      await asked[2]?.fail();
      expect(loader.state("h2")).toEqual({ failures: 1, reading: false });
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      expect(idsOf(3)).toEqual(["h1"]);
      expect(asked).toHaveLength(4);
      await asked[3]?.answer();
      expect(held("h1")).toBe(true);
      expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
      expect(loader.state("h2")).toEqual({ failures: 1, reading: false });
    });
  });

  test("R.close: closing while requeued prevents later send while caching the blocking answer", async () => {
    await withLoader(async ({ asked, held, idsOf, loader }) => {
      loader.band(["h1"]);
      loader.landed();
      await asked[0]?.fail();
      loader.retry("h1");
      await asked[1]?.answer(["h1"]);
      loader.band(["h1", "h2"]);
      expect(idsOf(2)).toEqual(["h2"]);
      loader.scrolled();
      expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
      loader.close();
      await asked[2]?.answer();
      expect(held("h2")).toBe(true);
      expect(held("h1")).toBe(false);
      expect(asked, "requeued id was sent after close").toHaveLength(3);
      loader.scrolled();
      loader.drawn();
      await tick(3_000);
      loader.retry("h1");
      expect(asked).toHaveLength(3);
    });
  });

  test("R.eligibility: send-time rejection of a blocked requeued retry drops reading until a later eligible scroll", async () => {
    let near = false;
    await withLoader(
      async ({ asked, held, idsOf, loader }) => {
        loader.band(["h1"]);
        loader.landed();
        await asked[0]?.fail();
        loader.retry("h1");
        await asked[1]?.answer(["h1"]);
        loader.band(["h1", "h2"]);
        expect(idsOf(2)).toEqual(["h2"]);
        loader.scrolled();
        expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
        await asked[2]?.answer();
        expect(held("h2")).toBe(true);
        expect(asked, "ineligible requeued retry sent on blocking answer").toHaveLength(3);
        expect(loader.state("h1")).toEqual({ failures: 1, reading: false });

        near = true;
        loader.scrolled();
        expect(idsOf(3)).toEqual(["h1"]);
        expect(asked).toHaveLength(4);
        expect(loader.state("h1")).toEqual({ failures: 1, reading: true });
        await asked[3]?.answer();
        expect(held("h1")).toBe(true);
        expect(loader.state("h1")).toEqual({ failures: 0, reading: false });
      },
      (ids) => (near ? ids : [])
    );
  });
});
