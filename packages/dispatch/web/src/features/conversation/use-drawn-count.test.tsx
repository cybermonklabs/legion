import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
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
