/** The page changes `textarea-undo.e2e.ts` lands between two keys of a typed run: what it holds
 *  back from the page until it lets it through (`Hold`), the bounded tries of a run typed across a
 *  held update (`typeAcrossUpdate`), the pages it lands them on, and the plays of its rows whose
 *  run goes on while the server's own answer or write lands. */
import { CLEARANCE_PROPERTY, MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import { createComment, patchIssue, publishAgentStreamFrame } from "./api";
import { routeFloats, seedRefusedMove, updateBanner } from "./foot-floats";
import { holdFirstRequest } from "./hold-first-request";
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Locator, type Page } from "./test";
import { at, commentBox, liveComposer, SELECT_ALL, shownNewMarks } from "./undo-reading";
import { longestPause, RUN_PAUSE, settled, typeWhileLanding } from "./undo-timing";
import { type LandedRun, type TypedRun, typeThroughList } from "./undo-writing";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

/** What a row holds back from the page until it lets it through. */
interface Hold {
  /** How many messages or answers wait in the hold now. */
  readonly held: () => number;
  /** Holds everything that comes from now on. */
  readonly hold: () => void;
  /** Hands the page everything held, at once, and holds nothing more. */
  readonly release: () => Promise<void>;
}

/** Holds what Dispatch sends the page over its live socket (`Hold`), installed before the page
 *  loads. */
async function holdLiveSocket(page: Page): Promise<Hold> {
  const waiting: (() => void)[] = [];
  let holding = false;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    server.onMessage((message) => {
      if (holding) waiting.push(() => route.send(message));
      else route.send(message);
    });
  });
  return {
    held: () => waiting.length,
    hold: () => {
      holding = true;
    },
    release: async () => {
      holding = false;
      for (const send of waiting.splice(0)) send();
    },
  };
}

/** Holds the answers to the page's API reads (`Hold`): each read goes to Dispatch at once, and
 *  its answer waits, so the page takes it with no server time once let through. */
export async function holdReads(page: Page): Promise<Hold> {
  const waiting: (() => Promise<void>)[] = [];
  let holding = false;
  await page.route(/\/api\/v1\//, async (route) => {
    if (!holding || route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    const response = await route.fetch();
    // A read whose answer came after the release goes to the page at once.
    if (holding) waiting.push(() => route.fulfill({ response }));
    else await route.fulfill({ response });
  });
  return {
    held: () => waiting.length,
    hold: () => {
      holding = true;
    },
    release: async () => {
      holding = false;
      await Promise.all(waiting.splice(0).map((answer) => answer()));
    },
  };
}

/** A page update a row lands between two keys of a typed run. */
interface PageUpdate {
  /** Makes the write whose update the hold keeps, the row's `attempt`-th. */
  readonly write: (attempt: number) => Promise<unknown>;
  /** Waits until the page shows the `attempt`-th update. */
  readonly landed: (attempt: number) => Promise<void>;
  /** Puts the page back where the next write changes it again, before a later attempt. */
  readonly reset?: () => Promise<void>;
}

/** How many times `typeAcrossUpdate` arms its update and types across it before it fails for want
 *  of a try typed within a run's pause. */
const UPDATE_TRIES = 5;

/** Holds `update`'s write in `hold`, types `abc` into `field`, lets the update through and waits
 *  until it shows, types `de` and undoes once: one undo empties the box once each key of `abcde`
 *  came within a run's pause of the one before, the update landing between `c` and `d` (R1). Arms
 *  afresh until a try types so, and fails when none of `UPDATE_TRIES` does, naming the longest
 *  pause of each. */
export async function typeAcrossUpdate(
  field: Locator,
  hold: Hold,
  update: PageUpdate
): Promise<void> {
  const page = field.page();
  const tries: number[] = [];
  for (let attempt = 0; attempt < UPDATE_TRIES; attempt += 1) {
    if (attempt > 0) {
      // A deletion of the selection is a step of its own, so the next try's run starts afresh.
      await field.focus();
      await page.keyboard.press(SELECT_ALL);
      await page.keyboard.press("Delete");
      await expect(field).toHaveValue("");
      await update.reset?.();
    }
    hold.hold();
    await update.write(attempt);
    await expect.poll(hold.held, { intervals: [20] }).toBeGreaterThan(0);
    // Whatever else the write has the server send waits in the hold too.
    await page.waitForTimeout(1_000);
    const run = await typeThroughList(field, [
      {
        keys: "abc",
        until: async () => {
          await hold.release();
          await update.landed(attempt);
        },
      },
      { keys: "de" },
    ]);
    expect(run.steps).toEqual([at("abc"), at("abcde")]);
    const longest = longestPause(run.inputs, [[0, 1]]);
    tries.push(longest);
    if (longest > RUN_PAUSE) continue;
    expect(run.readings).toEqual([at("abcde"), at("")]);
    return;
  }
  throw new Error(
    `no try typed abcde across the update with each key within ${RUN_PAUSE} ms of the one before in ${UPDATE_TRIES} tries: ${tries.join(", ")} ms`
  );
}

