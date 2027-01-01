/** @stack real scratch: holds the replies of an approval's card until its document is drawn */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { nextFrames } from "./frames";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { keyboardFollowsFocus, PHONE_KEYBOARD } from "./phone-keyboard";
import { type BrowserContext, expect, type Locator, type Page, type Request, test } from "./test";
import { touchDrag } from "./touch";
import { asUser } from "./users";

const agent = { actor: { id: "e2e-late-replies", kind: "session" as const }, as: "agent" as const };
const alice = { login: "alice" };
const HEADING = "Ledger cluster move";
const FIRST = "The mirror moves first and the ledger one day later.";
const PARAGRAPHS = Array.from(
  { length: 30 },
  (_, at) =>
    `Paragraph ${at + 1} says how the ledger reads each lease once, which part of the mirror waits for it, and what a person sees while the two of them still differ by a few minutes.`
);
const LAST = "This is the last reply.";
const MORE =
  "I read the three runs again and compared them with the plan: the mirror takes the copy first, the ledger follows one day later, and no lease is read twice. In the second run the copy waited for a lock that the nightly count held, so the step took four minutes longer than the plan says. I would keep the order, write the longer time into step two, and name the count as the thing that can hold it. If you agree I change these two lines and ask for the approval again.";

const REPLIES = {
  long: [
    { body: MORE, by: agent },
    { body: MORE, by: alice },
    { body: `${MORE}\n\n${LAST}`, by: agent },
  ],
  short: [
    { body: "Step 2 says about 25 minutes. Is that measured?", by: agent },
    { body: "Measured on staging last Thursday: 23 minutes.", by: alice },
    { body: `Then the plan holds as written. ${LAST}`, by: agent },
  ],
} as const;
type Length = keyof typeof REPLIES;

const SIZES = [
  { height: 844, name: "390 touch", touch: true, width: 390 },
  { height: 800, name: "1280 mouse", touch: false, width: 1280 },
  { height: 900, name: "1440 mouse", touch: false, width: 1440 },
] as const;
type Size = (typeof SIZES)[number];
type Place = "inbox" | "threads";
type Reader =
  | "top"
  | "a little down"
  | "middle"
  | "scrolling"
  | "typing at the top"
  | "typing in the middle";

const BEFORE_CARET = "Ship the mirror";
const AFTER_CARET = " before the ledger";
const WHILE_ARRIVING = ", and only the mirror,";

async function seed(key: string): Promise<{ id: string; key: string }> {
  await createProject({ key, name: `Ledger ${key}` });
  const issue = await createIssue({
    project: key,
    spec: `# ${HEADING}\n\n${FIRST}\n\n${PARAGRAPHS.join("\n\n")}\n`,
    title: "Ledger cluster move",
  });
  await createIssueArtifact(
    issue.key,
    { content: "# Verification\n\nThe ledger reads each lease once.\n", name: "verification.md" },
    agent
  );
  const { ask } = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { include_verification: true, summary: "The mirror-first plan." },
      agent
    )
  );
  return { id: ask.id, key: issue.key };
}

async function reply(seeded: { id: string; key: string }, length: Length): Promise<void> {
  for (const { body, by } of REPLIES[length]) {
    await createComment(seeded.key, { ask_id: seeded.id, body }, by);
  }
}

interface Hold {
  readonly urls: string[];
  release(): void;
}

async function holdAskReads(page: Page, id: string): Promise<Hold> {
  const gate = Promise.withResolvers<void>();
  const urls: string[] = [];
  let holding = true;
  await page.route(
    (url) => url.pathname.startsWith("/api/") && `${url.pathname}${url.search}`.includes(id),
    async (route) => {
      const request: Request = route.request();
      if (holding && request.method() === "GET") {
        urls.push(new URL(request.url()).pathname.replace(id, "<ask>"));
        await gate.promise;
      }
      await route.fallback();
    }
  );
  return {
    release: () => {
      holding = false;
      gate.resolve();
    },
    urls,
  };
}

