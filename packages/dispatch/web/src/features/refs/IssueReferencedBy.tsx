import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useEffect, useRef, useState } from "react";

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
  page?: boolean;
  pages?: {
    readonly window: ReferencedByWindow;
    readonly words: ListMoreValue["words"];
  };
  reference: string;
}

export function IssueReferencedBy({
  page = false,
  pages,
  reference,
  ...drawing
}: IssueReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const surface = page ? "details" : "header";
  const query = useInfiniteQuery({ ...referencedByPagesQuery(reference, surface), ...freshness });
  const edges = heldReferencedByRows(query.data);
  const sources = heldReferencedBySources(query.data);
  const paged = page ? pages : undefined;
  const { list, state } = useReferencedByList(reference, surface, paged?.window);
  const count = useQuery({ ...referencedByCountQuery(reference, surface), ...freshness });
  const { press } = usePressAndFocus();
  const drawn = referencedByDrawing({ count: count.data, pages: query.data, read: query, state });
  const nextRetry = useRef<HTMLButtonElement>(null);
  const [shown, setShown] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setShown(true), 250);
    return () => clearTimeout(timer);
  }, []);

  const pressNext = (rowAt: RowAt, read: () => Promise<boolean>) =>
    press({
      focusTarget: (answer) => {
        if (answer === false) return nextRetry.current;
        return answer === true ? rowAt(drawn.rows) : undefined;
      },
      read,
    });
  if (!shown) return null;
  return (
    <ListDrawing
      {...drawing}
      drawn={drawn.rows}
      edges={edges}
      empty={drawn.empty}
      loading={drawn.loading}
      page={page}
      retry={list.retry}
      sizeOf={(key) => sources.get(key)}
      under={(rowAt) => {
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
        if (paged !== undefined) {
          return {
            kind: "details",
            more:
              footer === undefined
                ? null
                : { held: footer.disabled, left: footer.left, onMore, words: paged.words },
          };
        }
        return {
          fetching: footer?.disabled === true,
          hasMore: footer !== undefined,
          kind: "app",
          onFetch: onMore,
        };
      }}
      unavailable={drawn.unavailable}
    />
  );
}
