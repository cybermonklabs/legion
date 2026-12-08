import { useEffect } from "react";
import { useLocation } from "react-router-dom";

import { placeInView } from "../doc/readers-place";
import { type IssueTab, parseIssuePath } from "../refs/page-routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { drawsContents } from "./contents-frame";
import { FILTER_CONTROL, WORDS_BOX } from "./IssuePresets";
import { bringOnScreen, FILTER_ROW_ATTRIBUTE } from "./identity-block";
import { issueAddress, presetPath, wordsQuery } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import { READER_ACTS } from "./reader-acts";
import { useWriteEntry } from "./readers-row-record";
import { focusAsOpening, leaveTheView } from "./tree-focus";

/**
 * The parts of the page a chord brings the reader to, by the mark the page draws each one
 * with. They are the marks `e2e/issue-page.ts` reads the page by, so the keyboard and the
 * checks look for the same element and neither has a name of its own for a part of the page.
 */
const PARTS = {
  // The filter by words: its box (`IssuePresets.tsx`), which the element carrying the mark holds,
  // in the menu of the view row's Filter control at every width (design part 5).
  filter: WORDS_BOX,
  // The outline, by its name: the Contents pane's list is a tree too, and it stands before the
  // outline in the page.
  tree: `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`,
} as const;

/** What takes the focus inside each part, where the part itself does not: the tree's one tab
 *  stop. */
const TAKES_FOCUS: Readonly<Record<keyof typeof PARTS, string | undefined>> = {
  // The words box is its own focus.
  filter: undefined,
  tree: '[data-node-row][tabindex="0"]',
};

/**
 * How many frames a chord keeps what it showed on screen after it showed it. What a chord
 * opens mounts over several commits and some of it places its own reader as it does, which can
 * scroll what the chord had just shown off the screen. The chord is the reader's own request and
 * the later intent, so it is what stands - and only until the reader moves the focus off the
 * control the chord left it on, which is them moving on.
 */
const SETTLING_FRAMES = 20;

/** Shows `shown`, which is `found` where the whole part fits the screen and the control the
 *  chord leaves the focus on where it does not. */
function showPart(found: HTMLElement, takes: HTMLElement): HTMLElement {
  const whole = found.getBoundingClientRect().height <= window.innerHeight;
  const shown = whole ? found : takes;
  placeInView(shown, { block: whole ? "start" : "center" });
  bringOnScreen(shown);
  return shown;
}

/** The frame the pending `t f` waits for the Filter control in, if one does: a press while one
 *  waits takes its place, so the menu opens once. */
let waitingForFilterControl: number | undefined;

/**
 * Opens the Filter menu and puts the caret in its words box, in the frame in which the view row
 * draws the Filter control (design part 5): the row draws no control until the page's reads have
 * answered, so a chord pressed before then waits for it, however long the reads take, and gives
 * up only when the page's view row is gone. The words are in the Filter control's menu: the
 * chord opens the menu as the reader's press would, and goes on to the words once it is drawn.
 */
function openFilterMenuWhenDrawn(): void {
  if (waitingForFilterControl !== undefined) cancelAnimationFrame(waitingForFilterControl);
  const look = () => {
    waitingForFilterControl = undefined;
    const control = document.querySelector<HTMLElement>(FILTER_CONTROL);
    if (control !== null) {
      control.click();
      reachPart("filter");
      return;
    }
    if (document.querySelector(`[${FILTER_ROW_ATTRIBUTE}]`) !== null) {
      waitingForFilterControl = requestAnimationFrame(look);
    }
  };
  look();
}

/** The wait of the chord that reached for a part the page had not drawn yet, if one waits: a
 *  chord pressed while one waits takes its place, and the reader's next act, or the row going,
 *  ends it. */
let reaching: AbortController | undefined;

function stopReaching(): void {
  reaching?.abort();
}

/** The element of `part` the page has drawn, or null while it has not: a part mounted inside a
 *  hidden element is not drawn yet either, and a hidden control takes no focus. */
function drawnPart(part: keyof typeof PARTS): HTMLElement | null {
  const found = document.querySelector<HTMLElement>(PARTS[part]);
  return found === null || found.closest("[hidden]") !== null ? null : found;
}

/**
 * Brings the part of the page `part` names on screen and puts the focus in it, once the page
 * has drawn it: a chord navigates, and what it opens is on the page a frame or two later (R9,
 * c-keyboard, which reads both the box and the focus), or as long after as the reads its view
 * draws from take (the view draws nothing before the page's first frame, `slots/first-frame.ts`).
 * A part not drawn yet is waited for by what the page tells: the document changing, in which the
 * part is drawn or its hidden mark goes. No count of frames ends the wait, since no count says how
 * long a read takes; the reader's next act (`READER_ACTS`) does, as it ends the page's own placing
 * of the focus, and so does a chord pressed after, or the view row going. A page that draws no
 * such part leaves the focus where it was. A chord that turns a view on (`opensView`) shows
 * nothing: the view opens at the top of the page (part N's R1, `slots/stage.tsx`'s `ViewStage`),
 * and the focus the chord puts in its tree is the view's opening focus (`focusAsOpening`), on
 * the tab-stop row or on the tree itself, which places nothing on screen.
 */