/** A message of the session's conversation before the row: when it was written, its id, who
 *  wrote it and its words. */
interface Said {
  readonly at: number;
  readonly id: string;
  readonly role: "assistant" | "user";
  readonly text: string;
}

/** The session's live view a row lands its turn's changes on (`liveTurns`). */
interface LiveTurns {
  /** Publishes the answer, its `text` as it stands, still streaming or done. */
  readonly answer: (text: string, streaming: boolean) => Promise<unknown>;
  readonly field: Locator;
  readonly hold: Hold;
  /** The last answer the view draws. */
  readonly last: Locator;
  /** Starts an answer of its own, after every frame so far, for `answer` to write. */
  readonly nextAnswer: () => void;
  /** The composer's Stop, which shows while a turn runs. */
  readonly stop: Locator;
  /** Publishes the turn's start, or its end. */
  readonly turn: (running: boolean) => Promise<unknown>;
  /** An answer's `writing…` line, which shows while the answer streams. */
  readonly writing: Locator;
}

/** The session's live view, with `said` replayed as its conversation so far, opened with what
 *  Dispatch sends it over its live socket held (`holdLiveSocket`), once its composer shows empty,
 *  its last answer is `said`'s last and, before any turn frame, the composer says that the session
 *  reports no turns. Each frame `turn` and `answer` publish takes the session's next sequence
 *  number, as a live session's frames do, and each turn and answer an id of its own: `answer`
 *  writes the answer `nextAnswer` last started, or the first after `said`. */
export async function liveTurns(page: Page, said: readonly Said[]): Promise<LiveTurns> {
  await seedWritingBoxes();
  const frames = said.map(({ text, ...message }, index) => ({
    kind: "message",
    message: { ...message, parts: [{ text, type: "text" }], streaming: false },
    seq: index + 1,
    v: 1,
  }));
  await publishAgentStreamFrame(
    SESSION.session_id,
    { frames, session_id: SESSION.session_id, v: 1 },
    "replay"
  );
  const hold = await holdLiveSocket(page);
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const last = page.getByTestId("agent-message-assistant").last();
  const answered = said.filter(({ role }) => role === "assistant").at(-1);
  if (answered === undefined) throw new Error("the session's conversation holds no answer");
  await expect(last).toContainText(answered.text);
  await expect(page.getByTestId("agent-stop-unavailable")).toBeVisible();
  let seq = said.length;
  let answerId = `turn-answer-${seq + 1}`;
  return {
    answer: (text, streaming) => {
      seq += 1;
      return publishAgentStreamFrame(SESSION.session_id, {
        kind: "message",
        message: {
          at: 10_000,
          id: answerId,
          parts: [{ text, type: "text" }],
          role: "assistant",
          streaming,
        },
        seq,
        v: 1,
      });
    },
    field,
    hold,
    last,
    nextAnswer: () => {
      answerId = `turn-answer-${seq + 1}`;
    },
    stop: page.getByTestId("agent-composer").getByRole("button", { exact: true, name: "Stop" }),
    turn: (running) => {
      seq += 1;
      return publishAgentStreamFrame(
        SESSION.session_id,
        running
          ? { kind: "turn", running, seq, stoppable: true, turnId: `turn-${seq}`, v: 1 }
          : { kind: "turn", reason: "No turn is running.", running, seq, stoppable: false, v: 1 }
      );
    },
    writing: page.getByTestId("agent-message-running"),
  };
}

/** The issue's Conversation over a comment that cites the shared world's other issue, whose status
 *  is In progress, opened with the comment box empty once the cited issue's link reads its status
 *  and the reader's read mark has taken the Conversation's `New` marks off the page. Answers the
 *  box, the cited issue's key, and its link as it reads `status`. */
