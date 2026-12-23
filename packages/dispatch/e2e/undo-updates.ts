import { CLEARANCE_PROPERTY, MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import { createComment, patchIssue, publishAgentStreamFrame } from "./api";
import { holdFirstRequest } from "./editor";
import { routeFloats, seedRefusedMove, updateBanner } from "./foot-floats";
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Locator, type Page, test } from "./test";
import { at, commentBox, liveComposer, SELECT_ALL, shownNewMarks } from "./undo-reading";
import { longestPause, RUN_PAUSE, settled, typeWhileLanding } from "./undo-timing";
import { type LandedRun, type TypedRun, typeThroughList } from "./undo-writing";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

interface Hold {
  readonly hold: () => void;
  readonly ready: () => Promise<void>;
  readonly release: () => Promise<void>;
}

async function holdLiveSocket(page: Page, writtenThrough: () => number): Promise<Hold> {
  const waiting: (() => void)[] = [];
  const received = new Set<number>();
  let wanted: { readonly seq: number; readonly reached: () => void } | undefined;
  let holding = false;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    server.onMessage((message) => {
      if (!holding) {
        route.send(message);
        return;
      }
      waiting.push(() => route.send(message));
      const frame = JSON.parse(String(message)) as {
        type?: string;
        event?: string;
        data?: { seq?: number };
      };
      const seq = frame.data?.seq;
      if (frame.type !== "agent" || frame.event !== "frame" || seq === undefined) return;
      received.add(seq);
      if (wanted?.seq === seq) wanted.reached();
    });
  });
  return {
    hold: () => {
      holding = true;
    },
    ready: () => {
      const seq = writtenThrough();
      if (received.has(seq)) return Promise.resolve();
      const { promise, resolve } = Promise.withResolvers<void>();
      wanted = { seq, reached: resolve };
      return promise;
    },
    release: async () => {
      holding = false;
      wanted = undefined;
      received.clear();
      for (const send of waiting.splice(0)) send();
    },
  };
}

export async function holdReads(page: Page, issueKey: string): Promise<Hold> {
  const waiting: (() => Promise<void>)[] = [];
  let held: { promise: Promise<void>; resolve: () => void } | undefined;
  const summary = `/api/v1/issues/${issueKey}/summary`;
  const readsSummary = (url: URL) =>
    url.pathname === summary ||
    (/^\/api\/v\d+\/reference-reads$/.test(url.pathname) &&
      url.searchParams.getAll("read").some((read) => new URL(read, url).pathname === summary));
  await page.route(readsSummary, async (route) => {
    const armed = held;
    if (armed === undefined || route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    const response = await route.fetch();
    if (held === armed) {
      waiting.push(() => route.fulfill({ response }));
      armed.resolve();
    } else {
      await route.fulfill({ response });
    }
  });
  return {
    hold: () => {
      held = Promise.withResolvers<void>();
    },
    ready: () => {
      if (held === undefined) throw new Error(`no held Summary read for ${issueKey} was armed`);
      return held.promise;
    },
    release: async () => {
      held = undefined;
      await Promise.all(waiting.splice(0).map((answer) => answer()));
    },
  };
}

interface PageUpdate {
  readonly write: (attempt: number) => Promise<unknown>;
  readonly landed: (attempt: number) => Promise<void>;
  readonly reset?: () => Promise<void>;
}

const UPDATE_TRIES = 5;

export async function typeAcrossUpdate(
  field: Locator,
  hold: Hold,
  update: PageUpdate
): Promise<void> {
  const page = field.page();
  const tries: number[] = [];
  for (let attempt = 0; attempt < UPDATE_TRIES; attempt += 1) {
    if (attempt > 0) {
      await field.focus();
      await page.keyboard.press(SELECT_ALL);
      await page.keyboard.press("Delete");
      await expect(field).toHaveValue("");
      await update.reset?.();
    }
    hold.hold();
    const run = await test.step("Hold the update through the first three keys", async () => {
      try {
        await update.write(attempt);
        await hold.ready();
        return await typeThroughList(field, [
          {
            keys: "abc",
            until: async () => {
              await hold.release();
              await update.landed(attempt);
            },
          },
          { keys: "de" },
        ]);
      } finally {
        await hold.release();
      }
    });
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

interface Said {
  readonly at: number;
  readonly id: string;
  readonly role: "assistant" | "user";
  readonly text: string;
}

interface LiveTurns {
  readonly answer: (text: string, streaming: boolean) => Promise<unknown>;
  readonly field: Locator;
  readonly hold: Hold;
  readonly last: Locator;
  readonly nextAnswer: () => void;
  readonly stop: Locator;
  readonly turn: (running: boolean) => Promise<unknown>;
  readonly writing: Locator;
}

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
  let seq = said.length;
  const hold = await holdLiveSocket(page, () => seq);
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const last = page.getByTestId("agent-message-assistant").last();
  const answered = said.filter(({ role }) => role === "assistant").at(-1);
  if (answered === undefined) throw new Error("the session's conversation holds no answer");
  await expect(last).toContainText(answered.text);
  await expect(page.getByTestId("agent-stop-unavailable")).toBeVisible();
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
  const readMark = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname === `/api/v1/me/issues/${world.host}/state`
  );
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const cited = (status: string) =>
    page
      .locator(`[data-turn="comment:${citing.id}"]`)
      .getByRole("link", { name: new RegExp(`^${world.target}, ${status}, `) });
  await expect(cited("In progress")).toBeVisible();
  await readMark;
  await expect(shownNewMarks(page)).toHaveCount(0);
  return { cited, field, target: world.target };
}

type RoomChange = "takes room" | "releases room" | "resizes with room";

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
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    }
    await page.evaluate(() => window.scrollTo(0, 0));
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
    const changeRoom = async () => {
      if (pass === "takes room") {
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await settled((within) => expect(updateBanner(page)).toBeVisible(within));
        await settled((within) => expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after", within));
      } else if (pass === "releases room") {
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
      until: async () => {
        await settled((within) => expect(pill).toHaveAccessibleName(address, within));
        await expect.poll(() => asked, { intervals: [16] }).toBeGreaterThan(0);
      },
    },
    {
      keys: " now",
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

export async function acrossStatusMove(page: Page): Promise<LandedRun> {
  const { cited, field, target } = await citingConversation(page);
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

export async function acrossNewMarks(page: Page): Promise<LandedRun> {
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
