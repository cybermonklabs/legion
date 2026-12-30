import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { TREE_WORDS } from "./tree-words";
import { type Crumb, crumbLine } from "./tree-zoom";

function Step({
  crumb,
  onZoom,
  shrinks,
}: {
  readonly crumb: Crumb;
  readonly onZoom: (id: string | null) => void;
  readonly shrinks: boolean;
}): ReactNode {
  return (
    <span className={`flex items-baseline gap-1 ${shrinks ? "min-w-0" : "shrink-0"}`}>
      {/* biome-ignore lint/plugin/native-control: a breadcrumb step drawn as an inline link that takes no focus; the design Button draws a control box */}
      <button
        className="dispatch-inline-link max-w-[14rem] min-h-0! min-w-0! truncate py-1 text-left underline"
        data-tree-crumb={crumb.id ?? ""}
        onClick={() => onZoom(crumb.id)}
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={-1}
        type="button"
      >
        {crumb.words}
      </button>
      <span aria-hidden>›</span>
    </span>
  );
}

/** The way back above an open row: the whole tree, then each level above the row, then the row.
 *  With more than three levels above the row the line holds the first post, "…" and the two levels
 *  just above the row, each cut short to keep the line one line; a press on "…" draws every level
 *  in its place, as the line was drawn before. A row opened anew starts the line short again. */
export function TreeCrumbs({
  here,
  onZoom,
  trail,
}: {
  readonly here: string;
  readonly onZoom: (id: string | null) => void;
  readonly trail: readonly Crumb[];
}): ReactNode {
  const [opened, setOpened] = useState(false);
  const nav = useRef<HTMLElement>(null);
  /** The level a key press on "…" hands the focus to, since "…" itself is gone once it is pressed. */
  const reveal = useRef<string | null>(null);
  const { between, first, near } = crumbLine(trail, opened);
  useLayoutEffect(() => {
    const id = reveal.current;
    if (!opened || id === null) return;
    reveal.current = null;
    nav.current?.querySelector<HTMLElement>(`[data-tree-crumb="${CSS.escape(id)}"]`)?.focus();
  }, [opened]);
  return (
    <nav
      aria-label={TREE_WORDS.crumbs}
      className={`mb-1 flex min-w-0 items-baseline gap-x-1 text-xs text-page-quiet ${opened ? "flex-wrap" : "overflow-hidden whitespace-nowrap"}`}
      data-tree-crumbs=""
      ref={nav}
    >
      {first.map((crumb) => (
        <Step crumb={crumb} key={crumb.id ?? ""} onZoom={onZoom} shrinks={crumb.id !== null} />
      ))}
      {between.length === 0 ? null : (
        <span className="flex shrink-0 items-baseline gap-1">
          {/* biome-ignore lint/plugin/native-control: the breadcrumb's "…", drawn as the steps beside it are; the design Button draws a control box */}
          <button
            aria-label={TREE_WORDS.crumbsBetween(between.length)}
            className="dispatch-inline-link min-h-0! min-w-0! py-1 underline"
            data-tree-crumbs-between=""
            onClick={(event) => {
              if (document.activeElement === event.currentTarget) {
                reveal.current = between[0]?.id ?? null;
              }
              setOpened(true);
            }}
            onMouseDown={(event) => event.preventDefault()}
            type="button"
          >
            …
          </button>
          <span aria-hidden>›</span>
        </span>
      )}
      {near.map((crumb) => (
        <Step crumb={crumb} key={crumb.id ?? ""} onZoom={onZoom} shrinks />
      ))}
      <span
        aria-current="page"
        className="min-w-0 max-w-[14rem] truncate font-semibold text-page-ink"
        data-tree-crumb-here=""
      >
        {here}
      </span>
    </nav>
  );
}