async function open(
  user: BrowserContext,
  place: Place,
  size: Size,
  seeded: { id: string; key: string },
  before: (page: Page) => Promise<void> = async () => {}
): Promise<{ card: Locator; page: Page }> {
  const page = await user.newPage();
  await before(page);
  if (place === "inbox") {
    await page.goto("/?assignee=everyone");
    await selectRow(page, seeded.id);
    const within = size.width < 1024 ? readingView(page) : inboxPane(page);
    return { card: within.locator("article[data-ask-card]"), page };
  }
  await page.goto(`${buildIssuePath({ key: seeded.key, kind: "threads", record: seeded.id })}?threads=1`);
  return {
    card: page.locator("#issue-threads-panel [data-testid='inbox-pane'] article[data-ask-card]"),
    page,
  };
}

async function still(page: Page, card: Locator): Promise<void> {
  let same = 0;
  let last = "";
  await expect
    .poll(
      async () => {
        const now = await card.evaluate((frame) => {
          const scroller = frame.querySelector("[data-inbox-pane-scroller]");
          const foot = frame.querySelector("[data-held-foot]");
          return JSON.stringify([
            scroller?.scrollHeight,
            scroller?.scrollTop,
            foot?.getBoundingClientRect().top,
          ]);
        });
        same = now === last ? same + 1 : 0;
        last = now;
        return same;
      },
      { intervals: [120], message: "the card stands still" }
    )
    .toBeGreaterThanOrEqual(5);
  await nextFrames(page);
}

async function documentDrawn(place: Place, card: Locator): Promise<void> {
  await expect(card.locator("[data-ask-card-head]").first(), "the card's head").toBeVisible();
  const documents = card.locator("[data-ask-documents]");
  if (place === "threads") {
    await expect(documents, "Threads draws no document").toHaveCount(0);
    return;
  }
  await expect(
    documents.getByRole("heading", { level: 1, name: HEADING }),
    "the document's heading"
  ).toBeAttached();
  await expect(documents.getByText(PARAGRAPHS[29] ?? ""), "its last paragraph").toBeAttached();
  await expect(card.locator("[data-approval-document-tab]")).toHaveCount(2);
}

async function scrollToMiddle(page: Page, card: Locator, size: Size): Promise<void> {
  const box = await card.locator("[data-inbox-pane-scroller]").boundingBox();
  if (box === null) throw new Error("the card draws no scroller");
  const x = box.x + box.width / 2;
  if (size.touch) {
    for (let drag = 0; drag < 3; drag += 1) {
      await touchDrag(page, { x, y: box.y + box.height * 0.8 }, { x, y: box.y + box.height * 0.2 }, 0, 8);
    }
  } else {
    await page.mouse.move(x, box.y + box.height / 2);
    for (let turn = 0; turn < 10; turn += 1) await page.mouse.wheel(0, 120);
  }
  await page.waitForTimeout(900);
}

function noteBox(card: Locator): Locator {
  return card.locator("[data-held-foot] textarea");
}

async function startTyping(page: Page, card: Locator, size: Size): Promise<void> {
  if (size.touch) {
    await keyboardFollowsFocus(page, size.height - PHONE_KEYBOARD);
    await noteBox(card).tap();
  } else {
    await noteBox(card).click();
  }
  await expect(noteBox(card)).toBeFocused();
  await page.keyboard.type(`${BEFORE_CARET}${AFTER_CARET}`);
  for (const _ of AFTER_CARET) await page.keyboard.press("ArrowLeft");
}

interface Look {
  readonly caret: readonly [number, number] | null;
  readonly covered: number;
  readonly dividerAbove: number | null;
  readonly dividerBelow: number | null;
  readonly focus: string;
  readonly goneAbove: readonly string[];
  readonly focusKept: boolean;
  readonly footEdge: number;
  readonly footHeight: number;
  readonly linesAboveBox: readonly string[];
  readonly paneHeight: number;
  readonly readable: number;
  readonly replies: number;
  readonly repliesAboveBox: boolean;
  readonly screen: number;
  readonly scrollTop: number;
  readonly seen: string;
  readonly seenInView: boolean;
  readonly seenKept: boolean;
  readonly seenTop: number;
  readonly words: string | null;
}

