import { useLocation, useNavigate } from "react-router-dom";

import { useDelayedFocus } from "../../components/reader-acts";
import { type KeyBinding, useKeymap, useKeymapScope } from "../../hooks/keymap";
import { placeInView } from "../../lib/readers-place";
import { focusOnDocument } from "../../lib/roving";
import { parseIssuePath } from "../refs/page-routes";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { bringOnScreen } from "./identity-block";
import { issueAddress, presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import {
  FAILED_READ_RETRY,
  focusIsLeftToOpening,
  leaveFocusToOpening,
  OUTLINE,
} from "./tree-focus";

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

function drawn(selector: string): HTMLElement | null {
  const found = document.querySelector<HTMLElement>(selector);
  return found?.closest("[hidden]") === null ? found : null;
}

function reachPart(
  part: keyof typeof PARTS,
  landing: AbortController,
  leaveOn: ((on: Element | null) => void) | undefined,
  left = DRAWING_FRAMES
): void {
  if (landing.signal.aborted) return;
  const found = drawn(PARTS[part]);
  if (found === null) {
    if (left > 0) requestAnimationFrame(() => reachPart(part, landing, leaveOn, left - 1));
    else landing.abort();
    return;
  }
  const inside = TAKES_FOCUS[part];
  const takes = inside === undefined ? found : (found.querySelector<HTMLElement>(inside) ?? found);
  landing.abort();
  if (leaveOn === undefined || (takes !== found && (focusOnDocument() || focusIsLeftToOpening()))) {
    leaveOn?.(takes);
    takes.focus({ preventScroll: true });
  }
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

export function toggled(view: Preset, active: Preset): Preset {
  return view === active ? "conversation" : view;
}

export const CHORDS: readonly {
  keys: KeyBinding["keys"];
  label: string;
  part?: keyof typeof PARTS;
  tab: Preset;
}[] = [
  {
    keys: "t w",
    label: `Turn ${PRESET_NAMES.dashboard} on or off`,
    tab: "dashboard",
  },
  {
    keys: "t t",
    label: `Turn ${PRESET_NAMES.threads} on or off`,
    tab: "threads",
  },
  {
    keys: "t s",
    label: `Turn the ${PRESET_NAMES.spec} filter on or off`,
    part: "tree",
    tab: "spec",
  },
  {
    keys: "t k",
    label: `Turn the ${PRESET_NAMES.verification} filter on or off`,
    part: "tree",
    tab: "verification",
  },
  {
    keys: ["t p", "t e"],
    label: `Turn the ${PRESET_NAMES.plan} filter on or off`,
    part: "tree",
    tab: "plan",
  },
  {
    keys: "t d",
    label: `Turn the ${PRESET_NAMES.decisions} filter on or off`,
    part: "tree",
    tab: "decisions",
  },
  {
    keys: "t c",
    label: `${PRESET_NAMES.conversation}: turn every filter off`,
    part: "tree",
    tab: "conversation",
  },
];

export function useIssueKeymap(issueKey: string): void {
  const navigate = useNavigate();
  const watch = useDelayedFocus();
  const watchLeft = useDelayedFocus();
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname);
  const active =
    route === undefined ? "conversation" : issueAddress(route, search, hash, undefined).preset;
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  useKeymap(
    "issue",
    CHORDS.map(({ keys, label, part, tab }) => ({
      effect: "moves the reader" as const,
      id: `tab-${tab}`,
      keys,
      label,
      run: () => {
        const next = toggled(tab, active);
        const to = presetPath(issueKey, next);
        if (part === undefined) {
          navigate(to);
          return;
        }
        const landing = watch(
          (into) =>
            into instanceof Element &&
            (into.matches("main") ||
              into.closest(PARTS[part]) !== null ||
              into.matches(FAILED_READ_RETRY))
        );
        const leaveOn =
          next === "conversation" && drawn(OUTLINE) === null
            ? (on: Element | null) =>
                leaveFocusToOpening(on, watchLeft((into) => into === on).signal)
            : undefined;
        leaveOn?.(document.activeElement);
        navigate(to);
        requestAnimationFrame(() => reachPart(part, landing, leaveOn));
      },
    }))
  );
}
