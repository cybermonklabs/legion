import { useCallback, useSyncExternalStore } from "react";

import {
  COMPACT_VIEWPORT_QUERY,
  MD_VIEWPORT_QUERY,
  PHONE_VIEWPORT_QUERY,
  READING_PANE_QUERY,
  useMediaQuery,
} from "../shell/useDialog";

/**
 * The three proposals of the header and ask card design that the owner accepts or refuses on the
 * prototype itself (dispatch://INFRA-6758/spec#b-r-proposals): each is a choice the reader
 * switches in Settings' Preview section, kept in this browser, and every surface that draws the
 * proposal reads it here. Dispatch holds nothing of them.
 *
 * - `colour`: how P0, P1, High and Blocking are drawn. `grey` is the design's (Part 3, rule 7):
 *   Blocking in red, every other level in the text colour or the quiet grey, P0 by its mark's
 *   shape. `coloured` gives P0 and Blocking the red and P1 and High the orange.
 * - `statusIcons`: which set of status icons stands for an issue's status, one icon for each of
 *   the nine statuses and no word beside it (`features/issue/StatusIcon.tsx`).
 * - `layout1024`: what a window from 768 to 1279 px wide draws: `desktop` the wide layout (the
 *   Inbox's list beside its reading pane, the issue page's sidebar beside its body), `phone` the
 *   phone's layout, `own` the layout of its own that main draws there.
 */
export const PROTOTYPE_CHOICES = {
  colour: ["grey", "coloured"],
  layout1024: ["own", "desktop", "phone"],
  statusIcons: ["rings", "glyphs", "track"],
} as const;

export type PrototypeChoiceName = keyof typeof PROTOTYPE_CHOICES;
export type PrototypeChoice<N extends PrototypeChoiceName> = (typeof PROTOTYPE_CHOICES)[N][number];

/** Each choice's words in Settings, and each value's. */
export const PROTOTYPE_CHOICE_WORDS: {
  [N in PrototypeChoiceName]: { label: string; values: Record<PrototypeChoice<N>, string> };
} = {
  colour: {
    label: "Priority and urgency colour",
    values: {
      coloured: "Coloured: P0 and Blocking red, P1 and High orange",
      grey: "Shades of grey",
    },
  },
  layout1024: {
    label: "Windows from 768 to 1279 px",
    values: {
      desktop: "The desktop layout",
      own: "A layout of their own",
      phone: "The phone layout",
    },
  },
  statusIcons: {
    label: "Status icons",
    values: { glyphs: "Glyphs", rings: "Rings", track: "Track" },
  },
};

const listeners = new Set<() => void>();

function notify(): void {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  if (listeners.size === 0) window.addEventListener("storage", notify);
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) window.removeEventListener("storage", notify);
  };
}

/** Where this browser keeps one choice. */
export function prototypeChoiceKey(name: PrototypeChoiceName): string {
  return `dispatch.prototype.${name}`;
}

/** The stored value of `name`, or its first value when nothing valid is stored. */
export function readPrototypeChoice<N extends PrototypeChoiceName>(name: N): PrototypeChoice<N> {
  const values = PROTOTYPE_CHOICES[name] as readonly string[];
  let stored: string | null = null;
  try {
    stored = window.localStorage.getItem(prototypeChoiceKey(name));
  } catch {
    stored = null;
  }
  return (stored !== null && values.includes(stored) ? stored : values[0]) as PrototypeChoice<N>;
}

/** One proposal's choice, and the way to change it; every caller hears a change at once, and
 *  another tab's by the window's `storage` event. */
export function usePrototypeChoice<N extends PrototypeChoiceName>(
  name: N
): [PrototypeChoice<N>, (next: PrototypeChoice<N>) => void] {
  const value = useSyncExternalStore(subscribe, () => readPrototypeChoice(name));
  const choose = useCallback(
    (next: PrototypeChoice<N>) => {
      try {
        window.localStorage.setItem(prototypeChoiceKey(name), next);
      } catch {
        return;
      }
      notify();
    },
    [name]
  );
  return [value, choose];
}

/** Whether the window draws the desktop layout - the Inbox's list beside its reading pane, the
 *  issue page's sidebar beside its body: from 1280 px always, and from 768 px where the reader
 *  chose the desktop layout for windows from 768 to 1279 px (`layout1024`). */
export function useDesktopLayout(): boolean {
  const [layout] = usePrototypeChoice("layout1024");
  const wide = useMediaQuery(READING_PANE_QUERY);
  const middle = useMediaQuery(MD_VIEWPORT_QUERY);
  return wide || (layout === "desktop" && middle);
}

/** Whether the window draws the phone's layout - the Inbox's one bar and its short rows, the
 *  issue page's sidebar after its body: below 768 px always, and up to 1279 px where the reader
 *  chose the phone layout for windows from 768 to 1279 px (`layout1024`). */
export function usePhoneLayout(): boolean {
  const [layout] = usePrototypeChoice("layout1024");
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const compact = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  return phone || (layout === "phone" && compact);
}