export async function citingConversation(page: Page): Promise<{
  readonly cited: (status: string) => Locator;
  readonly field: Locator;
  readonly target: string;
}> {
  const world = await seedWritingBoxes();
  await patchIssue(world.target, { status: "in_progress" });
  const citing = await createComment(world.host, {
    body: `Blocked on dispatch://${world.target}.`,
  });
  // Alice has read nothing of the host, so the dwell on its newest card writes her read mark,
  // which lands before the keys.
  const readMark = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname === `/api/v1/me/issues/${world.host}/state`
  );
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  // The cited issue is named by its key, its status and its title once its summary is read.
  const cited = (status: string) =>
    page
      .locator(`[data-turn="comment:${citing.id}"]`)
      .getByRole("link", { name: new RegExp(`^${world.target}, ${status}, `) });
  await expect(cited("In progress")).toBeVisible();
  await readMark;
  await expect(shownNewMarks(page)).toHaveCount(0);
  return { cited, field, target: world.target };
}

/** How a row changes the room the issue page's column holds for its floats: a float comes, a
 *  float goes, or the screen's height changes. */
type RoomChange = "takes room" | "releases room" | "resizes with room";

/** One play of the row of `pass`: `abc`, End, then `Z` and `e` with the column's room changed
 *  between them, undone once. */
