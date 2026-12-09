import { afterEach, expect, test } from "bun:test";
import { cleanup, render } from "@testing-library/react";
import type { ReactNode } from "react";

import { ComposerFoot } from "./ComposerFoot";

afterEach(cleanup);

const PASTE_LINE = "Paste or drop a picture to show it inline, or any other file to attach it.";

/** The foot as a composer draws it, refusing its send for `submitReason`, with `send` in its slot
 *  where one is given. */
function drawFoot(send?: ReactNode) {
  return render(
    <form>
      <ComposerFoot
        compact={false}
        footId="foot"
        footTone=""
        held={false}
        hint={<p id="foot">Type a message first.</p>}
        pills={[]}
        send={send}
        sendBusy={undefined}
        sendMark={undefined}
        submitReason="Type a message first."
        title="Send"
      >
        <p>The send's state.</p>
      </ComposerFoot>
    </form>
  );
}

test("with no send of its host's, the foot draws its own Send and the line that says why it refuses", () => {
  const view = drawFoot();
  const send = view.getByRole("button", { name: "Send" });
  expect(send).toHaveAttribute("aria-disabled", "true");
  expect(send).toHaveAttribute("aria-describedby", "foot");
  expect(view.getByText("Type a message first.")).toHaveAttribute("id", "foot");
  expect(view.getByText(PASTE_LINE)).toBeInTheDocument();
  expect(view.getByText("The send's state.")).toBeInTheDocument();
});

test("a host's send stands in the slot, in place of the foot's own Send and its line", () => {
  const view = drawFoot(<button type="submit">Reply</button>);
  expect(view.getAllByRole("button").map((button) => button.textContent)).toEqual(["Reply"]);
  expect(view.queryByText("Type a message first.")).toBeNull();
  // What the foot draws above its send stays, in its order, with the host's send after it.
  const words = [...view.container.querySelectorAll("form > *")].map((part) => part.textContent);
  expect(words).toEqual([PASTE_LINE, "The send's state.", "Reply"]);
});
