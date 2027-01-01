// A settings section: one section of the Settings page. Each `*.settings.tsx` file of a feature
// exports `contribution`, whose `id` and `order` are literals and whose `Section` is a component
// with no props that draws its own heading and draws nothing where it has nothing to list.
// web/scripts/contributions/kinds/settings.ts reads the literals and writes
// features/settings/sections.generated.ts, inside the Settings feature, so the sections load in
// the Settings page's lazy chunk; the page draws them in the order of `order`.
//
// A section whose content arrives late says so with `useSettingsSectionPending(pending)`: once no
// section is pending, the page scrolls again to the section that the address names.

import {
  type ComponentType,
  createContext,
  createElement,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useSyncExternalStore,
} from "react";

export interface SettingsSectionContribution {
  readonly id: string;
  /** Its place on the page: lower first. */
  readonly order: number;
  readonly Section: ComponentType;
}

/** The sections of one Settings page that say their content is still to come. */
export interface PendingSections {
  /** One section is pending until it calls the answer. */
  hold(): () => void;
  /** How many times the page has had no pending section after it had one. */
  settled(): number;
  subscribe(listener: () => void): () => void;
}

export function pendingSections(): PendingSections {
  let held = 0;
  let settled = 0;
  const listeners = new Set<() => void>();
  return {
    hold() {
      held += 1;
      let released = false;
      return () => {
        if (released) return;
        released = true;
        held -= 1;
        if (held > 0) return;
        settled += 1;
        for (const listener of [...listeners]) listener();
      };
    },
    settled: () => settled,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

const PendingSectionsContext = createContext<PendingSections | undefined>(undefined);

export function PendingSectionsProvider({
  children,
  sections,
}: {
  children: ReactNode;
  sections: PendingSections;
}): ReactNode {
  return createElement(PendingSectionsContext.Provider, { value: sections }, children);
}

/** The count of `settled()` of the page's pending sections, which changes when the last one ends. */
export function useSectionsSettled(sections: PendingSections): number {
  return useSyncExternalStore(sections.subscribe, sections.settled, sections.settled);
}

/** A section says that its content is still to come while `pending` is true. */
export function useSettingsSectionPending(pending: boolean): void {
  const sections = useContext(PendingSectionsContext);
  useLayoutEffect(
    () => (pending && sections !== undefined ? sections.hold() : undefined),
    [pending, sections]
  );
}
