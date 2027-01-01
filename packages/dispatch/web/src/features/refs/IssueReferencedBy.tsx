import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useRef } from "react";

import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
import type { ListMoreValue } from "../../components/ShowMore";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { ListDrawing, type ListPlace, type RowAt } from "./ReferencedBy";
import { useNewIssuePageFreshness } from "./reference-target";
import { referencedByDrawing } from "./referenced-by-drawing";
import {
  heldReferencedByRows,
  heldReferencedBySources,
  type ReferencedByWindow,
  referencedByCountQuery,
  referencedByPagesQuery,
  useReferencedByList,
} from "./referenced-by-pages";

interface IssueReferencedByProps
  extends ListPlace,
    Pick<ComponentProps<typeof ListDrawing>, "retried" | "retryRef"> {
  pages?: {
    readonly window: ReferencedByWindow;
    readonly words: ListMoreValue["words"];
  };
  reference: string;
}

export function IssueReferencedBy({
  pages,
  reference,
  ...drawing
}: IssueReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const surface = pages === undefined ? "header" : "details";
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
      filling={drawn.loading || (drawn.footer?.kind === "more" && drawn.rows < state.window)}
      loading={drawn.loading}
      page={pages !== undefined}
      part={{
        rows: drawn.rows,
        sizeOf: (key) => sources.get(key),
        under: (rowAt) => {
          const footer = drawn.footer;
          if (footer?.kind === "retry") {
            return {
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