function reachPart(part: keyof typeof PARTS, opensView = false): void {
  stopReaching();
  const found = drawnPart(part);
  if (found !== null) {
    focusPart(found, part, opensView);
    return;
  }
  const waiting = new AbortController();
  reaching = waiting;
  const drawing = new MutationObserver(() => {
    const arrived = drawnPart(part);
    if (arrived === null) return;
    waiting.abort();
    focusPart(arrived, part, opensView);
  });
  waiting.signal.addEventListener("abort", () => {
    drawing.disconnect();
    if (reaching === waiting) reaching = undefined;
  });
  drawing.observe(document.body, {
    attributeFilter: ["hidden"],
    attributes: true,
    childList: true,
    subtree: true,
  });
  // The press that started the chord is the one being handled now, which a listener added now
  // does not hear; the next act is the reader's.
  for (const type of READER_ACTS) {
    window.addEventListener(type, () => waiting.abort(), {
      capture: true,
      signal: waiting.signal,
    });
  }
}

/** Puts the focus in `found`, the drawn element of `part`, as the chord asks. */
function focusPart(found: HTMLElement, part: keyof typeof PARTS, opensView: boolean): void {
  // The menu is a layer over the page, under the control that opened it, which no scroll of the
  // page brings nearer: the box takes the caret where it stands.
  if (part === "filter") {
    found.focus({ preventScroll: true });
    return;
  }
  const inside = TAKES_FOCUS[part];
  const takes = inside === undefined ? found : (found.querySelector<HTMLElement>(inside) ?? found);
  if (opensView) {
    focusAsOpening(takes);
    return;
  }
  // The focus is taken without scrolling to it, and what the chord opens is then shown from its
  // own top. A part taller than the screen cannot be shown whole, so there the chord shows the
  // control it leaves the reader on instead, in the middle of the screen.
  takes.focus({ preventScroll: true });
  showPart(found, takes);
  keepPartOnScreen(found, takes, SETTLING_FRAMES);
}

/** Shows the part again, for `left` frames, whenever what the chord showed has been scrolled
 *  off the screen by the page drawing itself. The focus leaving the control the chord placed
 *  ends it: from there the reader is moving by their own keys and the page follows them. */
function keepPartOnScreen(found: HTMLElement, takes: HTMLElement, left: number): void {
  if (left <= 0) return;
  requestAnimationFrame(() => {
    if (document.activeElement !== takes) return;
    const whole = found.getBoundingClientRect().height <= window.innerHeight;
    const box = (whole ? found : takes).getBoundingClientRect();
    if (box.top < 0 || box.bottom > window.innerHeight) showPart(found, takes);
    keepPartOnScreen(found, takes, left - 1);
  });
}

/**
 * The view a view's chord turns on from the view `active`: the view itself, or, where that view
 * is the one on, Conversation, the page with every view off - the chord toggles it, as pressing
 * the view's own control does (R2).
 */
function toggled(view: Preset, active: Preset): Preset {
  return view === active ? "conversation" : view;
}

/**
 * The chords of the view row, which are the `t` table of the spec's Design section for its
 * views. Each one opens the address of a view (`presetPath`) and puts the focus in what that
 * address draws, once it has taken the focus off the view it leaves (`leaveTheView`).
 *
 * `t w` toggles Dashboard (dispatch://INFRA-5702/spec#b-r-new-page), and `t t` Threads
 * (dispatch://INFRA-5704/spec#b-r-control); neither draws an outline, so each leaves the focus
 * where it was. `t s`, `t k`, `t p` and `t d` toggle the Spec, Verification, Plan and Decisions
 * views, and `t c` is the conversation, the page with every view off; each leaves the focus in
 * the outline. A label names what the chord does on this page, in the view row's own names
 * (`PRESET_NAMES`). The table is exported for the inventory of the places that write
 * Conversation's address (`issue-address.test.ts`).
 */
