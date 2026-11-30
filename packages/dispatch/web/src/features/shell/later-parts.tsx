// The shell's later parts whose code loads apart from the entry (dispatch://INFRA-2918, the
// architect's (d), dispatch://INFRA-2918/comment/b0fc2a92-62d9-46ea-846f-5c30454db472, with the
// rule of dispatch://INFRA-2918/comment/d51cf341-db7f-4034-a87c-a870771801f3): the search bar,
// the keyboard help and the create dialog. Each draws nothing until the reader opens it, so no
// route draws one before its own first paint, and the page's entry, which every address
// evaluates before anything draws, holds none of their code. The shell asks for all of it as it
// draws its later parts (`useLaterShellParts`): with its first commit, or, on an address whose
// route holds them (the Evals tab's), once that route's first screen has painted. So the code is
// in before a reader opens any of them, and each draws in the render that opens it
// (`preloadable`); one the reader opens before its code is in opens once it arrives.
//
// The Inbox drawer stays in the entry: its own code is about a kilobyte, the Inbox it draws is
// the Inbox page's and stays there for that page's first paint, and the composer census follows
// the drafts' boxes from the shell into it through its import (`__tests__/composer-census`).
import { type ComponentType, lazy, type ReactNode, Suspense, useState } from "react";

import { ErrorBoundary } from "./ErrorBoundary";
import { type Preloadable, preloadable } from "./preloadable";

/** The code of `component`, exported by the module `read` loads, as `lazy()` takes it. */
function codeOf<Props>(
  read: () => Promise<ComponentType<Props>>
): Preloadable<{ default: ComponentType<Props> }> {
  return preloadable(() => read().then((component) => ({ default: component })));
}

const searchPalette = codeOf(() =>
  import("../search/SearchPalette").then((module) => module.SearchPalette)
);
const shortcutHelp = codeOf(() => import("./ShortcutHelp").then((module) => module.ShortcutHelp));
const createIssueDialog = codeOf(() =>
  import("../issue/CreateIssueDialog").then((module) => module.CreateIssueDialog)
);

/** The code of every later part that loads apart from the entry. */
export const LATER_PART_CODE: readonly Preloadable<unknown>[] = [
  searchPalette,
  shortcutHelp,
  createIssueDialog,
];

/** Asks for the code of every later part that loads apart from the entry, where it has not been
 *  asked for yet (`useLaterShellParts` calls it as the shell draws its later parts). */
export function preloadLaterParts(): void {
  for (const code of LATER_PART_CODE) code.preload();
}

export const SearchPalette = lazy(searchPalette.load);
export const ShortcutHelp = lazy(shortcutHelp.load);
export const CreateIssueDialog = lazy(createIssueDialog.load);

/**
 * Draws `children`, a later part whose code loads apart from the entry, from the first render in
 * which `shown` is true, and keeps it drawn from then on, as the shell kept the part mounted while
 * it was closed: a closed part draws nothing, and what it holds (the bar's chosen row, which runs
 * once it has closed) stays. Until then it draws nothing and asks for no code. A part shown
 * before its code is in draws once that code arrives, under a boundary of its own with no
 * fallback, so nothing else of the shell waits for it or is hidden by it; one whose code fails to
 * load says so in its own `region` (`ErrorBoundary`), as a route's page does, and the rest of the
 * shell goes on.
 */
export function LaterPart({
  children,
  region,
  shown,
}: {
  children: ReactNode;
  region: string;
  shown: boolean;
}): ReactNode {
  const [drawn, setDrawn] = useState(shown);
  if (shown && !drawn) setDrawn(true);
  if (!drawn) return null;
  return (
    <ErrorBoundary region={region}>
      <Suspense fallback={null}>{children}</Suspense>
    </ErrorBoundary>
  );
}
