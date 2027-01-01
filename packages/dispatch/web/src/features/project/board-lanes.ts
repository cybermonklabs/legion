import type { QueryClient } from "@tanstack/react-query";

import type { BoardPages } from "../../api/board-reads";
import type { IssueSummary } from "../../api/types";
import { issuePriority } from "../../components/list/issue-priority";

const NO_CARDS: IssueSummary[] = [];

export function cardsInPages(data: BoardPages | undefined): IssueSummary[] {
  if (data === undefined) return NO_CARDS;
  if (data.pages.length === 1) return data.pages[0]?.items ?? NO_CARDS;
  const byKey = new Map<string, IssueSummary>();
  for (const page of data.pages) {
    for (const card of page.items ?? NO_CARDS) byKey.set(card.key, card);
  }
  return [...byKey.values()];
}

export function rowBelow(
  cards: readonly IssueSummary[],
  card: IssueSummary
): IssueSummary | undefined {
  return cards.find(
    (row) =>
      row.rank > card.rank ||
      (row.rank === card.rank &&
        (row.created_at > card.created_at ||
          (row.created_at === card.created_at && row.key > card.key)))
  );
}

function withCard(data: BoardPages | undefined, card: IssueSummary): BoardPages | undefined {
  const cards = cardsInPages(data);
  if (data === undefined || cards.some(({ key }) => key === card.key)) return undefined;
  const below = rowBelow(cards, card);
  const into =
    below === undefined
      ? data.pages.length - 1
      : data.pages.findIndex(({ items }) => items?.includes(below));
  return {
    ...data,
    pages: data.pages.map((page, index) => {
      const total = page.total + 1;
      if (index !== into) return { ...page, total };
      const items = [...(page.items ?? NO_CARDS)];
      items.splice(below === undefined ? items.length : items.indexOf(below), 0, card);
      return { ...page, items, total };
    }),
  };
}

export function placeInNewLanes(client: QueryClient): void {
  const pages = client.getQueryCache().findAll({
    queryKey: ["issues", "board"],
    predicate: ({ queryKey }) => queryKey[5] !== "all" && queryKey[6] === "page",
  });
  for (const { queryKey, state } of pages) {
    for (const card of cardsInPages(state.data as BoardPages | undefined)) {
      const { level } = issuePriority(card);
      if (level === queryKey[5]) continue;
      client.setQueryData<BoardPages>([...queryKey.slice(0, 5), level, "page"], (data) =>
        withCard(data, card)
      );
    }
  }
}
