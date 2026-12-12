import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { useDrawnCount } from "./use-drawn-count";

/** Every card that left the page, by id, in the order it went. */
const unmounted: string[] = [];

/** A card that says when it leaves the page. */
function Card({ id }: { id: string }): ReactNode {
  useLayoutEffect(() => () => void unmounted.push(id), [id]);
  return <li data-turn={id}>{id}</li>;
}

/** A list as the Conversation draws one (`DrawnTurns`): the cards the count says, in order. */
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

/** The ids of the cards drawn now. */
function drawn(): string[] {
  return Array.from(
    screen.getByRole("list", { name: "Cards" }).querySelectorAll("li"),
    (card) => card.getAttribute("data-turn") ?? ""
  );
}

// A card listed above the cards drawn while the draw is not done - a new conversation, or one
// whose activity moved it up - is drawn with them, and every card drawn before stays drawn and
// mounted, so a reply the reader is writing in one keeps its focus. The row reads the list before
// the draw's next step, which waits for a task of its own.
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