type Probed = Window & {
  __probe?: {
    focus: Element | null;
    painted: number[];
    rows: { element: Element; text: string }[];
    scrolls: number[];
    seen: Element;
    text: string;
    tops: number[];
    tracking: boolean;
  };
};

async function look(page: Page, card: Locator, mark: boolean): Promise<Look> {
  await nextFrames(page);
  return card.evaluate((frame, marks) => {
    const held = window as Probed;
    const pane = frame.closest('[data-testid="inbox-pane"]');
    const scroller = frame.querySelector<HTMLElement>("[data-inbox-pane-scroller]");
    const content = scroller?.querySelector("[data-inbox-pane-content]");
    const foot = frame.querySelector<HTMLElement>("[data-held-foot]");
    const box = foot?.querySelector("textarea");
    if (!pane || !scroller || !content || !foot || !box) {
      throw new Error(
        `missing: ${JSON.stringify({ box: !box, content: !content, foot: !foot, pane: !pane, scroller: !scroller })}`
      );
    }
    const paneBox = pane.getBoundingClientRect();
    const port = scroller.getBoundingClientRect();
    const footBox = foot.getBoundingClientRect();
    const stuck = (element: Element) => {
      for (let at: Element | null = element; at !== null && at !== content; at = at.parentElement) {
        if (["sticky", "fixed"].includes(getComputedStyle(at).position)) return true;
      }
      return false;
    };
    const x = port.left + port.width / 2;
    const lines: number[] = [];
    for (let y = Math.ceil(paneBox.top); y < paneBox.bottom; y += 1) {
      const hit = document.elementFromPoint(x, y + 0.5);
      if (hit !== null && content.contains(hit) && !stuck(hit)) lines.push(y);
    }
    const first = lines[0] ?? 0;
    const last = lines.at(-1) ?? 0;
    if (marks) {
      const middle = (first + last) / 2;
      let seen: Element | null = null;
      let nearest = Number.POSITIVE_INFINITY;
      for (const one of content.querySelectorAll("*")) {
        const words = [...one.childNodes].some(
          (node) => node instanceof Text && node.data.trim() !== ""
        );
        const at = one.getBoundingClientRect();
        if (!words || at.height === 0 || at.width < 8 || stuck(one)) continue;
        if (!one.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) continue;
        const away = Math.max(at.top - middle, middle - at.bottom, 0) + Math.abs((at.top + at.bottom) / 2 - middle) / 1000;
        if (away < nearest) {
          nearest = away;
          seen = one;
        }
      }
      seen ??= content;
      held.__probe = {
        focus: document.activeElement,
        painted: [],
        rows: [...content.querySelectorAll("p, h1, h2, h3, li, [data-ask-question], [data-ask-about], button")]
          .filter((one) => {
            const at = one.getBoundingClientRect();
            return at.height > 0 && at.top >= port.top - 1 && at.bottom <= port.bottom + 1;
          })
          .map((element) => ({ element, text: element.textContent?.trim().slice(0, 60) ?? "" }))
          .filter(({ text }) => text !== ""),
        scrolls: [],
        seen,
        text: seen.textContent?.trim().slice(0, 40) ?? "",
        tops: [],
        tracking: true,
      };
      const probe = held.__probe;
      const track = () => {
        if (!probe.tracking) return;
        probe.tops.push(probe.seen.isConnected ? probe.seen.getBoundingClientRect().top : Number.NaN);
        probe.scrolls.push(scroller.scrollTop);
        const channel = new MessageChannel();
        channel.port1.onmessage = () => {
          probe.painted.push(probe.seen.isConnected ? probe.seen.getBoundingClientRect().top : Number.NaN);
        };
        channel.port2.postMessage(0);
        requestAnimationFrame(track);
      };
      track();
    }
    const probe = held.__probe;
    if (probe === undefined) throw new Error("nothing was marked");
    const again = probe.seen.isConnected
      ? probe.seen
      : [...content.querySelectorAll("*")].findLast((one) =>
          one.textContent?.trim().startsWith(probe.text)
        );
    const seenBox = again?.getBoundingClientRect();
    const replies = [...frame.querySelectorAll("[data-ask-thread] [data-reply]")];
    const documents = frame.querySelector("[data-ask-documents]");
    const bottomOf = (elements: readonly Element[]) =>
      Math.max(Number.NEGATIVE_INFINITY, ...elements.map((one) => one.getBoundingClientRect().bottom));
    const lastReply = replies.length === 0 ? null : bottomOf(replies);
    const end =
      documents === null
        ? (lastReply ?? Number.POSITIVE_INFINITY)
        : bottomOf([...documents.querySelectorAll("p, h1, h2, li")]);
    const column = frame.querySelector("[data-ask-body]")?.getBoundingClientRect().width ?? port.width;
    const drawn: string[] = [];
    for (const element of frame.querySelectorAll<HTMLElement>("*")) {
      if (element === foot || documents?.contains(element) === true) continue;
      const style = getComputedStyle(element);
      const rect = element.getBoundingClientRect();
      if (rect.width < column * 0.9 || element.matches("textarea, [data-mention-field]")) continue;
      for (const side of ["top", "bottom"] as const) {
        const thickness = Number.parseFloat(style.getPropertyValue(`border-${side}-width`));
        if (!(thickness > 0) || style.getPropertyValue(`border-${side}-style`) === "none") continue;
        if (/rgba\([^)]*,\s*0\)$|\/\s*0\)$|transparent/.test(style.getPropertyValue(`border-${side}-color`))) {
          continue;
        }
        const at = side === "top" ? rect.top : rect.bottom - thickness;
        const inFoot = foot.contains(element);
        const above = inFoot ? at <= box.getBoundingClientRect().top && element.contains(box) === false : at >= end - 1;
        if (!above) continue;
        drawn.push(
          `${element.tagName.toLowerCase()}${[...element.attributes]
            .filter(({ name }) => name.startsWith("data-"))
            .map(({ name }) => `[${name}]`)
            .join("")} ${side} ${thickness} px at ${Math.round(at - footBox.top)} px from the foot`
        );
      }
    }
    const documentStyle = documents === null ? null : getComputedStyle(documents);
    const divided = documentStyle !== null && Number.parseFloat(documentStyle.borderTopWidth) > 0;
    const documentTop = documents?.getBoundingClientRect().top ?? 0;
    const focused = document.activeElement;
    const nameOf = (element: Element | null) =>
      element === null
        ? "none"
        : `${element.tagName.toLowerCase()} ${
            element.getAttribute("aria-label") ??
            element.getAttribute("data-testid") ??
            element.getAttribute("placeholder") ??
            element.textContent?.trim().slice(0, 40) ??
            ""
          }`.trim();
    return {
      caret: focused === box ? ([box.selectionStart, box.selectionEnd] as const) : null,
      covered: Math.max(0, port.bottom - footBox.top),
      dividerAbove: divided && lastReply !== null ? documentTop - lastReply : null,
      dividerBelow: divided ? Number.parseFloat(documentStyle?.paddingTop ?? "0") : null,
      focus: nameOf(focused),
      goneAbove: probe.rows
        .filter(({ element }) => element.isConnected && element.getBoundingClientRect().top < port.top - 1)
        .map(({ text }) => text),
      focusKept: focused === probe.focus,
      footEdge: Number.parseFloat(getComputedStyle(foot).borderTopWidth),
      footHeight: footBox.height,
      linesAboveBox: drawn,
      paneHeight: paneBox.height,
      readable: lines.length,
      replies: replies.length,
      repliesAboveBox: replies.every(
        (one) =>
          !foot.contains(one) &&
          (one.compareDocumentPosition(box) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
          scroller.contains(one)
      ),
      screen: window.innerHeight,
      scrollTop: scroller.scrollTop,
      seen: probe.text,
      seenInView:
        seenBox !== undefined && seenBox.bottom > first && seenBox.top < last && lines.length > 0,
      seenKept: probe.seen.isConnected,
      seenTop: seenBox?.top ?? Number.NaN,
      words: box.value,
    };
  }, mark);
}

