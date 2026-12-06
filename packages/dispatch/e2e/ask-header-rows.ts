// What the rows of `ask-header-sweep.e2e.ts` and `ask-header-at-width.e2e.ts` share:
// the session every ask is asked by and the start every row takes
// from it, the widths `web/src/styles.css` names a header's layouts by, what a card's header and
// a closed issue's answered block draw (`Drawn`), and the answered decision block both files
// seed. A helper one of those files needs stays in that file.
import { readFileSync } from "node:fs";

import { type FakeSession, setLiveSessions } from "./agents";
import { answerAsk, createIssue, createProject } from "./api";
import type { Drawn, Lines } from "./ask-header-reader";
import { indexedBlockAsk } from "./editor";
import { asSession } from "./inbox-threads";
import { resetDatabase } from "./seed";
import { sessionIds } from "./session-ids";

/** The one session every ask here is asked by, and whose turn an agent's turn is: its title is
 *  the longest name a header draws, the name that has to give up its width. */
export const planner: FakeSession = {
  capabilities: ["steer"],
  dir: "/workspaces/planner",
  last_seen: 1_700_000_000_000,
  machine_id: "e2e",
  roles: [],
  session_id: sessionIds.planner,
  title: "Release planner for the ledger mirror",
};

export const asker = asSession(planner);

/** What every row of both files starts from, before it seeds anything: an emptied database, and
 *  `planner` the one session the fake Envoy holds live. */
export async function resetToPlanner(): Promise<void> {
  await resetDatabase();
  await setLiveSessions([planner]);
}

/** The sheet whose `@theme` names the decision block header's layout width as a container size
 *  (`--container-ask-block-line`). */
const STYLESHEET = readFileSync(new URL("../web/src/styles.css", import.meta.url), "utf8");

/** The browser's own default font size, which every row reads at unless it says otherwise: the
 *  px of a `rem`, since nothing in `styles.css` sizes the root. */
export const DEFAULT_FONT = 16;

/** The width `styles.css`'s `@theme` names `--container-<name>`, in px of a root whose `rem` is
 *  `rem` px: the one place each layout width is written, so these rows read the width the
 *  classes do. */
export function containerWidth(name: string, rem = DEFAULT_FONT): number {
  const found = new RegExp(`--container-${name}:\\s*([\\d.]+)rem;`).exec(STYLESHEET);
  if (found?.[1] === undefined) {
    throw new Error(`web/src/styles.css's @theme names no --container-${name} in rem`);
  }
  return Number(found[1]) * rem;
}

/** From this width a read-only decision block's header is one line, below it rows
 *  (`--container-ask-block-line`, 36rem). */
const ASK_BLOCK_LINE = containerWidth("ask-block-line");
/** From this width of the ask body the time on its first line says its long form ("59 minutes
 *  ago", `Timestamp`'s `shortUnder`), and where nothing leads the line (a decision block's card)
 *  its end stands alone at the row's right, at most three quarters of it; below it the time says
 *  its short form ("59m ago") and that end takes the row's width from its left. The body is the
 *  container (`@container/ask-body` on `web/src/features/ask-body/AskBody.tsx`'s root), and both
 *  switch at `@max-[32rem]/ask-body`: the time in `web/src/features/refs/Timestamp.tsx`'s
 *  `SHORT_FORM_UNDER`, the end in `AskHeader.tsx`'s `UNLED`. Where something leads (the kind),
 *  the line keeps one layout on both sides of it, above the question's words. */
export const ASK_BODY_WIDE = 32 * DEFAULT_FONT;
/** Under this width of the ask body, where something leads the end of its first line (the kind),
 *  who asked and when stand beside the kind where every part fits on the line with the asker's
 *  name whole, and on a line of their own under it where they do not, the name whole on up to two
 *  lines; the kind's line keeps the label and the copy control (`@max-[20rem]/ask-body` in
 *  `CardAskHeader`, whose comment says why the width is there). */
export const ASK_BODY_STACKED = 20 * DEFAULT_FONT;