export const CHORDS: readonly {
  keys: string;
  label: string;
  /** The view the chord turns on from the view on, whose address it opens. */
  opens: (active: Preset) => Preset;
  /** The part the chord puts the focus in, where the address draws one. */
  part?: keyof typeof PARTS;
  /** What names the binding: the tab the address was that tab's, or Threads, which no tab of
   *  today's page is, so `IssueTab` and the tabs today's page binds stay as they are. */
  tab: IssueTab | "threads";
}[] = [
  {
    keys: "t w",
    label: `Turn ${PRESET_NAMES.dashboard} on or off`,
    opens: (active) => toggled("dashboard", active),
    tab: "dashboard",
  },
  {
    keys: "t t",
    label: `Turn ${PRESET_NAMES.threads} on or off`,
    opens: (active) => toggled("threads", active),
    tab: "threads",
  },
  {
    keys: "t s",
    label: `Turn the ${PRESET_NAMES.spec} filter on or off`,
    part: "tree",
    opens: (active) => toggled("spec", active),
    tab: "spec",
  },
  // `t v` is the activity and `t c` the conversation, so the checks take their own `k`; `t p`
  // is free (`p` alone focuses the priority, which is a different scope of key).
  {
    keys: "t k",
    label: `Turn the ${PRESET_NAMES.verification} filter on or off`,
    part: "tree",
    opens: (active) => toggled("verification", active),
    tab: "verification",
  },
  {
    keys: "t p",
    label: `Turn the ${PRESET_NAMES.plan} filter on or off`,
    part: "tree",
    opens: (active) => toggled("plan", active),
    tab: "plan",
  },
  {
    keys: "t d",
    label: `Turn the ${PRESET_NAMES.decisions} filter on or off`,
    part: "tree",
    opens: (active) => toggled("decisions", active),
    tab: "decisions",
  },
  {
    keys: "t c",
    label: `${PRESET_NAMES.conversation}: turn every filter off`,
    part: "tree",
    opens: () => "conversation",
    tab: "conversation",
  },
];

/**
 * The `issue` scope of the new issue page, the chords of its view row in it, and the selection
 * bar's `q` and `d` (`threads/quote-reply.ts`).
 *
 * The scope is the issue page: the page's other keys bind into this same scope as the parts that
 * draw what they act on land, and none pushes a scope of its own.
 *
 * The bar shows over the words of a text a reader may quote - an entry of a thread's opened
 * record, a thread's card or an ask's card in Details, which is no dialog beside the page from
 * the phone's width up, so its keys are this scope's (`MarginSheet`'s `drawer`) - and its two
 * keys act wherever it shows them, the focus on the page or in Details: `q` quotes the words in
 * a reply, and `d` defines an ask's words. The tree's own `q` stands down while they are
 * selected (`useTreeKeymap.ts`'s `tree-question`), as the Inbox's list keys stand down while a
 * card's apply, so no press fires two bindings. An ask card holding the focus takes both first,
 * in its own scope (`ask-card-keys.ts`); the phone's Details is a dialog, which registers the two
 * in its own scope (`useDialog`).
 */
export function useIssueKeymap(issueKey: string): void {
  const navigate = useWriteEntry();
  const { hash, pathname, search } = useLocation();
  // The view the address has on, which a view's chord toggles from: the issue's own address is
  // Dashboard's unless it names a node or words, so the whole address is read.
  const route = parseIssuePath(pathname);
  const active =
    route === undefined ? "conversation" : issueAddress(route, search, hash, undefined).preset;
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  // The wait of a chord for a part not drawn yet goes with the row that binds it.
  useEffect(() => stopReaching, []);
  useKeymap(
    "issue",
    CHORDS.map(({ keys, label, opens, part, tab }) => ({
      // A chord opens an address and leaves the focus in what it drew.
      effect: "moves the reader" as const,
      id: `tab-${tab}`,
      keys,
      label,
      run: () => {
        // A chord pressed before the last one found its part is the reader's later intent.
        stopReaching();
        const view = opens(active);
        // The view the stage draws now goes, so the focus leaves it first, as a press of the
        // view's control takes it (`IssuePresets.tsx`): a chord pressed on a row of that view
        // leaves Details on the issue's own facts, as the press does.
        navigate(presetPath(issueKey, view), { before: () => leaveTheView(view) });
        // The part is looked for once the address has drawn: the outline is the same element
        // under every view, and a row of the view being left would take the focus and then be
        // unmounted with it - a view draws its rows at another depth than the outline does. A
        // chord that turns a view on reaches its tree as the view opens, at the page's top.
        const opensView = view !== "conversation";
        if (part !== undefined) {
          requestAnimationFrame(() => reachPart(part, opensView));
        }
      },
    }))
  );
  // The filter by words narrows the view the reader is already on, so it opens no address of
  // its own: what it types is `?q=`, which the box itself writes (part N's R4).
  useKeymap("issue", [
    {
      // The chord puts the caret in the box, and opens Conversation first where the view draws
      // none, which moves the reader.
      effect: "moves the reader",
      id: "tab-filter",
      keys: "t f",
      label: "Filter by words",
      run: () => {
        // The menu is open already: the chord puts the caret in its box.
        if (document.querySelector(PARTS.filter) !== null) {
          reachPart("filter");
          return;
        }
        // Where the view draws no Filter control - on Dashboard and on Threads, which draw no
        // outline - the chord turns Conversation on with the words kept, and opens its box there
        // (part N's R4, ST-1). Where it draws one, the row may not have drawn it yet, and the
        // menu opens in the frame in which it does (`openFilterMenuWhenDrawn`). The view left goes
        // with the focus off it first, as each view's chord takes it (`leaveTheView`).
        if (!drawsContents(active)) {
          const words = new URLSearchParams(search).get("q") ?? "";
          navigate(`${presetPath(issueKey, "conversation")}${wordsQuery(words)}`, {
            before: () => leaveTheView("conversation"),
          });
        }
        openFilterMenuWhenDrawn();
      },
    },
  ]);
}
