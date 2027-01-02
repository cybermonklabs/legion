import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useId, useRef, useState } from "react";

import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
import type { ListMoreValue } from "../../components/ShowMore";
import { useFocusHandOff, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { PAGE_FOOT_ATTRIBUTE } from "./page-foot";
import { ListDrawing, type ListPlace, ReferencedByToggle, type RowAt } from "./ReferencedBy";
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

  const pressNext = (rowAt: RowAt, read: () => Promise<boolean>) =>
    press({
      focusTarget: (answer, pressed) => {
        if (answer === false) return nextRetry.current;
        if (answer !== true) return undefined;
        return rowAt(drawn.rows) ?? (pressed?.isConnected === false ? rowAt(-1) : undefined);
      },
      read: () => {
        const ended = pressWriteOut(pressOfWrite());
        return read().finally(ended);
      },
    });
  return (
    <ListDrawing
      {...drawing}
      edges={edges}
      empty={drawn.empty}
      filling={drawn.filling}
      loading={drawn.loading}
      page={pages !== undefined}
      part={{
        rows: drawn.rows,
        sizeOf: (key) => sources.get(key),
        under: (rowAt) => {
          const footer = drawn.footer;
          if (footer?.kind === "retry") {
            return {
              error: query.error,
              held: footer.busy,
              kind: "retry",
              onRetry: () => void pressNext(rowAt, list.retry),
              retryRef: nextRetry,
            };
          }
          const onMore = () => void pressNext(rowAt, list.press);
          if (pages !== undefined) {
            return {
              kind: "details",
              more:
                footer === undefined
                  ? null
                  : { held: footer.disabled, left: footer.left, onMore, words: pages.words },
            };
          }
          return {
            fetching: footer?.disabled === true,
            hasMore: footer !== undefined,
            kind: "app",
            onFetch: onMore,
          };
        },
      }}
      retry={list.retry}
      unavailable={drawn.unavailable === undefined ? undefined : query}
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
