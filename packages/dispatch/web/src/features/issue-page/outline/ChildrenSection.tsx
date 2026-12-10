import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import type { IssueChild } from "../../../api/types";
import { ChevronIcon } from "../../../components/DisclosureToggle";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../../theme/shell-classes";
import { useUserPreference } from "../../shell/userPreference";
import { ChildrenProgress } from "../ChildrenProgress";
import { ChildIssueFacts, ChildIssueTag } from "../IssueChildren";
import { authorText } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { ShowNext } from "../threads/ShowNext";

/** How many children the open section draws at a time (R17.22, root R40). */
export const CHILDREN_SECTION_PAGE = 20;

/** What the browser keeps for a reader who opened the section, and for one who folded it. */
const KEPT_OPEN = "open";
const KEPT_FOLDED = "folded";

/**
 * Whether the children section is folded, and the setter that keeps the reader's choice: a
 * browser preference of the signed-in reader, carried to every issue they open (R17.26,
 * `useUserPreference`). With nothing kept the section opens folded at every width (D8, R17.23),
 * and a kept choice, open or folded, overrides that opening.
 */
export function useChildrenSectionFold(): readonly [boolean, (folded: boolean) => void] {
  return useUserPreference<boolean>(
    "issue.children-section",
    (stored) => stored !== KEPT_OPEN,
    (folded) => (folded ? KEPT_FOLDED : KEPT_OPEN)
  );
}

/**
 * The children's section at the top of Conversation's body, above the outline (R17.22): the
 * list of the issue's direct children with their progress. It is not the children's placement
 * in the outline, which still draws each child as one row with its key, title and status
 * (R17.27).
 *
 * Its head is the control that folds and opens it and the header's own child-progress component
 * (`ChildrenProgress`), so folded or open it keeps the bar and both labelled counts, the direct
 * children and the whole subtree (R17.24-25). It opens folded on a fresh preference and as the
 * reader last left it otherwise (`useChildrenSectionFold`). Open, it lists 20 children at a time,
 * each with its key as a link to its own page, its title, and its status, what blocks it and who
 * holds it (`ChildIssueFacts`, `None` where it has no value), and no author line, since the read
 * gives a child none (R16.14). The control under them draws the next 20 and says how many are
 * left (`ShowNext`); paging is no fold, every child it draws stays drawn, and the focus goes to
 * the first child it adds.
 *
 * `t h` and the children's own address, `/children`, put the focus on the section's control
 * (R17.26): the chord through `useIssueKeymap.ts`'s `reachPart`, and the address as the section
 * is drawn for it, where `takesFocus` says the focus is the page's to give (`slots/body.tsx`),
 * once for each following of the address (`focusKey`).
 */
export function ChildrenSection({
  childIssues,
  focusKey,
  takesFocus,
}: {
  readonly childIssues: readonly IssueChild[];
  /** Which following of the address the section is drawn for (`useFollowing`). */
  readonly focusKey?: string;
  /** Whether the section's control takes the focus as it is drawn: given only where the
   *  address names the children. */
  readonly takesFocus?: (control: HTMLElement) => boolean;
}): ReactNode {
  const [folded, setFolded] = useChildrenSectionFold();
  const [shown, setShown] = useState(CHILDREN_SECTION_PAGE);
  const [firstAdded, setFirstAdded] = useState<string | undefined>(undefined);
  const listId = useId();
  const toggle = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLUListElement>(null);
  // biome-ignore lint/correctness/useExhaustiveDependencies: each following of the address gives the focus once more.
  useEffect(() => {
    const control = toggle.current;
    if (control !== null && takesFocus?.(control) === true) control.focus();
  }, [focusKey, takesFocus]);
  useEffect(() => {
    if (firstAdded === undefined) return;
    list.current
      ?.querySelector<HTMLElement>(`[data-child-row="${CSS.escape(firstAdded)}"] [data-child-key]`)
      ?.focus();
  }, [firstAdded]);
  const drawn = childIssues.slice(0, shown);
  return (
    <section
      aria-label={CONTROL_LABELS.children}
      className={`mb-3 flex min-w-0 flex-col gap-2 rounded-lg border px-3 py-2 ${pageLineBorder}`}
      data-children-section=""
      data-testid="issue-children-section"
    >
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <button
          aria-controls={folded ? undefined : listId}
          aria-expanded={!folded}
          aria-label={CONTROL_LABELS.children}
          className={`flex size-6 shrink-0 items-center justify-center rounded ${pageMutedText} ${focusVisibleRing}`}
          data-children-toggle=""
          onClick={() => setFolded(!folded)}
          ref={toggle}
          type="button"
        >
          <ChevronIcon expanded={!folded} />
        </button>
        <ChildrenProgress childIssues={childIssues} />
      </div>
      {folded ? null : (
        <>
          <ul className="flex min-w-0 flex-col gap-1" id={listId} ref={list}>
            {drawn.map((child) => (
              <li
                className={`min-w-0 text-sm leading-6 [overflow-wrap:anywhere] ${pageInkText}`}
                data-child-row={child.key}
                key={child.key}
              >
                <ChildIssueTag child={child} tabStops />{" "}
                <span {...authorText}>{child.title}</span>
                <ChildIssueFacts child={child} tabStops whole />
              </li>
            ))}
          </ul>
          <ShowNext
            busy={false}
            left={childIssues.length - drawn.length}
            onShow={() => {
              setFirstAdded(childIssues[shown]?.key);
              setShown(shown + CHILDREN_SECTION_PAGE);
            }}
          />
        </>
      )}
    </section>
  );
}
