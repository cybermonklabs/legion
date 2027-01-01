/** @stack real scratch: holds the replies of an approval's card until its document is drawn */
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
    { body: `Reply 1. ${MORE}`, by: agent },
    { body: `Reply 2. ${MORE}`, by: alice },
    { body: `Reply 3. ${MORE}\n\n${LAST}`, by: agent },
  ],
  short: [
    { body: "Reply 1. Step 2 says about 25 minutes. Is that measured?", by: agent },
    { body: "Reply 2. Measured on staging last Thursday: 23 minutes.", by: alice },
    { body: `Reply 3. Then the plan holds as written. ${LAST}`, by: agent },
  ],
} as const;
type Length = keyof typeof REPLIES;

const SIZES = [
  { height: 844, name: "390 touch", touch: true, width: 390 },
  { height: 800, name: "1280 mouse", touch: false, width: 1280 },
  { height: 900, name: "1440 mouse", touch: false, width: 1440 },
] as const;
type Size = (typeof SIZES)[number];
type Place = "inbox";
type Reader = "top" | "a little down" | "middle" | "typing at the top" | "typing in the middle";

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
  size: Size,
  seeded: { id: string; key: string }
): Promise<{ card: Locator; page: Page }> {
  const page = await user.newPage();
  await page.goto("/?assignee=everyone");
  await selectRow(page, seeded.id);
  const within = size.width < 1024 ? readingView(page) : inboxPane(page);
  return { card: within.locator("article[data-ask-card]"), page };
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

async function documentDrawn(card: Locator): Promise<void> {
  await expect(card.locator("[data-ask-card-head]").first(), "the card's head").toBeVisible();
  const documents = card.locator("[data-ask-documents]");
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

interface Line {
  readonly bottom: number;
  readonly top: number;
  readonly whole: boolean;
}

interface Layout {
  readonly content: number;
  readonly documents: readonly [number, number];
  readonly fold: string | null;
  readonly head: string | null;
  readonly heights: readonly number[];
  readonly order: readonly string[];
  readonly question: readonly [number, number];
  readonly thread: readonly [number, number];
}

interface Look {
  readonly caret: readonly [number, number] | null;
  readonly focusKept: boolean;
  readonly layout: Layout;
  readonly passage: { readonly inView: boolean; readonly text: string; readonly top: number };
  readonly question: readonly Line[];
  readonly rule: {
    readonly aboveDocument: boolean;
    readonly fromThreadToBox: number;
    readonly freeIfAtTheFoot: number;
    readonly newestInView: boolean;
    readonly threadShare: number;
  };
  readonly scrollTop: number;
  readonly words: string;
}

type Probed = Window & {
  __probe?: {
    focus: Element | null;
    passage: Element;
    painted: { passage: number; question: number }[];
    tracking: boolean;
  };
};

async function look(page: Page, card: Locator, mark: boolean): Promise<Look> {
  await nextFrames(page);
  return card.evaluate((frame, marks) => {
    const held = window as Probed;
    const pane = frame.closest('[data-testid="inbox-pane"]');
    const scroller = frame.querySelector<HTMLElement>("[data-inbox-pane-scroller]");
    const content = scroller?.querySelector<HTMLElement>("[data-inbox-pane-content]");
    const foot = frame.querySelector<HTMLElement>("[data-held-foot]");
    const box = foot?.querySelector("textarea");
    const question = content?.querySelector<HTMLElement>("[data-ask-question]");
    const thread = content?.querySelector<HTMLElement>("[data-ask-thread]");
    const documents = content?.querySelector<HTMLElement>("[data-ask-documents]");
    if (!pane || !scroller || !content || !foot || !box || !question || !thread || !documents) {
      throw new Error(
        `missing: ${JSON.stringify({ box: !box, content: !content, documents: !documents, foot: !foot, pane: !pane, question: !question, thread: !thread })}`
      );
    }
    const port = scroller.getBoundingClientRect();
    const edge = Math.min(port.bottom, foot.getBoundingClientRect().top);
    const round = (value: number) => Math.round(value * 10) / 10;
    const ownWords = (one: Element) =>
      [...one.childNodes].some((node) => node instanceof Text && node.data.trim() !== "");
    const range = document.createRange();
    range.selectNodeContents(question);
    const lines = new Map<number, DOMRect>();
    for (const rect of range.getClientRects()) {
      if (rect.width > 2 && rect.height > 2) lines.set(Math.round(rect.bottom / 4), rect);
    }
    const seen = [...lines.values()].map((rect): Line => {
      const y = (rect.top + rect.bottom) / 2;
      const hits = [rect.left + 2, (rect.left + rect.right) / 2, rect.right - 2].every((x) => {
        const hit = document.elementFromPoint(x, y);
        return hit !== null && question.contains(hit);
      });
      return {
        bottom: round(rect.bottom),
        top: round(rect.top),
        whole: hits && rect.top >= port.top - 0.5 && rect.bottom <= edge + 0.5,
      };
    });
    if (marks) {
      const middle = (port.top + edge) / 2;
      let passage: Element | null = null;
      let nearest = Number.POSITIVE_INFINITY;
      for (const one of content.querySelectorAll("*")) {
        const at = one.getBoundingClientRect();
        if (!ownWords(one) || at.height === 0 || at.width < 8) continue;
        if (!one.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) continue;
        const away =
          Math.max(at.top - middle, middle - at.bottom, 0) +
          Math.abs((at.top + at.bottom) / 2 - middle) / 1000;
        if (away < nearest) {
          nearest = away;
          passage = one;
        }
      }
      if (passage === null) throw new Error("no words in the middle of the card");
      const probe = { focus: document.activeElement, painted: [], passage, tracking: true } as NonNullable<
        Probed["__probe"]
      >;
      held.__probe = probe;
      const read = () => ({
        passage: probe.passage.isConnected
          ? probe.passage.getBoundingClientRect().top
          : Number.NaN,
        question: question.isConnected ? question.getBoundingClientRect().top : Number.NaN,
      });
      const track = () => {
        if (!probe.tracking) return;
        const channel = new MessageChannel();
        channel.port1.onmessage = () => probe.painted.push(read());
        channel.port2.postMessage(0);
        requestAnimationFrame(track);
      };
      track();
    }
    const probe = held.__probe;
    const from = content.getBoundingClientRect().top;
    const span = (one: Element): readonly [number, number] => {
      const at = one.getBoundingClientRect();
      return [round(at.top - from), round(at.height)];
    };
    const replies = [...thread.querySelectorAll("[data-reply]")];
    const fold = [...thread.querySelectorAll("button")].find((one) =>
      /earlier repl/.test(one.textContent ?? "")
    );
    const heading = [...thread.querySelectorAll("*")].find(
      (one) => ownWords(one) && /^\d+ repl(y|ies)$/.test(one.textContent?.trim() ?? "")
    );
    const passage = probe?.passage.isConnected === true ? probe.passage.getBoundingClientRect() : null;
    const newest = replies.at(-1)?.getBoundingClientRect();
    const paneHeight = pane.getBoundingClientRect().height;
    const threadBox = thread.getBoundingClientRect();
    const above = port.top - pane.getBoundingClientRect().top;
    return {
      caret:
        document.activeElement === box ? ([box.selectionStart, box.selectionEnd] as const) : null,
      focusKept: probe !== undefined && document.activeElement === probe.focus,
      layout: {
        content: round(content.getBoundingClientRect().height),
        documents: span(documents),
        fold: fold === undefined ? null : `${fold.textContent?.trim()}, ${fold.getAttribute("aria-expanded")}`,
        head: heading?.textContent?.trim() ?? null,
        heights: replies.map((one) => round(one.getBoundingClientRect().height)),
        order: replies.map((one) => /Reply \d/.exec(one.textContent ?? "")?.[0] ?? "?"),
        question: span(question),
        thread: span(thread),
      },
      passage: {
        inView: passage !== null && passage.bottom > port.top && passage.top < edge,
        text: probe?.passage.textContent?.trim().slice(0, 40) ?? "",
        top: passage === null ? Number.NaN : round(passage.top),
      },
      question: seen,
      rule: {
        aboveDocument:
          (thread.compareDocumentPosition(documents) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
        freeIfAtTheFoot: round(
          ((paneHeight - above - foot.getBoundingClientRect().height - threadBox.height) /
            paneHeight) *
            100
        ),
        fromThreadToBox: round(edge - threadBox.bottom),
        newestInView: newest !== undefined && newest.top >= port.top - 0.5 && newest.bottom <= edge + 0.5,
        threadShare: round((threadBox.height / paneHeight) * 100),
      },
      scrollTop: scroller.scrollTop,
      words: box.value,
    };
  }, mark);
}

async function furthest(page: Page): Promise<{ frames: number; passage: number; question: number }> {
  return page.evaluate(() => {
    const probe = (window as Probed).__probe;
    if (probe === undefined) throw new Error("nothing was marked");
    probe.tracking = false;
    const first = probe.painted[0];
    if (first === undefined) throw new Error("no frame was read");
    return {
      frames: probe.painted.length,
      passage: Math.max(...probe.painted.map(({ passage }) => Math.abs(passage - first.passage))),
      question: Math.max(
        ...probe.painted.map(({ question }) => Math.abs(question - first.question))
      ),
    };
  });
}

interface Case {
  readonly arrive: "one by one" | "together";
  readonly length: Length;
  readonly reader: Reader;
  readonly size: Size;
}

const CASES: readonly Case[] = SIZES.flatMap((size) =>
  (["short", "long"] as const).flatMap((length): Case[] => [
    { arrive: "together", length, reader: "top", size },
    { arrive: "together", length, reader: "typing at the top", size },
    { arrive: "one by one", length, reader: "top", size },
    { arrive: "together", length, reader: "a little down", size },
    { arrive: "together", length, reader: "middle", size },
    { arrive: "together", length, reader: "typing in the middle", size },
  ])
);

for (const { arrive, length, reader, size } of CASES.filter(
  (one) => one.reader === "top" && one.arrive === "together"
)) {
  const name = `${size.name}, ${length} replies ${arrive}, reader ${reader}`;
  // SLOW(>=2s): one approval, its card held before and after its replies, and opened anew.
  test(`scratch: ${name}`, async ({ browser }, testInfo) => {
    test.setTimeout(90_000);
    const seeded = await seed("LTE");
    const user = await asUser(browser, "alice", {
      hasTouch: size.touch,
      isMobile: size.touch,
      viewport: { height: size.height, width: size.width },
    });
    try {
      const { card, page } = await open(user, size, seeded);
      await documentDrawn(card);
      await still(page, card);
      const replies = card.locator("[data-ask-thread] [data-reply]");
      await expect(replies, "no reply before one is written").toHaveCount(0);
      const inDocument = reader.endsWith("middle");
      if (inDocument) await scrollToMiddle(page, card, size);
      if (reader === "a little down") {
        await card.locator("[data-inbox-pane-scroller]").evaluate((column) => {
          column.scrollTop = 24;
        });
      }
      const typing = reader.startsWith("typing");
      if (typing) await startTyping(page, card, size);
      await still(page, card);
      const shot = (on: Page, moment: string) =>
        on.screenshot({
          path: testInfo.outputPath(`${name.replaceAll(/[^a-z0-9]+/g, "-")}-${moment}.png`),
        });

      if (arrive === "together") {
        const quiet = await holdAskReads(page, seeded.id);
        await reply(seeded, length);
        await expect
          .poll(() => quiet.urls.length, { message: "the replies' read is held" })
          .toBeGreaterThan(0);
        await page.waitForTimeout(600);
        await expect(replies, "no reply while its read is held").toHaveCount(0);
        await finish(quiet.release);
      } else {
        await finish(() => {});
      }

      async function finish(release: () => void): Promise<void> {
        const before = await look(page, card, true);
        await shot(page, "1-before");
        const going = typing
          ? page.keyboard.type(WHILE_ARRIVING, { delay: 45 })
          : Promise.resolve();
        await page.waitForTimeout(350);
        release();
        if (arrive === "one by one") {
          for (const [at, { body, by }] of REPLIES[length].entries()) {
            await createComment(seeded.key, { ask_id: seeded.id, body }, by);
            await expect(replies.last()).toContainText(`Reply ${at + 1}.`);
          }
        }
        await going;
        await expect(replies.last(), "the last reply").toContainText(LAST);
        await still(page, card);
        const after = await look(page, card, false);
        const most = await furthest(page);
        await shot(page, "2-after");

        const again = await open(user, size, seeded);
        await documentDrawn(again.card);
        await expect(
          again.card.locator("[data-ask-thread] [data-reply]").last(),
          "opened anew: the last reply"
        ).toContainText(LAST);
        await still(again.page, again.card);
        const anew = await look(again.page, again.card, false);
        await shot(again.page, "3-anew");
        let unread: Layout | null = null;
        if (reader === "top" && arrive === "together") {
          const second = await seed("LTF");
          await reply(second, length);
          const first = await open(user, size, second);
          await documentDrawn(first.card);
          await expect(
            first.card.locator("[data-ask-thread] [data-reply]").last(),
            "opened with unread replies: the last reply"
          ).toContainText(LAST);
          await still(first.page, first.card);
          unread = (await look(first.page, first.card, false)).layout;
          await shot(first.page, "4-unread");
        }
        console.log(
          `CHECK ${JSON.stringify({ after, anew, arrive, before, length, most, reader, size: size.name, unread })}`
        );

        expect.soft(most.frames, "frames that were read").toBeGreaterThan(5);
        if (inDocument) {
          expect.soft(after.passage.inView, "2. the passage is in sight").toBe(true);
          expect
            .soft(Math.abs(after.passage.top - before.passage.top), "2. how far the passage moved")
            .toBeLessThanOrEqual(1);
          expect.soft(most.passage, "2. how far it moved at most on the way").toBeLessThanOrEqual(1);
        } else {
          expect.soft(before.question.length, "1. lines of the question").toBeGreaterThan(0);
          expect.soft(after.question, "1. the question's lines").toEqual(before.question);
          if (reader !== "a little down") {
            expect
              .soft(after.question.every(({ whole }) => whole), "1. every line of the question is whole")
              .toBe(true);
          }
          expect.soft(most.question, "1. how far the question moved at most on the way").toBeLessThanOrEqual(0.5);
        }
        expect.soft(after.focusKept, "1. the focus").toBe(true);
        if (typing) {
          const caret = BEFORE_CARET.length + WHILE_ARRIVING.length;
          expect.soft(after.words, "1. the typed words").toBe(`${BEFORE_CARET}${WHILE_ARRIVING}${AFTER_CARET}`);
          expect.soft(after.caret, "1. the caret").toEqual([caret, caret]);
        }
        expect.soft(after.layout, "3. the layout, late and opened anew").toEqual(anew.layout);
      }
    } finally {
      await user.close();
    }
  });
}
