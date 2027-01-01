import { useLocation, useNavigate } from "react-router-dom";

import { type DelayedFocus, useDelayedFocus } from "../../components/reader-acts";
import { placeInView } from "../doc/readers-place";
import { type IssueTab, parseIssuePath } from "../refs/page-routes";
import { type KeyBinding, useKeymap, useKeymapScope } from "../shell/keymap";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { bringOnScreen } from "./identity-block";
import { issueAddress, presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import { FAILED_READ_RETRY } from "./tree-focus";

const PARTS = {
  children: '[data-testid="issue-children"]',
  tree: `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`,
} as const;

type Part = keyof typeof PARTS;

const TAKES_FOCUS: Readonly<Record<Part, string | undefined>> = {
  children: "a[data-child-link], [data-children-done-toggle], [data-children-none]",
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

function reachPart(part: Part, landing: AbortController, left = DRAWING_FRAMES): void {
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

function toggled(key: string, view: Preset, active: Preset): string {
  return presetPath(key, view === active ? "conversation" : view);
}

export function landOnPart(watch: DelayedFocus, part: Part): void {
  const landing = watch(
    (into) =>
      into instanceof Element &&
      (into.matches("main") ||
        into.closest(PARTS[part]) !== null ||
        into.matches(FAILED_READ_RETRY))
  );
  requestAnimationFrame(() => reachPart(part, landing));
}

export const CHORDS: readonly {
  keys: KeyBinding["keys"];
  label: string;
  path: (key: string, active: Preset) => string;
  part?: Part;
  tab: IssueTab | "threads";
}[] = [
  {
    keys: "t w",
    label: `Turn ${PRESET_NAMES.dashboard} on or off`,
    path: (key, active) => toggled(key, "dashboard", active),
    tab: "dashboard",
  },
  {
    keys: "t t",
    label: `Turn ${PRESET_NAMES.threads} on or off`,
    path: (key, active) => toggled(key, "threads", active),
    tab: "threads",
  },
  {
    keys: "t s",
    label: `Turn the ${PRESET_NAMES.spec} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "spec", active),
    tab: "spec",
  },
  {
    keys: "t k",
    label: `Turn the ${PRESET_NAMES.verification} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "verification", active),
    tab: "verification",
  },
  {
    keys: ["t p", "t e"],
    label: `Turn the ${PRESET_NAMES.plan} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "plan", active),
    tab: "plan",
  },
  {
    keys: "t d",
    label: `Turn the ${PRESET_NAMES.decisions} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "decisions", active),
    tab: "decisions",
  },
  {
    keys: "t c",
    label: `${PRESET_NAMES.conversation}: turn every filter off`,
    part: "tree",
    path: (key) => presetPath(key, "conversation"),
    tab: "conversation",
  },
];

export function useIssueKeymap(issueKey: string): void {
  const navigate = useNavigate();
  const watch = useDelayedFocus();
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname);
  const active =
    route === undefined ? "conversation" : issueAddress(route, search, hash, undefined).preset;
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  useKeymap(
    "issue",
    CHORDS.map(({ keys, label, part, path, tab }) => ({
      effect: "moves the reader" as const,
      id: `tab-${tab}`,
      keys,
      label,
      run: () => {
        if (part !== undefined) landOnPart(watch, part);
        navigate(path(issueKey, active));
      },
    }))
  );
}
