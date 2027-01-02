import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useId, useRef, useState } from "react";

import type { ListMoreValue } from "../../components/ShowMore";
import { useFocusHandOff, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { PAGE_FOOT_ATTRIBUTE } from "./page-foot";
import {
  ListDrawing,
  type ListFooter,
  type ListPlace,
  ReferencedByToggle,
  rowAt,
} from "./ReferencedBy";
import { useNewIssuePageFreshness } from "./reference-target";
import { referencedByDrawing } from "./referenced-by-drawing";
import {
  heldReferencedByRows,
  heldReferencedBySources,
  type ReferencedByWindow,
  referencedByCountQuery,
  referencedByPagesQuery,
  useReferencedByList,
  useReferencedByMargin,
} from "./referenced-by-pages";
import { buildDispatchReference } from "./routes";

interface IssueReferencedByProps
  extends ListPlace,
    Pick<ComponentProps<typeof ListDrawing>, "retried" | "retryRef"> {
  pages?: {
    readonly window: ReferencedByWindow;
    readonly words: ListMoreValue["words"];
  };
  reference: string;
}

const surfaceOf = (pages: IssueReferencedByProps["pages"]) =>
  pages === undefined ? "header" : "details";

export function IssueReferencedBy({
  pages,
  reference,
  ...drawing
}: IssueReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const surface = surfaceOf(pages);
  const query = useInfiniteQuery({ ...referencedByPagesQuery(reference, surface), ...freshness });
  const edges = heldReferencedByRows(query.data);
  const sources = heldReferencedBySources(query.data);
  const { list, state } = useReferencedByList(reference, surface, pages?.window);
  const count = useQuery({ ...referencedByCountQuery(reference, surface), ...freshness });
  const { press } = usePressAndFocus();
  const drawn = referencedByDrawing({ count: count.data, pages: query.data, read: query, state });
  const nextRetry = useRef<HTMLButtonElement>(null);
  const section = useRef<HTMLElement>(null);

  const pressNext = (read: () => Promise<boolean>) =>
    press({
      focusTarget: (answer, pressed) => {
        if (answer === false) return nextRetry.current;
        if (answer !== true) return undefined;
        return (
          rowAt(section.current, drawn.rows) ??
          (pressed?.isConnected === false ? rowAt(section.current, -1) : undefined)
        );
      },
      read,
    });
  const onMore = () => pressNext(list.press);
  const more = drawn.footer?.kind === "more" ? drawn.footer : undefined;
  const footer: ListFooter =
    drawn.footer?.kind === "retry"
      ? {
          error: query.error,
          held: drawn.footer.busy,
          kind: "retry",
          onRetry: () => void pressNext(list.retry),
          retryRef: nextRetry,
        }
      : pages === undefined
        ? {
            fetching: more?.disabled === true,
            hasMore: more !== undefined,
            kind: "app",
            onFetch: onMore,
          }
        : {
            kind: "details",
            more:
              more === undefined
                ? null
                : { held: more.disabled, left: more.left, onMore, words: pages.words },
          };
  return (
    <ListDrawing
      {...drawing}
      edges={edges}
      empty={drawn.empty}
      filling={drawn.filling}
      listRef={section}
      loading={drawn.loading}
      page={pages !== undefined}
      part={{
        footer,
        rows: drawn.rows,
        sizeOf: (key) => sources.get(key),
      }}
      retry={list.retry}
      unavailable={drawn.unavailable && { ...drawn.unavailable, error: query.error }}
    />
  );
}

export function IssueFootReferences({
  handTo,
  issueKey,
  pages,
  shown,
}: Pick<IssueReferencedByProps, "pages"> & {
  readonly handTo: () => HTMLElement | null;
  readonly issueKey: string;
  readonly shown: boolean;
}): ReactNode {
  const reference = buildDispatchReference({ key: issueKey, kind: "issue" });
  const listed = useReferencedByMargin(reference, surfaceOf(pages));
  const [open, setOpen] = useState(false);
  const panel = useId();
  const control = useRef<HTMLButtonElement>(null);
  const retry = useRetryHandOff(
    () => document.getElementById(panel)?.querySelector<HTMLElement>("a[href]") ?? control.current
  );
  const leaving = useFocusHandOff(handTo);
  if (!shown) return null;
  return (
    <div
      className="space-y-2 pt-6"
      {...{ [PAGE_FOOT_ATTRIBUTE]: "" }}
      data-testid="issue-foot-references"
      ref={leaving}
    >
      <ReferencedByToggle
        controls={panel}
        count={listed}
        expanded={open}
        look={pages === undefined ? "link" : "page"}
        onToggle={() => setOpen((was) => !was)}
        ref={control}
      />
      {open ? (
        <IssueReferencedBy {...retry} pages={pages} reference={reference} toggle={{ id: panel }} />
      ) : null}
    </div>
  );
}