async function furthest(page: Page): Promise<{ frame: number; jump: number; painted: number }> {
  return page.evaluate(() => {
    const probe = (window as Probed).__probe;
    if (probe === undefined) throw new Error("nothing was marked");
    probe.tracking = false;
    const from = probe.tops[0] ?? Number.NaN;
    const most = (tops: readonly number[]) => Math.max(...tops.map((top) => Math.abs(top - from)));
    const steps = probe.scrolls.slice(1).map((top, at) => top - (probe.scrolls[at] ?? top));
    return {
      frame: most(probe.tops),
      jump: steps.reduce((far, step) => (Math.abs(step) > Math.abs(far) ? step : far), 0),
      painted: most(probe.painted),
    };
  });
}

interface Case {
  readonly length: Length;
  readonly place: Place;
  readonly reader: Reader;
  readonly size: Size;
  readonly when: "late" | "no delay";
}

const LATE: readonly Case[] = SIZES.flatMap((size) => [
  ...(["top", "middle", "typing at the top", "typing in the middle"] as const).map(
    (reader): Case => ({ length: "short", place: "inbox", reader, size, when: "late" })
  ),
  ...(["top", "a little down", "middle", "typing at the top", "scrolling"] as const).map(
    (reader): Case => ({ length: "long", place: "inbox", reader, size, when: "late" })
  ),
  { length: "short", place: "threads", reader: "top", size, when: "late" } as const,
  { length: "long", place: "threads", reader: "top", size, when: "late" } as const,
  { length: "long", place: "threads", reader: "typing at the top", size, when: "late" } as const,
]);
const CONTROL: readonly Case[] = SIZES.flatMap((size) =>
  (["inbox", "threads"] as const).flatMap((place) =>
    (["top", "typing at the top"] as const).map(
      (reader): Case => ({ length: "short", place, reader, size, when: "no delay" })
    )
  )
);

