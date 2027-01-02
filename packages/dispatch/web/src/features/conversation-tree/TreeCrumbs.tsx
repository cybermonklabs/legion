import { PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { TREE_WORDS } from "./tree-words";
import { type Crumb, crumbLine } from "./tree-zoom";

const WORDS =
  "dispatch-inline-link block max-w-[14rem] py-1 underline any-pointer-coarse:min-w-[min(32px,2rem)] any-pointer-coarse:text-center";

const STEP = "flex items-baseline gap-1 any-pointer-coarse:min-w-[calc(min(32px,2rem)+0.625rem)]";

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
    <span className={`${STEP} ${shrinks ? "min-w-0" : "shrink-0"}`}>
      <TextButton
        data-tree-crumb={crumb.id ?? ""}
        onClick={() => onZoom(crumb.id)}
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={-1}
        tone="inherit"
        wrap
      >
        <TruncatedText className={WORDS}>{crumb.words}</TruncatedText>
      </TextButton>
      <span aria-hidden>›</span>
    </span>
  );
}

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
  const reveal = useRef<string | null>(null);
  const { between, first, near } = crumbLine(trail, opened);
  useLayoutEffect(() => {
    const id = reveal.current;
    if (!opened || id === null) return;
    reveal.current = null;
    nav.current?.querySelector<HTMLElement>(`[data-tree-crumb="${CSS.escape(id)}"]`)?.focus();
  }, [opened]);
  return (
    <PaletteScope name="page">
      <nav
        aria-label={TREE_WORDS.crumbs}
        className={`-mt-1 flex min-w-0 items-baseline gap-x-1 py-1 text-xs text-page-quiet any-pointer-coarse:pt-2 any-pointer-coarse:pb-4 xl:any-pointer-coarse:pt-3 ${opened ? "flex-wrap any-pointer-coarse:gap-y-4 xl:any-pointer-coarse:gap-y-6" : "overflow-hidden whitespace-nowrap"}`}
        data-tree-crumbs=""
        ref={nav}
      >
        {first.map((crumb) => (
          <Step crumb={crumb} key={crumb.id ?? ""} onZoom={onZoom} shrinks={crumb.id !== null} />
        ))}
        {between.length === 0 ? null : (
          <span className={`${STEP} shrink-0`}>
            <TextButton
              aria-label={TREE_WORDS.crumbsBetween(between.length)}
              data-tree-crumbs-between=""
              onClick={(event) => {
                if (document.activeElement === event.currentTarget) {
                  reveal.current = between[0]?.id ?? null;
                }
                setOpened(true);
              }}
              onMouseDown={(event) => event.preventDefault()}
              tone="inherit"
              wrap
            >
              <span className={WORDS}>…</span>
            </TextButton>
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
    </PaletteScope>
  );
}
