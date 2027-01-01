import { expect, spyOn, test } from "bun:test";
import { render, screen, waitFor } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { useDrawnCount } from "./use-drawn-count";

const unmounted: string[] = [];

function Card({ id }: { id: string }): ReactNode {
  useLayoutEffect(() => () => void unmounted.push(id), [id]);
  return <li data-turn={id}>{id}</li>;
}

function List({ cards }: { cards: readonly { id: string }[] }): ReactNode {
  const count = useDrawnCount(cards, "all");
  return (
    <ol aria-label="Cards">
      {cards.slice(0, count).map((card) => (
        <Card id={card.id} key={card.id} />
      ))}
    </ol>
  );
}

function drawn(): string[] {
  return Array.from(
    screen.getByRole("list", { name: "Cards" }).querySelectorAll("li"),
    (card) => card.getAttribute("data-turn") ?? ""
  );
}

test("a card listed above a list drawn in part leaves every card drawn before it drawn and mounted", () => {
  unmounted.length = 0;
  const cards = Array.from({ length: 40 }, (_, index) => ({ id: `card-${index}` }));
  const view = render(<List cards={cards} />);
  const before = drawn();
  expect(before.length, "the first step drew some of the cards and not all").toBeLessThan(
    cards.length
  );
  view.rerender(<List cards={[{ id: "new" }, ...cards]} />);
  expect(drawn(), "the cards drawn once a card was listed above them").toEqual(["new", ...before]);
  expect(unmounted, "the cards that left the page").toEqual([]);
  view.unmount();
});

const CARD_COST_MS = 100;

let clockAhead = 0;

function CostlyCard({ id }: { id: string }): ReactNode {
  useLayoutEffect(() => {
    clockAhead += CARD_COST_MS;
  }, []);
  return <li data-turn={id}>{id}</li>;
}

function CostlyList({
  cards,
  counts,
}: {
  cards: readonly { id: string }[];
  counts: number[];
}): ReactNode {
  const count = useDrawnCount(cards, "all");
  useLayoutEffect(() => {
    counts.push(count);
  }, [count, counts]);
  return (
    <ol aria-label="Cards">
      {cards.slice(0, count).map((card) => (
        <CostlyCard id={card.id} key={card.id} />
      ))}
    </ol>
  );
}

test("a drawn step sizes the next step by the time its cards took, and a rerender with the same cards draws no step", async () => {
  clockAhead = 0;
  const realNow = performance.now.bind(performance);
  const clock = spyOn(performance, "now").mockImplementation(() => realNow() + clockAhead);
  try {
    const cards = Array.from({ length: 30 }, (_, index) => ({ id: `card-${index}` }));
    const counts: number[] = [];
    const view = render(<CostlyList cards={cards} counts={counts} />);
    await waitFor(() => expect(drawn()).toHaveLength(cards.length));
    expect(counts, "the count after each step, the first step's cards at 100 ms each").toEqual([
      10,
      20,
      ...Array.from({ length: 10 }, (_, index) => 21 + index),
    ]);
    view.rerender(<CostlyList cards={cards} counts={counts} />);
    expect(counts, "the counts once the same cards rendered again").toHaveLength(12);
    view.unmount();
  } finally {
    clock.mockRestore();
  }
});