export function acrossRoom(pass: RoomChange): (page: Page) => Promise<TypedRun> {
  return async (page) => {
    const issue = await seedRefusedMove();
    await withIssuePage(page.context(), "alice");
    await routeFloats(page, issue.key);
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = composerField(page);
    const column = page.getByTestId("issue-column");
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    await expect(updateBanner(page)).toHaveCount(0);
    await expect(column).not.toHaveAttribute(MARK_ATTRIBUTE);
    if (pass !== "takes room") {
      // The same build check as reloadWithBanner, without a navigation that would lose the box.
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      // A document column only takes `after` through footHeldAbove, above its sticky composer.
      await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    }
    // The reader is outside any room that a disappearing float would otherwise leave held.
    await page.evaluate(() => window.scrollTo(0, 0));
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
    const changeRoom = async () => {
      if (pass === "takes room") {
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await settled((within) => expect(updateBanner(page)).toBeVisible(within));
        await settled((within) => expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after", within));
      } else if (pass === "releases room") {
        // Dispatch the notice's own dismissal without a focus change splitting the typed run.
        await updateBanner(page)
          .getByRole("button", { name: "Dismiss update notice" })
          .dispatchEvent("click");
        await settled((within) => expect(updateBanner(page)).toHaveCount(0, within));
        await settled((within) => expect(column).not.toHaveAttribute(MARK_ATTRIBUTE, within));
      } else {
        const resize = await column.evaluateHandle((box, mark) => {
          const changes: (string | null)[] = [];
          const observer = new MutationObserver((records) => {
            changes.push(...records.map((record) => record.oldValue));
          });
          observer.observe(box, { attributeFilter: [mark], attributeOldValue: true });
          return { changes, observer };
        }, MARK_ATTRIBUTE);
        try {
          await page.setViewportSize({ height: 640, width: 1280 });
          // Both halves of the resize pass ran, even when the room's final height is unchanged.
          const bothHalves = () =>
            resize.evaluate(({ changes }) => changes.includes("after") && changes.includes(null));
          await expect.poll(bothHalves, { intervals: [16] }).toBe(true);
          await settled((within) =>
            expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after", within)
          );
        } finally {
          await resize.evaluate(({ observer }) => observer.disconnect());
          await resize.dispose();
        }
      }
      if (pass !== "releases room") {
        const clearance = () =>
          column.evaluate(
            (box, property) => Number.parseFloat(box.style.getPropertyValue(property)) || 0,
            CLEARANCE_PROPERTY
          );
        await expect.poll(clearance, { intervals: [16] }).toBeGreaterThan(0);
      }
      await settled((within) => expect(field).toBeFocused(within));
    };
    const run = await typeThroughList(field, [
      { keys: "abc" },
      { by: "press", keys: "End" },
      { keys: "Z", until: changeRoom },
      { keys: "e" },
    ]);
    expect(run.steps).toEqual([at("abc"), at("abc"), at("abcZ"), at("abcZe")]);
    return run;
  };
}

/** One play of the reference row: an issue's address while its target's summary is held, ` now`
 *  with the summary let through, and ` please`, undone once. Answers the run and the address. */
export async function throughAnswer(page: Page): Promise<TypedRun & { readonly address: string }> {
  const world = await seedWritingBoxes();
  const address = `dispatch://${world.target}`;
  const answer = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(`**/api/v1/issues/${world.target}/summary`, async (route) => {
    asked += 1;
    await answer.promise;
    await route.continue();
  });
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const pill = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("region", { name: "References" })
    .getByRole("link");
  const run = await typeThroughList(field, [
    {
      keys: `See ${address}`,
      // An address needs no read to be a pill, which draws it as written while its summary waits.
      until: async () => {
        await settled((within) => expect(pill).toHaveAccessibleName(address, within));
        await expect.poll(() => asked, { intervals: [16] }).toBeGreaterThan(0);
      },
    },
    {
      keys: " now",
      // The issue's pill is named by its key, its status and its title once its summary is read.
      until: async () => {
        answer.resolve();
        await settled((within) =>
          expect(pill).toHaveAccessibleName(new RegExp(`^${world.target}, `), within)
        );
      },
    },
    { keys: " please" },
  ]);
  expect(run.steps).toEqual([
    at(`See ${address}`),
    at(`See ${address} now`),
    at(`See ${address} now please`),
  ]);
  return { ...run, address };
}

/** One play of the cited issue's row: `abc` and `d`, then the cited issue's status moved while
 *  letters are typed until its mark shows the move (`typeWhileLanding`), and `e`, undone once. */
export async function acrossStatusMove(page: Page): Promise<LandedRun> {
  const { cited, field, target } = await citingConversation(page);
  // The cited issue's link once its mark shows the move.
  const moved = cited("Todo");
  let landing = "";
  const run = await typeThroughList(field, [
    { keys: "abc" },
    {
      keys: "d",
      until: async () => {
        landing = await typeWhileLanding(page, async () => {
          await patchIssue(target, { status: "todo" });
          await settled((within) => expect(moved).toBeVisible(within));
        });
      },
    },
    { keys: "e" },
  ]);
  expect(run.steps).toEqual([at("abc"), at("abcd"), at(`abcd${landing}e`)]);
  return { ...run, landing };
}

/** One play of the `New` marks row: `abc`, then the held read mark let through while letters are
 *  typed until the marks are gone (`typeWhileLanding`), and `Ze`, undone once. */
export async function acrossNewMarks(page: Page): Promise<LandedRun> {
  // Alice has read nothing of the host, whose cards the session and other people wrote.
  const world = await seedWritingBoxes();
  const { held } = await holdFirstRequest(page, /\/api\/v1\/me\/issues\/[^/]+\/state$/, {
    method: "PUT",
  });
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const marks = shownNewMarks(page);
  await expect(marks.first()).toBeVisible();
  // The page sends its read mark about a second after the Conversation is on screen: the write is
  // held before the keys, so it lands once let through between two keys.
  const route = await held;
  let landing = "";
  const run = await typeThroughList(field, [
    {
      keys: "abc",
      until: async () => {
        landing = await typeWhileLanding(page, async () => {
          await route.continue();
          await settled((within) => expect(marks).toHaveCount(0, within));
        });
      },
    },
    { keys: "Ze" },
  ]);
  expect(run.steps).toEqual([at("abc"), at(`abc${landing}Ze`)]);
  return { ...run, landing };
}

/** One play of the picture's row: `abc`, then `d` with the held bytes' failure let through, and
 *  `e`, undone once. */
export async function acrossFailedPicture(page: Page): Promise<TypedRun> {
  const world = await seedWritingBoxes();
  const slug = "absent-layout-png";
  const embedding = await createComment(world.host, {
    body: `![The absent layout](dispatch://${world.host}/artifact/${slug}@v1)`,
  });
  const answer = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(
    new RegExp(`/api/v1/issues/${world.host}/artifacts/${slug}/versions/1(\\?|$)`),
    async (route) => {
      asked += 1;
      await answer.promise;
      await route.continue();
    }
  );
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const pictures = page
    .locator(`[data-turn="comment:${embedding.id}"]`)
    .locator(`img[src*="/artifacts/${slug}/versions/1"]`);
  await expect.poll(() => pictures.count()).toBeGreaterThan(0);
  await expect.poll(() => asked).toBeGreaterThan(0);
  // Every picture of the version is off the page or hidden once its bytes have failed.
  const failed = () =>
    pictures.evaluateAll((drawn) => drawn.every((picture) => picture.closest("[hidden]") !== null));
  expect(await failed()).toBe(false);
  const run = await typeThroughList(field, [
    { keys: "abc" },
    {
      keys: "d",
      until: async () => {
        answer.resolve();
        await expect.poll(failed, { intervals: [16] }).toBe(true);
      },
    },
    { keys: "e" },
  ]);
  expect(run.steps).toEqual([at("abc"), at("abcd"), at("abcde")]);
  return run;
}
