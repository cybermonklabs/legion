import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { pressHeld } from "../__tests__/held-press";
import { ShowMore } from "./ShowMore";

test("Show more keeps the focus while the next page is read", async () => {
  const answer = Promise.withResolvers<void>();
  let reads = 0;
  function PagedList() {
    const [fetching, setFetching] = useState(false);
    return (
      <ShowMore
        fetching={fetching}
        hasMore
        onFetch={() => {
          reads += 1;
          setFetching(true);
          void answer.promise.then(() => setFetching(false));
        }}
      />
    );
  }
  const view = render(<PagedList />);
  try {
    const more = screen.getByRole("button", { name: "Show more" });
    await pressHeld(userEvent.setup(), more, { name: "Show more", sent: () => reads });
    expect(more).toHaveAccessibleName("Loading…");
  } finally {
    await act(async () => answer.resolve());
    view.unmount();
  }
});