for (const { length, place, reader, size, when } of [...CONTROL, ...LATE]) {
  const name = `${when}, ${place}, ${size.name}, ${length} replies, reader ${reader}`;
  // SLOW(>=2s): one approval, its card held before and after its replies.
  test(`scratch: ${name}`, async ({ browser }, testInfo) => {
    test.setTimeout(90_000);
    const seeded = await seed("LTE");
    if (when === "no delay") await reply(seeded, length);
    const user = await asUser(browser, "alice", {
      hasTouch: size.touch,
      isMobile: size.touch,
      viewport: { height: size.height, width: size.width },
    });
    try {
      const { card, page } = await open(user, place, size, seeded);
      await documentDrawn(place, card);
      await still(page, card);
      const replies = card.locator("[data-ask-thread] [data-reply]");
      if (when === "late") await expect(replies, "no reply before one is written").toHaveCount(0);
      else await expect(replies.last(), "the last reply").toContainText(LAST);
      if (reader.endsWith("middle")) await scrollToMiddle(page, card, size);
      if (reader === "a little down") {
        await card.locator("[data-inbox-pane-scroller]").evaluate((column) => {
          column.scrollTop = 24;
        });
      }
      const typing = reader.startsWith("typing");
      if (typing) await startTyping(page, card, size);
      await still(page, card);
      const shot = (moment: string) =>
        page.screenshot({
          path: testInfo.outputPath(`${name.replaceAll(/[^a-z0-9]+/g, "-")}-${moment}.png`),
        });

      const quiet = await look(page, card, true);
      const hold = await holdAskReads(page, seeded.id);
      if (when === "late") {
        await reply(seeded, length);
        await expect.poll(() => hold.urls.length, { message: "the replies' read is held" }).toBeGreaterThan(0);
        await page.waitForTimeout(600);
        await expect(replies, "no reply while its read is held").toHaveCount(0);
      }
      const waiting = await look(page, card, false);
      await shot("1-before");
      const scrolls = async () => {
        const box = await card.locator("[data-inbox-pane-scroller]").boundingBox();
        if (box === null) throw new Error("the card draws no scroller");
        const x = box.x + box.width / 2;
        if (size.touch) {
          await touchDrag(page, { x, y: box.y + box.height * 0.8 }, { x, y: box.y + box.height * 0.3 }, 0, 60);
          return;
        }
        await page.mouse.move(x, box.y + box.height / 2);
        for (let turn = 0; turn < 60; turn += 1) {
          await page.mouse.wheel(0, 10);
          await page.waitForTimeout(16);
        }
      };
      const going = typing
        ? page.keyboard.type(WHILE_ARRIVING, { delay: 45 })
        : reader === "scrolling"
          ? scrolls()
          : Promise.resolve();
      await page.waitForTimeout(350);
      hold.release();
      await going;
      await expect(replies.last(), "the last reply").toContainText(LAST);
      await still(page, card);
      const after = await look(page, card, false);
      const most = await furthest(page);
      await shot("2-after");
      await page.waitForTimeout(200);

      const moved = after.seenTop - quiet.seenTop;
      console.log(
        `PROBE ${JSON.stringify({ after, held: hold.urls, length, most, moved, place, quiet, reader, size: size.name, waiting, when })}`
      );
      expect.soft(after.replies, "replies on the card").toBeGreaterThanOrEqual(2);
      expect.soft(after.repliesAboveBox, "1. every reply stands above the note box").toBe(true);
      expect.soft(after.covered, "1. the foot covers nothing of the column").toBeLessThanOrEqual(0.5);
      expect.soft(after.linesAboveBox, "1. lines right above the note box").toEqual([]);
      for (const [moment, at] of [["before", waiting], ["after", after]] as const) {
        expect
          .soft(at.readable / at.paneHeight, `2. the share of the pane to read in, ${moment}`)
          .toBeGreaterThanOrEqual(0.35);
      }
      if (reader === "scrolling") {
        expect.soft(Math.abs(most.jump), "3. the longest step of the reader's own scroll").toBeLessThanOrEqual(120);
      } else {
        expect.soft(Math.abs(moved), "3. how far the read words moved").toBeLessThanOrEqual(1);
        expect.soft(most.painted, "3. how far they moved at most on the way, as painted").toBeLessThanOrEqual(1);
      }
      expect.soft(after.focusKept, `4. the focus: ${quiet.focus}, then ${after.focus}`).toBe(true);
      if (typing) {
        const caret = BEFORE_CARET.length + WHILE_ARRIVING.length;
        expect.soft(after.words, "4. the typed words").toBe(`${BEFORE_CARET}${WHILE_ARRIVING}${AFTER_CARET}`);
        expect.soft(after.caret, "4. the caret").toEqual([caret, caret]);
      }
    } finally {
      await user.close();
    }
  });
}