/** The end of the ask body's first line (`CardAskHeader`) where a kind leads it, whose label and
 *  copy control hold the end of its first line at every width, so neither takes a line under who
 *  asked and when: the reader holds the copy control to the line of the end's first part.
 *
 *  Under `ASK_BODY_STACKED` it is one line where every part fits on it with the asker's name
 *  whole, and two where they do not: the kind's, with the label and the copy control, and who
 *  asked and when's, the name whole on it, on up to two lines of its own text. The long-titled
 *  session's name never fits beside the kind there, so its sweeps read two lines; which width
 *  holds a short name on one line is the margin card's narrowed row's to say
 *  (`ask-header-sweep.e2e.ts`), from what each part is measured to take.
 *
 *  From `ASK_BODY_STACKED` it is one line where its parts fit, the asker's name cut first, and
 *  two where even the name's floor leaves the time no room beside it, which moves under the
 *  name, or where even who asked and when's least leaves them no room beside the kind, which
 *  moves them under it across the header's width. The desktop's boxes do that only with the
 *  wider "Answered" label, up to about 344 px of body: the margin card's header is two lines
 *  while a reader changes an answer ("Answered"), with the label and the copy control on the
 *  first line. A phone's 44 px touch boxes do it up to about 364 px (392 with "Answered"). From
 *  `ASK_BODY_WIDE`, where the time says its long form, it is one line with either label.
 *
 *  That is what every sweep of a card measured, on `chromium` and `iphone` and at the 16 px and
 *  20 px default fonts, but a card whose agent asker acts for a person: with the ` (for alice)`
 *  suffix it draws up to three lines under 260 px of body, and is held to its own lines
 *  (`ask-header-sweep.e2e.ts`'s `OWNED_CARD`). The counts are the reader's (`readHeader`): a
 *  part opens a line only below the foot of every part but the copy control on the line above,
 *  so the asker's name on two lines of its own text, which stand beside the time on one line of
 *  the header, counts once. A card whose end nothing leads - a decision block's, whose frame
 *  draws the kind - is held to its own lines too (`BLOCK_CARD`). */
const CARD_LINES: Lines = [[0, 1, 2]];

/** A read-only decision block's header (`BlockAskHeader`): from `ASK_BLOCK_LINE` one line, with
 *  "Answered by" on it or on the next; below, the urgency, `Decision` and the label - in two
 *  lines where even those do not fit beside the copy control - then who asked, then who
 *  answered. */
const ANSWERED_BLOCK_LINES: Lines = [
  [ASK_BLOCK_LINE, 1, 2],
  [0, 3, 4],
];

/** The header's own parts on an open ask's first line, at each place a card is drawn: the
 *  header is the row holding the line and the question's words under it (`[data-ask-card-row]`),
 *  its row (`Drawn.row`) the line's end, and its layout follows the ask body's width, which the
 *  sweeps size. The urgency notch, the anchor and whose turn it is stand outside it, on the card
 *  and under the words. */
export const CARD_HEADER: Drawn = {
  fields: {
    asked: "[data-ask-card-asked]",
    asker: "[data-ask-card-asked] [data-ask-asker-name]",
    copy: "[data-copy-ref] button",
    label: "[data-ask-state-label]",
    "live link": '[data-ask-card-asked] a[aria-label^="Open live conversation"]',
    time: "[data-ask-card-asked] time",
  },
  lines: CARD_LINES,
  row: "[data-ask-card-end]",
  sized: "[data-ask-body]",
};

/** A closed issue's answered block, whose own header draws everything. */
export const ANSWERED_BLOCK: Drawn = {
  fields: {
    answered: "[data-dispatch-ask-answered]",
    asked: "[data-dispatch-ask-asked]",
    asker: "[data-dispatch-ask-asked] > [title]",
    copy: "[data-copy-ref] button",
    decision: "strong",
    label: "[data-ask-state-label]",
    time: "[data-dispatch-ask-asked] time",
    urgency: "[data-dispatch-ask-pill]",
  },
  lines: ANSWERED_BLOCK_LINES,
  row: "header",
};

/** An issue whose spec holds one decision block, asked by the long-titled session and answered,
 *  with the time the server says the answer was given. Each row closes the issue once it has
 *  seeded what it needs on it: a closed issue's answered block draws its own header, since no
 *  card under it carries the provenance. */
export async function seedAnsweredBlock() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    {
      project: "CORE",
      spec: 'Intro.\n\n:::ask{#decide urgency="blocking" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n',
      title: "Closed block header",
    },
    asker
  );
  const blockAsk = await indexedBlockAsk(issue.key, "decide");
  const answered = await answerAsk(blockAsk.id, {
    expected_edited_at: null,
    selected: ["Left"],
    text: "Left.",
  });
  if (answered.answer === null) throw new Error("the answered ask holds no answer");
  return { answeredAt: answered.answer.at, blockAsk, issue };
}
