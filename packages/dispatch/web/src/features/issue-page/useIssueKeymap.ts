import { useLocation, useNavigate } from "react-router-dom";

import { useDelayedFocus } from "../../components/reader-acts";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import type { KeymapActionId } from "../../hooks/keymap-catalogue";
import { placeInView } from "../../lib/readers-place";
import { type IssueTab, parseIssuePath } from "../refs/page-routes";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { bringOnScreen } from "./identity-block";
import { issueAddress, presetPath } from "./issue-address";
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

function toggled(key: string, view: Preset, active: Preset): string {
  return presetPath(key, view === active ? "conversation" : view);
}

export const CHORDS: readonly {
  action: KeymapActionId;
  label: string;
  path: (key: string, active: Preset) => string;
  part?: keyof typeof PARTS;
  tab: IssueTab | "threads";
}[] = [
  {
    action: "issue.tab-dashboard",
    label: `Turn ${PRESET_NAMES.dashboard} on or off`,
    path: (key, active) => toggled(key, "dashboard", active),
    tab: "dashboard",
  },
  {
    action: "issue.tab-threads",
    label: `Turn ${PRESET_NAMES.threads} on or off`,
    path: (key, active) => toggled(key, "threads", active),
    tab: "threads",
  },
  {
    action: "issue.tab-spec",
    label: `Turn the ${PRESET_NAMES.spec} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "spec", active),
    tab: "spec",
  },
  {
    action: "issue.tab-verification",
    label: `Turn the ${PRESET_NAMES.verification} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "verification", active),
    tab: "verification",
  },
  {
    action: "issue.tab-plan",
    label: `Turn the ${PRESET_NAMES.plan} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "plan", active),
    tab: "plan",
  },
  {
    action: "issue.tab-decisions",
    label: `Turn the ${PRESET_NAMES.decisions} filter on or off`,
    part: "tree",
    path: (key, active) => toggled(key, "decisions", active),
    tab: "decisions",
  },
  {
    action: "issue.tab-conversation",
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
    CHORDS.map(({ action, label, part, path, tab }) => ({
      action,
      effect: "moves the reader" as const,
      id: `tab-${tab}`,
      label,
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
        navigate(path(issueKey, active));
        if (part !== undefined && landing !== undefined)
          requestAnimationFrame(() => reachPart(part, landing));
      },
    }))
  );
}
