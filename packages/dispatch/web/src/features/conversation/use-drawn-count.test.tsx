import { expect, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { useDrawnCount } from "./use-drawn-count";

/** Every card that left the page, by id, in the order it went. */
const unmounted: string[] = [];

/** A card that says when it leaves the page. */
function Card({ id }: { id: string }): ReactNode {
  useLayoutEffect(() => () => void unmounted.push(id), [id]);
  return <li data-turn={id}>{id}</li>;
}

/** A list as the Conversation draws one (`DrawnTurns`): the cards the count says, in order, of
 *  the first `drawable` of them, every card where it names none. */
function List({
  cards,
  drawable = cards.length,
}: {
  cards: readonly { id: string }[];
  drawable?: number;
}): ReactNode {
  const count = useDrawnCount(cards, "all", drawable);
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

/** Lets `tasks` tasks of the page run, each step of the draw among them. */
async function runTasks(tasks: number): Promise<void> {
  await act(async () => {
    for (let task = 0; task < tasks; task += 1) {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    }
  });
}

// The Conversation's cards past its first ones wait for the first answer of the names they draw
// (`DrawnTurns`): the steps draw no card past the first `drawable`, however many tasks pass, and
// draw the rest once it rises.
test("the steps draw no card past the first `drawable` until it rises, then draw the rest", async () => {
  const cards = Array.from({ length: 40 }, (_, index) => ({ id: `card-${index}` }));
  const view = render(<List cards={cards} drawable={20} />);
  try {
    await waitFor(() => expect(drawn()).toHaveLength(20));
    await runTasks(5);
    expect(drawn(), "the cards drawn while the rest wait").toEqual(
      cards.slice(0, 20).map((card) => card.id)
    );
    view.rerender(<List cards={cards} drawable={cards.length} />);
    await waitFor(() => expect(drawn()).toEqual(cards.map((card) => card.id)));
  } finally {
    view.unmount();
  }
});
