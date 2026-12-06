// What the rows of `ask-header-sweep.e2e.ts` and `ask-header-at-width.e2e.ts` share:
// the session every ask is asked by and the start every row takes
// from it, the widths `web/src/styles.css` names a header's layouts by, what a card's header and
// a closed issue's answered block draw (`Drawn`), and the answered decision block both files
// seed. A helper one of those files needs stays in that file.
import { readFileSync } from "node:fs";

import type { Locator } from "@playwright/test";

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

/** The content edge of a card on each side (the design's Part 5, 21.2 rule 1): 16 px inside its
 *  frame on a desktop, 12 px on a phone, the same in its head and its body. */
export const CARD_INSET = { desktop: 16, phone: 12 } as const;

/** A card's ask body as the page draws it, and the width the design gives it: the card frame's
 *  own width inside its border less the content edge on each side (`CARD_INSET`), both read
 *  from the page. `card` is the card's frame (`[data-ask-card]`) or a host's box around it. A
 *  body that draws narrower than its frame allows - a deeper inset, a box around it - reads
 *  less than its designed width, and the rows that hold a host's body to a width of its own
 *  hold it to this one. */
export async function cardBodyWidths(
  card: Locator,
  inset: number
): Promise<{ body: number; designed: number }> {
  return card.evaluate((root, edge) => {
    const frame = root.matches("[data-ask-card]") ? root : root.querySelector("[data-ask-card]");
    const body = frame?.querySelector("[data-ask-body]");
    if (frame === null || body === null || body === undefined) {
      throw new Error("the card draws no frame with an ask body in it");
    }
    return { body: body.getBoundingClientRect().width, designed: frame.clientWidth - 2 * edge };
  }, inset);
}

/** The lines the card's byline draws (the design's Part 2, 9.2 row 4, "one line above it for
 *  who asked, for whom and when"): one, at every width. The asker's avatar, their name,
 *  "· asked" and the time stand on it; the name gives up width, cut with an ellipsis
 *  (`data-one-line-name`), and the time, which may not shrink below its words, stands beside
 *  it whole.
 *
 *  `main` drew who asked and when at the end of the ask body's first line, beside the kind,
 *  the state label and the copy control, and held that end to one or two lines
 *  (`CardAskHeader`). This part draws the kind and the state in the card's own head
 *  (`CARD_HEAD`) and keeps the copy control in the head's "⋯" menu, so the line who asked and
 *  when stand on is the byline and nothing else stands on it. */
const BYLINE_LINES: Lines = [[0, 1, 1]];

/** A read-only decision block's header (`BlockAskHeader`): from `ASK_BLOCK_LINE` one line, with
 *  "Answered by" on it or on the next; below, the urgency, `Decision` and the label - in two
 *  lines where even those do not fit beside the copy control - then who asked, then who
 *  answered. */
const ANSWERED_BLOCK_LINES: Lines = [
  [ASK_BLOCK_LINE, 1, 2],
  [0, 3, 4],
];

/** The card's frame head, at each place a card is drawn with one: the kind with its mark, the
 *  urgency of an open ask or the state of a settled one - the one place the card names either
 *  (CR-1, CR-5) - and the "⋯" menu, which holds Open page and the copy control. The head reads
 *  its own width (`@container/askhead`), so a sweep sizes the head itself. A decision block's
 *  card draws no head: the block's own frame stands over it (`AskCard`'s `inBlock`).
 *
 *  The head gives no count of lines: it is a wrapping line of controls, and how many lines its
 *  parts take is what its host draws there - the issue and Assign to me below 44rem of head
 *  (`@max-[44rem]/askhead`), the snooze in words below 28rem - and how wide the host draws it.
 *  The seven checks hold it at every width all the same: nothing of it overlaps, nothing
 *  crosses its edges, its words share one baseline and no line of it starts or ends on a dot. */
export const CARD_HEAD: Drawn = {
  fields: {
    kind: "[data-ask-kind]",
    more: "[data-ask-more]",
    state: "[data-ask-urgency], [data-ask-state]",
  },
  row: "[data-ask-card-head]",
};

/** The card's byline, the line above the question at every place a card is drawn, settled as
 *  well as open (`ask-body/AskBody.tsx`'s `sourceLine`, handed to a record as well): the
 *  asker's avatar, their name, "· asked" and the time. Its layout follows the ask body's width,
 *  which the sweeps size, since the time's form does (`Timestamp`'s `shortUnder`,
 *  `ASK_BODY_WIDE`). */
export const CARD_BYLINE: Drawn = {
  fields: {
    avatar: "[data-ask-avatar]",
    asker: "[data-one-line-name]",
    time: "time",
  },
  lines: BYLINE_LINES,
  row: "[data-ask-byline]",
  sized: "[data-ask-body]",
};

/** A closed issue's answered block, whose own header draws everything. Its one control is the
 *  "⋯" menu, which holds Copy reference and the asking session's copy handles: the design's
 *  Part 2, 9.4 gives the menu the copy icon's own place, so the header draws no copy icon of
 *  its own (`ask-body/AskHeader.tsx`'s `BlockAskHeader`; INFRA-6758's architect, 2026-12-03). */
export const ANSWERED_BLOCK: Drawn = {
  fields: {
    answered: "[data-dispatch-ask-answered]",
    asked: "[data-dispatch-ask-asked]",
    asker: "[data-dispatch-ask-asked] > [title]",
    decision: "strong",
    label: "[data-ask-state-label]",
    more: "[data-ask-more]",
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
