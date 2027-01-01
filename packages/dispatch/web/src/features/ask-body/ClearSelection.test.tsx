import { afterEach, expect, test } from "bun:test";
import { cleanup, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { ClearSelection } from "./ClearSelection";

afterEach(cleanup);

function Choice({ held = false }: { readonly held?: boolean }): ReactNode {
  const [picked, setPicked] = useState(true);
  const [replied, setReplied] = useState(0);
  return (
    <fieldset>
      <input aria-label="Ship" type="radio" />
      <button onClick={() => setPicked(true)} type="button">
        Pick
      </button>
      <button onClick={() => setPicked(false)} type="button">
        Reset
      </button>
      <button onClick={() => setReplied((at) => at + 1)} type="button">
        Reply
      </button>
      <ClearSelection
        held={held}
        marks={undefined}
        onClear={() => setPicked(false)}
        palette="main"
        picked={picked}
        replied={replied}
      />
    </fieldset>
  );
}

test("Selection cleared is said after Clear selection, and not again after a later reset", async () => {
  const user = userEvent.setup();
  const view = render(<Choice />);
  const live = view.container.querySelector("[aria-live]");
  await user.click(view.getByRole("button", { name: "Clear selection" }));
  expect(live?.textContent).toBe("Selection cleared.");
  await user.click(view.getByRole("button", { name: "Pick" }));
  expect(live?.textContent).toBe("");
  await user.click(view.getByRole("button", { name: "Reset" }));
  expect(live?.textContent).toBe("");
});

test("Selection cleared is no longer said once the reply goes out", async () => {
  const user = userEvent.setup();
  const view = render(<Choice />);
  const live = view.container.querySelector("[aria-live]");
  await user.click(view.getByRole("button", { name: "Clear selection" }));
  expect(live?.textContent).toBe("Selection cleared.");
  await user.click(view.getByRole("button", { name: "Reply" }));
  expect(live?.textContent).toBe("");
});

test("Clear selection is held while the answer is sending", async () => {
  const user = userEvent.setup();
  const view = render(<Choice held />);
  const clear = view.getByRole("button", { name: "Clear selection" });
  expect(clear).toHaveAttribute("aria-disabled", "true");
  await user.click(clear);
  expect(clear).toBeInTheDocument();
});