for (const size of SIZES) {
  for (const place of ["inbox", "threads"] as const) {
    // SLOW(>=2s): one approval with replies, opened while every read of the ask is held.
    test(`scratch: opening with the ask's read held, ${place}, ${size.name}`, async ({ browser }, testInfo) => {
      test.setTimeout(90_000);
      const seeded = await seed("OPN");
      await reply(seeded, "short");
      const user = await asUser(browser, "alice", {
        hasTouch: size.touch,
        isMobile: size.touch,
        viewport: { height: size.height, width: size.width },
      });
      try {
        let hold: Hold | undefined;
        const { card, page } = await open(user, place, size, seeded, async (fresh) => {
          hold = await holdAskReads(fresh, seeded.id);
        });
        if (place === "inbox") await documentDrawn(place, card);
        await page.waitForTimeout(2_500);
        const cards = await card.count();
        const drawn = await card.locator("[data-ask-thread] [data-reply]").count();
        await page.screenshot({
          path: testInfo.outputPath(`opening-${place}-${size.width}-held.png`),
        });
        const held = [...(hold?.urls ?? [])];
        hold?.release();
        await documentDrawn(place, card);
        await expect(card.locator("[data-ask-thread] [data-reply]").last()).toContainText(LAST);
        console.log(
          `OPENING ${JSON.stringify({ cardsWhileHeld: cards, held, place, repliesWhileHeld: drawn, size: size.name })}`
        );
      } finally {
        await user.close();
      }
    });
  }
}
