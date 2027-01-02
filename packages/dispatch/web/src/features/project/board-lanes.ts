import type { IssueSummary } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import {
  type BoardPages,
  boardPageQuery,
  cachedLanes,
  moreCardsToLoad,
  withTotalChanged,
} from "../../api/board-reads";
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

export function withCardByRank(cards: readonly IssueSummary[], card: IssueSummary): IssueSummary[] {
  const at = cards.findIndex((row) => standsBelow(row, card));
  return at < 0 ? [...cards, card] : [...cards.slice(0, at), card, ...cards.slice(at)];
}

function standsBelow(row: IssueSummary, card: IssueSummary): boolean {
  if (row.rank !== card.rank) return row.rank > card.rank;
  if (row.created_at !== card.created_at) return row.created_at > card.created_at;
  return row.key > card.key;
}

function withCard(data: BoardPages, card: IssueSummary): BoardPages | undefined {
  if (cardsInPages(data).some(({ key }) => key === card.key)) return undefined;
  const below = data.pages.findIndex(({ items }) => items?.some((row) => standsBelow(row, card)));
  if (below < 0 && moreCardsToLoad(data.pages.at(-1))) return undefined;
  const into = below < 0 ? data.pages.length - 1 : below;
  return {
    ...data,
    pages: data.pages.map((page, index) => ({
      ...withTotalChanged(page, 1),
      items: index === into ? withCardByRank(page.items ?? [], card) : page.items,
    })),
  };
}

export function placeInNewLanes(client: QueryClient, picked: ReadonlySet<string>): void {
  for (const { data, filters, lane, project, status } of cachedLanes(client)) {
    for (const card of cardsInPages(data)) {
      const { level } = issuePriority(card);
      if (level === lane || !picked.has(card.key)) continue;
      const { queryKey } = boardPageQuery(project, filters, { lane: level, status });
      const target = client.getQueryData<BoardPages>(queryKey);
      const placed = target && withCard(target, card);
      if (placed !== undefined) client.setQueryData(queryKey, placed);
    }
  }
}
