import { useNavigate } from "react-router-dom";

import { useDelayedFocus } from "../../components/reader-acts";
import { placeInView } from "../doc/readers-place";
import { type KeyBinding, useKeymap, useKeymapScope } from "../shell/keymap";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { bringOnScreen } from "./identity-block";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import { FAILED_READ_RETRY } from "./tree-focus";

const PARTS = {
  tree: `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`,
} as const;

const TAKES_FOCUS: Readonly<Record<keyof typeof PARTS, string | undefined>> = {
  tree: '[data-node-row][tabindex="0"]',
};

const DRAWING_FRAMES = 20;

const SETTLING_FRAMES = 20;

function showPart(found: HTMLElement, takes: HTMLElement): HTMLElement {
  const whole = found.getBoundingClientRect().height <= window.innerHeight;
  const shown = whole ? found : takes;
  placeInView(shown, { block: whole ? "start" : "center" });
  bringOnScreen(shown);
  return shown;
}

function reachPart(
  part: keyof typeof PARTS,
  landing: AbortController,
  left = DRAWING_FRAMES
): void {
  if (landing.signal.aborted) return;
  const found = document.querySelector<HTMLElement>(PARTS[part]);
  if (found === null || found.closest("[hidden]") !== null) {
    if (left > 0) requestAnimationFrame(() => reachPart(part, landing, left - 1));
    else landing.abort();
    return;
  }
  const inside = TAKES_FOCUS[part];
  const takes = inside === undefined ? found : (found.querySelector<HTMLElement>(inside) ?? found);
  landing.abort();
  takes.focus({ preventScroll: true });
  showPart(found, takes);
  keepPartOnScreen(found, takes, SETTLING_FRAMES);
}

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

export const CHORDS: readonly {
  keys: KeyBinding["keys"];
  part?: keyof typeof PARTS;
  tab: Preset;
}[] = [
  { keys: "t w", tab: "dashboard" },
  { keys: "t c", part: "tree", tab: "conversation" },
  { keys: "t s", part: "tree", tab: "spec" },
  { keys: "t k", part: "tree", tab: "verification" },
  { keys: "t d", part: "tree", tab: "decisions" },
  { keys: ["t p", "t e"], part: "tree", tab: "plan" },
  { keys: "t t", tab: "threads" },
  { keys: "t a", tab: "artifacts" },
];

export function useIssueKeymap(issueKey: string): void {
  const navigate = useNavigate();
  const watch = useDelayedFocus();
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  useKeymap(
    "issue",
    CHORDS.map(({ keys, part, tab }) => ({
      effect: "moves the reader" as const,
      id: `tab-${tab}`,
      keys,
      label: `${PRESET_NAMES[tab]} ${CONTROL_LABELS.tab}`,
      run: () => {
        const landing =
          part === undefined
            ? undefined
            : watch(
                (into) =>
                  into instanceof Element &&
                  (into.matches("main") ||
                    into.closest(PARTS[part]) !== null ||
                    into.matches(FAILED_READ_RETRY))
              );
        navigate(presetPath(issueKey, tab));
        if (part !== undefined && landing !== undefined)
          requestAnimationFrame(() => reachPart(part, landing));
      },
    }))
  );
}
